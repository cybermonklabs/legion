//go:build linux

// Command holddriver drives the external-process runtime writer-exclusion proof.
// It owns real nats-server, secrets-broker (cmd/cipherd) and dev-oidc-issuer children
// through holdnative, composes writerhold.NewDeps over holdnative.Host and
// holdnative.Brokers, and executes candidate commands only through heldcmd.Run.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/buildversion"
)

const (
	statusPass    = "PASS"
	statusFail    = "FAIL"
	statusUnknown = "UNKNOWN"

	exitPass    = 0
	exitFail    = 1
	exitUsage   = 2
	exitUnknown = 3
)

type driverConfig struct {
	caseName    string
	natsBin     string
	natsVersion string
	brokerBin   string
	issuerBin   string
	workDir     string
	fault       string
	jsonOut     string
	pgDSN       string
	timeout     time.Duration

	// hookedQueuedWork runs the hooked queued-work forced arrangement (hooked_queued_work.go) on
	// hookedNatsBin instead of a case of the thirteen-case set.
	hookedQueuedWork bool
	hookedNatsBin    string
}

type serverSummary struct {
	Name        string `json:"name"`
	ServerID    string `json:"server_id"`
	Version     string `json:"version"`
	ClientPort  int    `json:"client_port"`
	MonitorPort int    `json:"monitor_port"`
	Generations int    `json:"generations"`
}

type replicaSummary struct {
	Name        string            `json:"name"`
	Identity    string            `json:"identity"`
	HTTPPort    int               `json:"http_port"`
	MetricsAddr string            `json:"metrics_addr"`
	HoldRead    bool              `json:"hold_read"`
	LogPath     string            `json:"log_path"`
	Decisions   map[string]uint64 `json:"decisions,omitempty"`
}

type caseReport struct {
	Case           string           `json:"case"`
	Version        string           `json:"version"`
	Status         string           `json:"status"`
	Assertion      string           `json:"assertion,omitempty"`
	Step           string           `json:"step,omitempty"`
	Detail         string           `json:"detail,omitempty"`
	Fault          string           `json:"fault,omitempty"`
	FaultEngaged   bool             `json:"fault_engaged"`
	DriverPath     string           `json:"driver_path"`
	DriverSHA256   string           `json:"driver_sha256"`
	DriverRevision string           `json:"driver_revision"`
	RunDir         string           `json:"run_dir,omitempty"`
	Servers        []serverSummary  `json:"servers,omitempty"`
	AuthReplicas   []replicaSummary `json:"auth_replicas,omitempty"`
	HoldStatus     string           `json:"hold_status,omitempty"`
	Evidence       map[string]any   `json:"evidence,omitempty"`
	Hooked         *hookedEvidence  `json:"hooked,omitempty"`
}

func main() {
	os.Exit(runMain(os.Args[1:]))
}

func runMain(args []string) int {
	cfg, code := parseFlags(args)
	if code >= 0 {
		return code
	}
	driverPath, driverDigest, driverRev := driverIdentity()
	report := caseReport{
		Case:           cfg.caseName,
		Version:        cfg.natsVersion,
		Status:         statusUnknown,
		Fault:          cfg.fault,
		DriverPath:     driverPath,
		DriverSHA256:   driverDigest,
		DriverRevision: driverRev,
		Evidence:       map[string]any{},
	}

	if cfg.pgDSN == "" {
		report.Step = "postgres"
		report.Detail = "neither LEGION_TEST_PG_DSN nor DATABASE_URL is set"
		return emitReport(cfg, report)
	}

	runner, ok := caseTable()[cfg.caseName]
	if cfg.hookedQueuedWork {
		runner, ok = caseHookedQueuedWork, true
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "holddriver: unknown case %q\n", cfg.caseName)
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()

	runner(ctx, cfg, &report)
	return emitReport(cfg, report)
}

