package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type capacityCloseAnswer struct {
	Outcome   string `json:"outcome"`
	Code      string `json:"code"`
	Reason    string `json:"reason"`
	RequestID string `json:"request_id"`
}

type capacityEvidence struct {
	results, verified, merged, qualified int64
	disposition                          string
}

type capacityDaemon struct {
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	handlers  []intake.Handler
	held      record.Slot
}

// TestTheParentKeepsItsOneSlotWhileItClosesAndCancelsItsChildren runs one managing parent and its
// children through a scratch Dispatch and the daemon's production fact handlers at capacity one.
// The parent's proven architect cannot park a child still waiting in todo. The daemon then hears
// that child's todo, and a second child's, from Dispatch's own events, takes Dispatch's delivery
// rank and admission reads, and its owed pass admits both P0 children outside the cap while the
// parent keeps the one capped slot and the root behind it waits in todo; the daemon's outbox sends
// each admission's in_progress to Dispatch. Once its approved check passes, the first child takes a
// verified close from the architect's request and the second from the project daemon's request. A
// third child still waiting in todo takes the architect's request with a reason as a cancellation
// that stores the reason and adds no result, no verified close and no delivered merge, so the issue
// that waits on it stays blocked in Dispatch and in the daemon's mirror, fed by the real close
// events and by Dispatch's listing in either order. Through all of it the parent keeps the one slot
// row it held, and the root waiting behind it gets none.
func TestTheParentKeepsItsOneSlotWhileItClosesAndCancelsItsChildren(t *testing.T) {
	t.Parallel()
	const project, architect = "LEGION", "ses-capacity-architect"
	const reason = "The parent no longer needs this work."
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: parentWaitGitHub(t)})
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Capacity one"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+project, map[string]string{"default_repository": liveRepo}, nil)
	if !board.stop() {
		t.Fatal("stop scratch Dispatch before it lists the project under the parent-status rule")
	}
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	board.start()
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	database, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatalf("open the scratch Dispatch's database: %v", err)
	}
	defer database.Close(context.Background())
	if _, err := database.Exec(ctx, `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`); err != nil {
		t.Fatalf("enable planned blocker delivery: %v", err)
	}

	parent := createBlockersIssue(t, board.base, project, "Parent", "", nil)
	setDispatchStatus(t, board.base, parent, "in_progress")
	behind := createBlockersIssue(t, board.base, project, "Root behind the parent", "", nil)
	setDispatchStatus(t, board.base, behind, "todo")
	if err := client.PutRoleHolders(ctx, parent, []dispatch.RoleHolder{{Role: "architect", Session: architect}}); err != nil {
		t.Fatalf("publish the architect of %s: %v", parent, err)
	}
	child := func(title string, released bool) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "parent": parent}
		if released {
			body["labels"] = []string{dispatch.LegionLabel}
		}
		key := createDispatchIssue(t, board.base, title, body, asPerson)
		if released {
			dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": 0}, nil, asPerson)
		}
		setDispatchStatus(t, board.base, key, "todo")
		return key
	}
	closed, waiting := child("Child the parent closes", true), child("Child the parent cancels", false)
	daemonClosed := child("Child the daemon closes for its parent", true)
	dependent := createBlockersIssue(t, board.base, project, "Work that waits on the cancelled child", "", []string{waiting})
	setDispatchStatus(t, board.base, dependent, "todo")

	asArchitect := func(method, path string, body any) (int, []byte) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		token := sharedScratchBroker().mint(architect, project, false, keyThumbprint(t, key))
		proven := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
		return dispatchAnswerWithClient(t, proven, board.base, method, path, body, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	}
	requestClose := func(issue, reason string) (int, capacityCloseAnswer, []byte) {
		t.Helper()
		for attempt := 0; ; attempt++ {
			state, err := client.ReadCloseState(ctx, issue)
			if err != nil {
				t.Fatalf("read the close of %s: %v", issue, err)
			}
			body := map[string]any{"request_id": uuid.NewString(), "expected_revision": state.Revision}
			if reason != "" {
				body["reason"] = reason
			}
			status, raw := asArchitect(http.MethodPost, "/api/v2/issues/"+issue+"/close", body)
			var answer capacityCloseAnswer
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatalf("decode the close answer of %s from %s: %v", issue, raw, err)
			}
			if answer.Code != "CLOSE_REVISION_STALE" || attempt == 5 {
				return status, answer, raw
			}
		}
	}
	evidence := func(issue string) capacityEvidence {
		t.Helper()
		var read capacityEvidence
		if err := database.QueryRow(ctx, `select
			(select count(*) from check_results where issue_key = $1),
			(select count(*) from events where issue_key = $1 and type = 'issue.closed' and payload #>> '{close,disposition}' = 'verified'),
			(select count(*) from pull_request_heads where issue_key = $1 and state = 'merged'),
			(select coalesce(sum(qualified), 0)::bigint from issue_blocker_deliveries(array[$1]::text[])),
			coalesce((select payload #>> '{close,disposition}' from events where issue_key = $1 and type = 'issue.closed'
				order by seq desc limit 1), '')`, issue).
			Scan(&read.results, &read.verified, &read.merged, &read.qualified, &read.disposition); err != nil {
			t.Fatalf("read the results and delivery evidence of %s: %v", issue, err)
		}
		return read
	}
	eligibility := func(issue string) (bool, []string) {
		t.Helper()
		var read struct {
			Eligible      *bool    `json:"eligible"`
			UnmetBlockers []string `json:"unmet_blockers"`
		}
		dispatchCall(t, board.base, http.MethodGet, "/api/v2/issues/"+issue, nil, &read)
		return read.Eligible != nil && *read.Eligible, read.UnmetBlockers
	}
	openChildren := func() []string {
		t.Helper()
		var read struct {
			Blockers []struct {
				Rule string   `json:"rule"`
				Keys []string `json:"keys"`
			} `json:"blockers"`
		}
		dispatchCall(t, board.base, http.MethodGet, "/api/v2/issues/"+parent+"/close", nil, &read)
		for _, blocker := range read.Blockers {
			if blocker.Rule == "CLOSE_CHILD_OPEN" {
				return slices.Sorted(slices.Values(blocker.Keys))
			}
		}
		return nil
	}
	passItsCheck := func(issue string) {
		t.Helper()
		verification := (&personHandoverRig{t: t, baseURL: board.base}).uploadDocument(issue, "verification.md",
			":::check{#delivery when=\"default_branch\"}\nThe child's work is on the default branch.\n:::\n")
		(&personHandoverRig{t: t, baseURL: board.base}).approve(verification)
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": "delivery", "verdict": "pass", "commit": parentWaitHead,
			"observed":         "The default branch head carries the child's work.",
			"negative_control": "The same read before the child's work found none of it.",
		}, nil, asPerson)
	}

	eventsBefore := scratchEventsOf(t, board.base, closed)
	status, answer := asArchitect(http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "backlog"})
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" {
		t.Fatalf("the architect's move of the waiting %s to backlog answered %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", closed, status, answer)
	}
	if got := scratchIssueOf(t, board.base, closed).Status; got != "todo" {
		t.Fatalf("%s stands %s after the refused move to backlog, want todo", closed, got)
	}
	requireEventsUnchanged(t, board.base, closed, "the refused move to backlog", eventsBefore)
	listedBefore, err := client.ListIssues(ctx, project, nil)
	if err != nil {
		t.Fatalf("list the issues of %s: %v", project, err)
	}
	seqOf := func(key string) int64 {
		at := slices.IndexFunc(listedBefore, func(s dispatch.IssueSummary) bool { return s.Key == key })
		if at < 0 {
			t.Fatalf("the listing of %s holds no %s", project, key)
		}
		return listedBefore[at].LastSeq
	}

	startDaemon := func(t *testing.T, log *slog.Logger) capacityDaemon {
		t.Helper()
		d := capacityDaemon{pool: isolatedOutboxPool(t), records: record.NewStore()}
		d.engine = workflow.New(d.records, workflow.Config{Project: project, Repositories: testRepositories}, log, workflowtest.Core)
		d.admission = admit.New(d.records, d.engine, 1, project, log)
		d.handlers = admit.Handlers(d.records, project, d.engine, d.admission)
		d.held = record.Slot{Issue: parent, Index: 0, AdmittedAt: time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)}
		seedCatchUp(t, d.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			for _, root := range []record.Issue{
				{Key: parent, Tree: parent, Project: project, Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "A", HandedOver: true, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, LastDispatchSeq: seqOf(parent)},
				{Key: behind, Tree: behind, Project: project, Title: "Root behind the parent", Phase: phase.Admitted, Generation: 1, Status: "todo",
					DispatchStatus: "todo", Rank: "B", HandedOver: true, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, LastDispatchSeq: seqOf(behind)},
			} {
				if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
					return err
				}
			}
			if err := records.PutSlot(ctx, tx, d.held); err != nil {
				return err
			}
			if err := openTreeTx(ctx, tx, project, parent); err != nil {
				return err
			}
			return blockers.Reconcile(ctx, tx, records, project, listedBefore)
		})
		return d
	}
	apply := func(t *testing.T, d capacityDaemon, key string, after int64, prepare func(intake.Fact) (intake.Fact, error)) int64 {
		t.Helper()
		raws, err := client.EventsAfter(ctx, key, after)
		if err != nil {
			t.Fatalf("read the events of %s: %v", key, err)
		}
		for _, raw := range raws {
			var event struct {
				ID  int64 `json:"id"`
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			after = max(after, event.Seq)
			fact, _, err := intake.DecodeDispatchEvent(project, key, raw)
			if err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
			if fact == nil {
				continue
			}
			if prepare != nil {
				if fact, err = prepare(fact); err != nil {
					t.Fatalf("prepare %s of %s as the daemon's intake does: %v", raw, key, err)
				}
			}
			if _, err := intake.ApplyFact(ctx, d.pool, "dispatch", intake.DispatchEventID(event.ID), fact, d.handlers...); err != nil {
				t.Fatalf("apply %s of %s: %v", raw, key, err)
			}
		}
		return after
	}
	daemonHolds := func(t *testing.T, d capacityDaemon, keys ...string) (map[string]record.Slot, map[string]*record.Issue) {
		t.Helper()
		holders, recorded := map[string]record.Slot{}, map[string]*record.Issue{}
		seedCatchUp(t, d.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			slots, err := records.Slots(ctx, tx)
			if err != nil {
				return err
			}
			for _, slot := range slots {
				holders[slot.Issue] = slot
			}
			for _, key := range keys {
				if recorded[key], err = records.Issue(ctx, tx, key); err != nil {
					return err
				}
			}
			return nil
		})
		return holders, recorded
	}
	parentKeepsItsRow := func(t *testing.T, d capacityDaemon, after string) {
		t.Helper()
		holders, recorded := daemonHolds(t, d, behind)
		if slot, holds := holders[parent]; !holds || slot.Index != d.held.Index || !slot.AdmittedAt.Equal(d.held.AdmittedAt) {
			t.Fatalf("after %s the daemon's slots are %+v, want %s still holding the row it held before, %+v", after, holders, parent, d.held)
		}
		if _, holds := holders[behind]; holds || recorded[behind] == nil || recorded[behind].Status != "todo" {
			t.Fatalf("after %s the root %s behind the parent reads %+v with slots %+v, want it still waiting in todo with no slot", after, behind, recorded[behind], holders)
		}
	}

	daemonLog := &testlog.Buffer{}
	daemonLogger := slog.New(slog.NewTextHandler(daemonLog, &slog.HandlerOptions{Level: slog.LevelDebug}))
	admitting := startDaemon(t, daemonLogger)
	admitting.admission.UseTaskAdmission(client.WorkflowSnapshot, func(string) {})
	repos := newRepositories(project, ghrepo.Renames{})
	repos.fill(ghrepo.MustParse(liveRepo))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read[liveRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse(liveRepo), DefaultBranch: "main"}, at: time.Now()}
	w := &workflowRuntime{pool: admitting.pool, records: admitting.records, engine: admitting.engine, admission: admitting.admission,
		handlers: admitting.handlers, dispatch: client, dispatchProject: project, bootID: "capacity", log: daemonLogger,
		repositories: repos, defaultBranches: branches}
	prepare := func(fact intake.Fact) (intake.Fact, error) {
		switch fact := fact.(type) {
		case intake.DispatchIssue:
			return w.prepareRepository(ctx, fact)
		case intake.DispatchArtifact:
			return w.prepareArtifact(ctx, fact)
		}
		return fact, nil
	}
	released := []string{closed, daemonClosed}
	heard := make(map[string]int64, len(released))
	for _, key := range released {
		heard[key] = apply(t, admitting, key, 0, prepare)
	}
	if _, recorded := daemonHolds(t, admitting, released...); recorded[closed] == nil || recorded[daemonClosed] == nil {
		t.Fatalf("after the children's todo events the daemon records %+v, want both children recorded under %s", recorded, parent)
	}
	read := admitting.admission.ReadTaskAdmission(ctx, []string{parent, behind, closed, daemonClosed})
	if _, err := w.applyOwedAdmissionPass(read, "owed-pass:capacity:admission", intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("apply the owed admission pass: %v", err)
	}
	var asks []intake.RankAsk
	for ask, asked := admitting.admission.TakeRankAsk(); asked; ask, asked = admitting.admission.TakeRankAsk() {
		if asks = append(asks, ask); len(asks) > 3 {
			t.Fatalf("the daemon asks Dispatch's delivery rank again after each answer: %+v\n%s", asks, daemonLog)
		}
		if _, err := w.applyAdmissionFact(read, "delivery-rank", fmt.Sprintf("delivery-rank:%s:capacity:%d", project, ask.ID), w.fetchDeliveryRank(read, ask)); err != nil {
			t.Fatalf("apply Dispatch's delivery rank for ask %d: %v", ask.ID, err)
		}
	}
	holders, recorded := daemonHolds(t, admitting, released...)
	for _, key := range released {
		if _, holds := holders[key]; !holds || recorded[key] == nil || recorded[key].Status != "in_progress" {
			var rank record.RankState
			seedCatchUp(t, admitting.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) (err error) {
				rank, err = records.RankState(ctx, tx, project)
				return err
			})
			shown, _ := json.Marshal(rank)
			owed, paid, pass := admitting.admission.OwedPasses()
			t.Fatalf("after the owed pass and Dispatch's rank %s reads %+v with the slots %+v, want the P0 child admitted in_progress in a slot outside the cap;"+
				" the daemon asked the rank %+v, holds the rank %s, owes %d passes, paid %d, last %+v, and logged:\n%s",
				key, recorded[key], holders, asks, shown, owed, paid, pass, daemonLog)
		}
	}
	if len(holders) != 1+len(released) {
		t.Fatalf("after the owed pass the daemon's slots are %+v, want the parent's and one for each admitted child", holders)
	}
	parentKeepsItsRow(t, admitting, "the admission of its children")
	sender := &outbox{dispatchProject: project, pool: admitting.pool, records: admitting.records, dispatch: client, handlers: []intake.Handler{admitting.engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for _, key := range released {
		if rows := statusRowsOf(t, admitting.pool, key); rows != 1 {
			t.Fatalf("the daemon's outbox holds %d status writes of %s after its admission, want one", rows, key)
		}
		var id int64
		var queued record.StatusWrite
		if err := admitting.pool.QueryRow(ctx, `select id, payload from outbox where kind = $1 and issue = $2`,
			record.OutboxKindDispatchStatus, key).Scan(&id, &queued); err != nil {
			t.Fatalf("read the status write of %s: %v", key, err)
		}
		if want := record.OrdinaryStatusWrite("in_progress", "todo", ""); queued != want {
			t.Fatalf("the daemon's outbox holds %+v for %s, want its admission's %+v", queued, key, want)
		}
		if err := sender.runRow(ctx, record.OutboxRow{ID: id, Kind: record.OutboxKindDispatchStatus, Issue: key}); err != nil {
			t.Fatalf("send the status write of %s: %v", key, err)
		}
		if got := scratchIssueOf(t, board.base, key).Status; got != "in_progress" {
			t.Fatalf("Dispatch shows %s %s after the daemon sent its admission, want in_progress", key, got)
		}
		if rows := statusRowsOf(t, admitting.pool, key); rows != 0 {
			t.Fatalf("the daemon's outbox still holds %d status writes of %s after the send, want none", rows, key)
		}
		events := scratchEventsOf(t, board.base, key)
		at := slices.IndexFunc(events, func(event scratchEvent) bool { return event.status() == "in_progress" })
		if daemon := (scratchActor{Kind: "session", ID: dispatch.DaemonSession(key)}); at < 0 || events[at].Actor != daemon {
			t.Fatalf("Dispatch's events of %s are %+v, want its move to in_progress made by the daemon %+v", key, events, daemon)
		}
	}

	passItsCheck(closed)
	verifiedStatus, verifiedAnswer, verifiedRaw := requestClose(closed, "")
	if verifiedStatus != http.StatusOK || verifiedAnswer.Outcome != "closed" {
		t.Fatalf("the architect's close of %s answered %d %s, want 200 closed", closed, verifiedStatus, verifiedRaw)
	}
	if got := scratchIssueOf(t, board.base, closed).Status; got != "done" {
		t.Fatalf("%s stands %s after its close, want done", closed, got)
	}
	if state, err := client.ReadCloseState(ctx, closed); err != nil || state.State != "closed" || state.Disposition != "verified" {
		t.Fatalf("the close of %s reads %+v (%v), want closed and verified", closed, state, err)
	}
	if open, want := openChildren(), slices.Sorted(slices.Values([]string{waiting, daemonClosed})); !slices.Equal(open, want) {
		t.Fatalf("the close of %s counts the open children %v, want %v", parent, open, want)
	}

	passItsCheck(daemonClosed)
	for attempt := 0; ; attempt++ {
		state, err := client.ReadCloseState(ctx, daemonClosed)
		if err != nil {
			t.Fatalf("read the close of %s: %v", daemonClosed, err)
		}
		verified, err := client.RequestClose(ctx, daemonClosed, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: state.Revision})
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale && attempt < 5 {
			continue
		}
		if err != nil || verified.Outcome != "closed" {
			t.Fatalf("the daemon's close of %s for its managing parent answered %+v, %v, want closed", daemonClosed, verified, err)
		}
		break
	}
	if got := scratchIssueOf(t, board.base, daemonClosed).Status; got != "done" {
		t.Fatalf("%s stands %s after its close, want done", daemonClosed, got)
	}
	if state, err := client.ReadCloseState(ctx, daemonClosed); err != nil || state.State != "closed" || state.Disposition != "verified" {
		t.Fatalf("the close of %s reads %+v (%v), want closed and verified", daemonClosed, state, err)
	}
	if open := openChildren(); !slices.Equal(open, []string{waiting}) {
		t.Fatalf("the close of %s counts the open children %v, want %s alone", parent, open, waiting)
	}
	for _, key := range released {
		heard[key] = apply(t, admitting, key, heard[key], prepare)
	}
	parentKeepsItsRow(t, admitting, "the verified closes of "+closed+" and "+daemonClosed)

	before := evidence(waiting)
	if before != (capacityEvidence{}) {
		t.Fatalf("before its cancellation %s holds %+v, want no result, close or delivery", waiting, before)
	}
	if eligible, unmet := eligibility(dependent); eligible || !slices.Equal(unmet, []string{waiting}) {
		t.Fatalf("before the cancellation %s reads eligible %t with unmet %v, want it blocked by %s", dependent, eligible, unmet, waiting)
	}
	status, answered, raw := requestClose(waiting, reason)
	if status != http.StatusOK || answered.Outcome != "closed" || answered.Reason != reason {
		t.Fatalf("the architect's close of %s with a reason answered %d %s, want 200 closed with %q", waiting, status, raw, reason)
	}
	if got := scratchIssueOf(t, board.base, waiting).Status; got != "done" {
		t.Fatalf("%s stands %s after its cancellation, want done", waiting, got)
	}
	var mark struct {
		Close struct {
			Disposition string `json:"disposition"`
			Reason      string `json:"reason"`
			RequestID   string `json:"request_id"`
		} `json:"close"`
	}
	events := scratchEventsOf(t, board.base, waiting)
	at := slices.IndexFunc(events, func(event scratchEvent) bool { return event.Type == "issue.closed" })
	if at < 0 || json.Unmarshal(events[at].Payload, &mark) != nil || mark.Close.Disposition != "cancelled" ||
		mark.Close.Reason != reason || mark.Close.RequestID != answered.RequestID {
		t.Fatalf("the close event of %s marks %+v, want a cancellation by request %s with %q", waiting, mark.Close, answered.RequestID, reason)
	}
	if after := evidence(waiting); after != (capacityEvidence{disposition: "cancelled"}) {
		t.Fatalf("after its cancellation %s holds %+v, want only the cancelled close: no new result, no verified close, no delivery", waiting, after)
	}
	if eligible, unmet := eligibility(dependent); eligible || !slices.Equal(unmet, []string{waiting}) {
		t.Fatalf("after the cancellation %s reads eligible %t with unmet %v, want it blocked by %s", dependent, eligible, unmet, waiting)
	}
	if open := openChildren(); len(open) != 0 {
		t.Fatalf("the close of %s counts the open children %v after the cancellation, want none", parent, open)
	}
	listedAfter, err := client.ListIssues(ctx, project, nil)
	if err != nil {
		t.Fatalf("list the issues of %s: %v", project, err)
	}

	cancelledAt := events[at].Seq
	for _, order := range []struct {
		name   string
		inputs []string
	}{
		{name: "the event, then the listing", inputs: []string{"the event", "the listing"}},
		{name: "the listing, then the event", inputs: []string{"the listing", "the event"}},
	} {
		t.Run(order.name, func(t *testing.T) {
			d := startDaemon(t, quietLogger())
			keepsItsSlot := func(after string) {
				t.Helper()
				var slots []record.Slot
				var root *record.Issue
				seedCatchUp(t, d.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					var err error
					if slots, err = records.Slots(ctx, tx); err != nil {
						return err
					}
					root, err = records.Issue(ctx, tx, behind)
					return err
				})
				if len(slots) != 1 || slots[0].Issue != d.held.Issue || slots[0].Index != d.held.Index || !slots[0].AdmittedAt.Equal(d.held.AdmittedAt) {
					t.Fatalf("after %s the slots are %+v, want only the slot %s held before, %+v", after, slots, parent, d.held)
				}
				if root == nil || root.Status != "todo" {
					t.Fatalf("after %s the root %s behind the parent reads %+v, want it still waiting in todo", after, behind, root)
				}
			}
			stillWaits := func(after string) {
				t.Helper()
				var rows []record.DispatchIssueRow
				seedCatchUp(t, d.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					var err error
					rows, err = records.DispatchIssues(ctx, tx, project)
					return err
				})
				if waits := blockers.Unfinished(blockers.Rows(rows), dependent); !slices.Contains(waits, waiting) {
					t.Fatalf("%s waits on %v after %s, want it waiting on %s", dependent, waits, after, waiting)
				}
				at := slices.IndexFunc(rows, func(row record.DispatchIssueRow) bool { return row.Key == waiting })
				if at < 0 || rows[at].Status != record.DoneStatus || rows[at].CancelledCloseSeq != cancelledAt {
					t.Fatalf("after %s the mirror holds %+v, want %s done and cancelled at sequence %d", after, rows, waiting, cancelledAt)
				}
			}

			keepsItsSlot("the seed")
			for _, key := range released {
				apply(t, d, key, seqOf(key), nil)
				keepsItsSlot("the verified close of " + key)
			}
			for _, input := range order.inputs {
				switch input {
				case "the event":
					apply(t, d, waiting, seqOf(waiting), nil)
				case "the listing":
					seedCatchUp(t, d.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
						return blockers.Reconcile(ctx, tx, records, project, listedAfter)
					})
				}
				stillWaits(input)
				keepsItsSlot(input)
			}
			if _, err := intake.ApplyFact(ctx, d.pool, "owed-pass", fmt.Sprintf("owed-pass:%s:capacity", order.name), intake.OwedPass{Since: time.Now()}, d.handlers...); err != nil {
				t.Fatalf("apply the owed admission pass: %v", err)
			}
			keepsItsSlot("the owed admission pass")
		})
	}
}
