package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	composed "github.com/cybermonklabs/legion/packages/daemon/internal/core/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type reader struct {
	ctx     context.Context
	st      *store.Store
	records *record.Postgres
	found   *readFindings
	names   *names
}

type refusedRead struct {
	times  int
	issues issues
}

type readFindings struct {
	sync.Mutex
	refused map[word]*refusedRead
	left    map[word]issues
	calls   int
	broken  error
}

func (f *readFindings) leave(what word, issue string) {
	f.Lock()
	defer f.Unlock()
	if f.left[what] == nil {
		f.left[what] = issues{}
	}
	f.left[what].add(issue)
}

func (f *readFindings) stopped() error {
	f.Lock()
	defer f.Unlock()
	return f.broken
}

func (f *readFindings) stop(err error) {
	f.Lock()
	defer f.Unlock()
	f.broken = err
}

func (f *readFindings) called() {
	f.Lock()
	defer f.Unlock()
	f.calls++
}

func (r *reader) refuse(what word, issue string, err error) {
	if serverFault(err) {
		r.found.stop(err)
		return
	}
	r.found.Lock()
	defer r.found.Unlock()
	text := what + ": " + r.names.cause(err)
	refused := r.found.refused[text]
	if refused == nil {
		refused = &refusedRead{issues: issues{}}
		r.found.refused[text] = refused
	}
	refused.times++
	refused.issues.add(issue)
}

const readers = 4

func (r *reader) each(count int, read func(*reader, int)) {
	var next atomic.Int64
	var working sync.WaitGroup
	for range readers {
		working.Go(func() {
			own := *r
			own.ctx = pg.ForConcurrentWorker(r.ctx)
			for {
				i := int(next.Add(1)) - 1
				if i >= count || r.found.stopped() != nil {
					return
				}
				read(&own, i)
			}
		})
	}
	working.Wait()
}

var errPanicked = errors.New("the build panics on it")

func guarded(call func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = errPanicked
		}
	}()
	return call()
}

type txRead struct {
	name word
	read func(context.Context, pgx.Tx) error
}

func got[T any](_ T, err error) error { return err }

func got2[A, B any](_ A, _ B, err error) error { return err }

var errNotBegun = errors.New("a read could not begin")

func (r *reader) all(issue string, reads []txRead) {
	for next := 0; next < len(reads) && r.found.stopped() == nil; {
		begun := false
		err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			begun = true
			for ; next < len(reads); next++ {
				r.found.called()
				if err := guarded(func() error { return reads[next].read(ctx, tx) }); err != nil {
					r.refuse(reads[next].name, issue, err)
					next++
					return err
				}
			}
			return nil
		})
		switch {
		case err == nil:
		case !begun:
			r.found.stop(fmt.Errorf("%w: %w", errNotBegun, err))
		case serverFault(err):
			r.found.stop(err)
		}
	}
}

func (r *reader) call(name word, issue string, call func() error) {
	if r.found.stopped() != nil {
		return
	}
	r.found.called()
	if err := guarded(call); err != nil {
		r.refuse(name, issue, err)
	}
}

func (c *check) read(ctx context.Context) (word, error) {
	if !c.migrated || !c.copies.made[booted] {
		return c.notRun()
	}
	if err := c.copies.analyze(ctx, booted); err != nil {
		return "", err
	}
	reading := pg.Track(ctx, pg.ClassBoot)
	st, err := c.openCopy(reading, booted)
	if err != nil {
		return "", err
	}
	defer st.Close()
	r := &reader{ctx: reading, st: st, records: record.NewStore(), names: &c.report.names,
		found: &readFindings{refused: map[word]*refusedRead{}, left: map[word]issues{}}}
	tables, rows, err := r.tables(ctx, c.copies)
	if err != nil {
		return "", err
	}
	queued, err := r.outbox(ctx, c.copies)
	if err != nil {
		return "", err
	}
	read, err := r.keys(ctx, c.copies)
	if err != nil {
		return "", err
	}
	for _, project := range c.projects {
		r.project(string(project), read)
	}
	r.issues(read)
	r.pulls(read)
	r.imports(read)
	if err := r.found.stopped(); err != nil {
		return "", err
	}
	for _, text := range slices.Sorted(maps.Keys(r.found.refused)) {
		refused := r.found.refused[text]
		c.report.find(refused.issues.sorted(), "the new build refuses %s, %d time(s)", text, refused.times)
	}
	for _, what := range slices.Sorted(maps.Keys(r.found.left)) {
		c.report.find(r.found.left[what].sorted(), "%s", what)
	}
	if len(read.imported) > 0 {
		c.report.findUnmeasured(issuesOf(read.imported).sorted(),
			"the new daemon has already run on this store and has taken over the tasks of %d issue(s), which the check does not judge", len(read.imported))
	}
	for _, each := range []struct{ issues, format string }{
		{retrosOfNoOneTask, "%d open retro(s) may belong to more than one task, so the store does not say which one the new daemon carries on"},
		{obligationsInOnePlace, "%d open obligation(s) stand in the table of their project and not beside it, or the other way round, or name no issue of the project, so the new daemon does not carry them on"},
	} {
		if err := c.findIssues(ctx, each.issues, each.format); err != nil {
			return "", err
		}
	}
	return say("%d tables with %d rows, %d queued rows decoded, %d reads over %d issues, %d pull requests and %d imports",
		tables, rows, queued, r.found.calls, len(read.issues), len(read.pulls), len(read.imports)), nil
}