func parseFlags(args []string) (driverConfig, int) {
	var cfg driverConfig
	fs := flag.NewFlagSet("holddriver", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&cfg.caseName, "case", "", "required runtime case name")
	fs.StringVar(&cfg.natsBin, "nats-bin", "", "absolute path to prebuilt nats-server binary")
	fs.StringVar(&cfg.natsVersion, "nats-version", "", "pinned nats-server major.minor.patch version")
	fs.StringVar(&cfg.brokerBin, "broker-bin", "", "absolute path to prebuilt broker (cipherd) binary")
	fs.StringVar(&cfg.issuerBin, "issuer-bin", "", "absolute path to prebuilt dev-oidc-issuer binary")
	fs.StringVar(&cfg.workDir, "work-dir", "", "existing absolute directory for this case's run")
	fs.StringVar(&cfg.fault, "fault", "", "optional fault variant name")
	fs.StringVar(&cfg.jsonOut, "json-out", "", "optional path to write JSON report")
	fs.DurationVar(&cfg.timeout, "timeout", 4*time.Minute, "per-case execution timeout")
	fs.BoolVar(&cfg.hookedQueuedWork, "hooked-queued-work", false, "run the hooked queued-work forced arrangement instead of a case")
	fs.StringVar(&cfg.hookedNatsBin, "hooked-nats-bin", "", "absolute path to the prebuilt hooked nats-server binary (--hooked-queued-work)")
	if err := fs.Parse(args); err != nil {
		return cfg, exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "holddriver: unexpected argument %q\n", fs.Arg(0))
		return cfg, exitUsage
	}
	// The hooked arrangement runs on the hooked nats-server alone, under its own name.
	if cfg.hookedQueuedWork {
		if cfg.caseName != "" || cfg.natsBin != "" {
			fmt.Fprintln(os.Stderr, "holddriver: --hooked-queued-work runs on --hooked-nats-bin and takes no --case or --nats-bin")
			return cfg, exitUsage
		}
		if cfg.hookedNatsBin == "" || !filepath.IsAbs(cfg.hookedNatsBin) {
			fmt.Fprintf(os.Stderr, "holddriver: --hooked-queued-work needs an absolute --hooked-nats-bin: %q\n", cfg.hookedNatsBin)
			return cfg, exitUsage
		}
		cfg.caseName = hookedCaseName
		cfg.natsBin = cfg.hookedNatsBin
	} else if cfg.hookedNatsBin != "" {
		fmt.Fprintln(os.Stderr, "holddriver: --hooked-nats-bin needs --hooked-queued-work")
		return cfg, exitUsage
	}
	for _, req := range []struct{ flagName, val string }{
		{"--case", cfg.caseName},
		{"--nats-bin", cfg.natsBin},
		{"--nats-version", cfg.natsVersion},
		{"--broker-bin", cfg.brokerBin},
		{"--issuer-bin", cfg.issuerBin},
		{"--work-dir", cfg.workDir},
	} {
		if req.val == "" {
			fmt.Fprintf(os.Stderr, "holddriver: %s is required\n", req.flagName)
			return cfg, exitUsage
		}
	}
	for _, p := range []struct{ flagName, val string }{
		{"--nats-bin", cfg.natsBin},
		{"--broker-bin", cfg.brokerBin},
		{"--issuer-bin", cfg.issuerBin},
		{"--work-dir", cfg.workDir},
	} {
		if !filepath.IsAbs(p.val) {
			fmt.Fprintf(os.Stderr, "holddriver: %s must be an absolute path: %q\n", p.flagName, p.val)
			return cfg, exitUsage
		}
	}
	cfg.pgDSN = strings.TrimSpace(os.Getenv("LEGION_TEST_PG_DSN"))
	if cfg.pgDSN == "" {
		cfg.pgDSN = strings.TrimSpace(os.Getenv("DATABASE_URL"))
	}
	return cfg, -1
}

func driverIdentity() (path, digest, revision string) {
	exe, err := os.Executable()
	if err == nil {
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
			exe = resolved
		}
		path = exe
		if sum, serr := fileSHA256(exe); serr == nil {
			digest = sum
		}
	}
	revision = buildversion.String()
	if info, ok := debug.ReadBuildInfo(); ok {
		var vcsRev, vcsMod string
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				vcsRev = s.Value
			case "vcs.modified":
				vcsMod = s.Value
			}
		}
		if vcsRev != "" {
			revision = fmt.Sprintf("%s (vcs.revision=%s vcs.modified=%s)", revision, vcsRev, vcsMod)
		}
	}
	return path, digest, revision
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", h.Sum(nil)), nil
}

func emitReport(cfg driverConfig, report caseReport) int {
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "holddriver: marshal report: %v\n", err)
		return exitUnknown
	}
	if cfg.jsonOut != "" {
		if err := os.WriteFile(cfg.jsonOut, append(raw, '\n'), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "holddriver: write json report %s: %v\n", cfg.jsonOut, err)
			return exitUnknown
		}
	}
	fmt.Printf("CASE %s VERSION %s STATUS %s", report.Case, report.Version, report.Status)
	if report.Assertion != "" {
		fmt.Printf(" ASSERTION %s", report.Assertion)
	}
	if report.Step != "" {
		fmt.Printf(" STEP %s", report.Step)
	}
	if report.Detail != "" {
		fmt.Printf(" DETAIL %q", report.Detail)
	}
	fmt.Println()
	switch report.Status {
	case statusPass:
		return exitPass
	case statusFail:
		return exitFail
	default:
		return exitUnknown
	}
}

func markUnknown(r *caseReport, step, format string, args ...any) {
	r.Status = statusUnknown
	r.Step = step
	r.Detail = fmt.Sprintf(format, args...)
}

func markFail(r *caseReport, assertion, format string, args ...any) {
	r.Status = statusFail
	r.Assertion = assertion
	r.Detail = fmt.Sprintf(format, args...)
}

func markPass(r *caseReport, format string, args ...any) {
	r.Status = statusPass
	r.Detail = fmt.Sprintf(format, args...)
}

type caseFunc func(ctx context.Context, cfg driverConfig, report *caseReport)

func caseTable() map[string]caseFunc {
	return map[string]caseFunc{
		"existing-client":         caseExistingClient,
		"new-client":              caseNewClient,
		"reconnect":               caseReconnect,
		"new-ordinary-credential": caseNewOrdinaryCredential,
		"operator-auth-only":      caseOperatorAuthOnly,
		"queued-work":             caseQueuedWork,
		"server-originated-write": caseServerOriginatedWrite,
		"unknown-row":             caseUnknownRow,
		"unenforcing-replica":     caseUnenforcingReplica,
		"incomplete-restart":      caseIncompleteRestart,
		"unsupported-topology":    caseUnsupportedTopology,
		"release":                 caseRelease,
		"abort":                   caseAbort,
	}
}
