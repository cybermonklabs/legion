package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Pods interface {
	ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error)
	ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error)
	MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error)
	VolumeNoticeCounts(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int) (store.VolumeNoticeCounts, error)
	RecordVolumeNotice(ctx context.Context, tx pgx.Tx, issue, podUID, trimmer string, episode int, at time.Time) (int, error)
}

func wakeRow(issue record.Issue, role claim.Role, kind, detail, task string) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Generation: issue.GenerationOf("start", role), Task: task,
		WakeKind: kind, WakeDetail: detail}
}

func (e *Engine) listenerWake(ctx context.Context, tx pgx.Tx, fact intake.ListenerWake) (intake.Result, error) {
	if e.cfg.Pods == nil {
		return intake.Result{}, nil
	}
	name, readNamed := fact.Role, e.cfg.Pods.ClaimByToken
	switch fact.Kind {
	case intake.ListenerWakeAgent, intake.ListenerWakeFollowed:
		name, readNamed = fact.Session, e.cfg.Pods.ClaimBySession
	case intake.ListenerWakeRole:
	default:
		return intake.Result{}, nil
	}
	named, found, err := readNamed(ctx, tx, name)
	if err != nil {
		return intake.Result{}, err
	}
	if !found {
		if fact.Kind == intake.ListenerWakeRole && fact.Kept {
			return intake.Result{}, e.firstMessageWake(ctx, tx, claim.Token(fact.Role))
		}
		return intake.Result{Unspent: fact.Kind == intake.ListenerWakeFollowed}, nil
	}
	if err := e.markMessage(ctx, tx, named.Token, fact.At); err != nil {
		return intake.Result{}, err
	}
	if woke, err := e.sessionWake(ctx, tx, named, fact); err != nil || woke {
		return intake.Result{}, err
	}
	if fact.Kind == intake.ListenerWakeRole {
		return intake.Result{}, e.retroWake(ctx, tx, named)
	}
	return intake.Result{}, nil
}

func (e *Engine) sessionWake(ctx context.Context, tx pgx.Tx, held supervise.Claim, fact intake.ListenerWake) (bool, error) {
	if held.Role != claim.RoleArchitect || held.State != supervise.StateQueued || held.Session == "" || held.ProjectReleased() ||
		!claim.IsTreeRoot(held.Issue, held.Tree) {
		return false, nil
	}
	root, err := e.store.Issue(ctx, tx, held.Issue)
	if err != nil || root == nil {
		return false, err
	}
	if !record.InWorkflow(*root) || root.Lingers() {
		return false, nil
	}
	own, err := stepClaim(*root, root.Key, claim.RoleArchitect)
	if err != nil || own != held.Token {
		return false, err
	}
	run, err := e.store.RoleRun(ctx, tx, held.Token, *root, claim.RoleArchitect)
	if err != nil {
		return false, err
	}
	kind, detail := wakeOfReport(fact)
	if run.StartQueued() {
		e.logOnCommit(ctx, "wake: the root architect is coming back on a start already queued; this wake takes nothing",
			"issue", root.Key, "kind", kind, "detail", detail)
		return true, nil
	}
	e.logOnCommit(ctx, "wake: a message to the root architect whose session ended starts it again",
		"issue", root.Key, "architect", held.Token, "kind", kind, "detail", detail)
	return true, e.enqueue(ctx, tx, root.Key, SessionWakeRow(*root, kind, detail))
}

func wakeOfReport(fact intake.ListenerWake) (kind, detail string) {
	switch fact.Kind {
	case intake.ListenerWakeAgent:
		return pods.WakeAgentMessage, fact.Session
	case intake.ListenerWakeFollowed:
		return pods.WakeFollowedTopic, fact.Topic
	}
	return pods.WakeRoleMessage, fact.Role
}

func SessionWakeTask(kind, detail string) string {
	sent := "somebody published a message to your role topic (" + detail + ")"
	switch kind {
	case pods.WakeAgentMessage:
		sent = "somebody sent a message to your session (" + detail + ")"
	case pods.WakeFollowedTopic:
		sent = "somebody published a message on a topic you follow (" + detail + ")"
	}
	return "Your session ended, and " + sent + " while no session held your role: this start is for that message. " +
		"Your session is as you left it. Envoy keeps a role message for one hour: a message kept for your role reaches this " +
		"session as an Envoy card that shows kept_at, possibly before this task."
}

func SessionWakeRow(root record.Issue, kind, detail string) record.SuperviseRequest {
	return wakeRow(root, claim.RoleArchitect, kind, detail, SessionWakeTask(kind, detail))
}

func (e *Engine) markMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) error {
	mark, err := e.cfg.Pods.MarkMessage(ctx, tx, token, at)
	if err != nil {
		return err
	}
	if notify := e.cfg.MessageMarked; notify != nil && !mark.IsZero() {
		pg.OnCommit(ctx, func() { notify(token, mark) })
	}
	return nil
}

func OpenStepsOf(issue record.Issue) []record.RunningStep {
	var open []record.RunningStep
	for _, step := range issue.Running {
		if issue.TakesWork(step) {
			open = append(open, step)
		}
	}
	return open
}

func RetroWakeOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, now time.Time) (run uint64, architect bool, err error) {
	open, err := records.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return 0, false, err
	}
	if open != nil && open.Agent == token {
		return open.Generation, false, nil
	}
	if !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return 0, false, nil
	}
	own, err := stepClaim(issue, issue.Key, claim.RoleArchitect)
	if err != nil || own != token {
		return 0, false, err
	}
	architect, err = records.TreeTakesRetroWake(ctx, tx, issue.Tree, now)
	return 0, architect, err
}

const wakeChecksBytes = 8 << 10

const (
	listedChecksLead     = ". Check runs, the newest of each name: "
	listedNoChecks       = ". Check runs: none listed"
	listedLeftOut        = "; %d more not listed"
	listedRun            = "run "
	listedApp            = "App "
	listedNoApp          = "no App named"
	listedStatusesLead   = ". Commit statuses, each context's last state that reached an end (no pending state is recorded): "
	listedStatusesUnread = ". This settlement's commit statuses were unread"
	listedStatusesEnd    = ". A commit status's current state is on GitHub"
)

func ciListed(pr record.PullRequest, statusesUnread bool) (checks, statuses string) {
	if report := pr.CurrentReport(); report != nil {
		return detailedCIListed(pr, report, statusesUnread)
	}
	view := settledViewOf(pr)
	runs := make(map[string]record.AttemptRun, len(pr.CheckRuns))
	for _, run := range pr.CheckRuns {
		runs[run.Name] = run
	}
	redNames := make(map[string]struct{}, len(pr.Failing)+len(pr.Cancelled))
	for _, name := range slices.Concat(pr.Failing, pr.Cancelled) {
		redNames[name] = struct{}{}
	}
	red := func(name string) bool {
		_, isRed := redNames[name]
		return isRed
	}
	names := slices.Sorted(maps.Keys(view.shown))
	slices.SortStableFunc(names, func(a, b string) int {
		switch redA, redB := red(a), red(b); {
		case redA && !redB:
			return -1
		case redB && !redA:
			return 1
		}
		return 0
	})
	kept := keptStatuses(pr, pr.CheckedHead)
	budget := wakeChecksBytes - len(reportUnknown) - len(listedChecksLead) - len(fmt.Sprintf(listedLeftOut, len(names))) -
		len(skippedClause(view.shown)) - len(listedStatusesEnd)
	if len(kept) > 0 {
		budget -= len(listedStatusesLead) + len(fmt.Sprintf(listedLeftOut, len(kept)))
	}
	if statusesUnread {
		budget -= len(listedStatusesUnread)
	}
	fits := func(entry string) bool {
		if len(entry)+len(", ") > budget {
			budget = 0
			return false
		}
		budget -= len(entry) + len(", ")
		return true
	}
	entry := func(name string) string {
		run := runs[name]
		var about []string
		logRunID := run.ID
		if run.RanNothing() && run.Verdict.ID != 0 {
			logRunID = run.Verdict.ID
		}
		if logRunID > 0 && red(name) {
			about = append(about, listedRun+strconv.FormatInt(logRunID, 10))
		}
		if run.AppID > 0 {
			about = append(about, listedApp+strconv.FormatInt(run.AppID, 10))
		} else {
			about = append(about, listedNoApp)
		}
		return strconv.Quote(name) + " " + view.shown[name] + " (" + strings.Join(about, ", ") + ")"
	}
	reds := 0
	for reds < len(names) && red(names[reds]) {
		reds++
	}
	var listedChecks, listedStatuses []string
	for _, name := range names[:reds] {
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	for _, status := range kept {
		if budget == 0 {
			break
		}
		listed := strconv.Quote(status.Context) + " " + string(status.State)
		if !fits(listed) {
			break
		}
		listedStatuses = append(listedStatuses, listed)
	}
	for _, name := range names[reds:] {
		if budget == 0 {
			break
		}
		listed := entry(name)
		if !fits(listed) {
			break
		}
		listedChecks = append(listedChecks, listed)
	}
	checks = listedChecksLead + strings.Join(listedChecks, ", ")
	if len(listedChecks) == 0 {
		checks = listedNoChecks
	}
	if left := len(names) - len(listedChecks); left > 0 {
		checks += fmt.Sprintf(listedLeftOut, left)
	}
	checks = reportUnknown + checks
	if len(kept) > 0 {
		statuses = listedStatusesLead + strings.Join(listedStatuses, ", ")
	}
	if left := len(kept) - len(listedStatuses); left > 0 {
		statuses += fmt.Sprintf(listedLeftOut, left)
	}
	if statusesUnread {
		statuses += listedStatusesUnread
	}
	return checks, statuses + listedStatusesEnd
}

func settlementWorker(s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	var last record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Task() != s.taskID || run.Role != role {
			continue
		}
		if run.Mark == record.RunOpen {
			last, found = run, true
			break
		}
		if !found || run.StartedAt.After(last.StartedAt) {
			last, found = run, true
		}
	}
	if found {
		project, err := claim.ProjectToken(s.issue.Project)
		if err != nil {
			return "", err
		}
		if worker, ours := last.ClaimOf(project); ours {
			return worker, nil
		}
		return "", fmt.Errorf("read the %s worker for task %s of %s: its stored run names no claim of project %s", role, s.walk.Task, s.issue.Key, project)
	}
	if s.walk.Stored && !taskWorks(s.walk, role) {
		return "", fmt.Errorf("read the %s worker for task %s of %s: the plan removed its step and no stored run names its worker", role, s.walk.Task, s.issue.Key)
	}
	return entryWorker(s, role, record.Run{})
}
