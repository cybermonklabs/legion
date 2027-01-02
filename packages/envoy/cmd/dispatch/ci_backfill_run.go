package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const ciBackfillCaller = "ci_backfill"

const backfillStatusPages = 10

const backfillPerPage = 100

type backfillLane struct {
	copyBoundary func(ctx context.Context) (seq uint64, epoch int64, err error)
	publish      func(ctx context.Context, room backfillRoom, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error)
	stream       func(ctx context.Context) (bus.NotificationStreamState, error)
	eventStore   func(ctx context.Context) (bus.CIConsumerState, error)
	durable      string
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
	pool     *store.Pool
	github   *githubapp.Client
	wire     *backfillWire
	pace     *backfillPace
	lane     backfillLane
	scope    backfillScope
	onlyHead *backfillHead
	calls    func() int64
	out, err io.Writer

	noEventStore bool

	started       time.Time
	activation    int64
	installations map[string]*backfillInstallation
	listed        int
	stillHeld     int
	read          int
	notWhole      int
	running       int
	noCI          int
	open, merged  neededCount
	unnamed       []string
	gate          eventStoreGate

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
	head             backfillHead
	answered         int
	failed, notFound bool
}

type neededCount struct{ listed, unread, notWhole, running int }

func (r *ciBackfillRun) countNeeded(h backfillHead, count func(*neededCount)) {
	if h.open {
		count(&r.open)
	}
	if h.newestMerge {
		count(&r.merged)
	}
}

func (r *ciBackfillRun) run(ctx context.Context) int {
	if r.scope == backfillNeededByOpen {
		serving, err := cievents.Serving(ctx, r.pool)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: read whether Dispatch answers from its CI record: %v\n", err)
			return 1
		}
		if !serving {
			fmt.Fprintln(r.out, "ci-backfill: Dispatch does not answer from its CI record yet, so this run reads nothing")
			return 0
		}
	}
	generation, err := laneAdmits(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 2
	}
	r.activation = generation
	release, err := lockBackfill(ctx, r.pool)
	switch {
	case errors.Is(err, errAnotherBackfill) && r.scope == backfillNeededByOpen:
		fmt.Fprintf(r.out, "ci-backfill: %v\n", err)
		return 0
	case errors.Is(err, errAnotherBackfill):
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 2
	case err != nil:
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	defer release()
	return r.readAndPublish(ctx)
}

var errAnotherBackfill = errors.New("another backfill runs, so this run reads nothing")

func lockBackfill(ctx context.Context, pool *store.Pool) (release func(), err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the backfill's lock: %w", err)
	}
	lock := advisorystore.LockDutyLease("ci-backfill")
	held, err := lock.Try(ctx, conn)
	if err != nil || !held {
		conn.Release()
		if err != nil {
			return nil, fmt.Errorf("take the backfill's lock: %w", err)
		}
		return nil, errAnotherBackfill
	}
	return func() {
		if err := duty.FreeSessionUnlock(conn, lock.Unlock()); err != nil {
			slog.Warn("dispatch: free the lock of the CI backfill", "error", err)
		}
	}, nil
}

