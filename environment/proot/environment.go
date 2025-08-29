package proot

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"emperror.dev/errors"
	"github.com/apex/log"
	"github.com/pterodactyl/wings/environment"
	"github.com/pterodactyl/wings/events"
	"github.com/pterodactyl/wings/system"
)

// StdWriter is a writer that is used to stream the logs from the running command to the
// log callback function.
type StdWriter struct {
	w func([]byte)
}

// Write writes the given bytes to the underlying writer.
func (sw *StdWriter) Write(p []byte) (n int, err error) {
	sw.w(p)
	return len(p), nil
}

type Metadata struct {
	// The rootfs path for this environment.
	RootFS string

	// The command invocation string to use for the server.
	Invocation string

	// The working directory for the server.
	Cwd string

	// The bindings for the proot command.
	Bindings []string
}

// Ensure that the Docker environment is always implementing all the methods
// from the base environment interface.
var _ environment.ProcessEnvironment = (*Environment)(nil)

type Environment struct {
	mu sync.RWMutex

	// The public identifier for this environment.
	Id string

	// The environment configuration.
	Configuration *environment.Configuration

	meta *Metadata

	// The command process for the running server instance.
	Cmd *exec.Cmd

	// The stdin writer for the process.
	stdin io.WriteCloser

	// Controls the hijacked response stream which exists only when we're attached to
	// the running container instance.
	// stream *types.HijackedResponse

	// Holds the stats stream used by the polling commands so that we can easily close it out.
	// stats io.ReadCloser

	emitter *events.Bus

	logCallbackMx sync.Mutex
	logCallback   func([]byte)

	// Tracks the environment state.
	st *system.AtomicString

	// Determines if the stats polling is currently running.
	listening *system.AtomicBool

	// The last measured CPU time.
	lastCpuTime uint64

	// The last measured total system CPU time.
	lastTotalCpuTime uint64

	// The time of the last CPU measurement.
	lastCpuTimeRead time.Time

	// The path to the proc filesystem.
	procPath string

	// The start time of the process.
	startTime time.Time

	ctx       context.Context
	cancelCtx context.CancelFunc
}

// New creates a new base proot environment.
func New(id string, m *Metadata, c *environment.Configuration) (*Environment, error) {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Environment{
		Id:            id,
		Configuration: c,
		meta:          m,
		st:            system.NewAtomicString(environment.ProcessOfflineState),
		emitter:       events.NewBus(),
		listening:     system.NewAtomicBool(false),
		procPath:      "/proc",
		ctx:           ctx,
		cancelCtx:     cancel,
	}
	return e, nil
}

func (e *Environment) log() *log.Entry {
	return log.WithField("environment", e.Type()).WithField("server_id", e.Id)
}

func (e *Environment) Type() string {
	return "proot"
}

func (e *Environment) Config() *environment.Configuration {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.Configuration
}

func (e *Environment) Events() *events.Bus {
	return e.emitter
}

