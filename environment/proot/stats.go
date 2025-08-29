package proot

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pterodactyl/wings/environment"
)

// Polls the stats for the server instance every 2 seconds and emits them to
// the event bus.
func (e *Environment) pollStats(ctx context.Context) {
	ticker := time.NewTicker(time.Second * 2)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			stats, err := e.Stats(ctx)
			if err != nil {
				e.log().WithField("error", err).Warn("proot: failed to get stats for server")
				continue
			}
			if stats == nil {
				continue
			}
			e.Events().Publish(environment.ResourceEvent, stats)
		}
	}
}

// Stats returns the current stats for the server instance.
func (e *Environment) Stats(ctx context.Context) (*environment.Stats, error) {
	if e.Cmd == nil || e.Cmd.Process == nil {
		return nil, nil
	}

	pid := e.Cmd.Process.Pid
	statPath := fmt.Sprintf("%s/%d/stat", e.procPath, pid)
	statmPath := fmt.Sprintf("%s/%d/statm", e.procPath, pid)
	ioPath := fmt.Sprintf("%s/%d/io", e.procPath, pid)

	// Get memory usage.
	statm, err := os.ReadFile(statmPath)
	if err != nil {
		return nil, err
	}
	if len(statm) == 0 {
		return nil, nil
	}
	fields := strings.Fields(string(statm))
	if len(fields) < 2 {
		return nil, nil
	}
	mem, _ := strconv.ParseUint(fields[1], 10, 64)

	// Get CPU usage.
	stat, err := os.ReadFile(statPath)
	if err != nil {
		return nil, err
	}
	if len(stat) == 0 {
		return nil, nil
	}
	fields = strings.Fields(string(stat))
	if len(fields) < 15 {
		return nil, nil
	}
	utime, _ := strconv.ParseUint(fields[13], 10, 64)
	stime, _ := strconv.ParseUint(fields[14], 10, 64)
	processCpuTime := utime + stime

	// Get total system CPU time from /proc/stat.
	// The first line of /proc/stat is the total CPU time for the system.
	// The values are: user, nice, system, idle, iowait, irq, softirq
	totalStat, err := os.ReadFile(fmt.Sprintf("%s/stat", e.procPath))
	if err != nil {
		return nil, err
	}
	if len(totalStat) == 0 {
		return nil, nil
	}
	lines := strings.Split(string(totalStat), "\n")
	if len(lines) == 0 {
		return nil, nil
	}
	totalFields := strings.Fields(lines[0])
	if len(totalFields) < 2 {
		return nil, nil
	}

	var totalCpuTime uint64
	for i := 1; i < len(totalFields); i++ {
		val, _ := strconv.ParseUint(totalFields[i], 10, 64)
		totalCpuTime += val
	}

	var cpuUsage float64
	if e.lastCpuTime > 0 {
		cpuDiff := float64(processCpuTime - e.lastCpuTime)
		totalDiff := float64(totalCpuTime - e.lastTotalCpuTime)
		if totalDiff > 0 {
			cpuUsage = (cpuDiff / totalDiff) * 100.0
		}
	}

	e.lastCpuTime = processCpuTime
	e.lastTotalCpuTime = totalCpuTime
	e.lastCpuTimeRead = time.Now()

	// Get disk I/O stats.
	var diskRead, diskWrite uint64
	io, err := os.ReadFile(ioPath)
	if err == nil {
		lines := strings.Split(string(io), "\n")
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			switch fields[0] {
			case "rchar:":
				diskRead, _ = strconv.ParseUint(fields[1], 10, 64)
			case "wchar:":
				diskWrite, _ = strconv.ParseUint(fields[1], 10, 64)
			}
		}
	}

	return &environment.Stats{
		Memory:      mem * uint64(os.Getpagesize()),
		CpuAbsolute: cpuUsage,
		Disk: environment.DiskStats{
			ReadBytes:  diskRead,
			WriteBytes: diskWrite,
		},
	}, nil
}
