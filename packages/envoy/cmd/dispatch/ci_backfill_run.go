package main

import (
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

const ciBackfillCaller = "ci_backfill"

const backfillStatusPages = 10

const backfillPerPage = 100

type backfillLane struct {
	copyBoundary   func(ctx context.Context) (seq uint64, epoch int64, err error)
	answerBoundary func(ctx context.Context) (seq uint64, epoch int64, err error)
	publish        func(ctx context.Context, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error)
	fill           func(ctx context.Context) (lanerepair.StreamFill, error)
	durable        string
}

type backfillList struct {
	kind, member string
	path         func(owner, name, sha string) string
}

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

type ciBackfillRun struct {
	pool         *store.Pool
	github       *githubapp.Client
	wire         *backfillWire
	pace         *backfillPace
	lane         backfillLane
	readings     steadyHours
	statusesOnly bool
	calls        func() int64
	out, err     io.Writer

	started          time.Time
	installations    map[string]*backfillInstallation
	uninstalledRepos map[string]bool
	listed           int
	covered          int
	stillHeld        int
	wholeBefore      int
	published        int
	unreached        int
	capped           int
	lastSeq          uint64
	lastEpoch        int64
	failed           bool
}

type backfillRead struct {
	head     backfillHead
	answered int
	failed   bool
	covered  bool
}

func (r *ciBackfillRun) run(ctx context.Context) int {
	ctx = githubrate.WithCaller(ctx, ciBackfillCaller)
	generation, err := laneAdmits(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 2
	}
	r.started = r.pace.clock.Now().UTC()
	selection, err := listBackfillHeads(ctx, r.pool, r.statusesOnly, r.started)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	r.listed = selection.listed
	heads := selection.owed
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
	r.uninstalledRepos = map[string]bool{}
	for _, owner := range r.owners() {
		first := heads[slices.IndexFunc(heads, func(h backfillHead) bool { return h.owner() == owner })]
		if err := r.allow(ctx, r.installations[owner], first); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
			return 1
		}
	}
	var reads []backfillRead
	for _, h := range heads {
		repo := strings.ToLower(h.repo)
		if r.uninstalledRepos[repo] {
			continue
		}
		inst := r.installations[h.owner()]
		if !inst.refused && inst.stopped() == nil && r.streamRoom(ctx, inst) != nil {
			fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", inst.stopped(), inst.owner)
		}
		if inst.refused || inst.stopped() != nil {
			inst.unread++
			continue
		}
		owed, whole, err := backfillOwed(ctx, r.pool, h, r.statusesOnly)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: judge %s %s: %v\n", h.repo, h.sha, err)
			r.failed = true
			continue
		}
		if !owed {
			if whole {
				selection.verified[repo] = true
			}
			r.wholeBefore++
			fmt.Fprintf(r.out, "ci-backfill: head whole before read: %s %s\n", h.repo, h.sha)
			continue
		}
		read := r.readHead(ctx, inst, h)
		if !r.uninstalledRepos[repo] {
			reads = append(reads, read)
		}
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
		if !read.failed && outcome != backfillNotWhole {
			selection.verified[strings.ToLower(read.head.repo)] = true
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
	held, err := stillHeld(ctx, r.pool, r.uninstalledRepos)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: count the open heads still held: %v\n", err)
		return 1
	}
	r.stillHeld = held
	var unresolvedOwner bool
	for _, inst := range r.installations {
		cause := inst.stopped()
		if errors.Is(cause, githubapp.ErrNoInstallation) {
			unresolvedOwner = unresolvedOwner || inst.unread > 0
		} else if inst.refused || cause != nil {
			r.failed = true
		}
	}
	var verified bool
	for repo := range selection.verified {
		if !r.uninstalledRepos[repo] {
			verified = true
			break
		}
	}
	unknown := !r.statusesOnly && (!verified || unresolvedOwner)
	if !r.failed && unknown {
		if !verified {
			fmt.Fprintln(r.out, "ci-backfill: full backfill UNKNOWN because no eligible head was verified")
		} else {
			fmt.Fprintln(r.out, "ci-backfill: full backfill UNKNOWN because repositories remain unchecked after an owner's first lookup found no installation")
		}
	}
	r.writeLastLine(len(reads), notWhole, running, noCI)
	if r.failed {
		return 1
	}
	if !r.statusesOnly && !unknown && notWhole == 0 && held == 0 && r.unreached == 0 && r.capped == 0 {
		if err := cievents.RecordFullBackfill(ctx, r.pool, generation, r.lane.durable); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: record full backfill completion: %v\n", err)
			return 1
		}
	}
	return 0
}

func (r *ciBackfillRun) skipUninstalled(h backfillHead, err error) bool {
	if !errors.Is(err, githubapp.ErrNoInstallation) {
		return false
	}
	r.uninstalledRepos[strings.ToLower(h.repo)] = true
	fmt.Fprintf(r.out, "ci-backfill: skip %s because the GitHub App has no installation there\n", h.repo)
	return true
}

