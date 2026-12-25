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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciBackfillCaller = "ci_backfill"

const backfillStatusPages = 10

const backfillPerPage = 100

type backfillLane struct {
	copyBoundary   func(ctx context.Context) (seq uint64, epoch int64, err error)
	answerBoundary func(ctx context.Context) (seq uint64, epoch int64, err error)
	publish        func(ctx context.Context, subject string, r lanerepair.Read, f lanerepair.Fields) (uint64, []string, error)
	publishWhole   func(ctx context.Context, subject string, r lanerepair.Read, f lanerepair.Fields) (seq uint64, ids []string, tooLarge bool, err error)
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

	started       time.Time
	generation    int64
	installations map[string]*backfillInstallation
	listed        int
	covers        []backfillCover
	covered       int
	unrecorded    int
	stillHeld     int
	wholeBefore   int
	published     int
	unreached     int
	capped        int
	cut           []backfillHead
	unread        []unreadHead
	unreadHeld    map[string]int
	lastSeq       uint64
	lastEpoch     int64
	startSeq      uint64
	startEpoch    int64
	failed        bool
	laneChanged   bool
}

type backfillRead struct {
	head     backfillHead
	answered int
	failed   bool
}

type unreadHead struct {
	head       backfillHead
	step, kind string
	before     backfillOutcome
	judged     bool
}

