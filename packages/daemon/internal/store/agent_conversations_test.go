package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const testerToken claim.Token = "legion-legion-legion-209-tester"

func testerConversation(session string, started time.Time) AgentConversation {
	return AgentConversation{
		Session: session, Project: "legion", Issue: "LEGION-209", Role: claim.RoleTester, Token: testerToken,
		Harness: runtime.BackendOmp, Location: "/state/sessions/" + session + ".jsonl", StartedAt: started, RecordedAt: started,
	}
}

func sameConversation(t *testing.T, got, want AgentConversation) {
	t.Helper()
	if !got.StartedAt.Equal(want.StartedAt) || !got.RecordedAt.Equal(want.RecordedAt) {
		t.Errorf("conversation %s times = %v, %v; want %v, %v", want.Session, got.StartedAt, got.RecordedAt, want.StartedAt, want.RecordedAt)
	}
	got.StartedAt, got.RecordedAt, want.StartedAt, want.RecordedAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	if got != want {
		t.Errorf("conversation reads %+v, want %+v", got, want)
	}
}

func TestARegistrationRecordsItsConversationAndNothingAClaimDoesDeletesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	c := tmuxClaim(testerToken)
	c.Role, c.Session = claim.RoleTester, "ses-tester"
	if _, err := s.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	first := testerConversation("ses-tester", at(1))
	if _, err := s.RegisterConversation(ctx, first); err != nil {
		t.Fatal(err)
	}
	again := first
	again.Location, again.StartedAt, again.RecordedAt = "/state/sessions/moved.jsonl", at(9), at(9)
	written, err := s.RegisterConversation(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	want := again
	want.StartedAt, want.Source = at(1), ConversationRegistered
	sameConversation(t, written, want)
	got, ok, err := s.AgentConversation(ctx, "ses-tester")
	if err != nil || !ok {
		t.Fatalf("AgentConversation = %t, %v; want the row", ok, err)
	}
	sameConversation(t, got, want)

	ended := c
	ended.State, ended.Locator = supervise.StateQueued, nil
	fresh := ended
	fresh.Session, fresh.SessionFile = "", ""
	for _, put := range []supervise.Claim{ended, fresh} {
		if _, err := s.PutClaim(ctx, put); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.AgentConversation(ctx, "ses-tester")
		if err != nil || !ok {
			t.Fatalf("AgentConversation after the claim went %s with session %q = %t, %v; want the row kept", put.State, put.Session, ok, err)
		}
		sameConversation(t, got, want)
	}
	if _, ok, err := s.AgentConversation(ctx, "ses-unknown"); ok || err != nil {
		t.Errorf("AgentConversation of a session never recorded = %t, %v; want none", ok, err)
	}
}

func TestAConversationOfAProgramThatAFileDescribesIsRecorded(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("make the store: %v", err)
	}
	row := testerConversation("019a2e51-f158-78d3-8cce-c93ee37ddc8f", at(1))
	row.Harness = "goose_acp"
	written, err := st.RegisterConversation(t.Context(), row)
	if err != nil {
		t.Fatalf("register a conversation of %s: %v", row.Harness, err)
	}
	row.Source = ConversationRegistered
	sameConversation(t, written, row)
}

func TestTheCodexConversationMigrationKeepsEveryHarnessAcrossRollback(t *testing.T) {
	t.Parallel()
	const version = 20261226063429
	const constraint = "agent_conversations_harness_check"
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)

	var want []AgentConversation
	register := func(row AgentConversation) {
		t.Helper()
		written, err := st.RegisterConversation(ctx, row)
		if err != nil {
			t.Fatalf("register %s: %v", row.Harness, err)
		}
		row.Source = ConversationRegistered
		sameConversation(t, written, row)
		want = append(want, row)
	}
	for i, harness := range []runtime.Backend{"omp", "claude"} {
		legacy := testerConversation("ses-"+string(harness), at(i+1))
		legacy.Harness = harness
		register(legacy)
	}
	codex := testerConversation("019a2e51-f158-78d3-8cce-c93ee37ddc8e", at(3))
	codex.Role, codex.Token, codex.Harness = claim.RoleImplementer, "legion-legion-legion-209-implementer", runtime.BackendCodex
	if _, err := st.RegisterConversation(ctx, codex); !refusedBy(err, "23514", constraint) {
		t.Fatalf("register Codex before the migration = %v, want the old harness check to refuse it", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store: %v", err)
	}
	register(codex)

	unknown := testerConversation("ses-unknown", at(4))
	unknown.Harness = "unknown-backend"
	if _, err := st.RegisterConversation(ctx, unknown); !refusedBy(err, "23514", constraint) {
		t.Fatalf("register an unknown harness after the migration = %v, want the widened harness check to refuse it", err)
	}
	if block, err := migrations.WayBack(version); !errors.Is(err, migrations.ErrNoWayBack) {
		t.Fatalf("way back of the widened check = %q, %v; want both the constraint and the rows retained", block, err)
	}
	if n, err := st.Migrate(ctx); err != nil || n != 0 {
		t.Fatalf("roll the store forward again = %d applied, %v; want the widening still applied", n, err)
	}
	if n := timesRecorded(t, st, version); n != 1 {
		t.Fatalf("the widened check's migration is recorded %d times, want once", n)
	}
	got, err := st.AgentConversations(ctx, "legion")
	if err != nil || len(got) != len(want) {
		t.Fatalf("conversations after rollback and roll forward = %+v, %v; want all %d original conversations", got, err, len(want))
	}
	for i := range want {
		sameConversation(t, got[i], want[i])
	}
}