func (r *ciBackfillRun) owners() []string {
	owners := make([]string, 0, len(r.installations))
	for owner := range r.installations {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
}

func (r *ciBackfillRun) allow(ctx context.Context, inst *backfillInstallation, h backfillHead) error {
	if err := r.pace.open(ctx); err != nil {
		return err
	}
	owner, name, _ := strings.Cut(h.repo, "/")
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		if r.skipUninstalled(h, err) {
			inst.halt(err)
			return ctx.Err()
		}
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

func (r *ciBackfillRun) streamRoom(ctx context.Context, inst *backfillInstallation) error {
	fill, err := r.lane.fill(ctx)
	switch {
	case err != nil:
		inst.halt(fmt.Errorf("ci-backfill: %s: %w", inst.owner, err))
	case fill.Reached(backfillStreamCeiling):
		inst.halt(fmt.Errorf("ci-backfill: %s: the stream of the answers holds %d of its %d bytes, and a backfill stops at %d %%",
			inst.owner, fill.Bytes, fill.Limit, backfillStreamCeiling))
	}
	return inst.stopped()
}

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
	seq, epoch, err := r.lane.copyBoundary(ctx)
	if err != nil {
		return fail("read the copy boundary", err)
	}
	// A cover proves that its read started after an activation on the notification stream.
	// Component answers instead carry the copy boundary used to compare GitHub evidence.
	answerSeq, answerEpoch, err := r.lane.answerBoundary(ctx)
	if err != nil {
		return fail("read the notification boundary", err)
	}
	if r.lastEpoch != 0 && answerEpoch != r.lastEpoch {
		return fail("read the notification boundary", errors.New("the stream changed while the backfill published answers"))
	}
	if err := r.pace.open(ctx); err != nil {
		return fail("wait for the window", err)
	}
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		if r.skipUninstalled(h, err) {
			return read
		}
		return fail("mint the installation's token", err)
	}
	r.wire.register(token, inst)
	subject := contracts.GithubCIRepairSubject(owner, name)
	publish := func(object lanerepair.Object, body json.RawMessage) error {
		answer := lanerepair.Answer{Kind: object.Kind, ID: object.ID, Status: 200, Body: body}
		answered := lanerepair.Read{Object: object, Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started, Answers: []lanerepair.Answer{answer}}
		last, ids, err := r.lane.publish(ctx, subject, answered, lanerepair.Fields{Reason: contracts.RepairColdStart})
		components = append(components, ids...)
		if err != nil {
			return err
		}
		r.published++
		read.answered++
		r.lastSeq, r.lastEpoch = max(r.lastSeq, last), answerEpoch
		return nil
	}
	ready := func() error {
		if err := r.pace.ready(ctx, inst); err != nil {
			return err
		}
		return r.streamRoom(ctx, inst)
	}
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
		want = nil
	}
	statuses, end, listErr := r.github.CommitStatusList(ctx, token, owner, name, h.sha, want, backfillStatusPages, func() { _ = ready() })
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
		if err := r.publishCover(ctx, subject, h, answerSeq, answerEpoch, activation, components); err != nil {
			return fail("publish the lane_start_cover answer", err)
		}
		read.covered = true
		r.covered++
	}
	return read
}

const ciBackfillWait = 10 * time.Minute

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

const stillHeldHeads = `select distinct lower(repo), head_sha from pull_request_heads where state = 'open'`

func stillHeld(ctx context.Context, pool *store.Pool, uninstalledRepos map[string]bool) (int, error) {
	rows, err := pool.Query(ctx, stillHeldHeads)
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
		if uninstalledRepos[h.repo] {
			continue
		}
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

func (r *ciBackfillRun) publishCover(ctx context.Context, subject string, h backfillHead, seq uint64, epoch, activation int64, components []string) error {
	body, err := json.Marshal(contracts.LaneStartCover{Activation: activation, Complete: true, Components: slices.Clip(components)})
	if err != nil {
		return err
	}
	cover := lanerepair.Read{
		Object:   lanerepair.Object{Kind: contracts.GithubLaneStartCoverKind, Repo: h.repo, HeadSHA: h.sha, Name: h.sha},
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started,
		Answers: []lanerepair.Answer{{Kind: contracts.GithubLaneStartCoverKind, Status: 200, Body: body}},
	}
	last, _, err := r.lane.publish(ctx, subject, cover, lanerepair.Fields{Reason: contracts.RepairColdStart})
	if err != nil {
		return err
	}
	r.published++
	r.lastSeq, r.lastEpoch = max(r.lastSeq, last), epoch
	return nil
}

type listedObject struct {
	id   int64
	body json.RawMessage
}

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

func (r *ciBackfillRun) awaitApplied(ctx context.Context) error {
	_, epoch, err := r.lane.answerBoundary(ctx)
	if err != nil {
		return err
	}
	if epoch != r.lastEpoch {
		return fmt.Errorf("the notification stream is on epoch %d, not the epoch %d the run published on", epoch, r.lastEpoch)
	}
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
		case errors.Is(inst.stopped(), githubapp.ErrNoInstallation):
			fmt.Fprint(r.out, ", no installation for first repository")
		case inst.stopped() != nil:
			fmt.Fprint(r.out, ", stopped")
		}
		if inst.unread > 0 {
			fmt.Fprintf(r.out, ", %d heads not read", inst.unread)
		}
	}
	fmt.Fprintln(r.out)
}

func statusAnswerBody(status github.RepoStatus) (json.RawMessage, error) {
	encoded, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var entry contracts.StatusListEntry
	if err := json.Unmarshal(encoded, &entry); err != nil {
		return nil, err
	}
	return contracts.StatusListAnswerBody([]contracts.StatusListEntry{entry}), nil
}