func (r *reader) tables(ctx context.Context, copies *copies) (int, int, error) {
	conn, err := copies.connect(ctx, booted)
	if err != nil {
		return 0, 0, err
	}
	defer hangUp(ctx, conn)
	tables, err := tablesOf(ctx, conn)
	if err != nil {
		return 0, 0, err
	}
	total := 0
	for _, t := range tables {
		var rows int
		if err := conn.QueryRow(ctx, "select count((stored.*)::text) from "+t.from()+" stored").Scan(&rows); err != nil {
			r.refuse("a read of the table "+r.names.relation(t.schema, t.name), "", err)
			continue
		}
		total += rows
	}
	return len(tables), total, r.found.stopped()
}

func (r *reader) outbox(ctx context.Context, copies *copies) (int, error) {
	conn, err := copies.connect(ctx, booted)
	if err != nil {
		return 0, err
	}
	defer hangUp(ctx, conn)
	rows, err := conn.Query(ctx, "select id, kind, issue, payload from outbox order by id")
	if err != nil {
		return 0, err
	}
	count := 0
	var row record.OutboxRow
	_, err = pgx.ForEachRow(rows, []any{&row.ID, &row.Kind, &row.Issue, &row.Payload}, func() error {
		count++
		if err := guarded(func() error { return got(record.DecodeOutboxPayload(row)) }); err != nil {
			r.refuse("a queued row of the kind "+r.outboxName(row), row.Issue, err)
		}
		return nil
	})
	return count, err
}

func (r *reader) outboxName(row record.OutboxRow) word {
	name := r.names.value(valuesOf("outbox", "kind", "kind"), "read", string(row.Kind), 1)
	var says struct {
		Op   string `json:"op"`
		Kind string `json:"kind"`
	}
	if json.Unmarshal(row.Payload, &says) == nil {
		if says.Op != "" {
			name += " " + r.names.value(valuesOf("outbox", "payload", "payload->>'op'"), "read", says.Op, 1)
		}
		if says.Kind != "" {
			name += " " + r.names.value(valuesOf("outbox", "payload", "payload->>'kind'"), "read", says.Kind, 1)
		}
	}
	return name
}

type issueRow struct {
	key, tree  string
	generation int64
}

type pullRow struct {
	issue, repo, branch, base string
	number                    int
}

type taskRow struct {
	issue, task string
	generation  int64
}

type storedKeys struct {
	issues                     []issueRow
	pulls                      []pullRow
	tasks                      []taskRow
	keys, trees, repos, claims []string
	claimIssues                []string
	imports, imported          []string
	questions                  []string
}

