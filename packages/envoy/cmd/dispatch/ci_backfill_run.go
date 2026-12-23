package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciBackfillCaller is the caller kind of every call the backfill makes to GitHub
// (githubrate.WithCaller), which Dispatch's counter counts its calls under.
const ciBackfillCaller = "ci_backfill"

// backfillStatusPages is the most pages of a commit's status list the backfill reads.
const backfillStatusPages = 10

// backfillPerPage is the page size of every list the backfill reads, GitHub's largest.
const backfillPerPage = 100

// backfillLane is the backfill's way onto the CI lane: boundary reads the notification stream's
// last sequence and epoch, publish publishes one read on subject and answers the stream sequence of
// its last message and the message id of each answer it stored (contracts.RepairMessageID), and
// durable names the CI intake's durable, whose applied position the run waits for.
type backfillLane struct {
	boundary func(ctx context.Context) (seq uint64, epoch int64, err error)
	publish  func(ctx context.Context, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error)
	durable  string
}

// backfillList is one of a head's lists the full backfill reads: the kind of its objects, the
// member of the answer that holds them, and its path.
type backfillList struct {
	kind, member string
	path         func(owner, name, sha string) string
}

// backfillLists are a head's check runs (every attempt's), check suites and workflow runs.
var backfillLists = []backfillList{
	{contracts.GithubCheckRun, "check_runs", func(owner, name, sha string) string {
		return githubapp.RepoPath(owner, name) + "/commits/" + url.PathEscape(sha) + "/check-runs?filter=all"
	}},
	{contracts.GithubCheckSuite, "check_suites", func(owner, name, sha string) string {
		return githubapp.RepoPath(owner, name) + "/commits/" + url.PathEscape(sha) + "/check-suites"
	}},
	{contracts.GithubWorkflowRun, "workflow_runs", func(owner, name, sha string) string {
		return githubapp.RepoPath(owner, name) + "/actions/runs?head_sha=" + url.QueryEscape(sha)
	}},
}

// ciBackfillRun is one run of envoy-dispatch ci-backfill.
type ciBackfillRun struct {
	pool         *store.Pool
	github       *githubapp.Client
	wire         *backfillWire
	pace         *backfillPace
	lane         backfillLane
	readings     steadyHours
	statusesOnly bool
	// calls is how many calls Dispatch's counter counted under ciBackfillCaller.
	calls    func() int64
	out, err io.Writer

	started       time.Time
	installations map[string]*backfillInstallation
	listed        int
	covered       int
	stillHeld     int
	wholeBefore   int
	published     int
	unreached     int
	capped        int
	lastSeq       uint64
	lastEpoch     int64
	failed        bool
}

// backfillRead is what the run read of one head: how many objects GitHub answered for it, whether
// its read failed, and whether it published the head's lane_start_cover answer.
type backfillRead struct {
	head     backfillHead
	answered int
	failed   bool
	covered  bool
}

