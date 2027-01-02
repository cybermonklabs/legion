package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/roleresolution"
)

var sourceCommit string

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type provenance struct {
	Schema int    `json:"schema"`
	API    string `json:"api"`
	Commit string `json:"commit"`
}

type effectiveWindows struct {
	Live    int64 `json:"live_ns"`
	Horizon int64 `json:"horizon_ns"`
}

type productConfig struct {
	ProductCommit      string             `json:"product_commit"`
	ProductEnvironment map[string]*string `json:"product_environment"`
}

type runtimeProvenance struct {
	provenance
	productConfig
	EffectiveWindows effectiveWindows `json:"effective_windows"`
}

func capturedSettings(path, commit string, stderr io.Writer) (config productConfig, windows roleresolution.Windows, caller dispatchenvoy.RoleCaller, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, errors.New("read -product-config failed")
	}
	if err := json.Unmarshal(raw, &config); err != nil || config.ProductCommit != commit {
		return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, errors.New("-product-config must identify this executable's product commit")
	}
	for _, name := range []string{"ENVOY_SESSION_LIVE_WINDOW", "ENVOY_SESSION_GONE_HORIZON"} {
		value, present := config.ProductEnvironment[name]
		if !present {
			return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, fmt.Errorf("-product-config has no captured value for %s", name)
		}
		if value != nil {
			duration, err := time.ParseDuration(*value)
			if err != nil || duration <= 0 {
				return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, fmt.Errorf("-product-config has an invalid positive duration for %s", name)
			}
		}
	}
	machine := config.ProductEnvironment["ENVOY_MACHINE_ID"]
	if machine == nil {
		return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, errors.New("-product-config has no captured value for ENVOY_MACHINE_ID")
	}
	if caller, err = dispatchenvoy.NewRoleCaller(*machine); err != nil {
		return productConfig{}, roleresolution.Windows{}, dispatchenvoy.RoleCaller{}, fmt.Errorf("-product-config has an invalid ENVOY_MACHINE_ID: %w", err)
	}
	environment := func(name string) (string, bool) {
		value := config.ProductEnvironment[name]
		if value == nil {
			return "", false
		}
		return *value, true
	}
	windows.Live, windows.Horizon, err = roleresolution.SessionWindows(slog.New(slog.NewTextHandler(stderr, nil)), environment)
	return config, windows, caller, err
}

