package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	statusesOnly bool
	calls        func() int64
	out, err     io.Writer

	started       time.Time
	installations map[string]*backfillInstallation
	listed        int
	stillHeld     int
	read          int
	notWhole      int
	running       int
	noCI          int
	notFound      int

	covered, wholeBefore, unreached, capped atomic.Int64
	failed                                  atomic.Bool

	mu        sync.Mutex
	published int
	unsettled []backfillRead
	lastSeq   uint64
	lastEpoch int64
}

type backfillOutput struct {
	mu *sync.Mutex
	to io.Writer
}

func (o backfillOutput) Write(line []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.to.Write(line)
}

type backfillRead struct {
	head     backfillHead
	answered int
	failed   bool
	notFound bool
	covered  bool
}

func (r *ciBackfillRun) run(ctx context.Context) int {
	var readers sync.WaitGroup
	defer readers.Wait()
	ctx, stop := context.WithCancel(githubrate.WithCaller(ctx, ciBackfillCaller))
	defer stop()
	var lines sync.Mutex
	r.out, r.err = backfillOutput{&lines, r.out}, backfillOutput{&lines, r.err}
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
	for _, h := range heads {
		inst := r.installations[h.owner()]
		if inst == nil {
			inst = &backfillInstallation{owner: h.owner()}
			r.installations[inst.owner] = inst
		}
		if h.open {
			inst.open = append(inst.open, h)
		} else {
			inst.later = append(inst.later, h)
		}
	}
	var openHeads sync.WaitGroup
	var unread atomic.Int64
	for _, inst := range r.installations {
		openHeads.Add(1)
		readers.Go(func() {
			unread.Add(r.readHeads(ctx, inst, inst.open))
			openHeads.Done()
			r.readHeads(ctx, inst, inst.later)
		})
	}
	openHeads.Wait()
	if err := r.settle(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	switch {
	case r.statusesOnly || r.listed == 0:
	case unread.Load() > 0:
		fmt.Fprintf(r.err, "ci-backfill: not complete: %d heads of open pull requests were not read, so this run records no full backfill\n", unread.Load())
	default:
		if err := cievents.RecordFullBackfill(ctx, r.pool, generation, r.lane.durable); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: record full backfill completion: %v\n", err)
			return 1
		}
		fmt.Fprintf(r.out, "ci-backfill: complete: every head of an open pull request is read, and `ci-lane serve --generation %d` is permitted; the run goes on with the other heads\n", generation)
	}
	readers.Wait()
	if err := r.settle(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	held, err := stillHeld(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: count the open heads still held: %v\n", err)
		return 1
	}
	r.stillHeld = held
	r.writeLastLine()
	if r.failed.Load() {
		return 1
	}
	return 0
}

func (r *ciBackfillRun) readHeads(ctx context.Context, inst *backfillInstallation, heads []backfillHead) (unread int64) {
	for _, h := range heads {
		if inst.stopped() == nil && r.streamRoom(ctx, inst) != nil {
			fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", inst.stopped(), inst.owner)
		}
		if inst.stopped() != nil {
			r.failed.Store(true)
			inst.unread++
			unread++
			continue
		}
		owed, err := backfillOwed(ctx, r.pool, h, r.statusesOnly)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: judge %s %s: %v\n", h.repo, h.sha, err)
			r.failed.Store(true)
			unread++
			continue
		}
		if !owed {
			r.wholeBefore.Add(1)
			fmt.Fprintf(r.out, "ci-backfill: head whole before read: %s %s\n", h.repo, h.sha)
			continue
		}
		read := r.readHead(ctx, inst, h)
		r.mu.Lock()
		r.unsettled = append(r.unsettled, read)
		r.mu.Unlock()
		if read.failed {
			unread++
		}
		if cause := inst.stopped(); cause != nil {
			r.failed.Store(true)
			fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", cause, inst.owner)
		}
	}
	return unread
}

func (r *ciBackfillRun) settle(ctx context.Context) error {
	r.mu.Lock()
	reads, published, seq, epoch := r.unsettled, r.published, r.lastSeq, r.lastEpoch
	r.unsettled = nil
	r.mu.Unlock()
	if published > 0 {
		if err := r.awaitApplied(ctx, seq, epoch); err != nil {
			return fmt.Errorf("wait for the CI intake to apply the run's answers: %w", err)
		}
	}
	for _, read := range reads {
		outcome, err := judgeBackfilled(ctx, r.pool, read.head, read.answered, read.failed)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: read %s %s again: %v\n", read.head.repo, read.head.sha, err)
			r.failed.Store(true)
			outcome = backfillNotWhole
		}
		if read.notFound {
			r.notFound++
		}
		switch outcome {
		case backfillNotWhole:
			r.notWhole++
			fmt.Fprintf(r.out, "ci-backfill: head still not whole: %s %s\n", read.head.repo, read.head.sha)
		case backfillRunning:
			r.running++
		case backfillNoCI:
			if !read.notFound {
				r.noCI++
			}
		}
	}
	r.read += len(reads)
	return nil
}

var errBackfillStreamChanged = errors.New("the stream changed while the backfill published answers")

