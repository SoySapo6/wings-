package proot

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestStats(t *testing.T) {
	// Create a temporary directory for the mock proc files.
	tmpDir, err := os.MkdirTemp("", "proc")
	assert.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	// Create a mock process.
	cmd := exec.Command("sleep", "10")
	err = cmd.Start()
	assert.NoError(t, err)
	defer cmd.Process.Kill()

	// Create mock proc files.
	pid := cmd.Process.Pid
	procPath := fmt.Sprintf("%s/%d", tmpDir, pid)
	err = os.MkdirAll(procPath, 0755)
	assert.NoError(t, err)

	statmContent := "23313 5437 3753 1 0 5437 0"
	err = os.WriteFile(fmt.Sprintf("%s/statm", procPath), []byte(statmContent), 0644)
	assert.NoError(t, err)

	statContent := "1 (sleep) S 0 1 1 0 -1 4194560 254 0 0 0 13 4 0 0 20 0 1 0 12345 23870208 58 18446744073709551615 1 1 0 0 0 0 0 4096 0 0 0 0 17 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	err = os.WriteFile(fmt.Sprintf("%s/stat", procPath), []byte(statContent), 0644)
	assert.NoError(t, err)

	ioContent := "rchar: 1234\nwchar: 5678\n"
	err = os.WriteFile(fmt.Sprintf("%s/io", procPath), []byte(ioContent), 0644)
	assert.NoError(t, err)

	totalStatContent := "cpu  191494 2197 59858 5675824 1045 0 1028 0 0 0"
	err = os.WriteFile(fmt.Sprintf("%s/stat", tmpDir), []byte(totalStatContent), 0644)
	assert.NoError(t, err)

	e := &Environment{
		Cmd:      cmd,
		procPath: tmpDir,
	}

	stats, err := e.Stats(context.Background())
	assert.NoError(t, err)
	assert.NotNil(t, stats)

	assert.Equal(t, uint64(5437*os.Getpagesize()), stats.Memory)
	assert.Equal(t, uint64(1234), stats.Disk.ReadBytes)
	assert.Equal(t, uint64(5678), stats.Disk.WriteBytes)
	assert.Equal(t, float64(0), stats.CpuAbsolute) // First run, so no previous data.

	// Second run to test CPU usage calculation.
	time.Sleep(time.Second)

	statContent2 := "1 (sleep) S 0 1 1 0 -1 4194560 254 0 0 0 23 14 0 0 20 0 1 0 12345 23870208 58 18446744073709551615 1 1 0 0 0 0 0 4096 0 0 0 0 17 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	err = os.WriteFile(fmt.Sprintf("%s/stat", procPath), []byte(statContent2), 0644)
	assert.NoError(t, err)

	totalStatContent2 := "cpu  191594 2197 59958 5675924 1045 0 1028 0 0 0"
	err = os.WriteFile(fmt.Sprintf("%s/stat", tmpDir), []byte(totalStatContent2), 0644)
	assert.NoError(t, err)

	stats, err = e.Stats(context.Background())
	assert.NoError(t, err)
	assert.NotNil(t, stats)
	assert.True(t, stats.CpuAbsolute > 0)
}
