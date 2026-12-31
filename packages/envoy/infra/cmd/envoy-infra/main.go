package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/infra/barrierread"
	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/fanoutcmd"
	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/infra/roles"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/infra/waitingmetrics"
)

var version = "0.0.0-dev"

var stores = seed.Stores{seed.AWSSecretsManager: seed.AWS, seed.GCPSecretManager: seed.GCP}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "census" {
		signal.Ignore(syscall.SIGPIPE)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, stores, routes.OpenKubectl, barrierread.Open)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, stores seed.Stores, open routes.Opener, openStack barrierread.Opener) int {
	if len(args) > 0 && args[0] == "waiting-items-metrics" {
		return waitingmetrics.Command(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "census" {
		return census.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "seed" {
		return seed.Command(ctx, args[1:], stdout, stderr, stores)
	}
	if len(args) > 0 && args[0] == "render" {
		return render.Command(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "buckets" {
		return buckets.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "routes" {
		return routes.Command(ctx, args[1:], stdout, stderr, open)
	}
	if len(args) > 0 && args[0] == "topology" {
		return topology.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "roles" {
		return roles.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "fanout" {
		return fanoutcmd.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "barrier-read" || args[0] == "step-read") {
		return barrierread.Command(ctx, args[0], args[1:], stdout, stderr, openStack)
	}
	if len(args) > 0 && args[0] == "aws-role-token" {
		return runAWSRoleToken(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "cloudsql-backup-probe" {
		return newCloudSQLBackupProbe().run(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "ecs-task-arn" {
		return runECSTaskARN(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == "--version" {
		if _, err := fmt.Fprintln(stdout, version); err != nil {
			stderrf(stderr, "envoy-infra: could not print the version: %v\n", err)
			return 1
		}
		return 0
	}
	help := len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help")
	if !help {
		stderrf(stderr, "envoy-infra: the command is seed, render, buckets, routes, topology, roles, census, fanout, waiting-items-metrics, barrier-read, step-read, aws-role-token, cloudsql-backup-probe or ecs-task-arn, or --version alone\n")
	}
	stderrf(stderr, "usage: envoy-infra --version\n")
	seed.Command(ctx, []string{"--help"}, stdout, stderr, stores)
	render.Command([]string{"--help"}, stdout, stderr)
	buckets.Command(ctx, []string{"--help"}, stdout, stderr)
	routes.Command(ctx, []string{"--help"}, stdout, stderr, open)
	topology.Command(ctx, []string{"--help"}, stdout, stderr)
	roles.Command(ctx, []string{"--help"}, stdout, stderr)
	census.Usage(stderr)
	fanoutcmd.Command(ctx, []string{"--help"}, stdout, stderr)
	waitingmetrics.Command(ctx, []string{"--help"}, stderr)
	barrierread.Command(ctx, "barrier-read", []string{"--help"}, stdout, stderr, openStack)
	awsRoleTokenUsage(stderr)
	cloudSQLBackupProbeUsage(stderr)
	ecsTaskARNUsage(stderr)
	if help {
		return 0
	}
	return 2
}

func stderrf(stderr io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(stderr, format, args...)
}
