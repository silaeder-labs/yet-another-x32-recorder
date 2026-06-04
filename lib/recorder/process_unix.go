//go:build unix

package recorder

import (
	"os"
	"os/exec"
	"syscall"
)

var (
	gracefulStopSignal  os.Signal = syscall.SIGTERM
	interruptStopSignal os.Signal = syscall.SIGINT
	immediateStopSignal os.Signal = syscall.SIGKILL
)

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stopProcessGroup(cmd *exec.Cmd, signal os.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	sig, ok := signal.(syscall.Signal)
	if !ok {
		return cmd.Process.Signal(signal)
	}
	return syscall.Kill(-cmd.Process.Pid, sig)
}
