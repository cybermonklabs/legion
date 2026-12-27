package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commandDocumentCrafted = "\n" + pmdoctest.RespelledTitledParagraph + "\n"

func newCraftedDocument(t *testing.T, markdown string) commandDocumentFixture {
	t.Helper()
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{settle: pastTheRun})
	return seedCommandText(t, w, markdown+commandDocumentCrafted)
}

type commandStage string

const (
	commandProposal  commandStage = "proposal"
	commandReview    commandStage = "review"
	commandExecution commandStage = "execution"
)

type commandDocumentCall struct {
	commandDocumentFixture
	stage   commandStage
	run     string
	path    string
	plan    goingplan.Plan
	ticks   []commandTick
	rows    []agentwire.PlanRun
	client  agentwire.Client
	request agentwire.CallRequest
}

type commandDocumentAnswer struct {
	answer agentwire.CallAnswer
	err    error
	review *httptest.ResponseRecorder
}

func (f commandDocumentFixture) prepare(t *testing.T, stage commandStage, changes ...agentwire.PlanChange) commandDocumentCall {
	t.Helper()
	call := commandDocumentCall{commandDocumentFixture: f, stage: stage}
	if stage == commandProposal {
		created := dispatchRequest(t, f.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: commandDocumentWords}, "")
		requireCommandStatus(t, "start the document run", created, http.StatusCreated)
		call.run = decodeBody[struct{ ID string }](t, created).ID
		call.path = commandBarRuns + "/" + call.run
		call.client, call.request = e4Lease(t, f.server, call.run)
		call.request.Proposal = &agentwire.PlanProposal{Summary: commandDocumentWords, Changes: changes}
		return call
	}
	call.path, call.client = f.propose(t, commandDocumentWords, changes...)
	call.plan = f.readPlan(t, call.path)
	call.run = call.plan.Run
	rows := make([]int, len(changes))
	for i := range changes {
		rows[i] = i
		call.ticks = append(call.ticks, commandTick{Row: i, Tick: true})
	}
	if stage == commandReview {
		call.request = agentwire.CallRequest{Run: call.run, Step: 1}
		if err := f.db.Pool.QueryRow(t.Context(), `select lease_token::text from going_runs where id = $1::uuid`, call.run).Scan(&call.request.LeaseToken); err != nil {
			t.Fatalf("read the proposing agent's lease: %v", err)
		}
		return call
	}
	requireCommandStatus(t, "approve the document plan", f.review(t, call.path, call.plan, call.ticks...), http.StatusOK)
	run, step := claimCommandRows(t, call.client, call.run, rows)
	call.rows = run.Rows
	row := run.Rows[0]
	call.request = agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	return call
}

func (c commandDocumentCall) send(t *testing.T, ctx context.Context) commandDocumentAnswer {
	if c.stage == commandReview {
		return commandDocumentAnswer{review: c.review(t, c.path, c.plan, c.ticks...)}
	}
	answer, err := c.client.Call(ctx, c.request)
	return commandDocumentAnswer{answer: answer, err: err}
}

func (c commandDocumentCall) start(t *testing.T, ctx context.Context) <-chan commandDocumentAnswer {
	done := make(chan commandDocumentAnswer, 1)
	go func() { done <- c.send(t, ctx) }()
	return done
}

func (c commandDocumentCall) landings(t *testing.T) []goingplan.Landing {
	t.Helper()
	landings, err := goingplan.Landings(t.Context(), c.db.Pool, c.run)
	if err != nil {
		t.Fatalf("read the run's landings: %v", err)
	}
	return landings
}

func (f commandDocumentFixture) documents() *docs.Service {
	if previews, held := f.server.deps.Docs.(*commandPreviews); held {
		return previews.Service
	}
	return f.server.deps.Docs.(contentWriteRecorder).Service
}

func (f commandDocumentFixture) awaitSpellingWaiters(t *testing.T, count int, answered <-chan commandDocumentAnswer) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("%d document call(s) to queue for the occupied spelling place (the count waiting)", count), "a call", answered, func() (int, bool) {
		waiting := f.documents().SpellPlacesWaitingForTest()
		return waiting, waiting == count
	})
}