func (r *reader) keys(ctx context.Context, copies *copies) (*storedKeys, error) {
	conn, err := copies.connect(ctx, booted)
	if err != nil {
		return nil, err
	}
	defer hangUp(ctx, conn)
	read := &storedKeys{}
	var issue issueRow
	var pull pullRow
	var task taskRow
	var token, of, text string
	var done bool
	for _, list := range []struct {
		sql  string
		into []any
		keep func()
	}{
		{"select key, tree, generation from issues order by key", []any{&issue.key, &issue.tree, &issue.generation}, func() {
			read.issues, read.keys = append(read.issues, issue), append(read.keys, issue.key)
			if !slices.Contains(read.trees, issue.tree) {
				read.trees = append(read.trees, issue.tree)
			}
		}},
		{"select issue, repo, number, branch, coalesce(base, '') from pull_requests order by repo, number",
			[]any{&pull.issue, &pull.repo, &pull.number, &pull.branch, &pull.base}, func() {
				read.pulls = append(read.pulls, pull)
				if !slices.Contains(read.repos, pull.repo) {
					read.repos = append(read.repos, pull.repo)
				}
			}},
		{"select issue, generation, task from plan_tasks order by issue, generation, task", []any{&task.issue, &task.generation, &task.task},
			func() { read.tasks = append(read.tasks, task) }},
		{"select token, issue from claims order by token", []any{&token, &of}, func() {
			read.claims, read.claimIssues = append(read.claims, token), append(read.claimIssues, of)
		}},
		{"select issue, imported_at is not null from task_workflow_imports order by issue", []any{&text, &done}, func() {
			read.imports = append(read.imports, text)
			if done {
				read.imported = append(read.imported, text)
			}
		}},
		{"select id from answer_questions order by id", []any{&text}, func() { read.questions = append(read.questions, text) }},
	} {
		rows, err := conn.Query(ctx, list.sql)
		if err != nil {
			return nil, err
		}
		if _, err := pgx.ForEachRow(rows, list.into, func() error { list.keep(); return nil }); err != nil {
			return nil, err
		}
	}
	return read, nil
}