// run lists the heads, computes each installation's allowance, reads each head as the run reaches
// it, waits for the intake to apply what it published, and writes its last line. It answers the
// process's exit code: 2 where a head's installation has no reading, 1 where an installation was
// refused or stopped or a head's read failed, else 0.
func (r *ciBackfillRun) run(ctx context.Context) int {
	ctx = githubrate.WithCaller(ctx, ciBackfillCaller)
	generation, err := laneAdmits(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 2
	}
	r.started = r.pace.clock.Now().UTC()
	heads, listed, err := listBackfillHeads(ctx, r.pool, r.statusesOnly, r.started)
	r.listed = listed
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	r.installations = map[string]*backfillInstallation{}
	var missing []string
	for _, h := range heads {
		owner := h.owner()
		inst := r.installations[owner]
		if inst == nil {
			reading, given := r.readings[owner]
			if !given {
				if !slices.Contains(missing, owner) {
					missing = append(missing, owner)
				}
				continue
			}
			inst = &backfillInstallation{owner: owner, reading: reading}
			r.installations[owner] = inst
		}
		inst.heads++
	}
	if len(missing) > 0 {
		fmt.Fprintf(r.err, "ci-backfill: no --steady-hour reading for %s, whose heads the run reads; give one for each installation\n", strings.Join(missing, ", "))
		return 2
	}
	for _, owner := range r.owners() {
		first := heads[slices.IndexFunc(heads, func(h backfillHead) bool { return h.owner() == owner })]
		if err := r.allow(ctx, r.installations[owner], first); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
			return 1
		}
	}
	var reads []backfillRead
	for _, h := range heads {
		inst := r.installations[h.owner()]
		if inst.refused || inst.stopped() != nil {
			inst.unread++
			continue
		}
		owed, err := backfillOwed(ctx, r.pool, h, r.statusesOnly)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: judge %s %s: %v\n", h.repo, h.sha, err)
			r.failed = true
			continue
		}
		if !owed {
			r.wholeBefore++
			fmt.Fprintf(r.out, "ci-backfill: head whole before read: %s %s\n", h.repo, h.sha)
			continue
		}
		read := r.readHead(ctx, inst, h)
		reads = append(reads, read)
		if cause := inst.stopped(); cause != nil {
			fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", cause, inst.owner)
		}
	}
	if r.published > 0 {
		if err := r.awaitApplied(ctx); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: wait for the CI intake to apply the run's answers: %v\n", err)
			return 1
		}
	}
	var notWhole, running, noCI int
	for _, read := range reads {
		outcome, err := judgeBackfilled(ctx, r.pool, read.head, read.answered, read.failed)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: read %s %s again: %v\n", read.head.repo, read.head.sha, err)
			r.failed = true
			outcome = backfillNotWhole
		}
		switch outcome {
		case backfillNotWhole:
			notWhole++
		case backfillRunning:
			running++
		case backfillNoCI:
			noCI++
		}
	}
	held, err := stillHeld(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: count the open heads still held: %v\n", err)
		return 1
	}
	r.stillHeld = held
	r.writeLastLine(len(reads), notWhole, running, noCI)
	for _, inst := range r.installations {
		if inst.refused || inst.stopped() != nil {
			r.failed = true
		}
	}
	if r.failed {
		return 1
	}
	if !r.statusesOnly && r.listed > 0 && notWhole == 0 && held == 0 && r.unreached == 0 && r.capped == 0 {
		if err := cievents.RecordFullBackfill(ctx, r.pool, generation, r.lane.durable); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: record full backfill completion: %v\n", err)
			return 1
		}
	}
	return 0
}

// owners are the run's installations' owners, sorted.
func (r *ciBackfillRun) owners() []string {
	owners := make([]string, 0, len(r.installations))
	for owner := range r.installations {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
}

// allow reads inst's limit from GET /rate_limit with the token of h's repository, inside the
// window, and computes its allowance: 40 % of the limit less its reading. An allowance of zero or
// less refuses the installation, which the run then sends nothing more for. A token GitHub does
// not mint, or a limit it does not answer, stops the installation. allow answers an error only
// where the run cannot go on, its context ended.
func (r *ciBackfillRun) allow(ctx context.Context, inst *backfillInstallation, h backfillHead) error {
	if err := r.pace.open(ctx); err != nil {
		return err
	}
	owner, name, _ := strings.Cut(h.repo, "/")
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		inst.halt(fmt.Errorf("ci-backfill: %s: mint the installation's token: %w", inst.owner, err))
		fmt.Fprintf(r.err, "%v\n", inst.stopped())
		return ctx.Err()
	}
	r.wire.register(token, inst)
	_, status, header, err := r.github.Read(ctx, token, "/rate_limit")
	switch {
	case inst.stopped() != nil:
	case err != nil:
		inst.halt(fmt.Errorf("ci-backfill: %s: read GET /rate_limit: %w", inst.owner, err))
	case status != 200:
		inst.halt(fmt.Errorf("ci-backfill: %s: GET /rate_limit answered %d", inst.owner, status))
	default:
		_, err := fmt.Sscan(header.Get("X-RateLimit-Limit"), &inst.limit)
		if err != nil || inst.limit <= 0 {
			inst.halt(fmt.Errorf("ci-backfill: %s: GET /rate_limit answered the limit %q", inst.owner, header.Get("X-RateLimit-Limit")))
		}
	}
	if cause := inst.stopped(); cause != nil {
		fmt.Fprintf(r.err, "%v\n", cause)
		return ctx.Err()
	}
	inst.allowance = inst.limit*backfillShare/100 - inst.reading
	if inst.allowance <= 0 {
		inst.refused = true
		fmt.Fprintf(r.out, "ci-backfill: %s: refused: %d %% of the limit %d less the reading %d leaves an allowance of %d, so the run reads none of its %d heads\n",
			inst.owner, backfillShare, inst.limit, inst.reading, inst.allowance, inst.heads)
	}
	return nil
}

