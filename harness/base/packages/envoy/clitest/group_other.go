//go:build !unix

package clitest

import (
	"context"
	"os/exec"
)

func inOwnGroup(*exec.Cmd) {}

func waitGroup(context.Context, *exec.Cmd) bool { return true }
