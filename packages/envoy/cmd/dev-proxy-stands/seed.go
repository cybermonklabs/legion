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
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/judge/replay/replaytest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// runSeedPersonDecisions runs with the stack broker's environment and its policy.
// JudgeRemote stays false: these are decisions made by the key's person.
func runSeedPersonDecisions(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("seed-person-decisions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	database := fs.String("database-url", "", "the isolated fixture database URL")
	name := fs.String("key", "", "the key whose person decisions are replayed")
	days := fs.Int("days", 31, "the number of daily person decisions")
	issue := fs.String("issue", standInOpenIssue, "the issue each request names")
	target := fs.String("target", "https://github.com/acme-org/widgets", "the signed target; empty names none")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if *database == "" || *name == "" || *days < 1 || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "seed-person-decisions: --database-url, --key and positive --days are required")
		return exitUsageError
	}
	err := seedPersonDecisions(ctx, *database, *name, *days, *issue, *target, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "seed-person-decisions:", err)
		return 1
	}
	return 0
}

func seedPersonDecisions(ctx context.Context, database, name string, days int, issue, target string, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	machine, err := fixtureMachine(ctx, database)
	if err != nil {
		return err
	}
	defer machine.Store.Close()
	st, cur := machine.Store, machine.Policy
	secret, ok := cur.Get().Secrets[name]
	if !ok {
		return fmt.Errorf("the policy does not serve %s", name)
	}
	page, err := replaytest.BrowserSession(ctx, st, secret.Owner)
	if err != nil {
		return err
	}
	locations := []string{}
	if target != "" {
		locations = append(locations, target)
	}
	decisions, err := replaytest.SeedMonth(ctx, replaytest.Fixture{Store: st, Machine: machine, Page: page, Until: time.Now().Add(-time.Hour).Truncate(time.Hour), Days: days, Name: name, Requester: "replay-requester@example.test", Lifetime: 600, Projects: []string{standInProject}, Locations: locations, Reason: func(day int) string {
		return fmt.Sprintf("%s: read %s for the replay fixture (request %d)", issue, target, day)
	}})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(decisions)
}

// fixtureMachine is a request machine on database under the stack broker's environment, reading
// the secrets through the store's registry entry as cipherd does (backends.Lookup, OpenStore). Only
// the development store, memory, is accepted (Backend.Development).
func fixtureMachine(ctx context.Context, database string) (*requests.Machine, error) {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return nil, err
	}
	backend, err := backends.Lookup(cfg.Secrets.Store())
	if err != nil {
		return nil, err
	}
	if !backend.Development() {
		return nil, errors.New("the fixture requires the memory development store")
	}
	opened, err := backend.OpenStore(ctx, cfg.Secrets)
	if err != nil {
		return nil, err
	}
	local := opened.Store
	var profiles policy.Profiles
	if cfg.ProfilesFile != "" {
		data, err := os.ReadFile(cfg.ProfilesFile)
		if err != nil {
			return nil, err
		}
		profiles, err = policy.ParseProfiles(data)
		if err != nil {
			return nil, err
		}
	}
	st, err := store.Open(ctx, database)
	if err != nil {
		return nil, err
	}
	cur, err := policy.NewCurrent(ctx, policy.Loader{Store: local, Profiles: profiles, Revisions: st, Configuration: cfg.PolicyConfiguration}, 24*time.Hour)
	if err != nil {
		st.Close()
		return nil, err
	}
	machine := &requests.Machine{Store: st, Policy: cur, Secrets: local, PendingTTL: 12 * time.Hour, Audience: cfg.PublicURL, Skew: time.Minute, Replay: (&enroll.Service{Store: st}).Replay, Log: slog.New(slog.DiscardHandler)}
	machine.Chain = requests.NewChainVerifier(st, cfg.PublicURL, time.Minute, cur)
	return machine, nil
}

// runScopeDigest reproduces the API race fixture's lifetime-only stale digest.
func runScopeDigest(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scope-digest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("held", "", "the held record JSON")
	lifetime := fs.Int("lifetime", 300, "the lifetime whose scope digest to compute")
	if fs.Parse(args) != nil || *path == "" || fs.NArg() != 0 {
		return exitUsageError
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	digest, err := fixtureScopeDigest(ctx, *path, *lifetime)
	if err != nil {
		fmt.Fprintln(stderr, "scope-digest:", err)
		return 1
	}
	fmt.Fprintln(stdout, digest)
	return 0
}

func fixtureScopeDigest(ctx context.Context, path string, lifetime int) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var held wire.JudgeHeldRecord
	if err = json.Unmarshal(raw, &held); err != nil {
		return "", err
	}
	machine, err := fixtureMachine(ctx, os.Getenv("BROKER_DATABASE_URL"))
	if err != nil {
		return "", err
	}
	defer machine.Store.Close()
	var target record.Target
	if held.Target != nil {
		target, err = record.ParseTarget(held.Target.Locations)
		if err != nil {
			return "", err
		}
	}
	return requests.ScopeDigest(machine.Policy.Get(), held.RecordID, held.Names, &lifetime, target), nil
}