// readHead reads h, inside the window and inst's allowance: with the full backfill its check runs,
// suites and workflow runs, then its status list until every context the record holds at h has been
// seen, and publishes each object it read as its own cold-start answer, each status context's
// newest status alone. Every answer carries the stream's last sequence and epoch when the read of
// h began, and the run's start as its read time.
//
// A head of the lane's start set that no backfill read has covered (cievents.GapLaneStart, INFRA-7179
// spec v23) is read whole: with the full backfill, its status list to the list's end (no next page)
// within backfillStatusPages, whatever contexts the record holds. Where every list was read to its
// end and every answer was stored, the run then publishes the head's lane_start_cover answer, last,
// naming each answer's message id, so the intake clears the head's mark once each is applied. A
// cut, a failed page or a failed publish publishes no cover, and the head stays not whole;
// --statuses-only publishes none.
func (r *ciBackfillRun) readHead(ctx context.Context, inst *backfillInstallation, h backfillHead) backfillRead {
	read := backfillRead{head: h}
	activation, err := laneStartOwed(ctx, r.pool, h)
	if err != nil {
		read.failed, r.failed = true, true
		fmt.Fprintf(r.err, "ci-backfill: %s %s: read the lane's mark: %v\n", h.repo, h.sha, err)
		return read
	}
	cold := activation > 0 && !r.statusesOnly
	var components []string
	fail := func(what string, err error) backfillRead {
		fmt.Fprintf(r.err, "ci-backfill: %s %s: %s: %v\n", h.repo, h.sha, what, err)
		read.failed, r.failed = true, true
		return read
	}
	owner, name, _ := strings.Cut(h.repo, "/")
	seq, epoch, err := r.lane.boundary(ctx)
	if err != nil {
		return fail("read the stream's boundary", err)
	}
	if err := r.pace.open(ctx); err != nil {
		return fail("wait for the window", err)
	}
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return fail("mint the installation's token", err)
	}
	r.wire.register(token, inst)
	subject := contracts.GithubCIRepairSubject(owner, name)
	publish := func(object lanerepair.Object, body json.RawMessage) error {
		answer := lanerepair.Answer{Kind: object.Kind, ID: object.ID, Status: 200, Phase: contracts.RepairPhaseObject, Body: body}
		answered := lanerepair.Read{Object: object, Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started, Answers: []lanerepair.Answer{answer}}
		last, ids, err := r.lane.publish(ctx, subject, answered, lanerepair.Fields{Reason: contracts.RepairColdStart})
		components = append(components, ids...)
		if err != nil {
			return err
		}
		r.published++
		read.answered++
		r.lastSeq, r.lastEpoch = max(r.lastSeq, last), epoch
		return nil
	}
	ready := func() error { return r.pace.ready(ctx, inst) }
	if !r.statusesOnly {
		for _, list := range backfillLists {
			err := r.github.ReadListPages(ctx, token, list.path(owner, name, h.sha), backfillPerPage, 0, githubapp.PollResponseLimit, ready,
				func(page []byte) (bool, error) {
					objects, err := listedObjects(page, list.member)
					if err != nil {
						return false, err
					}
					for _, object := range objects {
						if err := publish(lanerepair.Object{Kind: list.kind, Repo: h.repo, HeadSHA: h.sha, ID: object.id}, object.body); err != nil {
							return false, fmt.Errorf("publish %s %d: %w", list.kind, object.id, err)
						}
					}
					return false, nil
				})
			if err != nil {
				return fail("read the "+list.member, err)
			}
		}
	}
	want, err := heldContexts(ctx, r.pool, h)
	if err != nil {
		return fail("read the contexts the record holds", err)
	}
	if cold {
		// No context to stop at: the list is read to its end, or to backfillStatusPages.
		want = nil
	}
	statuses, end, listErr := r.github.CommitStatusList(ctx, token, owner, name, h.sha, want, backfillStatusPages, func() { _ = ready() })
	// The list is newest first: the first status of a context is its newest, the one status of it
	// the run publishes.
	seen := map[string]bool{}
	for i := range statuses {
		held := statuses[i].GetContext()
		if seen[held] {
			continue
		}
		seen[held] = true
		body, err := statusAnswerBody(statuses[i])
		if err != nil {
			return fail("encode the status of "+held, err)
		}
		if err := publish(lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: h.repo, HeadSHA: h.sha, Name: held}, body); err != nil {
			return fail("publish the status of "+held, err)
		}
	}
	everySeen := len(want) > 0
	for held := range want {
		everySeen = everySeen && seen[held]
	}
	if !end && !everySeen {
		for held := range want {
			if !seen[held] {
				r.unreached++
			}
		}
		if listErr == nil {
			r.capped++
		}
	}
	if listErr != nil {
		return fail("read the status list", listErr)
	}
	if cold && end {
		if err := r.publishCover(ctx, subject, h, seq, epoch, activation, components); err != nil {
			return fail("publish the lane_start_cover answer", err)
		}
		read.covered = true
		r.covered++
	}
	return read
}