func (r *ciBackfillRun) readAndPublish(ctx context.Context) int {
	var readers sync.WaitGroup
	defer readers.Wait()
	ctx, stop := context.WithCancel(githubrate.WithCaller(ctx, ciBackfillCaller))
	defer stop()
	var lines sync.Mutex
	r.out, r.err = backfillOutput{&lines, r.out}, backfillOutput{&lines, r.err}
	r.started = r.pace.clock.Now().UTC()
	if r.pausesForEventStore() {
		fmt.Fprintf(r.out, "ci-backfill: this run pauses at %d messages that the event store has not acknowledged, or when the oldest may be %s old, and goes on below %d and %s\n",
			r.gate.limits.pausedAt, eventStorePausedAtAge, r.gate.limits.goesOnUnder, eventStoreGoesOnBefore)
	}
	var heads, listed []backfillHead
	var err error
	if r.onlyHead != nil {
		heads, listed = []backfillHead{*r.onlyHead}, []backfillHead{*r.onlyHead}
	} else if heads, listed, err = listBackfillHeads(ctx, r.pool, r.scope, r.started); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	r.listed = len(listed)
	for _, h := range listed {
		r.countNeeded(h, func(n *neededCount) { n.listed++ })
	}
	r.installations = map[string]*backfillInstallation{}
	for _, h := range heads {
		inst := r.installations[h.owner()]
		if inst == nil {
			inst = &backfillInstallation{owner: h.owner()}
			r.installations[inst.owner] = inst
		}
		if h.needed() {
			inst.needed = append(inst.needed, h)
		} else {
			inst.later = append(inst.later, h)
		}
	}
	var neededHeads sync.WaitGroup
	for _, inst := range r.installations {
		neededHeads.Add(1)
		readers.Go(func() {
			r.readHeads(ctx, inst, inst.needed)
			neededHeads.Done()
			r.readHeads(ctx, inst, inst.later)
		})
	}
	neededHeads.Wait()
	if err := r.settle(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	switch {
	case r.scope != backfillEveryHead || r.onlyHead != nil || r.listed == 0:
	case r.open.unread+r.merged.unread > 0:
		fmt.Fprintf(r.err, "ci-backfill: not complete: %d heads of open pull requests were not read, %d merged commits that open issues need were not read, so this run records no full backfill\n",
			r.open.unread, r.merged.unread)
	default:
		if err := cievents.RecordFullBackfill(ctx, r.pool, r.activation, r.lane.durable); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: record full backfill completion: %v\n", err)
			return 1
		}
		fmt.Fprintf(r.out, "ci-backfill: complete: every head of an open pull request is read, and the newest merged commit of each open issue in each repository, so `ci-lane serve --generation %d` is permitted; the run goes on with the other heads\n", r.activation)
		fmt.Fprintf(r.out, "ci-backfill: open heads: %d read, %d not whole, %d with a suite running now\n", r.open.listed, r.open.notWhole, r.open.running)
		fmt.Fprintf(r.out, "ci-backfill: needed by open issues: %d merged commits, %d not whole, %d with a suite running now\n", r.merged.listed, r.merged.notWhole, r.merged.running)
	}
	r.nameNotWhole()
	readers.Wait()
	if err := r.settle(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	r.nameNotWhole()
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

func (r *ciBackfillRun) readHeads(ctx context.Context, inst *backfillInstallation, heads []backfillHead) {
	missed := func(h backfillHead) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.countNeeded(h, func(n *neededCount) { n.unread++ })
	}
	for _, h := range heads {
		if inst.stopped() == nil {
			if _, err := r.streamRoom(ctx, inst); err != nil {
				fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", err, inst.owner)
			}
		}
		if inst.stopped() != nil {
			r.failed.Store(true)
			inst.unread++
			missed(h)
			continue
		}
		owed, held, err := backfillOwed(ctx, r.pool, h, r.scope)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: judge %s %s: %v\n", h.repo, h.sha, err)
			r.failed.Store(true)
			missed(h)
			continue
		}
		if !owed {
			r.wholeBefore.Add(1)
			fmt.Fprintf(r.out, "ci-backfill: head whole before read: %s %s\n", h.repo, h.sha)
			continue
		}
		read := r.readHead(ctx, inst, h, held.Known)
		r.mu.Lock()
		r.unsettled = append(r.unsettled, read)
		r.mu.Unlock()
		if read.failed {
			missed(h)
		}
		if cause := inst.stopped(); cause != nil {
			r.failed.Store(true)
			fmt.Fprintf(r.err, "%v; the run reads none of %s's other heads\n", cause, inst.owner)
		}
	}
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
		h := read.head
		outcome, reason, err := judgeBackfilled(ctx, r.pool, read)
		if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: read %s %s again: %v\n", h.repo, h.sha, err)
			r.failed.Store(true)
			outcome, reason = backfillNotWhole, "the record was not read"
		}
		switch outcome {
		case backfillNotWhole:
			r.notWhole++
			r.countNeeded(h, func(n *neededCount) { n.notWhole++ })
			r.unnamed = append(r.unnamed, fmt.Sprintf("ci-backfill: head still not whole: %s %s: %s", h.repo, h.sha, reason)+h.neededBy())
		case backfillRunning:
			r.running++
			r.countNeeded(h, func(n *neededCount) { n.running++ })
		case backfillNoCI:
			r.noCI++
			if len(h.issues) > 0 {
				r.countNeeded(h, func(n *neededCount) { n.notWhole++ })
				r.unnamed = append(r.unnamed, fmt.Sprintf("ci-backfill: GitHub holds no CI for: %s %s", h.repo, h.sha)+h.neededBy())
			}
		}
	}
	r.read += len(reads)
	return nil
}