func TestAScanNeverRewritesARowAndARegistrationOutranksAScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	registered := testerConversation("ses-registered", at(5))
	if _, err := s.RegisterConversation(ctx, registered); err != nil {
		t.Fatal(err)
	}
	scanOfRegistered := testerConversation("ses-registered", at(2))
	scanOfRegistered.Location = "/elsewhere.jsonl"
	if recorded, err := s.ScanConversations(ctx, []AgentConversation{scanOfRegistered}); err != nil || recorded != 0 {
		t.Fatalf("a scan of a registered session recorded %d, %v; want nothing recorded", recorded, err)
	}
	registered.Source = ConversationRegistered
	got, ok, err := s.AgentConversation(ctx, "ses-registered")
	if err != nil || !ok {
		t.Fatalf("AgentConversation of the registered session = %t, %v; want the row", ok, err)
	}
	sameConversation(t, got, registered)

	scanned := testerConversation("ses-scanned", at(3))
	if recorded, err := s.ScanConversations(ctx, []AgentConversation{scanned, testerConversation("ses-scanned", at(6))}); err != nil || recorded != 1 {
		t.Fatalf("a scan of an unrecorded session, twice in one scan, recorded %d, %v; want the first recorded", recorded, err)
	}
	if recorded, err := s.ScanConversations(ctx, []AgentConversation{testerConversation("ses-scanned", at(4))}); err != nil || recorded != 0 {
		t.Fatalf("a second scan recorded %d, %v; want nothing recorded", recorded, err)
	}
	scanned.Source = ConversationScanned
	got, ok, err = s.AgentConversation(ctx, "ses-scanned")
	if err != nil || !ok {
		t.Fatalf("AgentConversation of the scanned session = %t, %v; want the row", ok, err)
	}
	sameConversation(t, got, scanned)

	resumed := testerConversation("ses-scanned", at(20))
	if _, err := s.RegisterConversation(ctx, resumed); err != nil {
		t.Fatal(err)
	}
	resumed.Source = ConversationRegistered
	got, ok, err = s.AgentConversation(ctx, "ses-scanned")
	if err != nil || !ok {
		t.Fatalf("AgentConversation of the resumed session = %t, %v; want the row", ok, err)
	}
	sameConversation(t, got, resumed)
}

func TestRoleConversationsAreNewestFirstWithRegisteredBeforeScanned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	for _, c := range []AgentConversation{testerConversation("old-registered", at(1)), testerConversation("new-registered", at(4))} {
		if _, err := s.RegisterConversation(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ScanConversations(ctx, []AgentConversation{testerConversation("old-scanned", at(0)), testerConversation("late-scanned", at(7))}); err != nil {
		t.Fatal(err)
	}
	other := testerConversation("reviewer", at(9))
	other.Role, other.Token = claim.RoleReviewer, "legion-legion-legion-209-reviewer"
	elsewhere := testerConversation("elsewhere", at(9))
	elsewhere.Project, elsewhere.Token = "widgets", "legion-widgets-legion-209-tester"
	for _, c := range []AgentConversation{other, elsewhere} {
		if _, err := s.RegisterConversation(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := s.RoleConversations(ctx, testerToken)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sessionsOf(rows), []string{"new-registered", "old-registered", "late-scanned", "old-scanned"}; !slices.Equal(got, want) {
		t.Errorf("RoleConversations = %v, want %v", got, want)
	}
	all, err := s.AgentConversations(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sessionsOf(all), []string{"old-scanned", "old-registered", "new-registered", "late-scanned", "reviewer"}; !slices.Equal(got, want) {
		t.Errorf("AgentConversations = %v, want %v", got, want)
	}
}

func TestAScanOfAProjectOfProductionSizeIsOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	cs := make([]AgentConversation, 0, productionClaims+productionClaims/2)
	for n := range cap(cs) {
		cs = append(cs, testerConversation(fmt.Sprintf("ses-%05d", n), at(n%60)))
	}
	sent := &sentStatements{}
	recorded, err := statementTracedStore(t, s, sent).ScanConversations(ctx, cs)
	if err != nil || recorded != len(cs) {
		t.Fatalf("the scan recorded %d of %d conversations, %v; want every one", recorded, len(cs), err)
	}
	var inserts, transaction []string
	for _, statement := range sent.statements() {
		if strings.Contains(statement, "insert into agent_conversations") {
			inserts = append(inserts, statement)
		} else {
			transaction = append(transaction, statement)
		}
	}
	t.Logf("the scan's transaction sent %q besides its inserts", transaction)
	if len(inserts) != 1 || len(transaction) > 3 {
		t.Fatalf("the scan of %d conversations sent %d inserts and %d other statements %q; want one insert in one transaction", len(cs), len(inserts), len(transaction), transaction)
	}
}

func sessionsOf(rows []AgentConversation) []string {
	var sessions []string
	for _, r := range rows {
		sessions = append(sessions, r.Session)
	}
	return sessions
}