func (r *reader) project(project string, read *storedKeys) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		r.refuse("ProjectToken", "", err)
		return
	}
	s, st, now, keys := r.records, r.st, time.Now().UTC(), read.keys
	for _, spelled := range []string{project, token} {
		p := spelled
		r.call("LiveClaims", "", func() error { return got(st.LiveClaims(r.ctx, p)) })
		r.call("EveryClaimOfProject", "", func() error { return got(st.EveryClaimOfProject(r.ctx, p)) })
		r.call("AgentConversations", "", func() error { return got(st.AgentConversations(r.ctx, p)) })
		r.call("OpenQuestions", "", func() error { return got(st.OpenQuestions(r.ctx, p)) })
		r.call("Controller", "", func() error { return got2(st.Controller(r.ctx, p)) })
		r.call("OpenPause", "", func() error { return got2(st.OpenPause(r.ctx, p)) })
		r.call("LastEndedPause", "", func() error { return got2(st.LastEndedPause(r.ctx, p)) })
		r.call("PodReplacements", "", func() error { return got(st.PodReplacements(r.ctx, p)) })
		r.call("ReadProjectRelease", "", func() error { return got2(st.ReadProjectRelease(r.ctx, p)) })
		r.call("HeldSessions", "", func() error { return got(st.HeldSessions(r.ctx, p)) })
		r.call("HeldTaskIssues", "", func() error { return got(st.HeldTaskIssues(r.ctx, p)) })
		r.call("GatewayClasses", "", func() error { return got(st.GatewayClasses(r.ctx, p)) })
		r.call("FleetAlertLines", "", func() error { return got(st.FleetAlertLines(r.ctx, p)) })
		r.call("PendingTaskWorkflowImports", "", func() error { return got(st.PendingTaskWorkflowImports(r.ctx, p)) })
	}
	r.call("CapabilityReports", "", func() error { return got(st.CapabilityReports(r.ctx)) })
	r.call("SchemaVersion", "", func() error { return got(st.SchemaVersion(r.ctx)) })
	for _, question := range read.questions {
		r.call("AnswerToolCalls", "", func() error { return got(st.AnswerToolCalls(r.ctx, question)) })
	}
	r.all("", []txRead{
		{"Issues", func(ctx context.Context, tx pgx.Tx) error { return got(s.Issues(ctx, tx)) }},
		{"Slots", func(ctx context.Context, tx pgx.Tx) error { return got(s.Slots(ctx, tx)) }},
		{"SlotReservations", func(ctx context.Context, tx pgx.Tx) error { return got(s.SlotReservations(ctx, tx)) }},
		{"OpenProductionChecks", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenProductionChecks(ctx, tx)) }},
		{"PullRequestLinksWithRows", func(ctx context.Context, tx pgx.Tx) error { return got(s.PullRequestLinksWithRows(ctx, tx)) }},
		{"OwnWriteAskerIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.OwnWriteAskerIssues(ctx, tx)) }},
		{"IntakeRecords", func(ctx context.Context, tx pgx.Tx) error { return got(s.IntakeRecords(ctx, tx)) }},
		{"JudgedWrites", func(ctx context.Context, tx pgx.Tx) error { return got2(s.JudgedWrites(ctx, tx)) }},
		{"IssuesByKey", func(ctx context.Context, tx pgx.Tx) error { return got(s.IssuesByKey(ctx, tx, keys)) }},
		{"PhasesOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PhasesOf(ctx, tx, keys)) }},
		{"ArchitectEntries", func(ctx context.Context, tx pgx.Tx) error { return got(s.ArchitectEntries(ctx, tx, keys)) }},
		{"PullRequestsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PullRequestsOf(ctx, tx, keys)) }},
		{"PullRequestSetsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PullRequestSetsOf(ctx, tx, keys)) }},
		{"TaskPullRequestRowsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.TaskPullRequestRowsOf(ctx, tx, keys)) }},
		{"PlansOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlansOf(ctx, tx, keys)) }},
		{"PlanVersionsInUse", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlanVersionsInUse(ctx, tx, keys)) }},
		{"IssuesWithAgentWaiters", func(ctx context.Context, tx pgx.Tx) error { return got(s.IssuesWithAgentWaiters(ctx, tx, keys)) }},
		{"Gates", func(ctx context.Context, tx pgx.Tx) error { return got(s.Gates(ctx, tx, keys)) }},
		{"RootAsks", func(ctx context.Context, tx pgx.Tx) error { return got(s.RootAsks(ctx, tx, keys)) }},
		{"OpenRuns", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenRuns(ctx, tx, keys)) }},
		{"Runs", func(ctx context.Context, tx pgx.Tx) error { return got(s.Runs(ctx, tx, keys)) }},
		{"EntryRuns", func(ctx context.Context, tx pgx.Tx) error { return got(s.EntryRuns(ctx, tx, keys)) }},
		{"ProjectionEntryRuns", func(ctx context.Context, tx pgx.Tx) error { return got(s.ProjectionEntryRuns(ctx, tx, keys)) }},
		{"AssignmentsFor", func(ctx context.Context, tx pgx.Tx) error { return got(s.AssignmentsFor(ctx, tx, keys)) }},
		{"DispatchIssuesOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.DispatchIssuesOf(ctx, tx, keys)) }},
		{"DispatchChildren", func(ctx context.Context, tx pgx.Tx) error { return got(s.DispatchChildren(ctx, tx, keys)) }},
		{"LiveIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.LiveIssues(ctx, tx, project)) }},
		{"PublicationIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.PublicationIssues(ctx, tx, project)) }},
		{"IssuesOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.IssuesOf(ctx, tx, project, keys)) }},
		{"AncestorsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.AncestorsOf(ctx, tx, project, keys)) }},
		{"IssuesTheNativeImportOwns", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.IssuesTheNativeImportOwns(ctx, tx, project, keys))
		}},
		{"SlottedIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.SlottedIssues(ctx, tx, project)) }},
		{"UnfilledIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.UnfilledIssues(ctx, tx, project)) }},
		{"UnnamedIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.UnnamedIssues(ctx, tx, project)) }},
		{"HandedOffWithoutOpenOrMergedPullRequest", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, project))
		}},
		{"DispatchIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.DispatchIssues(ctx, tx, project)) }},
		{"AllPhases", func(ctx context.Context, tx pgx.Tx) error { return got(s.AllPhases(ctx, tx, project)) }},
		{"OpenPullRequests", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenPullRequests(ctx, tx, project)) }},
		{"PlanTasksOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlanTasksOf(ctx, tx, project)) }},
		{"TaskActsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.TaskActsOf(ctx, tx, project)) }},
		{"GatedIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.GatedIssues(ctx, tx, project)) }},
		{"QueuedSeedSteps", func(ctx context.Context, tx pgx.Tx) error { return got(s.QueuedSeedSteps(ctx, tx, project)) }},
		{"GatesOnBasisOfOtherProjects", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.GatesOnBasisOfOtherProjects(ctx, tx, project))
		}},
		{"Assignments", func(ctx context.Context, tx pgx.Tx) error { return got(s.Assignments(ctx, tx, project)) }},
		{"WaitingRuns", func(ctx context.Context, tx pgx.Tx) error { return got(s.WaitingRuns(ctx, tx, project)) }},
		{"PendingLateCounts", func(ctx context.Context, tx pgx.Tx) error { return got(s.PendingLateCounts(ctx, tx, project)) }},
		{"UnprovedSignOffs", func(ctx context.Context, tx pgx.Tx) error { return got(s.UnprovedSignOffs(ctx, tx, project)) }},
		{"OwedStarts", func(ctx context.Context, tx pgx.Tx) error { return got(s.OwedStarts(ctx, tx, project)) }},
		{"UnfinishedLanes", func(ctx context.Context, tx pgx.Tx) error { return got(s.UnfinishedLanes(ctx, tx, project)) }},
		{"HeldRows", func(ctx context.Context, tx pgx.Tx) error { return got(s.HeldRows(ctx, tx, project, "", now)) }},
		{"PauseHeldRows", func(ctx context.Context, tx pgx.Tx) error { return got(s.PauseHeldRows(ctx, tx, project, now)) }},
		{"StartsWaitingForPodSince", func(ctx context.Context, tx pgx.Tx) error { return got(s.StartsWaitingForPodSince(ctx, tx, project)) }},
		{"OpenIntakeGiveUps", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenIntakeGiveUps(ctx, tx, project, 10)) }},
		{"PendingStatusWrites", func(ctx context.Context, tx pgx.Tx) error { return got(s.PendingStatusWrites(ctx, tx, project)) }},
		{"StatePublication", func(ctx context.Context, tx pgx.Tx) error { return got(s.StatePublication(ctx, tx, project)) }},
		{"WaitingNotices", func(ctx context.Context, tx pgx.Tx) error { return got(s.WaitingNotices(ctx, tx, project, now)) }},
		{"SendFaults", func(ctx context.Context, tx pgx.Tx) error { return got(s.SendFaults(ctx, tx, project)) }},
		{"RankState", func(ctx context.Context, tx pgx.Tx) error { return got(s.RankState(ctx, tx, project)) }},
		{"GoalChecks", func(ctx context.Context, tx pgx.Tx) error { return got(s.GoalChecks(ctx, tx, project)) }},
		{"FlowRuns", func(ctx context.Context, tx pgx.Tx) error { return got(s.FlowRunsTx(ctx, tx, project, now)) }},
		{"ControllerSession", func(ctx context.Context, tx pgx.Tx) error { return got(s.ControllerSession(ctx, tx, token)) }},
		{"MergeHistoryRows", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.MergeHistoryRows(ctx, tx, project, read.repos))
		}},
		{"TreeLifecycles", func(ctx context.Context, tx pgx.Tx) error { return got(s.TreeLifecycles(ctx, tx, token, read.trees)) }},
		{"HolderClaims", func(ctx context.Context, tx pgx.Tx) error { return got(s.HolderClaims(ctx, tx, token, project)) }},
		{"ProjectReleasedClaims", func(ctx context.Context, tx pgx.Tx) error { return got(s.ProjectReleasedClaims(ctx, tx, token)) }},
		{"ArchitectLaunches", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.ArchitectLaunches(ctx, tx, token, read.trees))
		}},
		{"RecentClaimIssues", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.RecentClaimIssues(ctx, tx, project, now.Add(-30*24*time.Hour), now))
		}},
	})
}