func (r *ciBackfillRun) nameNotWhole() {
	for _, line := range r.unnamed {
		fmt.Fprintln(r.out, line)
	}
	r.unnamed = nil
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

func (r *ciBackfillRun) sent(messages int, seq uint64, epoch int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastEpoch != 0 && epoch != r.lastEpoch {
		return errBackfillStreamChanged
	}
	r.published += messages
	r.lastSeq, r.lastEpoch = max(r.lastSeq, seq), epoch
	return nil
}

// GitHub also answers 422 to a read that it throttles or finds invalid, so a 422 counts only where it
// names the commit, and not after GitHub has answered a list of that commit.
func answeredNotFound(err error, sha string, listed bool) bool {
	status, answered := errors.AsType[*githubapp.StatusError](err)
	return errors.Is(err, githubapp.ErrNoInstallation) || answered && (status.Status == http.StatusNotFound ||
		!listed && status.Status == http.StatusUnprocessableEntity && status.Message() == "No commit found for SHA: "+sha)
}

func (r *ciBackfillRun) ready(ctx context.Context, inst *backfillInstallation, h backfillHead) error {
	for {
		if err := r.pace.ready(ctx, inst, h); err != nil {
			return err
		}
		waited, err := r.streamRoom(ctx, inst)
		if err != nil {
			return err
		}
		// The window can close while the stream answers, and a form that does not pause never says that
		// it waited.
		if !waited && r.pace.window.open(r.pace.clock.Now()) {
			return nil
		}
	}
}

func (r *ciBackfillRun) readHead(ctx context.Context, inst *backfillInstallation, h backfillHead, known bool) backfillRead {
	read := backfillRead{head: h}
	var components []string
	listed := false
	fail := func(what string, err error) backfillRead {
		if answeredNotFound(err, h.sha, listed) {
			fmt.Fprintf(r.out, "ci-backfill: GitHub answers not found: %s %s: %s: %v\n", h.repo, h.sha, what, err)
			read.notFound = true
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
	answerStream, err := r.lane.stream(ctx)
	if err != nil {
		return fail("read the notification boundary", err)
	}
	if err := r.onEpoch(answerStream.Epoch); err != nil {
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
	publishAnswers := func(object lanerepair.Object, answers []lanerepair.Answer) error {
		answered := lanerepair.Read{Object: object, Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started, Answers: answers}
		last, ids, err := r.publish(ctx, inst, subject, answered)
		components = append(components, ids...)
		if err != nil {
			return err
		}
		read.answered++
		return r.sent(len(ids), last, answerStream.Epoch)
	}
	publish := func(object lanerepair.Object, body json.RawMessage) error {
		return publishAnswers(object, []lanerepair.Answer{{Kind: object.Kind, ID: object.ID, Status: http.StatusOK, Body: body}})
	}
	ready := func() error {
		if err := r.ready(ctx, inst, h); err != nil {
			return err
		}
		// The lists below ask each page with the head's first token, which can expire during a wait.
		renewed, err := r.github.RepositoryToken(ctx, owner, name)
		if err != nil {
			return err
		}
		r.wire.register(renewed, inst)
		r.github.ScopeTokenAs(token, renewed)
		return nil
	}
	if r.scope != backfillStatuses {
		var startedAgain []lanerepair.Object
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
						startedAgain = append(startedAgain, earlierAttempts(list.kind, h, object)...)
					}
					return false, nil
				})
			if err != nil {
				return fail("read the "+list.member, err)
			}
		}
		for _, object := range startedAgain {
			if err := ready(); err != nil {
				return fail("wait to read an earlier attempt", err)
			}
			answers, err := cievents.Readers()[object.Kind](githubapp.WithBeforePage(ctx, ready), r.github, token, object)
			if err == nil {
				err = refusedAnswer(answers)
			}
			if err != nil {
				return fail("read an earlier attempt", err)
			}
			if err := publishAnswers(object, answers); err != nil {
				return fail(fmt.Sprintf("publish attempt %d of %s %d", object.Attempt, object.Kind, object.ID), err)
			}
		}
	}
	var want map[string]bool
	if r.scope == backfillStatuses {
		if want, err = heldContexts(ctx, r.pool, h); err != nil {
			return fail("read the contexts the record holds", err)
		}
	}
	statuses, end, listErr := r.github.CommitStatusList(ctx, token, owner, name, h.sha, want, backfillStatusPages, ready)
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
	if r.scope != backfillStatuses && end && (known || read.answered > 0) {
		if err := r.publishCover(ctx, inst, subject, h, answerStream.LastSeq, answerStream.Epoch, components); err != nil {
			return fail("publish the lane_start_cover answer", err)
		}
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
		if waitsForCover(head) {
			held++
		}
	}
	return held, nil
}

