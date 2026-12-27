package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandPrivateProject = "BAY"
	commandPrivateAddress = "secret.example"
	commandNotices        = "Harbour access.\n\nThe notice ends.\n\nNorth gate opens at eight.\n\nThe notice ends.\n"

	commandAdmissionRead = "select plan, row, step, call, answer, effect, reversal"
	commandLandingSaved  = "insert into going_plan_landings"
	commandPlanSaved     = "insert into going_plans"
	commandPlanReviewed  = "update going_plans set state"
)

type commandPause struct {
	statement, ends string
	reached         chan struct{}
	released        chan struct{}
	resume          func()
}

func newCommandPause(t *testing.T) *commandPause {
	t.Helper()
	pause := &commandPause{reached: make(chan struct{}), released: make(chan struct{})}
	pause.resume = sync.OnceFunc(func() { close(pause.released) })
	t.Cleanup(pause.resume)
	return pause
}

func (p *commandPause) hold(ctx context.Context) {
	close(p.reached)
	select {
	case <-p.released:
	case <-ctx.Done():
	}
}

type commandPauseKey struct{}

type commandPauses struct {
	next   atomic.Pointer[commandPause]
	marked sync.Map
}

func (p *commandPauses) after(t *testing.T, statement, ends string) *commandPause {
	t.Helper()
	pause := newCommandPause(t)
	pause.statement, pause.ends = statement, ends
	p.next.Store(pause)
	return pause
}

func (p *commandPauses) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	pause := p.next.Load()
	if pause == nil {
		return ctx
	}
	if strings.Contains(data.SQL, pause.statement) {
		p.marked.Store(conn, pause)
		if pause.ends == "" {
			return context.WithValue(ctx, commandPauseKey{}, pause)
		}
		return ctx
	}
	if data.SQL == "commit" || data.SQL == "rollback" {
		if marked, _ := p.marked.LoadAndDelete(conn); marked == pause && data.SQL == pause.ends {
			return context.WithValue(ctx, commandPauseKey{}, pause)
		}
	}
	return ctx
}

func (p *commandPauses) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if pause, _ := ctx.Value(commandPauseKey{}).(*commandPause); pause != nil && p.next.CompareAndSwap(pause, nil) {
		pause.hold(ctx)
	}
}

type commandPreviews struct {
	contentWriteRecorder
	around atomic.Pointer[func(func() error) error]
}

func (p *commandPreviews) next(around func(preview func() error) error) {
	p.around.Store(&around)
}

func (p *commandPreviews) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	preview := func() error {
		before, after, token, err = p.contentWriteRecorder.PreviewSuggestion(ctx, artifactID, quote, replacement, occurrence)
		return err
	}
	if around := p.around.Swap(nil); around != nil {
		err = (*around)(preview)
	} else {
		err = preview()
	}
	return before, after, token, err
}

type commandEndingRun struct {
	commandDocumentFixture
	call     commandDocumentCall
	private  commandDocumentFixture
	project  string
	copied   bool
	pauses   *commandPauses
	previews *commandPreviews
}

func newCommandEndingRun(t *testing.T, markdown string) *commandEndingRun {
	t.Helper()
	pauses := &commandPauses{}
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{settle: pastTheRun, tracer: pauses})
	previews := &commandPreviews{contentWriteRecorder: w.server.deps.Docs.(contentWriteRecorder)}
	w.server.deps.Docs = previews
	r := &commandEndingRun{commandDocumentFixture: seedCommandText(t, w, markdown), project: commandWitnessProject, pauses: pauses, previews: previews}
	r.keepPrivate(t, commandWitnessProject)
	return r
}

func (r *commandEndingRun) keepPrivate(t *testing.T, project string) {
	t.Helper()
	seedExec(t, r.db, "make Alice and Bob members", `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`, commandWitnessAlice, commandWitnessBob)
	seedExec(t, r.db, "give Bob the private project", `update projects set owner = $1, visibility = 'private' where key = $2`, commandWitnessBob, project)
	r.giveAccess(t, project)
}