func (r *reader) issues(read *storedKeys) {
	s := r.records
	r.each(len(read.claims), func(r *reader, i int) {
		r.call("ReadClaim", read.claimIssues[i], func() error { return got2(r.st.ReadClaim(r.ctx, claim.Token(read.claims[i]))) })
	})
	loaders := map[string]workflowLoader{}
	for _, issue := range read.issues {
		if project := claim.ProjectOfKey(issue.key); loaders[project] == nil {
			loaders[project] = loaderOf(project)
		}
	}
	r.each(len(read.issues), func(r *reader, i int) {
		issue := read.issues[i]
		key, gen := issue.key, uint64(issue.generation)
		project, _ := claim.ProjectToken(claim.ProjectOfKey(key))
		r.all(key, []txRead{
			{"IssueStop", func(ctx context.Context, tx pgx.Tx) error { return got2(s.IssueStop(ctx, tx, key)) }},
			{"StopsSeen", func(ctx context.Context, tx pgx.Tx) error { return got(s.StopsSeen(ctx, tx, key)) }},
			{"IssueClaims", func(ctx context.Context, tx pgx.Tx) error { return got(s.IssueClaims(ctx, tx, project, key)) }},
			{"Phases", func(ctx context.Context, tx pgx.Tx) error { return got(s.Phases(ctx, tx, key)) }},
			{"RepoNote", func(ctx context.Context, tx pgx.Tx) error { return got(s.RepoNote(ctx, tx, key)) }},
			{"Defects", func(ctx context.Context, tx pgx.Tx) error { return got(s.Defects(ctx, tx, key)) }},
			{"NewestCheckRead", func(ctx context.Context, tx pgx.Tx) error { return got(s.NewestCheckRead(ctx, tx, key)) }},
			{"TaskPullRequests", func(ctx context.Context, tx pgx.Tx) error { return got(s.TaskPullRequests(ctx, tx, key)) }},
			{"TaskPullRequestRows", func(ctx context.Context, tx pgx.Tx) error { return got(s.TaskPullRequestRows(ctx, tx, key)) }},
			{"LeftPullRequests", func(ctx context.Context, tx pgx.Tx) error { return got(s.LeftPullRequests(ctx, tx, key)) }},
			{"MergePullRequest", func(ctx context.Context, tx pgx.Tx) error { return got(s.MergePullRequest(ctx, tx, key)) }},
			{"MergePullRequestRow", func(ctx context.Context, tx pgx.Tx) error { return got(s.MergePullRequestRow(ctx, tx, key)) }},
			{"MergeRunPullRequestRows", func(ctx context.Context, tx pgx.Tx) error { return got(s.MergeRunPullRequestRows(ctx, tx, key)) }},
			{"PlanStepsOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlanStepsOf(ctx, tx, key)) }},
			{"KeyNames", func(ctx context.Context, tx pgx.Tx) error { return got(s.KeyNames(ctx, tx, key)) }},
			{"PlansInForce", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlansInForce(ctx, tx, key)) }},
			{"GatesOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.GatesOf(ctx, tx, key)) }},
			{"Handover", func(ctx context.Context, tx pgx.Tx) error { return got(s.Handover(ctx, tx, key)) }},
			{"HandedOverRoot", func(ctx context.Context, tx pgx.Tx) error { return got(s.HandedOverRoot(ctx, tx, key)) }},
			{"RoleHolders", func(ctx context.Context, tx pgx.Tx) error { return got(s.RoleHolders(ctx, tx, key)) }},
			{"StepAgentClaims", func(ctx context.Context, tx pgx.Tx) error { return got(s.StepAgentClaims(ctx, tx, key)) }},
			{"ReviewAssignmentOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.ReviewAssignmentOf(ctx, tx, key)) }},
			{"ProductionChecksOfIssue", func(ctx context.Context, tx pgx.Tx) error { return got(s.ProductionChecksOfIssue(ctx, tx, key)) }},
			{"PullRequestLinksOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.PullRequestLinksOf(ctx, tx, key)) }},
			{"CaughtUpSeq", func(ctx context.Context, tx pgx.Tx) error { return got2(s.CaughtUpSeq(ctx, tx, key)) }},
			{"MergeHistoryOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.MergeHistoryOf(ctx, tx, key)) }},
			{"NewestRunRetro", func(ctx context.Context, tx pgx.Tx) error { return got(s.NewestRunRetro(ctx, tx, key)) }},
			{"NewestRetroAfterClose", func(ctx context.Context, tx pgx.Tx) error { return got(s.NewestRetroAfterClose(ctx, tx, key)) }},
			{"OpenRetrosOfIssue", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenRetrosOfIssue(ctx, tx, key)) }},
			{"PersonHandoverPending", func(ctx context.Context, tx pgx.Tx) error { return got(s.PersonHandoverPending(ctx, tx, key)) }},
			{"HasDispatchChildren", func(ctx context.Context, tx pgx.Tx) error { return got(s.HasDispatchChildren(ctx, tx, key)) }},
			{"DispatchClaim", func(ctx context.Context, tx pgx.Tx) error { return got(s.DispatchClaim(ctx, tx, key)) }},
			{"DispatchIssueApplied", func(ctx context.Context, tx pgx.Tx) error { return got(s.DispatchIssueApplied(ctx, tx, key)) }},
			{"GoalCheckOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.GoalCheckOf(ctx, tx, key)) }},
			{"the workflow of the issue", func(ctx context.Context, tx pgx.Tx) error {
				return got(loaders[claim.ProjectOfKey(key)].StateIn(ctx, tx, key, composed.WorkflowEvent{Part: composed.PartTable}))
			}},
			{"PlanRoleDefinitions", func(ctx context.Context, tx pgx.Tx) error { return got(s.PlanRoleDefinitions(ctx, tx, key, gen)) }},
			{"EarlierPlanTasks", func(ctx context.Context, tx pgx.Tx) error { return got(s.EarlierPlanTasks(ctx, tx, key, gen)) }},
			{"AgentWaiters", func(ctx context.Context, tx pgx.Tx) error { return got(s.AgentWaiters(ctx, tx, key, gen)) }},
			{"Attestations", func(ctx context.Context, tx pgx.Tx) error { return got(s.Attestations(ctx, tx, key, gen)) }},
			{"RunRetro", func(ctx context.Context, tx pgx.Tx) error { return got(s.RunRetro(ctx, tx, key, gen)) }},
			{"RetrosOfRun", func(ctx context.Context, tx pgx.Tx) error { return got(s.RetrosOfRun(ctx, tx, key, gen)) }},
			{"ProductionChecksOf", func(ctx context.Context, tx pgx.Tx) error { return got(s.ProductionChecksOf(ctx, tx, key, gen)) }},
		})
	})
	r.each(len(read.trees), func(r *reader, i int) {
		tree := read.trees[i]
		r.all(tree, []txRead{
			{"TreeIssues", func(ctx context.Context, tx pgx.Tx) error { return got(s.TreeIssues(ctx, tx, tree)) }},
			{"TreeCloses", func(ctx context.Context, tx pgx.Tx) error { return got(s.TreeCloses(ctx, tx, tree)) }},
			{"OpenRetrosOfTree", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenRetrosOfTree(ctx, tx, tree)) }},
			{"ParkedDecisions", func(ctx context.Context, tx pgx.Tx) error { return got(s.ParkedDecisions(ctx, tx, tree)) }},
			{"UnclaimedKept", func(ctx context.Context, tx pgx.Tx) error { return got2(s.UnclaimedKept(ctx, tx, tree)) }},
			{"TreeTold", func(ctx context.Context, tx pgx.Tx) error { return got(s.TreeTold(ctx, tx, tree)) }},
			{"OpenProductionChecksOfTree", func(ctx context.Context, tx pgx.Tx) error { return got(s.OpenProductionChecksOfTree(ctx, tx, tree)) }},
			{"TreeMembersRun", func(ctx context.Context, tx pgx.Tx) error { return got(s.TreeMembersRun(ctx, tx, tree)) }},
			{"ReadmittedApproval", func(ctx context.Context, tx pgx.Tx) error { return got2(s.ReadmittedApproval(ctx, tx, tree)) }},
		})
	})
	r.each(len(read.tasks), func(r *reader, i int) {
		task := read.tasks[i]
		r.all(task.issue, []txRead{{"ReturnCounts", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.ReturnCounts(ctx, tx, task.issue, uint64(task.generation), task.task))
		}}})
	})
}