// GitHub's list of a commit's workflow runs leaves out each attempt before a run's newest, and its list
// of check runs does not tell the newest attempt's from the earlier ones.
func earlierAttempts(kind string, h backfillHead, object listedObject) []lanerepair.Object {
	if kind != contracts.GithubWorkflowRun || object.attempt < 2 {
		return nil
	}
	var reads []lanerepair.Object
	for attempt := 1; attempt < object.attempt; attempt++ {
		reads = append(reads, lanerepair.Object{Kind: kind, Repo: h.repo, HeadSHA: h.sha, ID: object.id, Attempt: attempt})
	}
	return append(reads, lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: h.repo, HeadSHA: h.sha, ID: object.suite, Attempt: object.attempt})
}

// A reader of cievents gives GitHub's refusal as an answer, not as an error. A 404 says that the attempt
// is gone, so no later run could read it either.
func refusedAnswer(answers []lanerepair.Answer) error {
	for _, answer := range answers {
		switch {
		case answer.TooLarge:
			return fmt.Errorf("GitHub's answer for %s %d is larger than a read takes", answer.Kind, answer.ID)
		case answer.Status != http.StatusOK && answer.Status != http.StatusNotFound:
			return fmt.Errorf("GitHub answered %d for %s %d", answer.Status, answer.Kind, answer.ID)
		}
	}
	return nil
}

func (r *ciBackfillRun) publishCover(ctx context.Context, inst *backfillInstallation, subject string, h backfillHead, seq uint64, epoch int64, components []string) error {
	body, err := json.Marshal(contracts.LaneStartCover{Activation: r.activation, Complete: true, Components: slices.Clip(components)})
	if err != nil {
		return err
	}
	cover := lanerepair.Read{
		Object:   lanerepair.Object{Kind: contracts.GithubLaneStartCoverKind, Repo: h.repo, HeadSHA: h.sha, Name: h.sha},
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started,
		Answers: []lanerepair.Answer{{Kind: contracts.GithubLaneStartCoverKind, Status: 200, Body: body}},
	}
	last, ids, err := r.publish(ctx, inst, subject, cover)
	if err != nil {
		return err
	}
	return r.sent(len(ids), last, epoch)
}

type listedObject struct {
	id      int64
	attempt int
	suite   int64
	body    json.RawMessage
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
			ID      int64 `json:"id"`
			Attempt int   `json:"run_attempt"`
			Suite   int64 `json:"check_suite_id"`
		}
		if err := json.Unmarshal(body, &named); err != nil || named.ID <= 0 {
			return nil, fmt.Errorf("the page's %s holds an object %d with no id", member, i+1)
		}
		objects = append(objects, listedObject{id: named.ID, attempt: named.Attempt, suite: named.Suite, body: body})
	}
	return objects, nil
}

func (r *ciBackfillRun) awaitApplied(ctx context.Context, lastSeq uint64, lastEpoch int64) error {
	stream, err := r.lane.stream(ctx)
	if err != nil {
		return err
	}
	if stream.Epoch != lastEpoch {
		return fmt.Errorf("the notification stream is on epoch %d, not the epoch %d the run published on", stream.Epoch, lastEpoch)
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
		"%d heads still not whole, %d heads whose only gaps are suites running now, %d heads GitHub holds no CI for, "+
		"%d status contexts the list did not reach, %d heads whose status list stopped at %d pages; window %s",
		r.started.Format(time.RFC3339), last, r.listed, r.read, r.wholeBefore.Load(), r.covered.Load(), r.stillHeld, r.published, r.calls(),
		r.notWhole, r.running, r.noCI, r.unreached.Load(), r.capped.Load(), backfillStatusPages, r.pace.window)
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
