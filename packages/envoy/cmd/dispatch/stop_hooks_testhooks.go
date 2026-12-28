//go:build testhooks

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	holdLinesBuild    string
	serveFailureBuild string
	holdStopBuild     string
)

type stopHooks struct {
	holdLines, serveFailure, holdStop bool
}

func buildStopHooks() (hooks stopHooks, err error) {
	if hooks.holdLines, err = buildSwitch("holdLinesBuild", holdLinesBuild); err != nil {
		return stopHooks{}, err
	}
	if hooks.serveFailure, err = buildSwitch("serveFailureBuild", serveFailureBuild); err != nil {
		return stopHooks{}, err
	}
	if hooks.holdStop, err = buildSwitch("holdStopBuild", holdStopBuild); err != nil {
		return stopHooks{}, err
	}
	return hooks, nil
}

func buildSwitch(name, value string) (bool, error) {
	if value != "" && value != "on" {
		return false, fmt.Errorf("main.%s=%q is not on", name, value)
	}
	return value == "on", nil
}

func (h stopHooks) logs() *os.File {
	if h.holdLines {
		return os.Stdout
	}
	return os.Stderr
}

func (h stopHooks) beforeLines() {
	if h.holdLines {
		holdStandardError()
	}
}

func (h stopHooks) afterLines() {
	if h.holdLines {
		os.Stderr = os.Stdout
	}
}

func (h stopHooks) listening(listener net.Listener) {
	if !h.serveFailure {
		return
	}
	received := make(chan os.Signal, 1)
	signal.Notify(received, syscall.SIGUSR2)
	go func() {
		<-received
		_ = listener.Close()
	}()
}

func (h stopHooks) stopBegan(signals context.Context) {
	if h.holdStop {
		slog.Info(stopHeldLine)
		<-signals.Done()
	}
}

func (h stopHooks) stopEnded() {
	if h.holdLines {
		slog.Info(stopEndedLine)
	}
}

func holdStandardError() {
	var stat unix.Stat_t
	if err := unix.Fstat(heldStandardErrorFD, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		slog.Error("dispatch: the held-lines build needs its full standard-error pipe", "fd", heldStandardErrorFD, "error", err)
		os.Exit(2)
	}
	if err := unix.Dup2(heldStandardErrorFD, syscall.Stderr); err != nil {
		slog.Error("dispatch: install the held standard-error pipe", "error", err)
		os.Exit(2)
	}
	if err := unix.SetNonblock(syscall.Stderr, false); err != nil {
		slog.Error("dispatch: make the held standard-error pipe blocking", "error", err)
		os.Exit(2)
	}
	_ = unix.Close(heldStandardErrorFD)
}
