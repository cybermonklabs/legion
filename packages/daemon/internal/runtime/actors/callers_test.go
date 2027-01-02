package actors

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func callerLines(t *testing.T, r *Runtime) []string {
	t.Helper()
	callers, err := r.Callers(context.Background())
	if err != nil {
		t.Fatalf("Callers: %v", err)
	}
	lines := make([]string, 0, len(callers))
	for _, c := range callers {
		lines = append(lines, c.UID+" issue="+c.Issue+" controller="+map[bool]string{true: "yes", false: "no"}[c.Controller])
	}
	slices.Sort(lines)
	return lines
}

func reserveBound(t *testing.T, owners *fakeOwners, kind OwnerKind, key, name, uid string) Owner {
	t.Helper()
	reserved, _, err := owners.Reserve(context.Background(), Owner{Atespace: atespaceOf(testProject), Name: name, RequestID: uuid.NewString(),
		Kind: kind, Key: key, Template: issueTemplate})
	if err != nil {
		t.Fatalf("reserve %s: %v", name, err)
	}
	if uid == "" {
		return reserved
	}
	bound, err := owners.Bind(context.Background(), reserved.Atespace, reserved.Name, uid)
	if err != nil {
		t.Fatalf("bind %s to %s: %v", name, uid, err)
	}
	return bound
}

// The callers of an actor daemon's caller record are the actors of its live owner records that hold
// their UID: an issue's actor with its issue, the controller's with none. A record whose create got
// no UID yet, one whose delete the daemon means, and a closed one name no caller. When the records
// cannot be read, Callers lists no caller, so the writer writes no list it could not see.
func TestTheActorsWhoseRecordsHoldTheirUIDAreTheCallers(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	for _, issue := range []string{"LEGION-210", "LEGION-211", "LEGION-212"} {
		g.owners.addIssue(issue, issue)
	}
	reserveBound(t, g.owners, OwnerIssue, testIssue, "legion-208-aaaaaaaa", "uid-actor-208")
	reserveBound(t, g.owners, OwnerIssue, otherIssue, "legion-209-bbbbbbbb", "uid-actor-209")
	reserveBound(t, g.owners, OwnerController, testProject, "legion-controller-cccccccc", "uid-actor-controller")
	reserveBound(t, g.owners, OwnerIssue, "LEGION-210", "legion-210-dddddddd", "")
	deleting := reserveBound(t, g.owners, OwnerIssue, "LEGION-211", "legion-211-eeeeeeee", "uid-actor-211")
	if _, err := g.owners.MarkDeleting(g.ctx, deleting.UID, deleting.Revision, DeleteCleanup); err != nil {
		t.Fatal(err)
	}
	deleted := reserveBound(t, g.owners, OwnerIssue, "LEGION-212", "legion-212-ffffffff", "uid-actor-212")
	marked, err := g.owners.MarkDeleting(g.ctx, deleted.UID, deleted.Revision, DeleteCleanup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.owners.MarkDeleted(g.ctx, marked.UID, DeleteCleanup); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"uid-actor-208 issue=LEGION-208 controller=no",
		"uid-actor-209 issue=LEGION-209 controller=no",
		"uid-actor-controller issue= controller=yes",
	}
	if got := callerLines(t, g.r); !slices.Equal(got, want) {
		t.Errorf("Callers =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	g.owners.mu.Lock()
	g.owners.fail["List"] = context.DeadlineExceeded
	g.owners.mu.Unlock()
	if callers, err := g.r.Callers(g.ctx); !errors.Is(err, context.DeadlineExceeded) || callers != nil {
		t.Errorf("Callers with the owner records unread = %v, %v; want no caller and the read's error", callers, err)
	}
}

// A spawn that binds an issue's actor, and a cleanup that means and then records its delete, each
// wake the caller record after the owner record holds the change: the spawn's wake sees the record
// open and lists the actor, the first cleanup wake sees the record deleting and lists nothing, and the
// second sees the record closed. After WatchCallers(nil), a new actor wakes nothing.
func TestAnActorsBindAndItsDeleteWakeTheCallerRecordOnceTheRecordHoldsThem(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	var mu sync.Mutex
	var seen []string
	recordState := func() string {
		owner, ok, err := g.owners.Live(g.ctx, OwnerIssue, testIssue)
		switch {
		case err != nil:
			return "unread: " + err.Error()
		case !ok:
			return "closed"
		case owner.Deleting():
			return "deleting"
		}
		return "open"
	}
	g.r.WatchCallers(func() {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, strings.Join(callerLines(t, g.r), ";")+" | record "+recordState())
	})
	snapshots := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}

	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	bound := owner.UID + " issue=" + testIssue + " controller=no"
	if got, want := snapshots(), []string{bound + " | record open"}; !slices.Equal(got, want) {
		t.Fatalf("the wakes of a spawn saw %q, want one wake that already lists the bound actor and sees its record open: %q", got, want)
	}

	g.stopRole(loc)
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree = %v, want the actor deleted", err)
	}
	want := []string{bound + " | record open", " | record deleting", " | record closed"}
	if got := snapshots(); !slices.Equal(got, want) {
		t.Fatalf("the wakes of the spawn and the cleanup saw %q, want %q: the bind, then the delete meant and the delete recorded, each with no caller",
			got, want)
	}

	g.r.WatchCallers(nil)
	if _, err := g.r.Spawn(g.ctx, g.spec(otherIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	if other := g.owner(otherIssue); other.UID == "" {
		t.Fatalf("the spawn of %s left its record with no UID", otherIssue)
	}
	if got := snapshots(); len(got) != 3 {
		t.Errorf("after WatchCallers(nil) a spawn still woke the caller record: %q", got)
	}
}

// An actor hello whose verified token names another issuer than caller_records.issuer is admitted
// with a warning that names the actor and both issuers: the caller record names the actor by the
// record's issuer, so it matches none of the actor's model calls, and each would take class normal
// with no other sign. The same hello to a runtime told the actor's own issuer, or told none because
// the file sets no caller_records, is admitted with no such warning.
func TestAnActorHelloWhoseIssuerIsNotTheCallerRecordsIssuerWarns(t *testing.T) {
	t.Parallel()
	const other = "https://issuer.other.example"
	const warning = "actor runtime: an actor's token names another issuer than caller_records.issuer"
	logs := &lockedLog{}
	g := newRig(t, func(o *Options) {
		o.CallerIssuer = other
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
	})
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	logged := logs.String()
	for _, want := range []string{warning, "uid=" + owner.UID, "issuer=" + g.issuer.url, "caller_records_issuer=" + other} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log of the actor hello with caller_records.issuer %s lacks %q; it holds:\n%s", other, want, logged)
		}
	}

	hello := shimwire.LauncherHello{
		Token:   g.issuer.actorToken(t, substrate.Actor{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}, g.actors.LauncherAudience()),
		Sandbox: owner.Name, PodUID: owner.UID, LauncherID: "pid1-again-" + owner.UID, Actor: true, ActivationUID: owner.Activation,
	}
	for name, issuer := range map[string]string{"the actor's own issuer": g.issuer.url, "no caller_records": ""} {
		quiet := &lockedLog{}
		opts := g.options
		opts.CallerIssuer, opts.Log = issuer, slog.New(slog.NewTextHandler(quiet, nil))
		r, err := New(opts)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, refusal := r.LauncherResolver()(hello); refusal != "" {
			t.Fatalf("control, %s: the actor hello is refused: %s", name, refusal)
		}
		if strings.Contains(quiet.String(), warning) {
			t.Errorf("control, %s: the actor hello logged the issuer warning:\n%s", name, quiet.String())
		}
	}
}