func (r *ciBackfillRun) run(ctx context.Context) int {
	ctx = githubrate.WithCaller(ctx, ciBackfillCaller)
	var err error
	r.generation, err = laneAdmits(ctx, r.pool)
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 2
	}
	r.started = r.pace.clock.Now().UTC()
	if r.startSeq, r.startEpoch, err = r.lane.answerBoundary(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: read the notification stream's position: %v\n", err)
		return 1
	}
	heads, listed, err := listBackfillHeads(ctx, r.pool, r.statusesOnly, r.started)
	r.listed = listed
	if err != nil {
		fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
		return 1
	}
	r.installations = map[string]*backfillInstallation{}
	r.unreadHeld = map[string]int{}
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
		if !slices.ContainsFunc(inst.repos, func(repo string) bool { return strings.EqualFold(repo, h.repo) }) {
			inst.repos = append(inst.repos, h.repo)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(r.err, "ci-backfill: no --steady-hour reading for %s, whose heads the run reads; give one for each installation\n", strings.Join(missing, ", "))
		return 2
	}
	for _, owner := range r.owners() {
		if err := r.allow(ctx, r.installations[owner]); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %v\n", err)
			return 1
		}
	}
	var reads []backfillRead
	for _, h := range heads {
		inst := r.installations[h.owner()]
		if inst.refused || inst.stopped() != nil {
			inst.unread++
			if cause := inst.stopped(); cause != nil && rateLimited(cause) {
				r.failed = true
				continue
			}
			step := "installation_stopped"
			if inst.refused {
				step = "installation_refused"
			}
			r.unread = append(r.unread, unreadHead{head: h, step: step, kind: contracts.GithubCheckRun})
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
		if r.laneChanged {
			fmt.Fprintf(r.err, "ci-backfill: the CI lane's latest control is no longer activation %d; the run publishes nothing more and reads no other head\n", r.generation)
			break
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
	if !r.laneChanged {
		if err := r.checkLane(ctx); r.laneChanged {
			fmt.Fprintf(r.err, "ci-backfill: the CI lane's latest control is no longer activation %d; the CI intake applies none of the run's answers it reached after the change\n", r.generation)
		} else if err != nil {
			fmt.Fprintf(r.err, "ci-backfill: read the CI lane's latest control: %v\n", err)
			r.failed = true
		}
	}
	if err := r.countCovers(ctx); err != nil {
		fmt.Fprintf(r.err, "ci-backfill: count the covers the CI intake recorded: %v\n", err)
		r.failed = true
	}
	r.holdUnread(ctx)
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
	code := 0
	for _, inst := range r.installations {
		if inst.refused || inst.stopped() != nil {
			code = 1
		}
	}
	if r.failed || len(r.unread) > 0 || r.unrecorded > 0 || r.laneChanged {
		code = 1
	}
	code, completion := r.recordCompletion(ctx, code)
	r.writeLastLine(len(reads), notWhole, running, noCI, completion)
	return code
}

func (r *ciBackfillRun) recordCompletion(ctx context.Context, code int) (int, string) {
	switch {
	case r.laneChanged:
		return 1, "not recorded: the CI lane changed under the run"
	case r.statusesOnly:
		return code, "not recorded: a --statuses-only run records none"
	case r.failed:
		return code, "not recorded: a read or write failed for a cause beyond one repository"
	case r.listed == 0:
		return code, "not recorded: the run listed no head"
	}
	if err := cievents.RecordFullBackfill(ctx, r.pool, r.generation, r.lane.durable, delivery.MergeWindowRefreshChannel, mergewindow.MergeWindowChannel); err != nil {
		return 1, "not recorded: " + err.Error()
	}
	if len(r.unreadHeld) == 0 {
		return code, "recorded"
	}
	heads := 0
	for _, n := range r.unreadHeld {
		heads += n
	}
	return code, fmt.Sprintf("recorded; %d heads of %d repositories it could not read held", heads, len(r.unreadHeld))
}

func (r *ciBackfillRun) holdUnread(ctx context.Context) {
	if r.statusesOnly || r.laneChanged {
		return
	}
	for _, h := range r.cut {
		if err := r.holdCut(ctx, h); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %s %s: hold the head, its status list stopped at %d pages: %v\n", h.repo, h.sha, backfillStatusPages, err)
			r.failed = true
			if r.laneChanged {
				return
			}
		}
	}
	for _, u := range r.unread {
		outcome := u.before
		if !u.judged {
			var err error
			if outcome, err = judgeBackfilled(ctx, r.pool, u.head, 0, true); err != nil {
				fmt.Fprintf(r.err, "ci-backfill: %s %s: read the head it could not read again: %v\n", u.head.repo, u.head.sha, err)
				r.failed = true
				continue
			}
		}
		if outcome == backfillWhole || outcome == backfillRunning {
			continue
		}
		cause := fmt.Sprintf("backfill:unread:%s:%s:%s:%d", u.step, u.head.repo, u.head.sha, r.started.UnixNano())
		if err := r.hold(ctx, u.head, u.kind, cause, r.readingCause(u.head)); err != nil {
			fmt.Fprintf(r.err, "ci-backfill: %s %s: hold the head, which the run could not read: %v\n", u.head.repo, u.head.sha, err)
			r.failed = true
			if r.laneChanged {
				return
			}
			continue
		}
		r.unreadHeld[strings.ToLower(u.head.repo)]++
	}
}

func (r *ciBackfillRun) holdCut(ctx context.Context, h backfillHead) error {
	cause := fmt.Sprintf("backfill:status_list:%s:%s:%d", h.repo, h.sha, r.started.UnixNano())
	return r.hold(ctx, h, contracts.GithubStatusKind, cause, r.readingCause(h))
}

func rateLimited(err error) bool {
	if _, limited := githubapp.AsRateLimit(err); limited {
		return true
	}
	var refused *githubapp.StatusError
	if !errors.As(err, &refused) {
		return false
	}
	kind, _ := githubrate.ClassifyLimit(refused.Status, nil, []byte(refused.Body), time.Time{})
	return kind != githubrate.NoLimit
}

func (r *ciBackfillRun) owners() []string {
	owners := make([]string, 0, len(r.installations))
	for owner := range r.installations {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return owners
}

func (r *ciBackfillRun) allow(ctx context.Context, inst *backfillInstallation) error {
	if err := r.pace.open(ctx); err != nil {
		return err
	}
	var token string
	for i, repo := range inst.repos {
		owner, name, _ := strings.Cut(repo, "/")
		minted, err := r.github.RepositoryToken(ctx, owner, name)
		if err == nil {
			token = minted
			break
		}
		if ctx.Err() != nil || rateLimited(err) || i == len(inst.repos)-1 {
			inst.halt(fmt.Errorf("ci-backfill: %s: mint the installation's token through %s: %w", inst.owner, repo, err))
			fmt.Fprintf(r.err, "%v\n", inst.stopped())
			return ctx.Err()
		}
		fmt.Fprintf(r.err, "ci-backfill: %s: mint the installation's token through %s: %v; the run tries %s next\n", inst.owner, repo, err, inst.repos[i+1])
	}
	r.wire.register(token, inst)
	body, status, header, err := r.github.Read(ctx, token, "/rate_limit")
	switch {
	case inst.stopped() != nil:
	case err != nil:
		inst.halt(fmt.Errorf("ci-backfill: %s: read GET /rate_limit: %w", inst.owner, err))
	case status != 200:
		inst.halt(fmt.Errorf("ci-backfill: %s: GET /rate_limit: %w", inst.owner, githubapp.CheckResponse(status, header, body)))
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

func (r *ciBackfillRun) readHead(ctx context.Context, inst *backfillInstallation, h backfillHead) backfillRead {
	read := backfillRead{head: h}
	owed, before, err := laneStartOwed(ctx, r.pool, h)
	if err != nil {
		read.failed, r.failed = true, true
		fmt.Fprintf(r.err, "ci-backfill: %s %s: read the lane's mark: %v\n", h.repo, h.sha, err)
		return read
	}
	hold := !r.statusesOnly
	var components []string
	fail := func(what string, err error) backfillRead {
		fmt.Fprintf(r.err, "ci-backfill: %s %s: %s: %v\n", h.repo, h.sha, what, err)
		read.failed, r.failed = true, true
		return read
	}
	unread := func(step, kind, what string, err error) backfillRead {
		if ctx.Err() != nil || rateLimited(err) {
			return fail(what, err)
		}
		fmt.Fprintf(r.err, "ci-backfill: %s %s: %s: %v\n", h.repo, h.sha, what, err)
		read.failed = true
		r.unread = append(r.unread, unreadHead{head: h, step: step, kind: kind, before: backfillOutcomeOf(before, 0, true), judged: true})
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
		return unread("token", contracts.GithubCheckRun, "mint the installation's token", err)
	}
	r.wire.register(token, inst)
	subject := contracts.GithubCIRepairSubject(owner, name)
	var publishErr error
	publish := func(object lanerepair.Object, body json.RawMessage) error {
		if hold {
			if err := r.hold(ctx, h, object.Kind, r.readingCause(h), ""); err != nil {
				publishErr = fmt.Errorf("hold the head before its first answer: %w", err)
				return publishErr
			}
			hold = false
		} else if err := r.checkLane(ctx); err != nil {
			publishErr = err
			return err
		}
		answer := lanerepair.Answer{Kind: object.Kind, ID: object.ID, Status: 200, Phase: contracts.RepairPhaseObject, Body: body}
		answered := lanerepair.Read{Object: object, Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started, Answers: []lanerepair.Answer{answer}}
		last, ids, err := r.lane.publish(ctx, subject, answered, r.fields())
		components = append(components, ids...)
		if err != nil {
			publishErr = err
			return err
		}
		r.published++
		read.answered++
		r.lastSeq, r.lastEpoch = max(r.lastSeq, last), answerEpoch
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
				if publishErr != nil {
					return fail("read the "+list.member, err)
				}
				return unread(list.member, list.kind, "read the "+list.member, err)
			}
		}
	}
	var want map[string]bool
	if r.statusesOnly {
		if want, err = heldContexts(ctx, r.pool, h); err != nil {
			return fail("read the contexts the record holds", err)
		}
	}
	statuses, end, listErr := r.github.CommitStatusList(ctx, token, owner, name, h.sha, want, backfillStatusPages, func() { _ = ready() })
	seen := map[string]bool{}
	var newest []github.RepoStatus
	for i := range statuses {
		if held := statuses[i].GetContext(); !seen[held] {
			seen[held] = true
			newest = append(newest, statuses[i])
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
			if !r.statusesOnly {
				r.cut = append(r.cut, h)
			} else if err := r.holdCut(ctx, h); err != nil {
				return fail(fmt.Sprintf("hold the head, its status list stopped at %d pages", backfillStatusPages), err)
			}
		}
	}
	for i := range newest {
		held := newest[i].GetContext()
		body, err := statusAnswerBody(newest[i])
		if err != nil {
			return fail("encode the status of "+held, err)
		}
		if err := publish(lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: h.repo, HeadSHA: h.sha, Name: held}, body); err != nil {
			return fail("publish the status of "+held, err)
		}
	}
	if listErr != nil {
		return unread("status_list", contracts.GithubStatusKind, "read the status list", listErr)
	}
	if !r.statusesOnly && end && (owed || read.answered > 0) {
		if err := r.publishCover(ctx, subject, h, answerSeq, answerEpoch, components); err != nil {
			return fail("publish the lane_start_cover answer", err)
		}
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

func laneStartOwed(ctx context.Context, pool *store.Pool, h backfillHead) (bool, cievents.Head, error) {
	head, err := cievents.Read(ctx, pool, h.repo, h.sha)
	if err != nil {
		return false, cievents.Head{}, err
	}
	owed := slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
		return gap.Reason == cievents.GapBeforeActivation || gap.Reason == cievents.GapHeadBeforeActivation
	})
	return owed, head, nil
}

func (r *ciBackfillRun) readingCause(h backfillHead) string {
	return fmt.Sprintf("backfill:reading:%s:%s:%d", h.repo, h.sha, r.started.UnixNano())
}

func (r *ciBackfillRun) hold(ctx context.Context, h backfillHead, kind, cause, replaces string) error {
	return r.noteLane(cievents.HoldHead(ctx, r.pool, cievents.HeadHold{
		Activation: r.generation, Repo: h.repo, SHA: h.sha, Kind: kind, Cause: cause, Replaces: replaces,
		StreamEpoch: r.startEpoch, StreamSeq: r.startSeq,
	}))
}

func (r *ciBackfillRun) checkLane(ctx context.Context) error {
	return r.noteLane(cievents.CheckLane(ctx, r.pool, r.generation))
}

func (r *ciBackfillRun) noteLane(err error) error {
	if errors.Is(err, cievents.ErrLaneChanged) {
		r.laneChanged = true
	}
	return err
}

func (r *ciBackfillRun) fields() lanerepair.Fields {
	return lanerepair.Fields{Reason: contracts.RepairColdStart, Activation: r.generation}
}

func (r *ciBackfillRun) publishCover(ctx context.Context, subject string, h backfillHead, seq uint64, epoch int64, components []string) error {
	body, err := json.Marshal(contracts.LaneStartCover{Activation: r.generation, Complete: true, Components: slices.Clip(components)})
	if err != nil {
		return err
	}
	cover := lanerepair.Read{
		Object:   lanerepair.Object{Kind: contracts.GithubLaneStartCoverKind, Repo: h.repo, HeadSHA: h.sha, Name: h.sha},
		Boundary: seq, BoundaryEpoch: epoch, ReadAt: r.started,
		Answers: []lanerepair.Answer{{Kind: contracts.GithubLaneStartCoverKind, Status: 200, Phase: contracts.RepairPhaseObject, Body: body}},
	}
	if err := r.checkLane(ctx); err != nil {
		return err
	}
	last, ids, tooLarge, err := r.lane.publishWhole(ctx, subject, cover, r.fields())
	switch {
	case err != nil:
		return err
	case tooLarge:
		r.unrecorded++
		fmt.Fprintf(r.err, "ci-backfill: %s %s: the lane_start_cover answer naming %d answers is past the hub's max payload; the run publishes no cover of the head, which stays held\n",
			h.repo, h.sha, len(components))
		return nil
	}
	r.published++
	r.lastSeq, r.lastEpoch = max(r.lastSeq, last), epoch
	for _, id := range ids {
		r.covers = append(r.covers, backfillCover{head: h, delivery: id})
	}
	return nil
}

type backfillCover struct {
	head     backfillHead
	delivery string
}

func (r *ciBackfillRun) countCovers(ctx context.Context) error {
	for _, c := range r.covers {
		h := c.head
		var recorded bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from ci_lane_covers
			where generation = $1 and repo = lower($2) and head_sha = $3 and covered_delivery = $4)`,
			r.generation, h.repo, h.sha, c.delivery).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			r.covered++
			continue
		}
		r.unrecorded++
		fmt.Fprintf(r.err, "ci-backfill: %s %s: the CI intake recorded no cover of the head, which stays held\n", h.repo, h.sha)
	}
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

func (r *ciBackfillRun) writeLastLine(read, notWhole, running, noCI int, completion string) {
	last := "none"
	if at, sent := r.wire.lastCall(); sent {
		last = at.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(r.out, "ci-backfill: started %s, last call %s, %d heads listed, %d heads read, %d heads whole before read, "+
		"%d heads covered after the activation, %d covers the CI intake did not record, %d open heads still held, %d objects published, %d GitHub calls, "+
		"%d heads still not whole, %d heads whose only gaps are suites running now, %d heads GitHub holds no CI for, "+
		"%d status contexts the list did not reach, %d heads whose status list stopped at %d pages; window %s",
		r.started.Format(time.RFC3339), last, r.listed, read, r.wholeBefore, r.covered, r.unrecorded, r.stillHeld, r.published, r.calls(),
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
	fmt.Fprintf(r.out, "; full backfill of activation %d %s\n", r.generation, completion)
}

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
