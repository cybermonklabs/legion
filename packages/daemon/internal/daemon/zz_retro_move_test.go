package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	retroSkill  = "skill://legion-retro"
	movedRating = 2
	movedReason = "The retro that was open at the move rated this plan."
	otherReason = "Another reason for the same retro."
	ownNameText = "Probe the change under the name retro."
	ownNameFile = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n# The plan's own retro\n\n" + ownNameText + "\n"
	sealTakes   = 70 * time.Second
	heldStarts  = 90 * time.Second
	liveReports = 30 * time.Second
	liveTries   = 45
	commandPod  = "pod-of-this-row"
)

func (k *lineTake) movesRetros(restart string) {
	k.moved = map[string]bool{}
	for _, run := range k.runs {
		if run.Kind == "retro" && run.Run == "open" {
			k.moved[run.ID] = true
		}
	}
	k.command, k.heldStart = restart == "command", restart == "heldstart"
	if k.stands == "retrolive" {
		k.liveEnds = k.reportsLive
		k.liveLasts = liveReports
		if k.liveAtOnce = restart == "early"; k.liveAtOnce {
			k.liveLasts = time.Nanosecond
		}
	}
	if strings.HasPrefix(restart, "seal:") {
		k.mute, k.liveLasts = true, time.Hour
	}
	if strings.HasPrefix(k.stands, "ownname") {
		k.files = map[claim.Role]string{"retro": ownNameFile}
	}
}

func roleTextOf(spec runtime.SpawnSpec) string {
	text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths, RepositoryRole: spec.Prompt.RepositoryRole})
	if err != nil {
		return "unread: " + err.Error()
	}
	return text
}

// resultsFromRecords completes the old runs with the results that the old release wrote only to Dispatch.
func (k *lineTake) resultsFromRecords() {
	k.oldRetroRating()
	for i, run := range k.runs {
		if record, found := retroRowsOld.records[run.ID]; found && run.Result == "" {
			k.runs[i].Result = record.Result
		}
		k.note("MOVED the old %s run %s of the %s was %s, result %q", run.Kind, run.ID, run.Role, run.Run, k.runs[i].Result)
	}
}

func (k *lineTake) sealedPayload() {
	for _, query := range []string{
		`select 'the import of this row: ' || left(to_jsonb(i)::text, 6000) from task_workflow_imports i where $1 <> ''`,
		`select 'the claim ' || token || ' ' || state || ' generation ' || generation || ' session ' || coalesce(nullif(session, ''), '-') from claims where issue = $1 order by token`,
		`select 'the text ' || delivery_id || ' of ' || claim_token || ' delivered ' || (delivered_at is not null) || ' confirmed ' || (confirmed_at is not null) from pending_task_deliveries where $1 <> ''`,
	} {
		rows, err := k.r.st.Pool().Query(context.Background(), query, k.r.key)
		if err != nil {
			k.note("SEAL unread: %v", err)
			continue
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			k.note("SEAL unread: %v", err)
		}
		for _, line := range lines {
			k.note("SEAL %s", line)
		}
	}
}