type workflowLoader = *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect]

func loaderOf(project string) (loader workflowLoader) {
	workflow.New(record.NewStore(), workflow.Config{Project: project}, nil, func(records record.Store, engine *workflow.Engine) workflow.CoreEvents {
		core := workflowcore.New(records, engine)
		loader = workflowcore.Runner(nil, core).WithClock(engine)
		return workflowcore.NewEvents(loader, core)
	})
	return loader
}

const obligationsInOnePlace = `with listed as (
		select t.core, t.project, e.value#>>'{ID,Kind}' as kind, e.value#>>'{ID,Subject}' as subject, e.value#>>'{ID,Episode}' as episode, true as listed
		from core_obligation_tables t,
			jsonb_array_elements(case jsonb_typeof(t.state#>'{Table,Entries}') when 'array' then t.state#>'{Table,Entries}' else '[]' end) e),
	live as (select core, project, kind, subject, episode::text as episode, issue from core_live_obligations)
	select coalesce(live.issue, split_part(subject, '/', 1)) from listed full join live using (core, project, kind, subject, episode)
	where listed is null or live.issue is null or not exists (select from issues i where i.key = live.issue and i.project = live.project)`

const retrosOfNoOneTask = `select r.issue from retro_lifecycles r where r.legacy and r.ended_at is null and (r.task = '' or 1 < (
	select count(distinct s.task) from step_starts s where s.issue = r.issue and s.generation = r.generation and s.kind = 'retro'
		and s.started_at <= r.opened_at and (s.claim = r.agent or s.claim = '') and (r.entry = 0 or s.entry = r.entry)))`

