package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	rootLiveReports = 30 * time.Second
	rootNextWaits   = 4 * time.Minute
	rootGoesOnWaits = 150 * time.Second
	rootPausedWatch = 40 * time.Second
)

// rootTake holds what a row of a root that waits over a child at work needs beside the child's own take.
type rootTake struct {
	key       string
	paused    bool
	plannerOK bool
	runs      []lineRun
	open      lineRun
	next      claim.Role
	reported  []string
	refused   []string
	generated string
}

func rootStands(stands string) bool { return strings.HasPrefix(stands, "root") }

// rootPrepare reads the root and its runs from the old half, and lets only the child's open step report: the
// old agent from its live turn, 30 seconds after the boot, as the old release's tool sends it, or an agent that
// the new release starts for that step, through the route that its text names.
func (k *lineTake) rootPrepare() {
	text, err := os.ReadFile(filepath.Join(os.Getenv("UPGRADE_OUT"), k.row.store+".json"))
	if err != nil {
		k.t.Fatal(err)
	}
	var left struct {
		Root     string
		RootRuns []lineRun
	}
	if err := json.Unmarshal(text, &left); err != nil {
		k.t.Fatal(err)
	}
	rt := &rootTake{key: left.Root, runs: left.RootRuns, paused: strings.HasSuffix(k.stands, "paused"), plannerOK: strings.HasPrefix(k.stands, "rootplanned")}
	for _, run := range rt.runs {
		k.note("ROOT old run of the root %s: %s %s %s of task %s, %s %s, session %s", rt.key, run.ID, run.Kind, run.Role, run.Task, run.Run, run.Result, run.Session)
	}
	for _, run := range k.runs {
		if run.Run == "open" {
			rt.open = run
		}
	}
	rt.next = claim.RoleTester
	if rt.open.Role == "planner" {
		rt.next = claim.RoleImplementer
	}
	k.note("ROOT the child's open run %s of the %s; its next step is the %s; the root's planner passed %t; paused %t", rt.open.ID, rt.open.Role, rt.next, rt.plannerOK, rt.paused)
	k.root = rt
	k.mute = false
	k.liveEnds = k.childReportsLive
	k.liveLasts = rootLiveReports
	k.every = k.rootSpeaks
}

// oldToolReport is what the old release's legion tool sends for a planner's or an implementer's completion: the
// summary, no verdict, the handoff report with its head, and that head as the commit.
func (k *lineTake) oldToolReport(granted string) api.HandoffCompleteRequest {
	return api.HandoffCompleteRequest{GrantID: granted, Summary: "The work of the child is done.", Commit: k.head(),
		Report: `{"head": "` + k.head() + `", "note": "The child's work, reported from the turn that began before the move."}`}
}

func (k *lineTake) childReportsLive(c *stepClaimant) bool {
	rt := k.root
	granted, status, refused := k.grant(c)
	if granted == "" {
		rt.refused = append(rt.refused, fmt.Sprintf("+%s grant %d %s", tenths(k.since()), status, refused))
		k.note("ROOT LIVE REPORT of %s in %s at +%s: the grant is refused: %d %s", c.token, c.session, tenths(k.since()), status, refused)
		return len(rt.refused) >= liveTries
	}
	req := k.oldToolReport(granted)
	code, body := k.r.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
	k.note("ROOT LIVE REPORT of %s in %s at +%s by the old route, summary %q verdict %q commit %q report %s: %d %.400s", c.token, c.session, tenths(k.since()),
		req.Summary, req.Verdict, req.Commit, req.Report, code, body)
	if code != http.StatusOK {
		rt.refused = append(rt.refused, fmt.Sprintf("+%s %d %.300s", tenths(k.since()), code, body))
		return len(rt.refused) >= liveTries
	}
	rt.reported = append(rt.reported, fmt.Sprintf("old route +%s %d", tenths(k.since()), code))
	return true
}