// ciBackfillWait is how long after the latest activation's time a run may start, by the database's
// clock, strictly (INFRA-7179 spec v26): so its listing includes the heads pushed within the
// activation's 5-minute margin.
const ciBackfillWait = 10 * time.Minute

// laneAdmits refuses a run, full or --statuses-only, before the CI lane's first activation, while
// its latest control is a suspension, and until the database's clock is more than ciBackfillWait
// past the latest activation's time.
func laneAdmits(ctx context.Context, pool *store.Pool) (int64, error) {
	var generation int64
	var op string
	var activated *time.Time
	var now time.Time
	err := pool.QueryRow(ctx, `select coalesce((select generation from ci_lane_controls order by generation desc limit 1), 0),
		coalesce((select op from ci_lane_controls order by generation desc limit 1), ''),
		(select recorded_at from ci_lane_controls where op = 'activate' order by generation desc limit 1), clock_timestamp()`).
		Scan(&generation, &op, &activated, &now)
	switch {
	case err != nil:
		return 0, fmt.Errorf("read the CI lane's state: %w", err)
	case activated == nil:
		return 0, errors.New("no activation of the CI lane is recorded: record one with `envoy-dispatch ci-lane activate` first")
	case op == contracts.LaneSuspend:
		return 0, errors.New("the CI lane is suspended: record its activation with `envoy-dispatch ci-lane activate` first")
	case !now.After(activated.Add(ciBackfillWait)):
		return 0, fmt.Errorf("the CI lane was activated at %s by the database's clock, which reads %s; a run starts more than %s after the activation, after %s",
			activated.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339), ciBackfillWait, activated.Add(ciBackfillWait).UTC().Format(time.RFC3339))
	}
	return generation, nil
}

// stillHeld counts the open pull requests' current heads that the lane's activation rule still
// holds (cievents.GapHeadBeforeActivation or GapBeforeActivation), whether the run listed them or
// not: each reads unread with the rule named until a later run reads it or a newer fact clears it.
func stillHeld(ctx context.Context, pool *store.Pool) (int, error) {
	rows, err := pool.Query(ctx, `select distinct lower(repo), head_sha from pull_request_heads where state = 'open'`)
	if err != nil {
		return 0, err
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backfillHead, error) {
		var h backfillHead
		return h, row.Scan(&h.repo, &h.sha)
	})
	if err != nil {
		return 0, err
	}
	held := 0
	for _, h := range heads {
		head, err := cievents.Read(ctx, pool, h.repo, h.sha)
		if err != nil {
			return 0, err
		}
		if slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
			return gap.Reason == cievents.GapHeadBeforeActivation || gap.Reason == cievents.GapBeforeActivation
		}) {
			held++
		}
	}
	return held, nil
}

// laneStartOwed answers the generation of the latest activation where an activation marked h and no
// backfill read has covered it (cievents.GapLaneStart), and 0 otherwise: before any activation,
// while the lane is suspended, or where h holds no uncovered mark. It reads the generation before
// the head, so the activation is applied before the read's boundary is taken.
func laneStartOwed(ctx context.Context, pool *store.Pool, h backfillHead) (int64, error) {
	var activation int64
	if err := pool.QueryRow(ctx, `select coalesce(max(generation), 0) from ci_lane_controls where op = 'activate'`).Scan(&activation); err != nil {
		return 0, err
	}
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return 0, err
	}
	if !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapBeforeActivation || gap.Reason == cievents.GapHeadBeforeActivation
	}) {
		return 0, nil
	}
	return activation, nil
}

// publishCover publishes h's lane_start_cover answer (contracts.LaneStartCover) after every other
// answer of its read: of activation, complete, naming components, the message ids of those answers,
// with the read's boundary (seq, epoch) and the run's start as its read time.
func (r *ciBackfillRun) publishCover(ctx context.Context, subject string, h backfillHead, seq uint64, epoch, activation int64, components []string) error {
	body, err := json.Marshal(contracts.LaneStartCover{Activation: activation, Complete: true, Components: slices.Clip(components)})
	if err != nil {
		return err
	}
	cover := lanerepair.Read{
		Object:   lanerepair.Object{Kind: contracts.GithubLaneStartCoverKind, Repo: h.repo, HeadSHA: h.sha, Name: h.sha},
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started,
		Answers: []lanerepair.Answer{{Kind: contracts.GithubLaneStartCoverKind, Status: 200, Phase: contracts.RepairPhaseObject, Body: body}},
	}
	last, _, err := r.lane.publish(ctx, subject, cover, lanerepair.Fields{Reason: contracts.RepairColdStart})
	if err != nil {
		return err
	}
	r.published++
	r.lastSeq, r.lastEpoch = max(r.lastSeq, last), epoch
	return nil
}

