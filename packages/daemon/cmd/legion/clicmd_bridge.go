package main

// This file bridges the CLI primitives that moved to internal/app/clicmd
// so the remaining cmd/legion files compile without change.

import "github.com/sjawhar/legion/daemon/internal/app/clicmd"

// Type aliases: errors.As and construction work through these.
type exitCode = clicmd.ExitCode
type usageError = clicmd.UsageError
type action = clicmd.Action
type operator = clicmd.Operator

const (
	defaultConfigPath = clicmd.DefaultConfigPath
	daemonServer      = clicmd.DaemonServer
)

var (
	configOnly  = clicmd.ConfigOnly
	noArguments = clicmd.NoArguments
	runs        = clicmd.Runs
	refuse      = clicmd.Refuse
)

var requestTimeout = clicmd.RequestTimeout

func processEnvironment() map[string]string            { return clicmd.ProcessEnvironment() }
func environmentOf(environ []string) map[string]string { return clicmd.EnvironmentOf(environ) }
func refusal(status int, body []byte) string           { return clicmd.Refusal(status, body) }

var daemonClient = clicmd.DaemonClient