func (k *lineTake) rootSpeaks(c *stepClaimant, p takePrompt) {
	rt := k.root
	if p.attempt != "" && k.keys[p.attempt] == "" {
		k.view()
	}
	ours := string(c.token) == k.facts.Token && (p.attempt == "" || p.attempt == rt.open.ID)
	if !ours || len(rt.reported) > 0 || k.mute {
		k.note("ROOT SILENT the turn of %s in %s ends with no report; attempt %q, task %q, role %q", c.token, c.session, p.attempt, k.keys[p.attempt], k.roles[p.attempt])
		return
	}
	if p.attempt == "" {
		k.childReportsLive(c)
		return
	}
	receipt, err := k.client.SubmitRunReport(context.Background(), k.r.key, p.attempt, report.Submission{Launch: p.launch, BindingID: p.binding, Session: c.session,
		Facts: report.Facts{Summary: "The work of the child is done.", Verdict: "pass", Commit: k.head(), Body: `{"head": "` + k.head() + `"}`}})
	k.note("ROOT REPORT of %s in %s on %s by Dispatch's route: receipt %q %q, %v", c.token, c.session, p.attempt, receipt.ID, receipt.Status, err)
	if err != nil {
		rt.refused = append(rt.refused, fmt.Sprintf("+%s %v", tenths(k.since()), err))
		return
	}
	rt.reported = append(rt.reported, fmt.Sprintf("Dispatch route +%s %s", tenths(k.since()), receipt.Status))
}

func (k *lineTake) rootRows(query string, args ...any) []string {
	rows, err := k.r.st.Pool().Query(context.Background(), query, args...)
	if err != nil {
		return []string{"unread: " + err.Error()}
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return []string{"unread: " + err.Error()}
	}
	return lines
}

func (k *lineTake) rootShow(when string) {
	rt := k.root
	for _, line := range k.rootRows(`select key || ' phase ' || phase || ' status ' || status || ' generation ' || generation || ' parent ' || coalesce(parent, '-')
		from issues where key = $1 or parent = $1 order by key`, rt.key) {
		k.note("ROOT %s: daemon issue %s", when, line)
	}
	for _, line := range k.rootRows(`select token || ' ' || state || ' generation ' || generation || ' session ' || coalesce(nullif(session, ''), '-') || ' process ' || (locator is not null)
		from claims where $1 <> '' order by token`, rt.key) {
		k.note("ROOT %s: claim %s", when, line)
	}
	for _, key := range []string{rt.key, k.r.key} {
		view, err := k.client.WorkflowSnapshot(context.Background(), key)
		if err != nil {
			k.note("ROOT %s: Dispatch's workflow of %s is unread: %v", when, key, err)
			continue
		}
		k.note("ROOT %s: Dispatch's workflow of %s: open %t, status %q, %d attempts", when, key, view.Open, view.Status, len(view.Attempts))
		for _, attempt := range view.Attempts {
			k.note("ROOT %s: %s: %s", when, key, attemptText(attempt))
		}
	}
}

// rootStarts lists each start and each text from the place given that reached an agent of the root in one of the
// roles: an old claim of the role, or any claim of the root's issue launched as that role (the new release names
// its task claims legion-<project>-<issue>-task-<hash>), or a text on one of the root's attempts.
func (k *lineTake) rootStarts(roles []claim.Role, launchFrom, promptFrom int) []string {
	return k.startsOfIssue(k.root.key, roles, launchFrom, promptFrom)
}