func (c *check) findIssues(ctx context.Context, query, format string) error {
	conn, err := c.copies.connect(ctx, booted)
	if err != nil {
		return err
	}
	defer hangUp(ctx, conn)
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(keys) > 0 {
		c.report.find(issuesOf(keys).sorted(), format, len(keys))
	}
	return nil
}

func distinct(read *storedKeys, name func(pullRow) string) []pullRow {
	seen := map[[2]string]bool{}
	var first []pullRow
	for _, pull := range read.pulls {
		if at := [2]string{pull.repo, name(pull)}; !seen[at] {
			seen[at] = true
			first = append(first, pull)
		}
	}
	return first
}

func (r *reader) pulls(read *storedKeys) {
	s := r.records
	r.each(len(read.pulls), func(r *reader, i int) {
		pull := read.pulls[i]
		r.all(pull.issue, []txRead{
			{"PullRequestByNumber", func(ctx context.Context, tx pgx.Tx) error {
				return got(s.PullRequestByNumber(ctx, tx, pull.repo, pull.number))
			}},
			{"PullRequestRowByNumber", func(ctx context.Context, tx pgx.Tx) error {
				return got(s.PullRequestRowByNumber(ctx, tx, pull.repo, pull.number))
			}},
			{"ClearedPullRequestClock", func(ctx context.Context, tx pgx.Tx) error {
				return got(s.ClearedPullRequestClock(ctx, tx, pull.repo, pull.number))
			}},
			{"PullRequestLinkOf", func(ctx context.Context, tx pgx.Tx) error {
				return got(s.PullRequestLinkOf(ctx, tx, pull.repo, pull.number))
			}},
		})
	})
	branches := distinct(read, func(pull pullRow) string { return pull.branch })
	r.each(len(branches), func(r *reader, i int) {
		r.all(branches[i].issue, []txRead{{"OpenPullRequestsOnBranch", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.OpenPullRequestsOnBranch(ctx, tx, branches[i].repo, branches[i].branch))
		}}})
	})
	bases := distinct(read, func(pull pullRow) string { return pull.base })
	r.each(len(bases), func(r *reader, i int) {
		r.all("", []txRead{{"OpenPullRequestsOnBase", func(ctx context.Context, tx pgx.Tx) error {
			return got(s.OpenPullRequestsOnBase(ctx, tx, bases[i].repo, bases[i].base))
		}}})
	})
}