func (k *lineTake) attemptOf(id string) (dispatch.WorkflowAttempt, bool) {
	for _, attempt := range k.view().Attempts {
		if attempt.ID == id {
			return attempt, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func (k *lineTake) isRetro(l *takeLaunch) bool {
	return l.spec.Env[runtime.GeneratedRetroVariable] == "1" || string(l.spec.Role) == "retro"
}

// restartsBeforeTheStart lets the runtime hold the start of the old retro, restarts the daemon, and only then
// lets a start through.
func (k *lineTake) restartsBeforeTheStart(release func()) {
	asked := k.watch(heldStarts, func() bool { return slices.ContainsFunc(k.launches, k.isRetro) })
	if !asked {
		k.cannotSay("restart-before-the-start", "the daemon asked for no start of the retro within %s of the import: %s", heldStarts, k.launchesFrom(0))
	}
	for id := range k.moved {
		k.note("MOVED before the restart: %q", textRows(k.t, k.r.st.Pool(), `select 'launch ' || launch || ' session ' || coalesce(nullif(session, ''), '-') || ' claim ' || claim_token || ' ended ' || (ended_at is not null) from task_agent_launches where attempt::text = $1 order by launch`, id))
	}
	k.check("no-text-before-the-restart", !slices.ContainsFunc(k.prompts, func(p takePrompt) bool { return k.moved[p.attempt] }), "%d prompts before the restart", len(k.prompts))
	k.restart("between the import and the start of the old retro")
	for _, l := range k.launches {
		if l.outcome == "" && l.method == "Spawn" {
			l.outcome = "held until the restart, and never started"
			k.note("MOVED %s", l)
		}
	}
	k.startsHeld = false
	release()
}

// reportsMoved reports the old retro as its agent on the new release does, then sends the same report again and
// one with another reason.
func (k *retroRun) reportsMoved(c *stepClaimant, p takePrompt) {
	send := func(reason string) (string, error) {
		score := movedRating
		receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, p.attempt, report.Submission{Launch: p.launch, BindingID: p.binding, Session: c.session,
			Facts: report.Facts{Summary: "Looked back at the merged work.", Rating: &score, RatingReason: &reason}})
		return fmt.Sprintf("receipt %s %s", receipt.ID, receipt.Status), err
	}
	said, err := send(movedReason)
	k.note("MOVED REPORT of %s in %s on %s: %s, %v", c.token, c.session, k.keys[p.attempt], said, err)
	if err != nil {
		return
	}
	k.rated = append(k.rated, said)
	again, err := send(movedReason)
	other, otherErr := send(otherReason)
	k.replays = append(k.replays, fmt.Sprintf("again: %s, %v, the same receipt %t; with another reason: %s, %v", again, err, err == nil && strings.Fields(again)[1] == strings.Fields(said)[1], other, otherErr))
	k.note("MOVED REPLAY %s", k.replays[len(k.replays)-1])
}

// reportsLive reports the old retro by the daemon's own route, as the old release's agent does from the turn that
// it began before the move, with the HEAD of its workspace. It answers whether the agent has done with it: after a
// refusal the agent asks again in a second.
func (k *retroRun) reportsLive(c *stepClaimant) bool {
	send := func(reason string) (int, string) {
		granted, status, refused := k.grant(c)
		if granted == "" {
			return status, refused
		}
		score := movedRating
		code, body := k.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{GrantID: granted, Summary: "retro written", Commit: k.head(), PlanRating: &score, PlanReason: &reason}, false)
		return code, fmt.Sprintf("%.400s", body)
	}
	code, said := send(movedReason)
	k.note("MOVED LIVE REPORT of %s in %s at +%s: %d %s", c.token, c.session, tenths(k.since()), code, said)
	if code != http.StatusOK {
		k.liveRefused = append(k.liveRefused, fmt.Sprintf("+%s %d %s", tenths(k.since()), code, said))
		return len(k.liveRefused) >= liveTries
	}
	k.rated = append(k.rated, fmt.Sprintf("%d %s", code, said))
	again, text := send(movedReason)
	other, otherText := send(otherReason)
	k.replays = append(k.replays, fmt.Sprintf("again: %d %s; with another reason: %d %s", again, text, other, otherText))
	k.note("MOVED REPLAY %s", k.replays[len(k.replays)-1])
	return true
}

type movedStart struct {
	p takePrompt
	l *takeLaunch
}

func (s movedStart) String() string {
	if s.l == nil {
		return fmt.Sprintf("the text of attempt %s to the kept process of %s in %s at +%s", s.p.attempt, s.p.token, s.p.session, tenths(s.p.at))
	}
	return fmt.Sprintf("%s for attempt %s: program %q, %s=%q, its role text names the retrospective's skill %t, the plan's own text %t, worktree %+v", s.l, s.p.attempt, s.l.spec.AgentProgram,
		runtime.GeneratedRetroVariable, s.l.spec.Env[runtime.GeneratedRetroVariable], strings.Contains(s.l.roleText, retroSkill), strings.Contains(s.l.roleText, ownNameText), s.l.spec.TaskWorktree)
}

func (k *lineTake) startsOf(ours func(p takePrompt) bool) (starts []movedStart) {
	for _, p := range k.prompts {
		if !ours(p) {
			continue
		}
		s := movedStart{p: p}
		for _, l := range k.launches {
			if l.spec.BootToken == p.boot {
				s.l = l
			}
		}
		starts = append(starts, s)
	}
	return starts
}

// isRetrospective says whether the agent of a start got what makes it Legion's own retrospective.
func (s movedStart) isRetrospective() bool {
	return s.l != nil && s.l.outcome == "served" && s.l.spec.Env[runtime.GeneratedRetroVariable] == "1" && strings.Contains(s.l.roleText, retroSkill) && !strings.Contains(s.l.roleText, ownNameText)
}

func (k *lineTake) judgeMoved() {
	var undefined []takeEntry
	for _, e := range k.entries() {
		if strings.Contains(e.msg+" "+e.err, `task role "retro" is undefined for `) {
			undefined = append(undefined, e)
		}
	}
	k.check("no-undefined-retro", len(undefined) == 0, "%s", entriesText(undefined))

	if native := k.startsOf(k.ownRetro); len(native) > 0 {
		k.check("dispatchs-own-retro-really-starts", len(native) == 1 && native[0].isRetrospective(), "%d starts: %q; reported %q", len(native), native, k.reported)
		if k.command {
			k.check("dispatchs-own-retro-runs-by-command", native[0].p.class == "command" && len(k.reported) == 1, "%s; reported %q", native[0], k.reported)
		}
	}
	k.judgeOwnName()

	var old lineRun
	for _, run := range k.runs {
		if run.Kind == "retro" {
			old = run
		}
	}
	if old.ID == "" {
		return
	}
	starts := k.startsOf(func(p takePrompt) bool { return p.attempt == old.ID })
	if !k.moved[old.ID] {
		k.check("the-finished-retro-does-not-start", len(starts) == 0, "%d starts: %q", len(starts), starts)
		k.judgePlans(old.ID, retroRowsOld.rating, retroRowsOld.reason)
		return
	}
	attempt, _ := k.attemptOf(old.ID)
	rating, reason := (*int)(nil), (*string)(nil)
	if attempt.Report != nil {
		rating, reason = attempt.Report.Facts.Rating, attempt.Report.Facts.RatingReason
	}
	switch k.stands {
	case "retrostopped", "retronosource":
		k.check("the-old-retro-does-not-start", len(starts) == 0 && len(k.rated) == 0, "%d starts: %q, reports %q", len(starts), starts, k.rated)
		return
	case "retrolive":
		k.judgeLive(starts)
	default:
		ok := len(starts) == 1 && starts[0].isRetrospective()
		k.check("the-old-retro-really-starts", ok, "%d starts: %q; every launch %s", len(starts), starts, k.launchesFrom(0))
		if k.command && ok {
			k.check("the-old-retro-runs-by-command", starts[0].l.spec.AgentProgram != "" && starts[0].p.class == "command", "%s", starts[0])
		}
	}
	k.check("the-old-retro-is-rated-once", len(k.rated) == 1 && rating != nil && *rating == movedRating && retroRowsText(reason) == fmt.Sprintf("%q", movedReason),
		"reports taken %q; Dispatch's attempt %s holds the rating %s, %s", k.rated, old.ID, retroRowsNumber(rating), retroRowsText(reason))
	k.check("a-repeated-report-changes-nothing", len(k.replays) == len(k.rated) && len(k.rated) > 0 && !slices.ContainsFunc(k.replays, func(said string) bool {
		again, other, _ := strings.Cut(said, "; with another reason: ")
		return !strings.Contains(again, "the same receipt true") && !strings.HasPrefix(again, "again: 200 ") || strings.HasPrefix(other, "200 ") || strings.HasSuffix(other, ", <nil>")
	}), "%q", k.replays)
	retros := k.retroAttempts()
	k.check("no-second-retro", len(retros) == 0, "attempts of Dispatch's own retro beside the old one: %q, reported %q", retros, k.reported)
	want, text := movedRating, movedReason
	k.judgePlans(old.ID, &want, &text)
}

// judgeLive wants the old agent to report from the process, the conversation and the generation that it had.
func (k *lineTake) judgeLive(starts []movedStart) {
	var again []string
	for _, l := range k.launches {
		if k.isRetro(l) || string(l.spec.Role) == "implementer" {
			again = append(again, l.String())
		}
	}
	live := takeLive{}
	if k.takeRun.live != nil {
		live = *k.takeRun.live
	}
	k.check("the-live-retro-keeps-its-process", live.served && live.cut == "" && len(starts) == 0 && len(again) == 0,
		"%s in %s was in its turn from +%s to +%s, held in a turn just before its end %t, cut by %q; starts of the retro %q; starts of the implementer or the retro %q",
		live.token, live.session, tenths(live.began), tenths(live.ended), live.served, live.cut, starts, again)
	k.check("the-live-report-is-taken-at-once", len(k.rated) == 1 && len(k.liveRefused) == 0, "taken %q, refused before that %q", k.rated, k.liveRefused)
}

// judgeOwnName wants a role of the plan's own that is only named retro to stay an ordinary role.
func (k *lineTake) judgeOwnName() {
	for _, run := range k.runs {
		if run.Kind != "step" || run.Role != "retro" {
			continue
		}
		attempt, found := k.attemptOf(run.ID)
		starts := k.startsOf(func(p takePrompt) bool { return p.attempt == run.ID })
		said := fmt.Sprintf("the step %s of the plan's own role retro was %s; task %q; an attempt %t, reported %t; %d starts: %q", run.ID, run.Run, attempt.TaskKey, found, attempt.Report != nil, len(starts), starts)
		if run.Run == "ended" {
			k.check("the-plans-own-retro-stays-finished", found && attempt.Report != nil && len(starts) == 0, "%s", said)
			continue
		}
		k.check("the-plans-own-retro-is-an-ordinary-role", len(starts) == 1 && starts[0].l != nil && starts[0].l.spec.Env[runtime.GeneratedRetroVariable] == "" &&
			!strings.Contains(starts[0].l.roleText, retroSkill) && strings.Contains(starts[0].l.roleText, ownNameText), "%s", said)
		k.check("the-plans-own-retro-reports-without-a-rating", attempt.Report != nil && attempt.Report.Facts.Rating == nil, "%s", said)
	}
}

// judgePlans wants the project's plans to hold one rating of the closed issue, at the retro's own step.
func (k *lineTake) judgePlans(step string, rating *int, reason *string) {
	plans, err := k.r.readPlans()
	if err != nil {
		k.cannotSay("one-rating-in-the-project-plans", "the project's plans are unread: %v", err)
		return
	}
	at := slices.IndexFunc(plans.Issues, func(issue finishedIssueRead) bool { return issue.Issue == k.r.key })
	if at < 0 && k.closed() == "" {
		k.note("MOVED the issue is open, so the project's plans do not hold it yet")
		return
	}
	if at < 0 {
		k.cannotSay("one-rating-in-the-project-plans", "the project's plans hold %d closed issues and not %s, which is closed %t", len(plans.Issues), k.r.key, true)
		return
	}
	text, _ := json.Marshal(plans.Issues[at].Ratings)
	ratings := plans.Issues[at].Ratings
	k.check("one-rating-in-the-project-plans", rating != nil && reason != nil && len(ratings) == 1 && ratings[0].StepID == step && ratings[0].Rating == *rating && ratings[0].Reason == *reason,
		"%s; want one of %s, %s at the step %s", text, retroRowsNumber(rating), retroRowsText(reason), step)
}

// provesAbsence answers as the tmux runtime does: a process that it does not find is not there.
type provesAbsence struct{ *fake.Runtime }

func (provesAbsence) TaskProcessMissProvesAbsence() bool { return true }

func (k *takeRun) provesAbsence(r *ownerStepsRig) {
	r.tune = func(o *overrides) { o.runtime = fakeRuntime(provesAbsence{r.rt}, r.built).runtime }
}

func (k *takeRun) runsByCommand(r *ownerStepsRig) {
	r.tune = func(o *overrides) {
		o.runtime = fakeRuntime(agentProgramRuntime{Runtime: r.rt}, r.built).runtime
		o.bootAgentRuns = func(runs *taskwayRuns) { k.agentRuns.Store(runs) }
	}
}

// serveByCommand is the launcher and the agent of a start with an agent program. The agent gets no typed text: it
// reads its task by command, reports it, and ends its turn.
func (k *takeRun) serveByCommand(l *takeLaunch) string {
	ctx, r, spec := context.Background(), k.r, l.spec
	runs := k.agentRuns.Load()
	if runs == nil {
		return "the booted daemon named no agent runs"
	}
	stored, found, err := r.st.ReadClaim(ctx, spec.Claim)
	if err != nil || !found || stored.Locator == nil || stored.Generation != spec.Generation {
		return fmt.Sprintf("the store holds no process of it: found %t, generation %d, %v", found, stored.Generation, err)
	}
	if !l.ordered {
		if err := runs.Ordered(ctx, spec.Claim, commandPod, spec.Generation, ""); err != nil {
			return "its run is not ordered: " + err.Error()
		}
		l.ordered = true
		k.processes[spec.Claim] = stored.Locator.Incarnation
	}
	tell := func(turn string) {
		runs.AgentStateTold(spec.Claim, commandPod, 1, shimwire.LauncherChild{Generation: spec.Generation, PID: 42,
			Agent: &shimwire.LauncherAgent{Session: l.session, Conversation: l.session, Turn: turn}})
	}
	if !l.told {
		tell("")
		l.told = true
	}
	launches, err := r.st.TaskProcessLaunches(ctx, spec.Claim, spec.Generation)
	if err != nil || len(launches) == 0 {
		return fmt.Sprintf("its process has %d task launches, %v", len(launches), err)
	}
	launch := launches[len(launches)-1]
	if launch.Session != l.session {
		return fmt.Sprintf("its launch names the session %q", launch.Session)
	}
	word, err := k.client.TaskLaunchText(ctx, launch.TaskLaunch, l.session, launch.TaskLaunchProof)
	if err != nil || !word.Eligible || word.TaskText == nil {
		return fmt.Sprintf("Dispatch gives its launch no text: eligible %t, %v", word.Eligible, err)
	}
	p := takePrompt{at: k.since(), token: string(spec.Claim), session: l.session, boot: spec.BootToken, class: "command", delivery: launch.BindingID, attempt: launch.Attempt,
		binding: launch.BindingID, text: word.TaskText.Text, launch: launch.Launch}
	k.prompts = append(k.prompts, p)
	k.note("PROMPT %d by command to %s in %s: attempt %q launch %d binding %q: %.400q", len(k.prompts), p.token, p.session, p.attempt, p.launch, p.binding, p.text)
	tell("turn-1")
	if k.every != nil {
		k.every(&stepClaimant{r: r.stepRecordsRig, token: spec.Claim, issue: r.key, tree: spec.Tree, role: claim.Role(spec.Role), session: l.session}, p)
	}
	ended := turnEnd(spec.Generation, l.session, "turn-1", 1)
	ended.End.At = time.Now().UTC()
	if err := runs.TurnEnded(ctx, spec.Claim, commandPod, ended); err != nil {
		k.note("NOTE the end of the turn of %s is not taken: %v", spec.Claim, err)
	}
	tell("")
	return ""
}

// seals leaves this release's own store of the moved issue: its import is sealed, and no agent reported since.
func (k *lineTake) seals(as string) {
	k.watch(sealTakes, never)
	k.show("at the seal")
	k.sealedPayload()
	k.settle()
	left := struct {
		upgradeFacts
		Stands string
		Runs   []lineRun
	}{k.facts, k.stands, k.runs}
	left.Live = nil
	for _, held := range k.facts.Tokens {
		token := claim.Token(held)
		c, stored := k.r.claims[token], k.r.d.claim(token)
		if c == nil || stored.Locator == nil {
			k.note("SEAL %s is left without a process: connected %t, %s", token, c != nil, stored.State)
			continue
		}
		c.mu.Lock()
		left.Live = append(left.Live, liveWorker{Token: string(c.token), Issue: c.issue, Role: string(c.role), Tree: c.tree, Session: c.session, Secret: c.secret, BootToken: c.bootToken,
			Model: c.model, SetModel: c.setModel, Open: slices.Clone(c.open), Counts: c.counts, Read: c.read, OutsideForm: c.outsideForm, Overflowed: c.overflowed})
		c.mu.Unlock()
		k.note("SEAL %s is left in %s at generation %d, %s, in a turn %t", token, c.session, stored.Generation, stored.State, len(c.open) > 0)
	}
	if string(k.facts.Token) != "" && !slices.ContainsFunc(left.Live, func(w liveWorker) bool { return w.Token == k.facts.Token }) && len(left.Live) > 0 {
		left.Token, left.Session, left.Role = left.Live[0].Token, left.Live[0].Session, left.Live[0].Role
	}
	k.r.d.stop()
	left.Tokens = textRows(k.t, k.r.st.Pool(), `select token from claims where $1 <> '' order by token`, k.r.key)
	k.r.dispatch.stop()
	out := filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), "stores")
	if err := os.MkdirAll(out, 0o700); err != nil {
		k.t.Fatal(err)
	}
	identities := []databaseIdentity{dumpMoved(k.t, k.r.cfg.PostgresDSN, filepath.Join(out, as+".daemon.dump")), dumpMoved(k.t, k.r.dispatch.database, filepath.Join(out, as+".dispatch.dump"))}
	for file, value := range map[string]any{as + ".json": left, as + ".identity.json": identities} {
		text, err := json.Marshal(value)
		if err != nil {
			k.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, file), text, 0o600); err != nil {
			k.t.Fatal(err)
		}
	}
	k.note("SEAL the store %s holds %d and %d rows, %d live agents", as, identities[0].Total, identities[1].Total, len(left.Live))
	k.finished = true
}

