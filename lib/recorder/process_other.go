//go:build !unix

package recorder

import (
	"os"
	"os/exec"
)

var (
	gracefulStopSignal  os.Signal = os.Interrupt
	interruptStopSignal os.Signal = os.Interrupt
	immediateStopSignal os.Signal = os.Kill
)

func configureProcessGroup(cmd *exec.Cmd) {}

func stopProcessGroup(cmd *exec.Cmd, signal os.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Signal(signal)
}