// listedObject is one object of a list's page: its id and its body as GitHub answered it, byte for
// byte.
type listedObject struct {
	id   int64
	body json.RawMessage
}

// listedObjects are the objects of page, a list's answer that holds them under member.
func listedObjects(page []byte, member string) ([]listedObject, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(page, &answer); err != nil {
		return nil, fmt.Errorf("decode the page: %w", err)
	}
	raw, held := answer[member]
	if !held {
		return nil, fmt.Errorf("the page holds no %s", member)
	}
	var bodies []json.RawMessage
	if err := json.Unmarshal(raw, &bodies); err != nil {
		return nil, fmt.Errorf("decode the page's %s: %w", member, err)
	}
	objects := make([]listedObject, 0, len(bodies))
	for i, body := range bodies {
		var named struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(body, &named); err != nil || named.ID <= 0 {
			return nil, fmt.Errorf("the page's %s holds an object %d with no id", member, i+1)
		}
		objects = append(objects, listedObject{id: named.ID, body: body})
	}
	return objects, nil
}

// awaitApplied waits until the CI intake's applied position passes the stream sequence of the
// run's last publish, read once a second on the wall clock, since the intake is another process.
// It says once a minute what it waits for. A position on a later stream epoch than the run's means
// the stream was created again and lost what the run published, which ends the wait.
func (r *ciBackfillRun) awaitApplied(ctx context.Context) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	said := time.Now()
	for {
		var seq int64
		var epoch *int64
		err := r.pool.QueryRow(ctx, `select last_applied_seq, stream_epoch from ci_event_positions where durable = $1 and worker = 0`,
			r.lane.durable).Scan(&seq, &epoch)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		case epoch != nil && *epoch > r.lastEpoch:
			return fmt.Errorf("the intake's position is on stream epoch %d, after the epoch %d the run published on", *epoch, r.lastEpoch)
		case epoch != nil && *epoch == r.lastEpoch && uint64(seq) >= r.lastSeq:
			return nil
		}
		if time.Since(said) >= time.Minute {
			fmt.Fprintf(r.out, "ci-backfill: waiting for the CI intake to apply stream sequence %d (applied %d)\n", r.lastSeq, seq)
			said = time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// writeLastLine writes the run's last line: its counts, then the window and each installation's
// reading, limit and allowance.
func (r *ciBackfillRun) writeLastLine(read, notWhole, running, noCI int) {
	last := "none"
	if at, sent := r.wire.lastCall(); sent {
		last = at.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(r.out, "ci-backfill: started %s, last call %s, %d heads listed, %d heads read, %d heads whole before read, "+
		"%d heads covered after the activation, %d open heads still held, %d objects published, %d GitHub calls, "+
		"%d heads still not whole, %d heads whose only gaps are suites running now, %d heads GitHub holds no CI for, "+
		"%d status contexts the list did not reach, %d heads whose status list stopped at %d pages; window %s",
		r.started.Format(time.RFC3339), last, r.listed, read, r.wholeBefore, r.covered, r.stillHeld, r.published, r.calls(),
		notWhole, running, noCI, r.unreached, r.capped, backfillStatusPages, r.pace.window)
	for _, owner := range r.owners() {
		inst := r.installations[owner]
		fmt.Fprintf(r.out, "; %s: reading %d, limit %d, allowance %d", owner, inst.reading, inst.limit, inst.allowance)
		switch {
		case inst.refused:
			fmt.Fprint(r.out, ", refused")
		case inst.stopped() != nil:
			fmt.Fprint(r.out, ", stopped")
		}
		if inst.unread > 0 {
			fmt.Fprintf(r.out, ", %d heads not read", inst.unread)
		}
	}
	fmt.Fprintln(r.out)
}

// statusAnswerBody is the body of the one status answer the backfill publishes for status, a status
// of the commit's status list (contracts.StatusListAnswerBody), with the creator GitHub lists left
// out: the record keeps none.
func statusAnswerBody(status github.RepoStatus) (json.RawMessage, error) {
	encoded, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		return nil, err
	}
	delete(fields, "creator")
	return contracts.StatusListAnswerBody([]map[string]any{fields}), nil
}