const (
	unstartedStep = "the import gives a running step no attempt, so the new daemon does not carry it on"
	strandedRun   = "a run that an agent works on, or that waits for one, has no task that the new daemon works on, so nobody takes its report"
)

func (r *reader) imports(read *storedKeys) {
	r.each(len(read.imports), func(r *reader, i int) {
		issue := read.imports[i]
		r.call("the imported task workflow", issue, func() error {
			staged, err := daemon.ReadStagedTaskImport(r.ctx, r.st.Pool(), issue)
			if err != nil {
				return err
			}
			if len(staged.Gaps) > 0 || unstarted(issue, staged) {
				r.found.leave(unstartedStep, issue)
			}
			bindings, err := store.ReadLegacyTaskBindings(r.ctx, r.st.Pool(), issue)
			if err != nil {
				return err
			}
			live, err := staged.Source.LiveTaskLaunches(issue, staged.Generation, bindings)
			if err != nil {
				return err
			}
			queued, err := staged.Source.QueuedTaskRuns(issue)
			if err != nil {
				return err
			}
			for _, run := range slices.AppendSeq(slices.Collect(maps.Keys(live)), maps.Keys(queued)) {
				if !slices.ContainsFunc(staged.Import.Attempts, func(attempt dispatch.TaskImportAttempt) bool { return attempt.ID == run }) {
					r.found.leave(strandedRun, issue)
				}
			}
			return nil
		})
		r.call("ReadTaskWorkflowReports", issue, func() error { return got(store.ReadTaskWorkflowReports(r.ctx, r.st.Pool(), issue)) })
		r.call("ActiveTaskLaunches", issue, func() error { return got(r.st.ActiveTaskLaunches(r.ctx, issue)) })
	})
}

func unstarted(issue string, staged daemon.StagedTaskImport) bool {
	return slices.ContainsFunc(staged.Source.Tasks, func(task store.LegacyTaskState) bool {
		return task.Generation == staged.Generation && task.State == "running" && task.RunningKind == "step" && task.StepWait != string(record.StepWaitJoin) &&
			!slices.ContainsFunc(staged.Source.Runs, func(run store.LegacyTaskRun) bool {
				return run.Kind == "step" && run.Generation == staged.Generation && run.Task == task.Task && run.Place == task.Position && run.State == "open" &&
					slices.ContainsFunc(staged.Import.Attempts, func(attempt dispatch.TaskImportAttempt) bool { return attempt.Current && attempt.ID == run.ID(issue) })
			})
	})
}
