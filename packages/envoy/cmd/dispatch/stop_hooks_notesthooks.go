//go:build !testhooks

package main

import (
	"context"
	"net"
	"os"
)

type stopHooks struct{}

func buildStopHooks() (stopHooks, error) { return stopHooks{}, nil }

func (stopHooks) logs() *os.File            { return os.Stderr }
func (stopHooks) beforeLines()              {}
func (stopHooks) afterLines()               {}
func (stopHooks) listening(net.Listener)    {}
func (stopHooks) stopBegan(context.Context) {}
func (stopHooks) stopEnded()                {}
