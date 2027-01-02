package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/barrierread"
	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/fanoutcmd"
	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/infra/render"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/intake/queue"
)

var version = "0.0.0-dev"

var stores = seed.Stores{seed.AWSSecretsManager: seed.AWS, seed.GCPSecretManager: seed.GCP}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "census" {
		signal.Ignore(syscall.SIGPIPE)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, openers{stores: stores, routes: routes.OpenKubectl, stack: barrierread.Open, cluster: kubeclient.InCluster})
	stop()
	os.Exit(code)
}

type openers struct {
	stores  seed.Stores
	routes  routes.Opener
	stack   barrierread.Opener
	cluster accountgate.Opener
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, open openers) int {
	if len(args) > 0 && args[0] == "census" {
		return census.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "seed" {
		return seed.Command(ctx, args[1:], stdout, stderr, open.stores)
	}
	if len(args) > 0 && args[0] == "render" {
		return render.Command(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "buckets" {
		return buckets.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "intake" {
		return runIntake(ctx, args[1:], stdout, stderr, queue.Open)
	}
	if len(args) > 0 && args[0] == "routes" {
		return routes.Command(ctx, args[1:], stdout, stderr, open.routes)
	}
	if len(args) > 0 && args[0] == "topology" {
		return topology.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "barrier-read" || args[0] == "step-read") {
		return barrierread.Command(ctx, args[0], args[1:], stdout, stderr, open.stack)
	}
	if len(args) > 0 && args[0] == "accounts-compare" {
		return accountgate.Command(ctx, args[1:], stdout, stderr, open.cluster)
	}
	if len(args) > 0 && args[0] == "fanout" {
		return fanoutcmd.Command(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "aws-role-token" {
		return runAWSRoleToken(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "nats-sign-in" {
		return runNATSSignIn(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == core.CloudSQLBackupProbeName {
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
		stderrf(stderr, "envoy-infra: the command is seed, render, buckets, intake, routes, topology, census, barrier-read, step-read, accounts-compare, fanout, aws-role-token, nats-sign-in, %s, ecs-task-arn, or --version alone\n", core.CloudSQLBackupProbeName)
	}
	stderrf(stderr, "usage: envoy-infra --version\n")
	seed.Command(ctx, []string{"--help"}, stdout, stderr, open.stores)
	render.Command([]string{"--help"}, stdout, stderr)
	buckets.Command(ctx, []string{"--help"}, stdout, stderr)
	stderrf(stderr, "%s", resendUsage)
	routes.Command(ctx, []string{"--help"}, stdout, stderr, open.routes)
	topology.Command(ctx, []string{"--help"}, stdout, stderr)
	census.Usage(stderr)
	barrierread.Command(ctx, "barrier-read", []string{"--help"}, stdout, stderr, open.stack)
	accountgate.Command(ctx, []string{"--help"}, stdout, stderr, open.cluster)
	fanoutcmd.Command(ctx, []string{"--help"}, stdout, stderr)
	awsRoleTokenUsage(stderr)
	natsSignInUsage(stderr)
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