func (k *lineTake) startsOfIssue(key string, roles []claim.Role, launchFrom, promptFrom int) []string {
	prefix := strings.TrimSuffix(string(k.r.tokenOf(key, claim.RolePlanner)), string(claim.RolePlanner))
	ofRole := func(token string, launched claim.Role) (claim.Role, bool) {
		for _, role := range roles {
			if token == string(k.r.tokenOf(key, role)) || strings.HasPrefix(token, prefix) && launched == role {
				return role, true
			}
		}
		return "", false
	}
	roleOf := map[string]claim.Role{}
	var said []string
	for i, l := range k.launches {
		role, found := ofRole(string(l.spec.Claim), l.spec.Role)
		if found {
			roleOf[string(l.spec.Claim)] = role
		}
		if found && i >= launchFrom {
			said = append(said, fmt.Sprintf("start of %s's %s: %s", key, role, l))
		}
	}
	attempts := map[string]bool{}
	if view, err := k.client.WorkflowSnapshot(context.Background(), key); err == nil {
		for _, a := range view.Attempts {
			attempts[a.ID] = slices.Contains(roles, claim.Role(a.Definition.Role))
		}
	}
	for _, p := range k.prompts[min(promptFrom, len(k.prompts)):] {
		role, found := roleOf[p.token]
		if !found {
			role, found = ofRole(p.token, "")
		}
		if found || attempts[p.attempt] {
			said = append(said, fmt.Sprintf("text to %s's %s %s in %s at +%s, attempt %q: %.120q", key, role, p.token, p.session, tenths(p.at), p.attempt, p.text))
		}
	}
	return said
}

// stoppedRuns names the root's old runs that Dispatch's step records give as stopped.
func (rt *rootTake) stoppedRuns() []string {
	var ids []string
	for _, run := range rt.runs {
		if run.Result == "stopped" {
			ids = append(ids, run.ID)
		}
	}
	return ids
}

// rootFacts prints what decides whether a task of the root or the child is held stopped (task_reconcile.go's
// taskIssueStopped: the daemon's stopped_by, a parked status, or no parent and no label in Dispatch's snapshot),
// each task slot's close and release, and every Dispatch row that names a release of the child or the root.
func (k *lineTake) rootFacts(when string) {
	ctx := context.Background()
	for _, key := range []string{k.root.key, k.r.key} {
		if when != "before the boot" {
			if view, err := k.client.WorkflowSnapshot(ctx, key); err != nil {
				k.note("ROOT FACTS %s: the snapshot of %s is unread: %v", when, key, err)
			} else {
				parent := "nil"
				if view.Parent != nil {
					parent = fmt.Sprintf("%+v", *view.Parent)
				}
				k.note("ROOT FACTS %s: snapshot of %s: parent %s, labeled %t, status %q, open %t, %d task slots", when, key, parent, view.Labeled, view.Status, view.Open, len(view.Tasks))
				for _, slot := range view.Tasks {
					closed := "-"
					if slot.ClosedAt != nil {
						closed = slot.ClosedAt.UTC().Format(time.RFC3339Nano)
					}
					k.note("ROOT FACTS %s: slot of %s: key %s attempt %s closed %s release %q cancelled %t release required %t team %q", when, key, slot.Key, slot.Attempt, closed,
						slot.ReleaseID, slot.Cancelled, slot.ReleaseRequired, slot.TeamRun)
				}
			}
			for _, line := range k.rootRows(`select jsonb_build_object('key', key, 'parent', to_jsonb(i)->'parent', 'phase', to_jsonb(i)->'phase', 'status', to_jsonb(i)->'status',
				'stopped_by', to_jsonb(i)->'stopped_by', 'released_for_wait_at', to_jsonb(i)->'released_for_wait_at', 'tree', to_jsonb(i)->'tree',
				'generation', to_jsonb(i)->'generation')::text from issues i where key = $1`, key) {
				k.note("ROOT FACTS %s: the daemon's issue row %s", when, line)
			}
		}
		for _, line := range k.dispatchRows(`select e.seq || ' ' || e.type || ' at ' || e.created_at || ' by ' || coalesce(e.actor->>'id', e.actor::text, '-') || ': ' || left(e.payload::text, 400)
			from events e where e.issue_key = $1 order by e.seq desc limit 6`, key) {
			k.note("ROOT FACTS %s: Dispatch event of %s: %s", when, key, line)
		}
		for _, table := range k.dispatchRows(`select distinct table_name::text from information_schema.columns where table_schema = 'public' and column_name in ('release_id', 'released_by', 'release')`) {
			for _, line := range k.dispatchRows(`select left(to_jsonb(t)::text, 900) from "`+table+`" t where to_jsonb(t)::text like '%' || $1 || '"%' limit 6`, key) {
				k.note("ROOT FACTS %s: Dispatch row of %s in %s: %s", when, key, table, line)
			}
		}
	}
}