func (r *ciBackfillRun) onEpoch(epoch int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastEpoch != 0 && epoch != r.lastEpoch {
		return errBackfillStreamChanged
	}
	return nil
}

func (r *ciBackfillRun) sent(seq uint64, epoch int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastEpoch != 0 && epoch != r.lastEpoch {
		return errBackfillStreamChanged
	}
	r.published++
	r.lastSeq, r.lastEpoch = max(r.lastSeq, seq), epoch
	return nil
}

func answeredNotFound(err error, sha string, listed bool) bool {
	if errors.Is(err, githubapp.ErrNoInstallation) {
		return true
	}
	refusal, refused := errors.AsType[*githubapp.StatusError](err)
	if !refused {
		return false
	}
	named, noCommit := refusal.NoCommit()
	return refusal.Status == http.StatusNotFound || noCommit && named == sha && !listed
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
		read.failed = true
		r.failed.Store(true)
		fmt.Fprintf(r.err, "ci-backfill: %s %s: read the lane's mark: %v\n", h.repo, h.sha, err)
		return read
	}
	cold := activation > 0 && !r.statusesOnly
	var components []string
	listed := false
	fail := func(what string, err error) backfillRead {
		if answeredNotFound(err, h.sha, listed) {
			read.notFound = true
			fmt.Fprintf(r.out, "ci-backfill: GitHub answers not found: %s %s: %s: %v\n", h.repo, h.sha, what, err)
			return read
		}
		fmt.Fprintf(r.err, "ci-backfill: %s %s: %s: %v\n", h.repo, h.sha, what, err)
		read.failed = true
		r.failed.Store(true)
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
	if err := r.onEpoch(answerEpoch); err != nil {
		return fail("read the notification boundary", err)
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
		answer := lanerepair.Answer{Kind: object.Kind, ID: object.ID, Status: 200, Body: body}
		answered := lanerepair.Read{Object: object, Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started, Answers: []lanerepair.Answer{answer}}
		last, ids, err := r.lane.publish(ctx, subject, answered, lanerepair.Fields{Reason: contracts.RepairColdStart})
		components = append(components, ids...)
		if err != nil {
			return err
		}
		read.answered++
		return r.sent(last, answerEpoch)
	}
	ready := func() error {
		if err := r.pace.ready(ctx, inst, h); err != nil {
			return err
		}
		return r.streamRoom(ctx, inst)
	}
	if !r.statusesOnly {
		for _, list := range backfillLists {
			err := r.github.ReadListPages(ctx, token, list.path(owner, name, h.sha), backfillPerPage, 0, githubapp.PollResponseLimit, ready,
				func(page []byte) (bool, error) {
					listed = true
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
	listed = listed || len(statuses) > 0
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
				r.unreached.Add(1)
			}
		}
		if listErr == nil {
			r.capped.Add(1)
			fmt.Fprintf(r.out, "ci-backfill: head's status list stopped at %d pages: %s %s\n", backfillStatusPages, h.repo, h.sha)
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
		r.covered.Add(1)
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
	return r.sent(last, epoch)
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

func (r *ciBackfillRun) awaitApplied(ctx context.Context, lastSeq uint64, lastEpoch int64) error {
	_, epoch, err := r.lane.answerBoundary(ctx)
	if err != nil {
		return err
	}
	if epoch != lastEpoch {
		return fmt.Errorf("the notification stream is on epoch %d, not the epoch %d the run published on", epoch, lastEpoch)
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
		case epoch != nil && *epoch > lastEpoch:
			return fmt.Errorf("the intake's position is on stream epoch %d, after the epoch %d the run published on", *epoch, lastEpoch)
		case epoch != nil && *epoch == lastEpoch && uint64(seq) >= lastSeq:
			return nil
		}
		if time.Since(said) >= time.Minute {
			fmt.Fprintf(r.out, "ci-backfill: waiting for the CI intake to apply stream sequence %d (applied %d)\n", lastSeq, seq)
			said = time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *ciBackfillRun) writeLastLine() {
	last := "none"
	if at, sent := r.wire.lastCall(); sent {
		last = at.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(r.out, "ci-backfill: started %s, last call %s, %d heads listed, %d heads read, %d heads whole before read, "+
		"%d heads covered after the activation, %d open heads still held, %d objects published, %d GitHub calls, "+
		"%d heads still not whole, %d heads whose only gaps are suites running now, %d heads GitHub holds no CI for, %d heads GitHub answers not found for, "+
		"%d status contexts the list did not reach, %d heads whose status list stopped at %d pages; window %s",
		r.started.Format(time.RFC3339), last, r.listed, r.read, r.wholeBefore.Load(), r.covered.Load(), r.stillHeld, r.published, r.calls(),
		r.notWhole, r.running, r.noCI, r.notFound, r.unreached.Load(), r.capped.Load(), backfillStatusPages, r.pace.window)
	for _, owner := range slices.Sorted(maps.Keys(r.installations)) {
		inst := r.installations[owner]
		fmt.Fprintf(r.out, "; %s: limit %d", owner, inst.limit)
		if inst.stopped() != nil {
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