func (r *commandEndingRun) giveAccess(t *testing.T, project string) {
	t.Helper()
	seedExec(t, r.db, "name Alice on the private project", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, '{"kind":"user","id":"bob@d.example"}')`, project, commandWitnessAlice)
}

func (r *commandEndingRun) endAccess(t *testing.T, project string) {
	t.Helper()
	seedExec(t, r.db, "end Alice's access", `delete from project_access where project_key = $1 and principal = $2`, project, commandWitnessAlice)
}

func (r *commandEndingRun) addPrivateDocument(t *testing.T) {
	t.Helper()
	issue := createInteractionIssue(t, r.bob, commandPrivateProject, "Private plan", commandNotices)
	r.keepPrivate(t, commandPrivateProject)
	r.private = r.commandDocumentFixture
	r.private.issue, r.private.artifact = issue.Key, issue.PrimaryArtifactID
	r.private.blocks = readDocumentPreconditionBlocks(t, r.alice, issue.PrimaryArtifactID)
}

func (f commandDocumentFixture) askAfterSecondNotice(t *testing.T, ops ...map[string]any) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: commandDocumentEditTool, Arguments: commandJSON(t, map[string]any{
		"artifact": f.artifact, "summary": "Ask after the second notice",
		"ops":          append(ops, map[string]any{"op": "insert", "after": "The notice ends.", "occurrence": 1, "markdown": "Ask the harbour office."}),
		"precondition": map[string][]documentPreconditionBlock{"blocks": f.blocks[2:4]},
	})}
}

func (f commandDocumentFixture) nameAddress(t *testing.T) {
	t.Helper()
	f.editAsBob(t, map[string]string{"op": "insert", "after": "block:" + f.blocks[1].ID, "markdown": "The notice of " + commandPrivateAddress + " ends."},
		map[string]string{"op": "delete", "block": f.blocks[1].ID})
}

func (f commandDocumentFixture) addNote(t *testing.T) {
	t.Helper()
	f.editAsBob(t, map[string]string{"op": "insert", "after": "end", "markdown": "A note from Bob."})
}

func (f commandDocumentFixture) patchIssue(t *testing.T, issue string, fields map[string]string) {
	t.Helper()
	requireCommandStatus(t, "Bob changes the issue", dispatchRequest(t, f.bob, http.MethodPatch, "/api/v1/issues/"+issue, fields, ""), http.StatusOK)
}

func waitingCommandEdit() map[string]any {
	return map[string]any{"op": "replace", "find": "North gate opens at eight.", "with": pmdoctest.TitledParagraph}
}

func (r *commandEndingRun) landing(t *testing.T) *goingplan.Landing {
	t.Helper()
	for _, landing := range r.call.landings(t) {
		if row := r.call.request.Row; row != nil && landing.Plan == row.Plan && landing.Row == row.Row {
			return &landing
		}
	}
	return nil
}

type commandChange struct {
	name  string
	apply func(*testing.T, *commandEndingRun, commandMoment)
}

type commandMoment string

const (
	commandWaits     commandMoment = "while the call waits"
	commandCommitted commandMoment = "between the commit and the answer"
)

var (
	commandNothing      = commandChange{name: "nothing changes", apply: func(*testing.T, *commandEndingRun, commandMoment) {}}
	commandPlanReplaced = commandChange{name: "another plan is saved", apply: func(t *testing.T, r *commandEndingRun, moment commandMoment) {
		t.Helper()
		if moment == commandWaits && r.call.stage == commandProposal {
			if saved := r.call.send(t, t.Context()); saved.err != nil || saved.answer.Status != http.StatusOK {
				t.Fatalf("an identical call did not save the plan: HTTP %d %s (%v)", saved.answer.Status, saved.answer.Body, saved.err)
			}
			return
		}
		if moment == commandWaits && r.call.stage == commandExecution {
			if copied := r.call.send(t, t.Context()); r.landing(t) == nil {
				t.Fatalf("a copy of the call did not end the row: HTTP %d %s (%v)", copied.answer.Status, copied.answer.Body, copied.err)
			}
			r.copied = true
		}
		saved, err := r.call.client.Call(t.Context(), agentwire.CallRequest{Run: r.call.run, LeaseToken: r.call.request.LeaseToken,
			Step: r.call.request.Step + 1, Call: 1, Kind: agentwire.KindPlan,
			Proposal: &agentwire.PlanProposal{Summary: "Then name the plan", Changes: []agentwire.PlanChange{e4Rename(t, r.issue, "The next plan's title")}}})
		if err != nil || saved.Status != http.StatusOK {
			t.Fatalf("save the next plan: HTTP %d %s (%v)", saved.Status, saved.Body, err)
		}
	}}
	commandRunStopped = commandChange{name: "the run is stopped", apply: func(t *testing.T, r *commandEndingRun, _ commandMoment) {
		t.Helper()
		requireCommandStatus(t, "stop the run", dispatchRequest(t, r.alice, http.MethodPut, r.call.path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	}}
	commandAccessEnded = commandChange{name: "access to the document ends", apply: func(t *testing.T, r *commandEndingRun, _ commandMoment) {
		t.Helper()
		r.endAccess(t, r.project)
	}}
	commandDocumentRetired = commandChange{name: "the document is retired", apply: func(t *testing.T, r *commandEndingRun, _ commandMoment) {
		t.Helper()
		retireTestDocument(t, r.db, r.artifact)
	}}
)

type commandPark func(*testing.T, context.Context, *commandEndingRun) (parked func(<-chan commandDocumentAnswer), resume func())

func commandAtPlace(t *testing.T, ctx context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
	t.Helper()
	resume := r.holdSpellingPlace(t, ctx)
	return func(done <-chan commandDocumentAnswer) {
		t.Helper()
		r.awaitSpellingWaiters(t, 1, done)
		r.letLaterCallsSpell()
	}, resume
}

func (r *commandEndingRun) letLaterCallsSpell() {
	r.documents().SetSpellPlacesForTest(1, time.Hour)
	r.previews.around.Store(nil)
	r.writes.replace(r.writes.canonical.ServeHTTP)
}

func commandAtRoute(answer http.HandlerFunc) commandPark {
	return func(t *testing.T, _ context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
		t.Helper()
		pause := newCommandPause(t)
		first := make(chan struct{}, 1)
		first <- struct{}{}
		r.writes.replace(func(w http.ResponseWriter, req *http.Request) {
			select {
			case <-first:
				pause.hold(req.Context())
				if answer != nil {
					answer(w, req)
					return
				}
			default:
			}
			r.writes.canonical.ServeHTTP(w, req)
		})
		return func(<-chan commandDocumentAnswer) {
			t.Helper()
			testwait.Receive(t, "the call to reach its write route", pause.reached)
		}, pause.resume
	}
}

func commandAtStatement(statement, ends string) commandPark {
	return func(t *testing.T, _ context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
		t.Helper()
		pause := r.pauses.after(t, statement, ends)
		return func(<-chan commandDocumentAnswer) {
			t.Helper()
			testwait.Receive(t, "the call to stand after "+statement, pause.reached)
		}, pause.resume
	}
}

func commandAtSecondPreview(staleAgain bool) commandPark {
	return func(t *testing.T, ctx context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
		t.Helper()
		read, second, readAgain := newCommandPause(t), newCommandPause(t), newCommandPause(t)
		r.previews.next(func(preview func() error) error {
			err := preview()
			read.hold(ctx)
			return err
		})
		return func(<-chan commandDocumentAnswer) {
				t.Helper()
				testwait.Receive(t, "the first preview", read.reached)
				r.addNote(t)
				r.previews.next(func(preview func() error) error {
					second.hold(ctx)
					err := preview()
					if staleAgain {
						readAgain.hold(ctx)
					}
					return err
				})
				read.resume()
				testwait.Receive(t, "the second preview to start", second.reached)
			}, func() {
				t.Helper()
				second.resume()
				if staleAgain {
					testwait.Receive(t, "the second preview", readAgain.reached)
					r.addNote(t)
					readAgain.resume()
				}
			}
	}
}

func commandAfterPreview(t *testing.T, ctx context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
	t.Helper()
	pause := newCommandPause(t)
	r.previews.next(func(preview func() error) error {
		err := preview()
		pause.hold(ctx)
		return err
	})
	return func(<-chan commandDocumentAnswer) {
		t.Helper()
		testwait.Receive(t, "the preview", pause.reached)
	}, pause.resume
}

func commandAtPreviewAfterConflict(t *testing.T, ctx context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
	t.Helper()
	atRoute, conflict := commandAtRoute(commandRouteAnswers(apicode.PreconditionFailed))(t, ctx, r)
	pause := newCommandPause(t)
	return func(done <-chan commandDocumentAnswer) {
		t.Helper()
		atRoute(done)
		r.addNote(t)
		r.previews.next(func(preview func() error) error {
			pause.hold(ctx)
			return preview()
		})
		conflict()
		testwait.Receive(t, "the preview after the conflict", pause.reached)
	}, pause.resume
}

func commandBesideItsCopy(t *testing.T, ctx context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
	t.Helper()
	atPlace, resume := commandAtPlace(t, ctx, r)
	return func(done <-chan commandDocumentAnswer) {
		t.Helper()
		atPlace(done)
		if copied := r.call.send(t, ctx); copied.err != nil || r.landing(t) == nil {
			t.Fatalf("the copy did not land: HTTP %d %s (%v)", copied.answer.Status, copied.answer.Body, copied.err)
		}
		r.copied = true
	}, resume
}

func commandAnsweredAfterItsWrite(answer http.HandlerFunc) commandPark {
	return func(t *testing.T, _ context.Context, r *commandEndingRun) (func(<-chan commandDocumentAnswer), func()) {
		t.Helper()
		r.writes.replace(func(w http.ResponseWriter, req *http.Request) {
			r.writes.canonical.ServeHTTP(httptest.NewRecorder(), req)
			answer(w, req)
		})
		return func(<-chan commandDocumentAnswer) {}, func() {}
	}
}

func commandRouteAnswers(code apicode.Code) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { writeError(w, r, code, "the route's answer") }
}

func commandRouteFails(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
}

type commandOutcome struct {
	never      string
	code, says string
	state      string
	landed     bool
}

func commandNever(reason string) commandOutcome { return commandOutcome{never: reason} }

func (want commandOutcome) require(t *testing.T, r *commandEndingRun, got commandDocumentAnswer) {
	t.Helper()
	code, text, status := "", string(got.answer.Body), got.answer.Status
	if got.review != nil {
		code, text, status = decodeBody[struct{ Code string }](t, got.review).Code, got.review.Body.String(), got.review.Code
	} else if got.err != nil {
		var refused *agentwire.Error
		if !errors.As(got.err, &refused) {
			t.Fatalf("the call failed outside its protocol: %v", got.err)
		}
		code, text = refused.Code, got.err.Error()
	}
	landing := r.landing(t)
	switch {
	case want.landed:
		if landing == nil {
			t.Fatalf("the call answered HTTP %d %s %s and nothing landed", status, code, text)
		}
		if got.err != nil || status != landing.Answer.Status || !goingplan.SameValue(got.answer.Body, landing.Answer.Body) {
			t.Fatalf("the call answered HTTP %d %s %s, want its landing: HTTP %d %s", status, code, text, landing.Answer.Status, landing.Answer.Body)
		}
	case want.state != "":
		var answered struct {
			Plan  json.Number `json:"plan"`
			State string      `json:"state"`
		}
		if err := json.Unmarshal([]byte(text), &answered); err != nil || status != http.StatusOK {
			t.Fatalf("the call answered HTTP %d %s %s, want a plan that is %s", status, code, text, want.state)
		}
		if got.review == nil {
			if err := r.db.Pool.QueryRow(t.Context(), `select state from going_plans where run_id = $1::uuid and step = $2 and plan = $3::text::int`,
				r.call.run, r.call.request.Step, answered.Plan.String()).Scan(&answered.State); err != nil {
				t.Fatalf("read the plan that the call answered with, %s: %v", text, err)
			}
		}
		if answered.State != want.state {
			t.Fatalf("the call answered with a plan that is %q, want %q: %s", answered.State, want.state, text)
		}
	default:
		if code != want.code || !strings.Contains(text, want.says) {
			t.Fatalf("the call answered HTTP %d %s %s, want %s that says %q", status, code, text, want.code, want.says)
		}
		if landing != nil && !r.copied && want.code != agentwire.CodeRowSkipped {
			t.Fatalf("a refused call ended its row: %+v", landing)
		}
	}
	if want.says != commandPrivateAddress && strings.Contains(text, commandPrivateAddress) {
		t.Fatalf("the answer names the private address: %s", text)
	}
}

type commandEnding struct {
	name   string
	never  string
	stage  commandStage
	start  func(*testing.T) *commandEndingRun
	park   commandPark
	during func(*testing.T, *commandEndingRun)

	own                      commandOutcome
	replaced, stopped, ended commandOutcome
	retired                  commandOutcome

	commits     string
	uncommitted string
	noNextPlan  string
}

type commandCell struct {
	moment commandMoment
	change commandChange
	want   commandOutcome
}

func (e commandEnding) cells() []commandCell {
	cells := []commandCell{
		{"", commandNothing, e.own},
		{commandWaits, commandPlanReplaced, e.replaced},
		{commandWaits, commandRunStopped, e.stopped},
		{commandWaits, commandAccessEnded, e.ended},
	}
	if e.retired != (commandOutcome{}) {
		cells = append(cells, commandCell{commandWaits, commandDocumentRetired, e.retired})
	}
	after := e.own
	if e.commits == "" {
		after = commandNever(e.uncommitted)
	}
	next := after
	if e.noNextPlan != "" && after.never == "" {
		next = commandNever(e.noNextPlan)
	}
	return append(cells,
		commandCell{commandCommitted, commandPlanReplaced, next},
		commandCell{commandCommitted, commandRunStopped, after},
		commandCell{commandCommitted, commandAccessEnded, after},
	)
}

func (e commandEnding) run(t *testing.T, cell commandCell) {
	r := e.start(t)
	ctx := testwait.Context(t)
	parked, resume := e.park(t, ctx, r)
	resume = sync.OnceFunc(resume)
	defer resume()
	done := r.call.start(t, ctx)
	parked(done)
	if cell.moment == commandWaits {
		cell.change.apply(t, r, cell.moment)
	}
	if e.during != nil {
		e.during(t, r)
	}
	if cell.moment == commandCommitted {
		committed := r.pauses.after(t, e.commits, "commit")
		resume()
		testwait.Receive(t, "the call to commit its end", committed.reached)
		cell.change.apply(t, r, cell.moment)
		committed.resume()
	}
	resume()
	cell.want.require(t, r, testwait.Receive(t, "the call to answer", done))
}

func TestCommandCallAnswersFromItsLockedPassOrItsLanding(t *testing.T) {
	t.Parallel()
	endings := commandExecutionEndings()
	endings = append(endings, commandPreviewEndings(commandProposal)...)
	endings = append(endings, commandPreviewEndings(commandReview)...)
	for _, ending := range endings {
		name := string(ending.stage) + ": " + ending.name
		if ending.never != "" {
			t.Logf("%s: no change can land beside it: %s", name, ending.never)
			continue
		}
		for _, cell := range ending.cells() {
			cellName := name + "/" + strings.TrimSpace(string(cell.moment)+" "+cell.change.name)
			switch {
			case cell.want == (commandOutcome{}):
				t.Errorf("%s: the table states no answer", cellName)
			case cell.want.never != "":
				t.Logf("%s: cannot happen: %s", cellName, cell.want.never)
			default:
				t.Run(cellName, func(t *testing.T) {
					t.Parallel()
					ending.run(t, cell)
				})
			}
		}
	}
}

func commandExecutionEndings() []commandEnding {
	const (
		stillApproved  = "nothing is committed: the row keeps its approval"
		approvedFirst  = "a new plan is refused while a row is approved, and a copy of this call leaves the row approved"
		copyEndsLease  = "a new plan is refused while a row is approved, and a copy of this call ends the lease that saves one"
		refreshEnds    = "the refresh ends the lease, and only its holder saves a plan"
		sameAsLanded   = "the answer is lost only after the commit; until then the call is 'its write lands'"
		noLongerExists = "the row's target is no longer available"
	)
	var (
		stopped     = commandOutcome{code: agentwire.CodeStaleLease}
		ended       = commandOutcome{code: agentwire.CodeWriteNotApproved, says: noLongerExists}
		replaced    = commandOutcome{code: agentwire.CodeWriteNotApproved, says: "does not name a row of the run's current plan"}
		landed      = commandOutcome{landed: true}
		waitsAgain  = commandOutcome{code: agentwire.CodeRowWaits}
		failed      = commandOutcome{code: agentwire.CodeCallFailed}
		unavailable = commandOutcome{code: agentwire.CodeSignInUnavailable}
	)
	execution := func(markdown string, changes ...func(*commandEndingRun, *testing.T) agentwire.PlanChange) func(*testing.T) *commandEndingRun {
		return func(t *testing.T) *commandEndingRun {
			t.Helper()
			r := newCommandEndingRun(t, markdown)
			planned := make([]agentwire.PlanChange, len(changes))
			for i, change := range changes {
				planned[i] = change(r, t)
			}
			r.call = r.prepare(t, commandExecution, planned...)
			return r
		}
	}
	then := func(start func(*testing.T) *commandEndingRun, next func(*testing.T, *commandEndingRun)) func(*testing.T) *commandEndingRun {
		return func(t *testing.T) *commandEndingRun {
			t.Helper()
			r := start(t)
			next(t, r)
			return r
		}
	}
	edit := func(r *commandEndingRun, t *testing.T) agentwire.PlanChange { return r.directEditChange(t) }
	suggest := func(r *commandEndingRun, t *testing.T) agentwire.PlanChange { return r.suggestChange(t) }
	rename := func(r *commandEndingRun, t *testing.T) agentwire.PlanChange {
		return e4Rename(t, r.issue, "The approved title")
	}
	note := func(t *testing.T, r *commandEndingRun) { r.addNote(t) }
	failPreview := func(_ *testing.T, r *commandEndingRun) {
		r.previews.next(func(preview func() error) error {
			return errors.Join(preview(), errors.New("the document cannot be read"))
		})
	}
	const plain, crafted = commandDocumentBefore, commandDocumentBefore + commandDocumentCrafted
	endings := []commandEnding{
		{name: "admission refuses or replays", never: "it reads and decides in one pass under the run's lock, which waits for no place and commits nothing"},
		{name: "the database fails", never: "no locked pass can read what changed, so the call answers CALL_FAILED and the next call reads the row's landing"},
		{
			name: "the reviewer's sign-in cannot be confirmed", start: newLapsingCommandRun,
			park: commandAtStatement("select p.approver_kind", ""),
			during: func(t *testing.T, r *commandEndingRun) {
				seedExec(t, r.db, "age the confirmation", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, commandWitnessAlice)
			},
			own: unavailable, replaced: unavailable, stopped: stopped, ended: unavailable, uncommitted: stillApproved,
		},
		{
			name: "a needed row did not land", start: then(execution(plain, edit, func(r *commandEndingRun, t *testing.T) agentwire.PlanChange {
				return e4Rename(t, r.issue, "The approved title", 0)
			}), func(t *testing.T, r *commandEndingRun) {
				t.Helper()
				r.writes.replace(commandRouteAnswers(apicode.InvalidMarkdown))
				if refused := r.call.send(t, t.Context()); refused.err != nil || refused.answer.Status != http.StatusBadRequest {
					t.Fatalf("the needed row did not fail: HTTP %d %s (%v)", refused.answer.Status, refused.answer.Body, refused.err)
				}
				row := r.call.rows[1]
				r.call.request.Row, r.call.request.Tool, r.call.request.Arguments = &row.PlanRow, row.Tool, row.Arguments
				r.call.request.Call++
			}),
			park: commandAtStatement(commandAdmissionRead, "rollback"),
			own:  commandOutcome{code: agentwire.CodeRowSkipped}, replaced: replaced, stopped: stopped, ended: ended, commits: commandLandingSaved,
		},
		{name: "a needed row has not run", never: "admission refuses a row while an earlier one is approved, and an approved plan holds no row that waits"},
		{name: "a created issue is missing", never: "a create lands with its issue, and a row that needs one that did not land is 'a needed row did not land'"},
		{
			name: "the document changed", start: then(execution(crafted, suggest), note), park: commandAtPlace,
			own: waitsAgain, replaced: commandNever(copyEndsLease), stopped: stopped, ended: ended, retired: ended,
			commits: commandPlanReviewed, noNextPlan: refreshEnds,
		},
		{
			name: "the document changed and its preview is refused",
			start: then(execution(commandNotices+commandDocumentCrafted, func(r *commandEndingRun, t *testing.T) agentwire.PlanChange {
				return r.askAfterSecondNotice(t, waitingCommandEdit())
			}), func(t *testing.T, r *commandEndingRun) { r.nameAddress(t) }),
			park: commandAtPlace,
			own:  commandOutcome{code: agentwire.CodeWriteNotApproved, says: commandPrivateAddress}, replaced: commandNever(approvedFirst),
			stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
		{
			name: "the document changed and its preview fails", start: then(then(execution(crafted, suggest), note), failPreview), park: commandAtPlace,
			own: failed, replaced: commandNever(copyEndsLease), stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
		{
			name: "the person may no longer make the change", start: then(execution(plain, edit), func(t *testing.T, r *commandEndingRun) {
				r.patchIssue(t, r.issue, map[string]string{"status": "done"})
			}),
			park: commandAtStatement(commandAdmissionRead, "rollback"),
			own:  commandOutcome{code: agentwire.CodeWriteNotApproved, says: "can no longer make this change"}, replaced: commandNever(approvedFirst),
			stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
		{name: "the row no longer translates, or its issue or guarded version is gone", never: "the approved arguments are fixed, so only ended access reaches these: 'the person may no longer make the change/access to the document ends'"},
		{
			name: "its write lands", start: execution(crafted, suggest), park: commandAtPlace,
			own: landed, replaced: replaced, stopped: stopped, ended: ended, retired: ended, commits: commandLandingSaved,
		},
		{
			name: "a copy of the call lands first", start: execution(crafted, suggest), park: commandBesideItsCopy,
			own: landed, replaced: replaced, stopped: stopped, ended: ended, retired: ended, uncommitted: "the copy committed the landing, and this call commits nothing",
		},
		{
			name: "its edit lands and the route's answer is cut", start: execution(plain, edit),
			park: commandAnsweredAfterItsWrite(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, agentwire.CallBodyLimit+1)) }),
			own:  landed, replaced: commandNever(sameAsLanded), stopped: commandNever(sameAsLanded), ended: commandNever(sameAsLanded), commits: commandLandingSaved,
		},
		{
			name: "its edit lands and the route answers 500", start: execution(plain, edit), park: commandAnsweredAfterItsWrite(commandRouteFails),
			own: landed, replaced: commandNever(sameAsLanded), stopped: commandNever(sameAsLanded), ended: commandNever(sameAsLanded), commits: commandLandingSaved,
		},
		{name: "the write's own transaction refuses to keep the landing", never: "it refuses what a stop, a new plan or ended access changed: the waiting cells of 'its write lands'"},
		{
			name: "the write conflicts and the document changed", start: execution(crafted, suggest), park: commandAtPlace, during: note,
			own: waitsAgain, replaced: replaced, stopped: stopped, ended: ended, commits: commandPlanReviewed, noNextPlan: refreshEnds,
		},
		{
			name: "the write conflicts and the document is the same", start: execution(plain, edit), park: commandAtRoute(commandRouteAnswers(apicode.PreconditionFailed)),
			own: landed, replaced: replaced, stopped: stopped, ended: ended, commits: commandLandingSaved,
		},
		{
			name: "the write conflicts and the new preview is refused", start: execution(crafted, suggest), park: commandAtPlace,
			during: func(t *testing.T, r *commandEndingRun) {
				r.editAsBob(t, map[string]string{"op": "replace", "find": "See the old ferry map.", "with": "The ferry map moved."})
			},
			own: landed, replaced: replaced, stopped: stopped, ended: ended, commits: commandLandingSaved,
		},
		{
			name: "the write conflicts and the new preview waits", start: execution(plain, suggest), park: commandAtPreviewAfterConflict,
			own: waitsAgain, replaced: commandNever(copyEndsLease), stopped: stopped, ended: ended,
			uncommitted: "it commits as 'the write conflicts and the document changed' does",
		},
		{
			name: "the write conflicts and the new preview fails", start: execution(crafted, suggest), park: commandAtPlace,
			during: func(t *testing.T, r *commandEndingRun) {
				r.addNote(t)
				failPreview(t, r)
			},
			own: failed, replaced: replaced, stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
		{
			name: "the issue changed", start: execution(plain, rename), park: commandAtRoute(nil),
			during: func(t *testing.T, r *commandEndingRun) {
				r.patchIssue(t, r.issue, map[string]string{"title": "Bob's title"})
			},
			own: waitsAgain, replaced: replaced, stopped: stopped, ended: ended, commits: commandPlanReviewed, noNextPlan: refreshEnds,
		},
		{
			name: "the route refuses the change", start: execution(plain, edit), park: commandAtRoute(commandRouteAnswers(apicode.InvalidMarkdown)),
			own: landed, replaced: replaced, stopped: stopped, ended: ended, commits: commandLandingSaved,
		},
		{
			name: "the route asks for a retry", start: execution(plain, edit), park: commandAtRoute(commandRouteAnswers(apicode.EditQueueFull)),
			own: failed, replaced: replaced, stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
		{
			name: "the route answers 500 and nothing landed", start: execution(plain, edit), park: commandAtRoute(commandRouteFails),
			own: failed, replaced: replaced, stopped: stopped, ended: ended, uncommitted: stillApproved,
		},
	}
	for i := range endings {
		endings[i].stage = commandExecution
	}
	return endings
}

func newLapsingCommandRun(t *testing.T) *commandEndingRun {
	t.Helper()
	pauses := &commandPauses{}
	w, issuer := newRenewableCommandWitness(t, testServerOptions{store: storetest.Open(t), tracer: pauses})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "The ferry timetable")
	r := &commandEndingRun{commandDocumentFixture: commandDocumentFixture{commandWitness: w, issue: issue}, project: commandWitnessProject, pauses: pauses}
	r.keepPrivate(t, commandWitnessProject)
	r.call = r.prepare(t, commandExecution, e4Rename(t, issue, "The approved timetable"))
	issuer.FailToken(http.StatusServiceUnavailable, "")
	return r
}

func commandPreviewEndings(stage commandStage) []commandEnding {
	const unavailable = "not available to this person"
	var (
		review  = stage == commandReview
		waiting = commandOutcome{state: agentwire.StateWaiting}

		kept     = waiting
		replaced = waiting
		stopped  = commandOutcome{code: agentwire.CodeStaleLease}
		ended    = commandOutcome{code: agentwire.CodeCallRefused, says: unavailable}
		failed   = commandOutcome{code: agentwire.CodeCallFailed}
		twice    = commandOutcome{code: agentwire.CodeCallRefused, says: "the document changed while preparing the plan"}
		refused  = func(says string) commandOutcome {
			return commandOutcome{code: agentwire.CodeCallRefused, says: says}
		}
		refusedAlike = commandNever("no plan is saved: an identical call is refused as well")

		commits    = commandPlanSaved
		noNextPlan = ""
	)
	if review {
		kept = commandOutcome{state: "approved"}
		replaced = commandOutcome{code: apicode.GoingPlanChanged.Name(), says: "read the current plan before reviewing it"}
		stopped, refusedAlike = replaced, replaced
		ended = commandOutcome{code: apicode.GoingPlanReviewInput.Name(), says: unavailable}
		failed = commandOutcome{code: apicode.InternalError.Name()}
		twice = commandOutcome{code: apicode.GoingPlanChanged.Name(), says: "the document changed while reviewing the plan"}
		refused = func(says string) commandOutcome {
			return commandOutcome{code: apicode.GoingPlanReviewInput.Name(), says: says}
		}
		commits, noNextPlan = commandPlanReviewed, "the review ends the agent's lease, and only its holder saves a plan"
	}
	const (
		crafted  = commandDocumentBefore + commandDocumentCrafted
		nothing  = "nothing is committed"
		likeKept = "it commits as a plan that is kept, or that waits again, does"
	)
	start := func(markdown string, changes func(*testing.T, *commandEndingRun) []agentwire.PlanChange, then ...func(*testing.T, *commandEndingRun)) func(*testing.T) *commandEndingRun {
		return func(t *testing.T) *commandEndingRun {
			t.Helper()
			r := newCommandEndingRun(t, markdown)
			r.call = r.prepare(t, stage, changes(t, r)...)
			for _, next := range then {
				next(t, r)
			}
			return r
		}
	}
	suggest := func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
		return []agentwire.PlanChange{r.suggestChange(t)}
	}
	note := func(t *testing.T, r *commandEndingRun) { r.addNote(t) }
	endings := []commandEnding{
		{name: "the first locked pass is enough", never: "it needs no preview, so it waits for no place, and it commits as 'the plan is kept' does"},
		{name: "the database fails", never: "no locked pass can read what changed, so the call answers that it failed"},
		{
			name: "the plan is kept", start: start(crafted, suggest), park: commandAtPlace,
			own: kept, replaced: replaced, stopped: stopped, ended: ended, commits: commits, noNextPlan: noNextPlan,
		},
		{
			name: "the first document refuses", start: start(commandNotices+commandDocumentCrafted, func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
				return []agentwire.PlanChange{r.askAfterSecondNotice(t, waitingCommandEdit())}
			}, func(t *testing.T, r *commandEndingRun) { r.nameAddress(t) }),
			park: commandAtPlace, own: refused(commandPrivateAddress), replaced: refusedAlike, stopped: stopped, ended: ended, uncommitted: nothing,
		},
		{
			name: "a later document refuses", start: start(crafted, func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
				r.addPrivateDocument(t)
				r.project = commandPrivateProject
				return []agentwire.PlanChange{r.suggestChange(t), r.private.askAfterSecondNotice(t)}
			}),
			park: commandAtPlace, during: func(t *testing.T, r *commandEndingRun) { r.private.nameAddress(t) },
			own: refused(commandPrivateAddress), replaced: replaced, stopped: stopped, ended: ended, uncommitted: nothing,
		},
		{
			name: "a later row that is no document refuses", start: start(crafted, func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
				r.private.issue = r.newChild(t, "The harbour's closed issue", r.issue)
				return []agentwire.PlanChange{r.suggestChange(t), {Tool: "dispatch_claim", Arguments: commandJSON(t, map[string]string{"issue": r.private.issue})}}
			}, func(t *testing.T, r *commandEndingRun) {
				r.patchIssue(t, r.private.issue, map[string]string{"status": "done"})
			}),
			park: commandAtPlace, own: refused("a closed issue cannot be claimed"), replaced: refusedAlike, stopped: stopped, ended: ended, uncommitted: nothing,
		},
		{
			name: "the preparation fails", start: start(crafted, suggest, func(_ *testing.T, r *commandEndingRun) {
				r.previews.next(func(preview func() error) error {
					return errors.Join(preview(), errors.New("the document cannot be read"))
				})
			}),
			park: commandAtPlace, own: failed, replaced: replaced, stopped: stopped, ended: ended, uncommitted: nothing,
		},
		{
			name: "the document changes once", start: start(commandDocumentBefore, suggest), park: commandAtSecondPreview(false),
			own: waiting, replaced: replaced, stopped: stopped, ended: ended, uncommitted: likeKept,
		},
		{
			name: "the document changes twice", start: start(commandDocumentBefore, suggest), park: commandAtSecondPreview(true),
			own: twice, replaced: replaced, stopped: stopped, ended: ended, uncommitted: nothing,
		},
		{
			name: "a refusal is out of date", start: start(commandDocumentBefore, func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
				return []agentwire.PlanChange{r.moveNotice(t)}
			}, func(t *testing.T, r *commandEndingRun) {
				r.editAsBob(t, map[string]string{"op": "replace", "find": "Keep the tide notice here.", "with": "The tide notice moved."})
			}),
			park: commandAfterPreview, during: func(t *testing.T, r *commandEndingRun) {
				r.editAsBob(t, map[string]string{"op": "replace", "find": "The tide notice moved.", "with": "Keep the tide notice here."})
			},
			own: waiting, replaced: refusedAlike, stopped: stopped, ended: ended, uncommitted: likeKept,
		},
	}
	const later = "a row that the preparation refused is allowed under the lock"
	if review {
		endings = append(endings,
			commandEnding{
				name: "the changed plan waits again", start: start(crafted, suggest, note), park: commandAtPlace,
				own: waiting, replaced: replaced, stopped: stopped, ended: ended, commits: commits, noNextPlan: noNextPlan,
			},
			commandEnding{name: later, never: "a review first checks each row's target under the lock, so it refuses before it prepares"},
		)
	} else {
		endings = append(endings, commandEnding{
			name: later, start: start(crafted, func(t *testing.T, r *commandEndingRun) []agentwire.PlanChange {
				r.addPrivateDocument(t)
				r.endAccess(t, commandPrivateProject)
				return []agentwire.PlanChange{r.suggestChange(t), e4Rename(t, r.private.issue, "The private title"), r.moveNotice(t)}
			}),
			park: commandAtPlace, during: func(t *testing.T, r *commandEndingRun) { r.giveAccess(t, commandPrivateProject) },
			own: kept, replaced: refusedAlike, stopped: stopped, ended: ended, uncommitted: likeKept,
		})
	}
	for i := range endings {
		endings[i].stage = stage
	}
	return endings
}