func (k *lineTake) dispatchRows(query string, args ...any) []string {
	rows, err := k.conn.Query(context.Background(), query, args...)
	if err != nil {
		return []string{"unread: " + err.Error()}
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return []string{"unread: " + err.Error()}
	}
	return lines
}

func generationOf(claimText string) string {
	if fields := strings.Fields(claimText); len(fields) > 2 && fields[1] == "generation" {
		return fields[2]
	}
	return ""
}

func (k *lineTake) childClaim() string {
	lines := k.rootRows(`select state || ' generation ' || generation || ' session ' || coalesce(nullif(session, ''), '-') || ' process ' || (locator is not null) from claims where token = $1`, k.facts.Token)
	return strings.Join(lines, "; ")
}

func (k *lineTake) rootWaits() {
	rt := k.root
	ctx := context.Background()
	steps := []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	var imported bool
	if err := k.conn.QueryRow(ctx, `select exists (select 1 from workflow_task_imports where issue_key = $1)`, rt.key).Scan(&imported); err != nil {
		k.t.Fatal(err)
	}
	k.note("ROOT Dispatch took the old work of the root %s: %t", rt.key, imported)
	if rt.plannerOK {
		view, err := k.client.WorkflowSnapshot(ctx, rt.key)
		var said []string
		carried := err == nil
		for _, run := range rt.runs {
			if run.Kind != "step" || run.Role != "planner" || run.Run != "ended" || slices.Contains(k.root.stoppedRuns(), run.ID) {
				continue
			}
			at := slices.IndexFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == run.ID })
			if at < 0 {
				carried = false
				said = append(said, "no attempt "+run.ID)
				continue
			}
			a := view.Attempts[at]
			carried = carried && a.Report != nil && a.Decision != "fail" && a.Decision != "waiting"
			said = append(said, fmt.Sprintf("%s decision %q pass stands %t current %t", attemptText(a), a.Decision, a.PassStands, a.Current))
		}
		k.check("root-finished-planner-carried", carried, "%q, %v", said, err)
	}
	k.rootFacts("just after the import")
	before := k.childClaim()
	k.note("ROOT the child's claim %s at the boot: %s", k.facts.Token, before)
	k.rootShow("just after the import")
	if rt.paused {
		k.watch(rootPausedWatch, never)
		k.rootShow("40 seconds after the boot, still paused")
		k.check("nothing-starts-while-paused", len(k.launches) == 0 && len(k.prompts) == 0, "launches %s, %d texts", k.launchesFrom(0), len(k.prompts))
		code, body := k.r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
		k.note("ROOT RESUME asked at +%s: %d %.400s", tenths(k.since()), code, body)
		k.check("the-resume-is-taken", code == http.StatusOK || code == http.StatusAccepted, "%d %.300s", code, body)
	}
	nextToken := string(k.r.tokenOf(k.r.key, rt.next))
	nextStarted := func() bool {
		return slices.ContainsFunc(k.prompts, func(p takePrompt) bool { return p.token == nextToken })
	}
	started := k.watch(rootNextWaits, func() bool { return len(rt.reported) > 0 && nextStarted() })
	k.note("ROOT the child's %s started after its report %t at +%s; launches %s", rt.next, started, tenths(k.since()), k.launchesFrom(0))
	k.rootShow("after the child's report and its next step")
	k.rootFacts("after the child's report and its next step")
	attempt, found := k.attemptOf(rt.open.ID)
	k.check("child-report-taken-once", len(rt.reported) == 1 && len(rt.refused) == 0 && found && attempt.Report != nil,
		"taken %q, refused first %q; Dispatch's attempt %s found %t, reported %t", rt.reported, rt.refused, rt.open.ID, found, found && attempt.Report != nil)
	k.check("child-next-step-starts", started, "a text to the child's %s %s within %s: %t", rt.next, nextToken, rootNextWaits, started)

	var own []string
	for _, l := range k.launches {
		if string(l.spec.Claim) == k.facts.Token {
			own = append(own, l.String())
		}
	}
	after := k.childClaim()
	if rt.paused {
		resumed := len(own) == 1 && strings.Contains(own[0], k.facts.Session)
		k.check("child-resumes-its-own-session", resumed, "starts of the child's %s %s: %q (old session %s); claim at the boot %s, now %s",
			k.facts.Role, k.facts.Token, own, k.facts.Session, before, after)
	} else {
		live := takeLive{}
		if k.takeRun.live != nil {
			live = *k.takeRun.live
		}
		kept := live.served && live.cut == "" && len(own) == 0 && generationOf(before) != "" && generationOf(before) == generationOf(after) && strings.Contains(after, k.facts.Session)
		k.check("child-keeps-process-session-generation", kept, "%s in %s was in its turn from +%s to +%s, held %t, cut by %q; starts of its claim %q; claim at the boot %s, now %s",
			live.token, live.session, tenths(live.began), tenths(live.ended), live.served, live.cut, own, before, after)
	}
	sessions := map[string][]string{}
	if !rt.paused {
		sessions[rt.open.ID] = []string{k.facts.Session}
	}
	for _, p := range k.prompts {
		if p.attempt != "" && !slices.Contains(sessions[p.attempt], p.session) {
			sessions[p.attempt] = append(sessions[p.attempt], p.session)
		}
	}
	var two []string
	for id, held := range sessions {
		if len(held) > 1 {
			two = append(two, fmt.Sprintf("attempt %s (%s %s) in %q", id, k.keys[id], k.roles[id], held))
		}
	}
	k.check("one-agent-per-step", len(two) == 0 && (rt.paused || len(own) == 0) && len(own) <= 1, "attempts with two sessions %q; starts of the child's claim %q", two, own)
	waited := k.rootStarts(steps, 0, 0)
	k.check("root-waits-for-its-child", len(waited) == 0, "%q", waited)

	k.mute = true
	status, body := k.r.dispatchRequest(http.MethodPatch, "/api/v1/issues/"+k.r.key, map[string]any{"status": "done"}, "X-Dispatch-User", "step-records")
	k.note("ROOT DONE a person moves the child %s to done at +%s: %d %.400s", k.r.key, tenths(k.since()), status, body)
	k.relay()
	launched, prompted := len(k.launches), len(k.prompts)
	held := claim.RolePlanner
	if rt.plannerOK {
		held = claim.RoleImplementer
	}
	wentOn := k.watch(rootGoesOnWaits, func() bool {
		if time.Since(k.lastRelay) > time.Second {
			k.relay()
		}
		return len(k.rootStarts([]claim.Role{held}, launched, prompted)) > 0
	})
	k.rootShow("after the child was moved to done")
	k.note("ROOT after the child's move to done: %q", k.rootStarts(append(steps, claim.RoleArchitect), launched, prompted))
	if status != http.StatusOK {
		k.cannotSay("root-goes-on-when-the-child-is-done", "Dispatch refused the move of the child to done: %d %.300s", status, body)
	} else {
		k.check("root-goes-on-when-the-child-is-done", wentOn, "a start or a text for the root's %s within %s of the child's move to done: %t; %q", held, rootGoesOnWaits, wentOn,
			k.rootStarts([]claim.Role{held}, launched, prompted))
	}
	if rt.plannerOK {
		again := k.rootStarts([]claim.Role{claim.RolePlanner}, 0, 0)
		k.check("root-planner-stays-finished", len(again) == 0, "%q", again)
	}
}
