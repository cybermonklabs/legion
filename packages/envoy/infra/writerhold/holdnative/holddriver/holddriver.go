//go:build linux

// Package holddriver is the library of the external-process runtime writer-exclusion proof, which
// holddriver_test drives. It owns real nats-server, secrets-broker (cmd/cipherd) and
// dev-oidc-issuer children through holdnative, composes writerhold.NewDeps over holdnative.Host and
// holdnative.Brokers, and executes candidate commands only through heldcmd.Run.
package holddriver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/sjawhar/envoy/internal/buildversion"
)

const (
	statusPass    = "PASS"
	statusFail    = "FAIL"
	statusUnknown = "UNKNOWN"

	// exitUnknown is the exit runHeldCmd reports for a word heldcmd does not handle: none of a
	// command's own exits (0, 1 and 2).
	exitUnknown = 3
)

type driverConfig struct {
	natsBin     string
	natsVersion string
	brokerBin   string
	issuerBin   string
	workDir     string
	pgDSN       string
	deadline    time.Time // when the test binary's own limit ends it; zero without one
	ports       *fixedPortAllocator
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
	Form           string           `json:"form,omitempty"`
	Version        string           `json:"version"`
	Status         string           `json:"status"`
	Assertion      string           `json:"assertion,omitempty"`
	Step           string           `json:"step,omitempty"`
	Detail         string           `json:"detail,omitempty"`
	DriverPath     string           `json:"driver_path"`
	DriverSHA256   string           `json:"driver_sha256"`
	DriverRevision string           `json:"driver_revision"`
	RunDir         string           `json:"run_dir,omitempty"`
	Servers        []serverSummary  `json:"servers,omitempty"`
	AuthReplicas   []replicaSummary `json:"auth_replicas,omitempty"`
	HoldStatus     string           `json:"hold_status,omitempty"`
	Evidence       map[string]any   `json:"evidence,omitempty"`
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

type formFunc func(ctx context.Context, cfg driverConfig, form string, report *caseReport)

type runtimeCase struct {
	run     caseFunc
	forms   []string
	runForm formFunc
}

func caseTable() map[string]runtimeCase {
	return map[string]runtimeCase{
		"existing-client":         {run: caseExistingClient},
		"new-client":              {run: caseNewClient},
		"reconnect":               {run: caseReconnect},
		"new-ordinary-credential": {run: caseNewOrdinaryCredential},
		"operator-auth-only":      {run: caseOperatorAuthOnly},
		"queued-work":             {run: caseQueuedWork},
		"server-originated-write": {forms: serverOriginatedWriteCaseForms, runForm: caseServerOriginatedWriteForm},
		"unknown-row":             {run: caseUnknownRow},
		"unenforcing-replica":     {run: caseUnenforcingReplica},
		"incomplete-restart":      {run: caseIncompleteRestart},
		"unsupported-topology":    {forms: unsupportedTopologyCaseForms, runForm: caseUnsupportedTopologyForm},
		"release":                 {run: caseRelease},
		"abort":                   {run: caseAbort},
	}
}