func dumpMoved(t *testing.T, dsn, file string) databaseIdentity {
	t.Helper()
	ctx := context.Background()
	dsn = withoutPool(t, dsn)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	identity := databaseIdentity{File: filepath.Base(file), Rows: map[string]int64{}}
	if err := conn.QueryRow(ctx, `select current_database(), (select oid from pg_database where datname = current_database()),
		(select system_identifier::text from pg_control_system()), current_setting('server_version')`).
		Scan(&identity.Database, &identity.OID, &identity.Server, &identity.Version); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `select format('%I.%I', schemaname, tablename) from pg_tables where schemaname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var count int64
		if err := conn.QueryRow(ctx, `select count(*) from `+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count > 0 {
			identity.Rows[table] = count
			identity.Total += count
		}
	}
	program := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.Dir(os.Getenv("LINE_POSTGRES")), "pg_dump")
	if text, err := exec.Command(program, "--format=custom", "--no-owner", "--no-privileges", "--file="+file, "--dbname="+dsn).CombinedOutput(); err != nil {
		t.Fatalf("dump %s with %s: %v\n%s", identity.Database, program, err, text)
	}
	identity.SHA256, identity.Bytes = sumOfFile(t, file)
	return identity
}

func sumStores(t *testing.T, out string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(out, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		return
	}
	var sums strings.Builder
	for _, file := range files {
		sum, _ := sumOfFile(t, file)
		fmt.Fprintf(&sums, "%s  %s\n", sum, filepath.Base(file))
	}
	if err := os.WriteFile(filepath.Join(out, "SHA256SUMS"), []byte(sums.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("=== SUMS of %d files\n%s", len(files), sums.String())
}