func (f commandDocumentFixture) editAsBob(t *testing.T, ops ...map[string]string) editArtifactResponse {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.artifact) + "/edits"
	edited := dispatchRequest(t, f.bob, http.MethodPost, path, map[string]any{"ops": ops}, "")
	requireCommandStatus(t, "Bob edits the document", edited, http.StatusOK)
	return decodeBody[editArtifactResponse](t, edited)
}

func (f commandDocumentFixture) directEditChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	args := f.directEdit()
	args["artifact"] = f.artifact
	return agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, args)}
}

func (f commandDocumentFixture) moveNotice(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandSuggestTool, Arguments: commandJSON(t, map[string]string{
		"issue": f.issue, "artifact": f.artifact, "quote": "Keep the tide notice here.",
		"replace_with": "Keep the tide notice at the gate.", "body": commandDocumentRationale,
	})}
}

func TestCommandDocumentSpellingWaitReleasesCommandLocks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		stage      commandStage
		directEdit bool
		cookies    bool
		during     func(commandDocumentCall, *testing.T)
		wantCode   string
	}{
		{name: "proposal", stage: commandProposal},
		{name: "review", stage: commandReview},
		{name: "execution", stage: commandExecution},
		{name: "execution_edit", stage: commandExecution, directEdit: true},
		{name: "execution_lease", stage: commandExecution, wantCode: agentwire.CodeStaleLease, during: func(c commandDocumentCall, t *testing.T) {
			seedExec(t, c.db, "expire the queued call's lease", `update going_runs set lease_ends_at = '-infinity' where id = $1::uuid`, c.run)
		}},
		{name: "execution_sign-in", stage: commandExecution, cookies: true, wantCode: agentwire.CodeGrantEnded, during: func(c commandDocumentCall, t *testing.T) {
			seedExec(t, c.db, "revoke the approver's sign-in", `update user_sessions set generation = generation + 1 where login = $1`, commandWitnessAlice)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			options := testServerOptions{settle: pastTheRun}
			var w commandWitness
			if test.cookies {
				options.store = storetest.Open(t)
				w = newCookieCommandWitness(t, options)
			} else {
				w = newHeaderCommandWitnessWithOptions(t, options)
			}
			f := seedCommandText(t, w, commandDocumentBefore+commandDocumentCrafted)
			ctx := testwait.Context(t)
			change := f.suggestChange(t)
			if test.directEdit {
				change = f.directEditChange(t)
			}
			call := f.prepare(t, test.stage, change)
			before := f.document(t)
			testwait.Until(t, "all fixture statements to release their connections", func() (int32, bool) {
				acquired := f.db.Pool.Stat().AcquiredConns()
				return acquired, acquired == 0
			})
			_, _, previewToken, err := f.documents().PreviewSuggestion(ctx, f.artifact, commandDocumentQuote, commandDocumentReplacement, nil)
			if err != nil || previewToken == "" {
				t.Fatalf("read the document's preview token: %q (%v)", previewToken, err)
			}
			resume := f.holdSpellingPlace(t, ctx)
			defer resume()
			if token, err := f.documents().DocumentToken(ctx, f.artifact); err != nil || token != previewToken {
				t.Fatalf("read the unchanged token while all spelling places are occupied: %q, want %q (%v)", token, previewToken, err)
			}
			done := call.start(t, ctx)
			f.awaitSpellingWaiters(t, 1, done)
			if acquired := f.db.Pool.Stat().AcquiredConns(); acquired != 0 {
				t.Errorf("%s holds %d pooled connections while waiting for spelling, want none", test.stage, acquired)
			}
			probe, err := f.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if err := probe.QueryRow(ctx, `select id::text from going_runs where id = $1::uuid for no key update nowait`, call.run).Scan(&id); err != nil {
				t.Errorf("%s retains the run lock while waiting for spelling: %v", test.stage, err)
			}
			_ = probe.Rollback(ctx)
			var unlocked bool
			if err := f.db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, call.run).Scan(&unlocked); err != nil || !unlocked {
				t.Errorf("%s retains the command-write lock while waiting for spelling: free=%t (%v)", test.stage, unlocked, err)
			}
			if test.during != nil {
				test.during(call, t)
			}
			resume()
			got := testwait.Receive(t, "the document request to finish after spelling is available", done)
			landings := call.landings(t)
			switch {
			case test.during != nil:
				requireAgentCode(t, got.err, test.wantCode)
				if len(landings) != 0 {
					t.Fatalf("a stale queued request recorded a landing: %+v", landings)
				}
			case test.stage == commandReview:
				requireCommandStatus(t, "review after the spelling wait", got.review, http.StatusOK)
			case got.err != nil || got.answer.Status < 200 || got.answer.Status >= 300:
				t.Fatalf("%s after spelling wait: HTTP %d %s (%v)", test.stage, got.answer.Status, got.answer.Body, got.err)
			}
			if test.directEdit {
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "the approved direct edit stores one new version", commandDocumentState{commandDocumentAfter + commandDocumentCrafted, 2, 2})
				return
			}
			reader := f
			if test.cookies {
				reader.alice = f.bob
			}
			reader.requireDocument(t, "a proposal, approval or unaccepted suggestion leaves the document intact", before)
			open := 0
			if test.stage == commandExecution && test.during == nil {
				open = 1
			}
			f.requireSuggestions(t, open, open)
		})
	}
}

