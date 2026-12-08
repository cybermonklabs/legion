package policy_test

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldDirectory struct {
	*groupstest.Directory
	entered, release chan struct{}
	held             atomic.Bool
}

func (d *heldDirectory) Want(names []string) {
	if d.held.CompareAndSwap(false, true) {
		close(d.entered)
		<-d.release
	}
	d.Directory.Want(names)
}

func TestBlockedGroupDiscoveryDoesNotDelayEitherPublisher(t *testing.T) {
	d := &heldDirectory{Directory: groupstest.New(), entered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	open := func() { release.Do(func() { close(d.release) }) }
	t.Cleanup(open)
	store := memory.New(policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"))
	loader := policytest.Loader(store)
	loader.Groups = d
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	<-d.entered
	store.Put(policytest.Secret("TEAM_KEY", reviewersOwner, policy.TierHuman, "v"))
	done := make(chan error, 1)
	go func() { _, err := cur.RefreshOne(t.Context(), "TEAM_KEY"); done <- err }()
	if err := testwait.Receive(t, "reread publication while Want is blocked", done); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cur.Refresh(t.Context()) }()
	if err := testwait.Receive(t, "full publication while Want is blocked", done); err != nil {
		t.Fatal(err)
	}
	if cur.Get().Secrets["TEAM_KEY"].Owner != reviewersOwner {
		t.Fatal("new metadata was not published")
	}
	open()
	policytest.WaitEffects(t, cur)
	if got, want := d.Wants(), [][]string{{approversGroup}, {reviewersGroup}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("ordered full-load interest = %v; want %v, with no reread discovery", got, want)
	}
	if cur.Get().Groups() != record.Groups(d) {
		t.Fatal("publication lost its directory")
	}
}

type heldPolicyLog struct {
	mu               sync.Mutex
	messages         []string
	entered, release chan struct{}
	held             atomic.Bool
}

func (l *heldPolicyLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *heldPolicyLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *heldPolicyLog) WithGroup(string) slog.Handler            { return l }
func (l *heldPolicyLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == policy.RefusedMessage && l.held.CompareAndSwap(false, true) {
		close(l.entered)
		<-l.release
	}
	l.mu.Lock()
	l.messages = append(l.messages, r.Message)
	l.mu.Unlock()
	return nil
}

func TestBlockedPolicyLogDoesNotDelayPublicationAndEffectsStayOrdered(t *testing.T) {
	log := &heldPolicyLog{entered: make(chan struct{}), release: make(chan struct{})}
	before := slog.Default()
	slog.SetDefault(slog.New(log))
	defer slog.SetDefault(before)
	var release sync.Once
	open := func() { release.Do(func() { close(log.release) }) }
	defer open()
	store := memory.New(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
	cur := policytest.Current(t, store)
	store.Put(policytest.Secret("APP_KEY", typeOwner, "invalid", "v"))
	done := make(chan error, 1)
	go func() { done <- cur.Refresh(t.Context()) }()
	if err := testwait.Receive(t, "full publication without waiting for its log sink", done); err != nil {
		t.Fatal(err)
	}
	<-log.entered
	store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
	go func() { _, err := cur.RefreshOne(t.Context(), "APP_KEY"); done <- err }()
	if err := testwait.Receive(t, "reread publication without waiting for its log sink", done); err != nil {
		t.Fatal(err)
	}
	if cur.Get().Secrets["APP_KEY"].Tier != policy.TierHuman {
		t.Fatal("blocked log hid the new policy")
	}
	open()
	policytest.WaitEffects(t, cur)
	log.mu.Lock()
	defer log.mu.Unlock()
	if want := []string{policy.ProfilesAppliedMessage, policy.RefusedMessage, policy.ServableMessage}; !slices.Equal(log.messages, want) {
		t.Fatalf("effect order = %v; want exactly %v", log.messages, want)
	}
}

func TestPolicyEffectsRestartAfterIdleAndOutliveTheTickerContext(t *testing.T) {
	d := groupstest.New()
	store := memory.New()
	loader := policytest.Loader(store)
	loader.Groups = d
	ctx, cancel := context.WithCancel(t.Context())
	cur, err := policy.NewCurrent(ctx, loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	policytest.WaitEffects(t, cur)
	cancel()
	for range 40 {
		store.Put(policytest.Secret("TEAM_KEY", approversOwner, policy.TierHuman, "v"))
		if err := cur.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		store.Delete(policytest.ID("TEAM_KEY"))
		if err := cur.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
	}
	got := d.Wants()
	if len(got) != 81 {
		t.Fatalf("drained %d full-load effects; want exactly 81", len(got))
	}
	for i, names := range got {
		want := []string(nil)
		if i%2 == 1 {
			want = []string{approversGroup}
		}
		if !slices.Equal(names, want) {
			t.Fatalf("generation %d interest = %v; want %v", i+1, names, want)
		}
	}
}
