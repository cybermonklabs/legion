package ciphertest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testexec"
)

// storeCheckRefusesVariable, set, makes TestTheStoreCheckRunsAfterTheStoreOpensAndBeforeItsFirstRead
// give the rig a check that refuses, which TestAStoreCheckThatRefusesStopsTheRig runs in a child.
const storeCheckRefusesVariable = "CIPHERTEST_STORE_CHECK_REFUSES"

// standInRefusal is the refusing check's error, which the child's output must carry.
const standInRefusal = "the stand-in check refused the store"

// orderLog is what the stand-in backend, its store and the check did, in order.
type orderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *orderLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *orderLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// orderBackend is the memory backend whose ParseConfig and OpenStore log that they ran, and whose
// store logs each List: the rig opens it through WithOpenedSecretStore as cipherd would.
type orderBackend struct {
	memory.Backend
	t   *testing.T
	log *orderLog
}

func (b orderBackend) ParseConfig(prefix string, _ func(string) string) (secretstore.Config, error) {
	b.log.add("parse")
	return memory.Backend{}.ParseConfig(prefix, func(string) string { return "the stand-in opens no file" })
}

func (b orderBackend) OpenStore(context.Context, secretstore.Config, secretstore.OpenEnv) (secretstore.Opened, error) {
	b.log.add("open")
	b.t.Log("stand-in backend: OpenStore")
	held := memory.New(policytest.Secret("TEST_SECRET", "ada@example.com", policy.TierHuman, "test-secret-v1"))
	return secretstore.Opened{Store: orderStore{Store: held, t: b.t, log: b.log}}, nil
}

// orderStore is a store that logs each List, the call the policy's first load makes.
type orderStore struct {
	secretstore.Store
	t   *testing.T
	log *orderLog
}

func (s orderStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	s.log.add("list")
	s.t.Logf("stand-in store: List %q", prefix)
	return s.Store.List(ctx, prefix, opts)
}

// TestTheStoreCheckRunsAfterTheStoreOpensAndBeforeItsFirstRead: WithStoreCheck's check runs once
// WithOpenedSecretStore has parsed and opened the store, and before the policy's first load reads
// it, which is the store's first List. With storeCheckRefusesVariable set, the check refuses
// (TestAStoreCheckThatRefusesStopsTheRig).
func TestTheStoreCheckRunsAfterTheStoreOpensAndBeforeItsFirstRead(t *testing.T) {
	log := &orderLog{}
	refuse := os.Getenv(storeCheckRefusesVariable) != ""
	check := func(context.Context) error {
		log.add("check")
		if refuse {
			return errors.New(standInRefusal)
		}
		return nil
	}
	NewRig(t, WithOpenedSecretStore(orderBackend{t: t, log: log}), WithStoreCheck(check))
	events := log.list()
	if len(events) < 4 || !slices.Equal(events[:4], []string{"parse", "open", "check", "list"}) {
		t.Fatalf("the rig's calls = %v; want parse, open, check, then the first List", events)
	}
}

// TestAStoreCheckThatRefusesStopsTheRig: a check that refuses fails the rig with its error, once
// the store is open and before the store's first List. The child's output names the store's open
// (so the log the absence of a List is read from is the child's own) and holds no List.
func TestAStoreCheckThatRefusesStopsTheRig(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed broker tests")
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestTheStoreCheckRunsAfterTheStoreOpensAndBeforeItsFirstRead$", "-test.count=1", "-test.v", "-test.timeout=120s")
	cmd.Env = testexec.SelfEnv(os.Environ(), storeCheckRefusesVariable+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the rig started with a check that refused its store; want it to fail\n%s", out)
	}
	for _, want := range []string{
		"--- FAIL: TestTheStoreCheckRunsAfterTheStoreOpensAndBeforeItsFirstRead",
		"stand-in backend: OpenStore",
		"its check refused it before its first read: " + standInRefusal,
	} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("the child's output does not hold %q\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "stand-in store: List") {
		t.Fatalf("the store was read after its check refused it\n%s", out)
	}
}