func (e *Environment) Exists() (bool, error) {
	_, err := os.Stat(e.meta.RootFS)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (e *Environment) IsRunning(ctx context.Context) (bool, error) {
	return e.Cmd != nil && e.Cmd.Process != nil && e.Cmd.ProcessState == nil, nil
}

func (e *Environment) InSituUpdate() error {
	// Proot does not support in-situ updates.
	return nil
}

func (e *Environment) OnBeforeStart(ctx context.Context) error {
	e.log().Info("on before start")
	// Not sure what to do here yet.
	return nil
}

func (e *Environment) Start(ctx context.Context) error {
	e.SetState(environment.ProcessStartingState)

	p, err := e.getCommand()
	if err != nil {
		return err
	}
	e.Cmd = p

	// Attach to the process before starting it.
	if err := e.Attach(ctx); err != nil {
		return err
	}

	if err := e.Cmd.Start(); err != nil {
		return errors.Wrap(err, "proot: failed to start command")
	}
	e.startTime = time.Now()

	// Start polling for stats if we are not already doing so.
	if !e.listening.Load() {
		e.listening.Store(true)
		go e.pollStats(e.ctx)
	}

	e.SetState(environment.ProcessRunningState)
	go func() {
		if err := e.Cmd.Wait(); err != nil {
			e.log().WithField("error", err).Error("proot: command failed")
		}
		e.SetState(environment.ProcessOfflineState)
	}()
	return nil
}

// getCommand returns the exec.Cmd instance that will be used to run the server.
func (e *Environment) getCommand() (*exec.Cmd, error) {
	// Prepend the proot command and its arguments to the server's command.
	args := []string{
		"-r",
		e.meta.RootFS,
	}
	for _, binding := range e.meta.Bindings {
		args = append(args, "-b", binding)
	}
	args = append(args, e.meta.Invocation)

	cmd := exec.Command("proot", args...)
	cmd.Dir = e.meta.Cwd
	cmd.Env = e.Config().EnvironmentVariables()

	return cmd, nil
}

func (e *Environment) Stop(ctx context.Context) error {
	e.SetState(environment.ProcessStoppingState)
	if e.Cmd == nil || e.Cmd.Process == nil {
		e.SetState(environment.ProcessOfflineState)
		return nil
	}
	// Stop the stats polling.
	if e.listening.Load() {
		e.cancelCtx()
		e.listening.Store(false)
	}
	return e.Cmd.Process.Kill()
}

func (e *Environment) WaitForStop(ctx context.Context, duration time.Duration, terminate bool) error {
	if e.State() == environment.ProcessOfflineState {
		return nil
	}

	timeout := time.After(duration)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			if terminate {
				return e.Terminate(ctx, "SIGKILL")
			}
			return errors.New("proot: process did not stop in time")
		case <-ticker.C:
			if e.State() == environment.ProcessOfflineState {
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// No change.

func (e *Environment) Terminate(ctx context.Context, signal string) error {
	if e.Cmd == nil || e.Cmd.Process == nil {
		return nil
	}

	var sig os.Signal
	switch signal {
	case "SIGKILL":
		sig = syscall.SIGKILL
	case "SIGTERM":
		sig = syscall.SIGTERM
	case "SIGINT":
		sig = syscall.SIGINT
	default:
		return errors.New("proot: unsupported signal: " + signal)
	}

	return e.Cmd.Process.Signal(sig)
}

func (e *Environment) Destroy() error {
	e.log().Info("proot: destroying environment")
	return nil
}

func (e *Environment) ExitState() (uint32, bool, error) {
	if e.Cmd == nil || e.Cmd.ProcessState == nil {
		return 0, false, nil
	}
	// TODO: Check if the process was killed by OOM.
	return uint32(e.Cmd.ProcessState.ExitCode()), false, nil
}

func (e *Environment) Create() error {
	e.log().Info("proot: creating environment")
	// The rootfs is expected to be created by the user or another process.
	// We just need to make sure the directory exists.
	exists, err := e.Exists()
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("proot: rootfs does not exist")
	}
	return nil
}

func (e *Environment) Attach(ctx context.Context) error {
	if e.Cmd == nil {
		return errors.New("proot: command is not initialized")
	}

	stdout, err := e.Cmd.StdoutPipe()
	if err != nil {
		return errors.Wrap(err, "proot: failed to get stdout pipe")
	}

	stderr, err := e.Cmd.StderrPipe()
	if err != nil {
		return errors.Wrap(err, "proot: failed to get stderr pipe")
	}

	stdin, err := e.Cmd.StdinPipe()
	if err != nil {
		return errors.Wrap(err, "proot: failed to get stdin pipe")
	}
	e.stdin = stdin

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		// We don't need to do anything with the error here, just log it and move on.
		// The process will be terminated when the reader is closed.
		io.Copy(&StdWriter{w: e.logCallback}, stdout)
	}()

	go func() {
		defer wg.Done()
		io.Copy(&StdWriter{w: e.logCallback}, stderr)
	}()

	go func() {
		wg.Wait()
		e.log().Info("proot: stdout and stderr readers have been closed")
	}()

	return nil
}

func (e *Environment) SendCommand(cmd string) error {
	if e.stdin == nil {
		return errors.New("proot: stdin is not initialized")
	}
	_, err := io.WriteString(e.stdin, cmd+"\n")
	return err
}

func (e *Environment) Readlog(lines int) ([]string, error) {
	e.log().Info("proot: Readlog is not implemented")
	return []string{}, nil
}

func (e *Environment) State() string {
	return e.st.Load()
}

func (e *Environment) SetState(state string) {
	e.st.Store(state)
	e.emitter.Publish(environment.StateChangeEvent, state)
}

func (e *Environment) Uptime(ctx context.Context) (int64, error) {
	running, err := e.IsRunning(ctx)
	if err != nil {
		return 0, err
	}
	if !running {
		return 0, nil
	}
	return time.Since(e.startTime).Milliseconds(), nil
}

func (e *Environment) SetLogCallback(f func([]byte)) {
	e.logCallbackMx.Lock()
	defer e.logCallbackMx.Unlock()
	e.logCallback = f
}