func (f commandDocumentFixture) holdSpellingPlace(t *testing.T, ctx context.Context) func() {
	t.Helper()
	documents := f.documents()
	documents.SetSpellPlacesForTest(1, time.Hour)
	held, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, resume)
	done := make(chan error, 1)
	var previewErr error
	go func() {
		done <- documents.SpellingTries(ctx, func(ctx context.Context) {
			_, _, _, previewErr = documents.PreviewSuggestion(ctx, f.artifact, "Harbour access", pmdoctest.TitledParagraph, nil)
		}, func(context.Context) {
			close(held)
			<-release
		})
	}()
	testwait.Receive(t, "the synthetic request to hold the only spelling place", held)
	if occupied, _ := documents.SpellPlacesHeldForTest(); previewErr != nil || occupied != 1 {
		t.Fatalf("the synthetic request holds %d spelling places, want the only one: %v", occupied, previewErr)
	}
	return sync.OnceFunc(func() {
		resume()
		if err := testwait.Receive(t, "the synthetic spelling holder to finish", done); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCommandDocumentUnchangedApprovedRowRunsWithoutAPreview(t *testing.T) {
	t.Parallel()
	f := newCraftedDocument(t, commandDocumentBefore)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	reached := make(chan struct{}, 1)
	f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		f.writes.canonical.ServeHTTP(w, r)
	})
	resume := f.holdSpellingPlace(t, ctx)
	defer resume()
	done := call.start(t, ctx)
	f.awaitSpellingWaiters(t, 1, done)
	select {
	case <-reached:
	default:
		t.Fatal("the unchanged approved row waited for a preview before it reached its write")
	}
	resume()
	if got := testwait.Receive(t, "the approved suggestion", done); got.err != nil || got.answer.Status != http.StatusCreated {
		t.Fatalf("the approved suggestion did not land: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireSuggestions(t, 1, 1)
}

func TestConcurrentCommandDocumentCallsReplayOneLanding(t *testing.T) {
	t.Parallel()
	f := newCraftedDocument(t, commandDocumentBefore)
	before := f.document(t)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	resume := f.holdSpellingPlace(t, ctx)
	defer resume()
	one, other := call.start(t, ctx), call.start(t, ctx)
	f.awaitSpellingWaiters(t, 2, one)
	resume()
	first := testwait.Receive(t, "one copy's answer", one)
	second := testwait.Receive(t, "the other copy's answer", other)
	if first.err != nil || second.err != nil || first.answer.Status != http.StatusCreated ||
		second.answer.Status != first.answer.Status || string(second.answer.Body) != string(first.answer.Body) {
		t.Fatalf("concurrent copies did not replay one successful answer: %+v (%v), %+v (%v)", first.answer, first.err, second.answer, second.err)
	}
	landings := call.landings(t)
	if len(landings) != 1 || landings[0].Step != call.request.Step || landings[0].Call != call.request.Call {
		t.Fatalf("concurrent copies recorded more than their exact call: %+v", landings)
	}
	call.request.Call++
	requireAgentCode(t, call.send(t, ctx).err, agentwire.CodeWriteNotApproved)
	f.requireSuggestions(t, 1, 1)
	f.requireDocument(t, "duplicate and mismatched-key calls leave the document intact", before)
}

func TestConcurrentCommandDocumentCallLeavesARowItsEditQueueRefuses(t *testing.T) {
	t.Parallel()
	const beyondTheQueue = 64
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.directEditChange(t))
	ctx := testwait.Context(t)
	letTurnGo, err := f.documents().AcquireConditionalEdit(ctx, f.artifact)
	if err != nil {
		t.Fatalf("hold the document's edit turn: %v", err)
	}
	letTurnGo = sync.OnceFunc(letTurnGo)
	defer letTurnGo()
	queued := call.start(t, ctx)
	testwait.UntilPolling(t, 5*time.Millisecond, "one copy to queue behind the held turn (the edits queued)", func() (int, bool) {
		var edits int
		if err := f.db.Pool.QueryRow(ctx, `select coalesce(sum(queued), 0)::int from doc_conditional_edit_queue where artifact_id = $1`, f.artifact).Scan(&edits); err != nil {
			t.Fatalf("read the document's edit queue: %v", err)
		}
		return edits, edits == 2
	})
	filling, cancel := context.WithCancel(ctx)
	defer cancel()
	left := make(chan error, beyondTheQueue)
	for range beyondTheQueue {
		go func() {
			release, err := f.documents().AcquireConditionalEdit(filling, f.artifact)
			if err == nil {
				release()
			}
			left <- err
		}()
	}
	if err := testwait.Receive(t, "an edit refused by the full queue", left); !errors.Is(err, docs.ErrPreconditionBusy) {
		t.Fatalf("the first edit to leave the queue = %v, want the queue full", err)
	}
	refused := call.send(t, ctx)
	if refused.err == nil {
		t.Errorf("the refused copy answered HTTP %d %s, want no outcome while the row can still run", refused.answer.Status, refused.answer.Body)
	} else {
		requireAgentCode(t, refused.err, agentwire.CodeCallFailed)
	}
	if landings := call.landings(t); len(landings) != 0 {
		t.Errorf("the full queue ended the row: %+v", landings)
	}
	cancel()
	for range beyondTheQueue - 1 {
		testwait.Receive(t, "the other edits to leave the queue", left)
	}
	letTurnGo()
	if got := testwait.Receive(t, "the queued copy after its turn came", queued); got.err != nil || got.answer.Status != http.StatusOK {
		t.Fatalf("the queued copy did not land the approved edit: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireDocument(t, "the queued copy stores one new version", commandDocumentState{commandDocumentAfter, 2, 2})
}

func TestCommandRowKeepsItsApprovalWhenTheRouteAsksForARetry(t *testing.T) {
	t.Parallel()
	f := newCommandDocument(t)
	call := f.prepare(t, commandExecution, f.suggestChange(t))
	ctx := testwait.Context(t)
	refusals := make(chan apicode.Code, 1)
	f.writes.replace(func(w http.ResponseWriter, r *http.Request) {
		select {
		case code := <-refusals:
			writeError(w, r, code, "nothing was written; try again")
		default:
			f.writes.canonical.ServeHTTP(w, r)
		}
	})
	for _, code := range []apicode.Code{
		apicode.ClaimContended, apicode.DocNewerContent, apicode.EditQueueFull,
		apicode.ParentContended, apicode.RankContended, apicode.RouteChanged,
	} {
		refusals <- code
		got := call.send(t, ctx)
		if landings := call.landings(t); got.err == nil || len(landings) != 0 {
			t.Fatalf("%s ended the row: HTTP %d %s (%v), landings %+v", code.Name(), got.answer.Status, got.answer.Body, got.err, landings)
		}
		requireAgentCode(t, got.err, agentwire.CodeCallFailed)
	}
	if got := call.send(t, ctx); got.err != nil || got.answer.Status != http.StatusCreated {
		t.Fatalf("the same call did not land once the route took it: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
	}
	f.requireSuggestions(t, 1, 1)
}

func TestCommandDocumentPreviewRevalidatesAfterTakingRunLock(t *testing.T) {
	t.Parallel()
	const (
		notice    = "Keep the tide notice here."
		equal     = "Harbour access.\n\n" + notice + "\n\nNorth gate opens at eight.\n\n" + notice + "\n"
		addition  = "Ask the harbour office."
		newAccess = "Harbour access notice."
	)
	for _, test := range []struct {
		name, seed string
		change     func(commandDocumentFixture, *testing.T) agentwire.PlanChange
		land       func(commandDocumentFixture, *testing.T) editArtifactResponse
		sameToken  bool
		want       commandDocumentState
		proposed   string
	}{
		{
			name: "text", seed: commandDocumentBefore, change: commandDocumentFixture.suggestChange,
			land: func(f commandDocumentFixture, t *testing.T) editArtifactResponse {
				return f.editAsBob(t, map[string]string{"op": "replace", "find": "Harbour access.", "with": newAccess})
			},
			want:     commandDocumentState{strings.Replace(commandDocumentBefore, "Harbour access.", newAccess, 1), 2, 2},
			proposed: strings.Replace(commandDocumentAfter, "Harbour access.", newAccess, 1),
		},
		{
			name: "equal_blocks", seed: equal,
			change: func(f commandDocumentFixture, t *testing.T) agentwire.PlanChange {
				return agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, map[string]any{
					"artifact": f.artifact, "summary": commandDocumentSummary,
					"ops":          []map[string]string{{"op": "insert", "after": "block:" + f.blocks[1].ID, "markdown": addition}},
					"precondition": map[string][]documentPreconditionBlock{"blocks": f.blocks[1:2]},
				})}
			},
			land: func(f commandDocumentFixture, t *testing.T) editArtifactResponse {
				f.editAsBob(t, map[string]string{"op": "move", "block": f.blocks[3].ID, "before": "block:" + f.blocks[1].ID})
				return f.editAsBob(t, map[string]string{"op": "move", "block": f.blocks[1].ID, "after": "block:" + f.blocks[2].ID})
			},
			sameToken: true,
			want:      commandDocumentState{equal, 3, 3},
			proposed:  equal + "\n" + addition + "\n",
		},
	} {
		for _, stage := range []commandStage{commandProposal, commandReview} {
			t.Run(test.name+"_"+string(stage), func(t *testing.T) {
				f := newCraftedDocument(t, test.seed)
				want := test.want
				want.markdown += commandDocumentCrafted
				ctx := testwait.Context(t)
				call := f.prepare(t, stage, test.change(f, t))
				token, err := f.documents().DocumentToken(ctx, f.artifact)
				if err != nil {
					t.Fatal(err)
				}
				resume := f.holdSpellingPlace(t, ctx)
				defer resume()
				done := call.start(t, ctx)
				f.awaitSpellingWaiters(t, 1, done)
				releaseRun := holdLock(t, f.db, `select 1 from going_runs where id = $1::uuid for no key update`, call.run)
				defer releaseRun()
				resume()
				awaitLockWaiters(t, f.db, 1)
				landed := test.land(f, t)
				if (landed.Token == token) != test.sameToken {
					t.Fatalf("the document's token went from %q to %q; want it kept: %t", token, landed.Token, test.sameToken)
				}
				releaseRun()
				got := testwait.Receive(t, "the request to recompute after the document changed", done)
				if stage == commandReview {
					requireCommandStatus(t, "refresh rather than approve the stale document", got.review, http.StatusOK)
				} else if got.err != nil || got.answer.Status != http.StatusOK {
					t.Fatalf("proposal after a single document change: HTTP %d %s (%v)", got.answer.Status, got.answer.Body, got.err)
				}
				current := f.readPlan(t, call.path)
				var base goingDocumentBase
				var shown struct {
					Diff string `json:"diff"`
				}
				if current.State != agentwire.StateWaiting || len(current.Rows) != 1 ||
					json.Unmarshal(current.Rows[0].Before, &base) != nil || json.Unmarshal(current.Rows[0].After, &shown) != nil ||
					base.Version != test.want.version || base.Token != landed.Token {
					t.Fatalf("the saved plan reused the stale preview: %+v", current)
				}
				if want := text.UnifiedDiff(want.markdown, test.proposed+commandDocumentCrafted); shown.Diff != want {
					t.Fatalf("the plan pairs version %d with the diff\n%s\nwant\n%s", base.Version, shown.Diff, want)
				}
				f.requireSuggestions(t, 0, 0)
				f.requireDocument(t, "only Bob's actual edits are stored", want)
			})
		}
	}
}