type destination struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type reading struct {
	ObservedAt   time.Time      `json:"observed_at"`
	State        string         `json:"state"`
	EventID      *int64         `json:"event_id"`
	Owner        *string        `json:"owner"`
	Since        *time.Time     `json:"since"`
	Destinations []destination  `json:"destinations"`
	Error        *string        `json:"error"`
	ReadDuration *readDurations `json:"read_duration_seconds,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	code := run(ctx, os.Args[1:], sourceCommit, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, commit string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("outbox-oldest-sampler", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.Bool("version", false, "print the embedded source commit and API schema as JSON")
	install := fs.String("install", "", "copy this executable to the existing runner volume, then print its provenance")
	checkConfig := fs.Bool("check-config", false, "validate captured product settings and print them raw, with the effective role windows and role delivery")
	configPath := fs.String("product-config", "", "existing outbox-sampler.json with the actual product commit and captured role-window and role-delivery environment")
	expected := fs.String("expect-commit", "", "required full source commit; refuse a different executable before reading credentials")
	pgFile := fs.String("pg-file", "", "file containing the existing run database URL")
	natsURL := fs.String("nats", "", "existing run NATS URLs, separated by commas; use its configured environment identity")
	out := fs.String("out", "", "private JSONL output file")
	interval := fs.Duration("interval", 5*time.Second, "cadence between independent bounded reads, at least two seconds")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	refuse := func(why string) int {
		_, _ = fmt.Fprintln(stderr, "outbox-oldest-sampler:", why)
		return 2
	}
	if fs.NArg() != 0 || !fullCommit.MatchString(commit) {
		return refuse("needs no positional arguments and a build with an embedded full source commit")
	}
	proof := provenance{Schema: 1, API: "outbox.OldestOwed", Commit: commit}
	if *version {
		if *install != "" || *checkConfig || *configPath != "" || *pgFile != "" || *natsURL != "" || *out != "" {
			return refuse("-version cannot start or install a sampler")
		}
		if err := json.NewEncoder(stdout).Encode(proof); err != nil {
			return 1
		}
		return 0
	}
	if !fullCommit.MatchString(*expected) || *expected != commit {
		return refuse("-expect-commit must equal this executable's embedded full source commit")
	}
	if *install != "" {
		if *checkConfig || *configPath != "" || *pgFile != "" || *natsURL != "" || *out != "" {
			return refuse("-install cannot read the run database or NATS")
		}
		if err := installExecutable(*install); err != nil {
			_, _ = fmt.Fprintln(stderr, "outbox-oldest-sampler: install failed:", err)
			return 1
		}
		if err := json.NewEncoder(stdout).Encode(proof); err != nil {
			return 1
		}
		return 0
	}
	if *configPath == "" {
		return refuse("needs -product-config with the run's captured product settings")
	}
	captured, windows, caller, err := capturedSettings(*configPath, commit, stderr)
	if err != nil {
		return refuse(err.Error())
	}
	runtimeProof := runtimeProvenance{
		provenance: proof, productConfig: captured,
		EffectiveWindows: effectiveWindows{Live: int64(windows.Live), Horizon: int64(windows.Horizon)},
	}
	if *checkConfig {
		if *pgFile != "" || *natsURL != "" || *out != "" {
			return refuse("-check-config cannot start a sampler")
		}
		if err := json.NewEncoder(stdout).Encode(runtimeProof); err != nil {
			return 1
		}
		return 0
	}
	if *pgFile == "" || *natsURL == "" || *out == "" || *interval < 2*time.Second {
		return refuse("needs -pg-file, -nats, -out and -interval of at least two seconds")
	}
	if err := json.NewEncoder(stdout).Encode(runtimeProof); err != nil {
		return 1
	}
	file, err := privateOutput(*out)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "outbox-oldest-sampler: open private output failed")
		return 1
	}
	defer func() { _ = file.Close() }()
	encoder := json.NewEncoder(file)
	unavailable := func(why string) int {
		_ = encoder.Encode(reading{ObservedAt: time.Now().UTC(), State: "unavailable", Error: &why})
		_, _ = fmt.Fprintln(stderr, "outbox-oldest-sampler:", why)
		return 1
	}
	secret, err := os.ReadFile(*pgFile)
	if err != nil {
		return unavailable("read run database credential file failed")
	}
	config, err := store.PoolConfig(strings.TrimSpace(string(secret)))
	if err != nil {
		return unavailable("parse run database credential file failed")
	}
	config.MaxConns, config.MinConns = 2, 0
	config.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	config.ConnConfig.RuntimeParams["application_name"] = "outbox-oldest-sampler"
	config.ConnConfig.Tracer = samplerSQLTiming{}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return unavailable("open run database failed")
	}
	defer pool.Close()
	database := &store.Store{Pool: store.NewPool(pool)}
	urls := strings.Split(*natsURL, ",")
	client, err := bus.Connect(urls, bus.WithEnvironment(os.LookupEnv), bus.WithName("outbox-oldest-sampler"), bus.WithConnectInBackground())
	if err != nil {
		return unavailable("open existing run NATS identity failed")
	}
	defer client.Close()
	roleService, err := envoybus.ConnectRoleService("outbox-oldest-sampler", urls, os.LookupEnv, caller.ReplyPrefix, caller.Subject)
	if err != nil {
		return unavailable("open the run's NATS identity for the role service failed")
	}
	defer roleService.Close()
	holders := dispatchenvoy.NewRoleReader(caller, roleService, clock.Real(), slog.New(slog.NewTextHandler(stderr, nil)))
	deps := outbox.Deps{Store: database, UnsentReads: database.Pool, TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources, RoleClaims: holders, Sessions: roleresolution.NewBuckets(client, windows)}
	read := func() error { return encoder.Encode(readOldest(ctx, deps)) }
	if err := read(); err != nil {
		return 1
	}
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := file.Sync(); err != nil {
				return 1
			}
			return 0
		case <-ticker.C:
			if err := read(); err != nil {
				return 1
			}
		}
	}
}

func readOldest(ctx context.Context, deps outbox.Deps) reading {
	began := time.Now()
	r := reading{ObservedAt: began.UTC(), State: "none"}
	timing := &readTiming{}
	ctx = context.WithValue(ctx, timingKey{}, timing)
	if deps.RoleClaims != nil {
		deps.RoleClaims = timedSamplerClaims{ClaimStore: deps.RoleClaims, timing: timing}
	}
	if deps.Sessions != nil {
		deps.Sessions = timedSamplerSessions{SessionLookup: deps.Sessions, timing: timing}
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	owed, err := outbox.OldestOwed(readCtx, deps)
	if err != nil {
		r.State, r.Error = "unavailable", new(err.Error())
	} else if owed != nil {
		r.State, r.ObservedAt, r.EventID, r.Owner, r.Since = "owed", owed.ObservedAt.UTC(), new(owed.EventID), new(owed.Owner), new(owed.Since)
		for _, d := range owed.Destinations {
			r.Destinations = append(r.Destinations, destination{Kind: d.Kind, Key: d.Key})
		}
	}
	r.ReadDuration = timing.result(began)
	return r
}

func privateOutput(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func installExecutable(path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	input, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.CreateTemp(filepath.Dir(path), ".outbox-oldest-sampler-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(output.Name()) }()
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Chmod(0o755); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	return os.Rename(output.Name(), path)
}
