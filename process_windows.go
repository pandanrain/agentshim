//go:build windows

package agentshim

import (
	"os/exec"
	"time"
)

func setupProcessGroup(_ *exec.Cmd) {}

func getProcessGroupID(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	return cmd.Process.Pid
}

func terminateProcessGroup(cmd *exec.Cmd, _ int) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func killProcessGroup(cmd *exec.Cmd, _ int) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func waitProcessWithTimeout(cmd *exec.Cmd, pgid int, terminateFirst bool) error {
	if terminateFirst {
		terminateProcessGroup(cmd, pgid)
	}
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	select {
	case err := <-waitDone:
		return err
	case <-time.After(1500 * time.Millisecond):
		killProcessGroup(cmd, pgid)
		return <-waitDone
	}
}
