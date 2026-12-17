package record

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// BlockerPullRequest is one pull request recorded on an issue another issue waits on, as the
// controller tick last read it from GitHub (BlockerMerge). A value the read did not get is left
// empty: State "" is a pull request whose state GitHub did not answer, DefaultBranch "" a
// repository whose default branch the daemon could not read, Branch "" a pull request whose head
// branch nothing read, and a zero MergedAt a merge whose time GitHub did not name.
type BlockerPullRequest struct {
	Repo   string           `json:"repo"`
	Number int              `json:"number"`
	State  PullRequestState `json:"state,omitempty"`
	// Branch is the branch the pull request merges from (its head), which with Repo and HeadRepo
	// says whether it is the pull request of one of the blocker's planned merges
	// (BlockerMerge.Planned).
	Branch string `json:"branch,omitempty"`
	// HeadRepo is the repository Branch lives in (GitHub's head.repo.full_name, under the name
	// GitHub holds it under now): Repo's own repository for a branch of it, another for a fork's,
	// and "" where nothing read it or GitHub names none (a deleted fork).
	HeadRepo string `json:"headRepo,omitempty"`
	// Base is the branch the pull request merges into, and DefaultBranch the default branch of the
	// repository it merges into.
	Base          string    `json:"base,omitempty"`
	DefaultBranch string    `json:"defaultBranch,omitempty"`
	MergedAt      time.Time `json:"mergedAt,omitzero"`
	// Read says the record holds no row of this pull request of a blocker it records, so what the
	// daemon knows of it is Dispatch's attribution answer or the turn's own read of GitHub, which
	// no event keeps current (recordedMerge): the turn reads it again while an issue waits on the
	// blocker (BlockerMerge.ReadsAgain). It is never stored: the stored read is itself a read.
	Read bool `json:"-"`
}

// BlockerMerge is what the controller tick last read of whether Issue, an issue another issue
// waits on, has merged its work: each pull request recorded on it, Dispatch's pull request of the
// issue, the pull-request links on it and those the daemon records for its task branches, and the
// last time it was reopened from done.
type BlockerMerge struct {
	Issue  string
	ReadAt time.Time
	// Known says Dispatch's read of the issue named its pull request and its links: a Dispatch
	// release that serves neither names no pull request of the issue, which is not one with none.
	Known        bool
	PullRequests []BlockerPullRequest
	// Planned is each of the blocker's planned merges: each task of its current plan whose work
	// merges by itself (plan.Merging), by the branch it works on, in the blocker issue's own
	// repository (PlannedMerge). Nil where the plan is not known: a blocker with no plan rows, or a
	// Dispatch read that serves no plan of the issue, or one written by a daemon that names no
	// task's merge or branch. The wait on a blocker with a known plan ends when every planned merge
	// is on the default branch (blockers' workMerged); on one with none known, the blocker counts
	// as one planned merge, from any branch in any repository.
	Planned []PlannedMerge
	// HistoryKnown says the issue's Dispatch event log was read through the sequence of the read
	// of the issue, and ReopenedAt is when that log last moved the issue from done to another
	// status, zero where it never did.
	HistoryKnown bool
	ReopenedAt   time.Time
	// Seq is the Dispatch sequence of the read of the issue the merge read took its pull requests
	// from, 0 where Dispatch answered none: a read at or past the mirror's sequence of the issue
	// covers the issue as the mirror shows it (blockers.WaitedOn).
	Seq    int64
	Status string
	// Recorded says the merge was judged from the record of an issue the daemon holds and from
	// its track (DispatchIssuesOf, BlockerTrack) rather than from a stored read, and Done that the
	// mirror showed the issue done when the tick chose to read it, for a started issue that lists
	// it with no read covering its close (blockers.WaitedOn). Neither is stored.
	Recorded bool
	Done     bool
	// TrackOnly is a recorded blocker the turn reads only for its track, and only past its sequence.
	TrackOnly bool
}

// BlockerCut is a dependent's generation standing past Blocker while Dispatch showed it done at Seq.
type BlockerCut struct {
	Dependent  string
	Blocker    string
	Generation uint64
	Seq        int64
}

type BlockerPREvent struct {
	Type string    `json:"event"`
	At   time.Time `json:"created_at"`
}

type BlockerPRHistory struct {
	Repo   string
	Number int
	// Branch is the branch the pull request merges from (its head), and HeadRepo the repository
	// that branch lives in, as BlockerPullRequest's.
	Branch        string
	HeadRepo      string
	CreatedAt     time.Time
	MergedAt      time.Time
	Base          string
	DefaultBranch string
	// Unreadable is a pull request GitHub answers 404 for, or whose owner has no App installed.
	Unreadable bool
	Events     []BlockerPREvent
}

// BlockerWindowRead is one read of Blocker that decides its cuts (blockers.MergedWhileStood).
// Planned is the blocker's planned merges as that read knows them, from the record for a blocker
// the daemon records and from Dispatch's read of the issue for any other, nil where the read knows
// no plan (BlockerMerge.Planned).
type BlockerWindowRead struct {
	Blocker      string
	Events       []json.RawMessage
	CurrentSeq   int64
	CurrentKnown bool
	CurrentPulls []BlockerPullRequest
	Recorded     []BlockerPullRequest
	Pulls        []BlockerPRHistory
	Planned      []PlannedMerge
	Complete     bool
}

// ReadsAgain says whether the turn must read the blocker's pull requests again although the
// judgement is complete: the merge rests on a pull request of it the record holds no row of
// (BlockerPullRequest.Read), or on one whose state nothing has answered, and only a read shows
// either close, merge or open again (daemon's readMerges).
func (m BlockerMerge) ReadsAgain() bool {
	for _, pull := range m.PullRequests {
		if pull.Read || pull.State == "" {
			return true
		}
	}
	return false
}

func (s *Postgres) PutBlockerMerge(ctx context.Context, tx pgx.Tx, merge BlockerMerge) error {
	pulls := merge.PullRequests
	if pulls == nil {
		pulls = []BlockerPullRequest{}
	}
	encoded, err := json.Marshal(pulls)
	if err != nil {
		return fmt.Errorf("encode the pull requests of %s's merge read: %w", merge.Issue, err)
	}
	var planned []byte
	if merge.Planned != nil {
		if planned, err = json.Marshal(merge.Planned); err != nil {
			return fmt.Errorf("encode the planned merges of %s's merge read: %w", merge.Issue, err)
		}
	}
	var reopened *time.Time
	if !merge.ReopenedAt.IsZero() {
		reopened = &merge.ReopenedAt
	}
	// read_at moves on every newer read, so a read older than one already written changes nothing
	// even where the newer read repeated the stored one; only a read that changes what the
	// judgement reads marks a record write.
	var changed bool
	err = tx.QueryRow(ctx, `with held as (select known, pull_requests, history_known, reopened_at, seq, status, planned from blocker_merges where issue = $1),
		written as (
			insert into blocker_merges as kept (issue, read_at, known, pull_requests, history_known, reopened_at, seq, status, planned)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			on conflict (issue) do update set read_at = excluded.read_at, known = excluded.known,
				pull_requests = excluded.pull_requests, history_known = excluded.history_known, reopened_at = excluded.reopened_at,
				seq = excluded.seq, status = excluded.status, planned = excluded.planned
			where kept.read_at < excluded.read_at
			returning 1)
		select exists (select 1 from written) and not exists (select 1 from held
			where (known, pull_requests, history_known, reopened_at, seq, status, planned)
				is not distinct from ($3, $4::jsonb, $5, $6::timestamptz, $7::bigint, $8::text, $9::jsonb))`,
		merge.Issue, merge.ReadAt, merge.Known, encoded, merge.HistoryKnown, reopened, merge.Seq, merge.Status, planned).Scan(&changed)
	if err != nil {
		return fmt.Errorf("put the merge read of %s: %w", merge.Issue, err)
	}
	if changed {
		noteRecordWrite(ctx)
	}
	return nil
}

func (s *Postgres) AcceptBlockers(ctx context.Context, tx pgx.Tx, dependent string, generation uint64, blockers []string) error {
	if len(blockers) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `with resolved as (
			delete from blocker_cuts where dependent = $1 and blocker = any($2::text[]) and generation = $3
		)
		insert into blocker_acceptances as held (dependent, blocker, generation)
		select $1, candidates.blocker, $3 from unnest($2::text[]) as candidates(blocker)
		on conflict (dependent, blocker) do update set generation = excluded.generation
		where held.generation < excluded.generation`, dependent, blockers, int64(generation))
	if err != nil {
		return fmt.Errorf("accept the merges of %v for %s at generation %d: %w", blockers, dependent, generation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) PutBlockerCut(ctx context.Context, tx pgx.Tx, cut BlockerCut) error {
	if _, err := tx.Exec(ctx, `insert into blocker_cuts (dependent, blocker, generation, cut_seq) values ($1, $2, $3, $4)
		on conflict (dependent, blocker, generation) do nothing`, cut.Dependent, cut.Blocker, int64(cut.Generation), cut.Seq); err != nil {
		return fmt.Errorf("keep the cut of %s for %s at %d: %w", cut.Blocker, cut.Dependent, cut.Seq, err)
	}
	return nil
}

func (s *Postgres) ResolveBlockerCut(ctx context.Context, tx pgx.Tx, cut BlockerCut, merged bool) error {
	tag, err := tx.Exec(ctx, `delete from blocker_cuts c using issues i
		where c.dependent = $1 and c.blocker = $2 and c.generation = $3 and c.cut_seq = $4
			and i.key = c.dependent and i.generation = c.generation`, cut.Dependent, cut.Blocker, int64(cut.Generation), cut.Seq)
	if err != nil {
		return fmt.Errorf("resolve the cut of %s for %s at %d: %w", cut.Blocker, cut.Dependent, cut.Seq, err)
	}
	if tag.RowsAffected() == 0 || !merged {
		return nil
	}
	return s.AcceptBlockers(ctx, tx, cut.Dependent, cut.Generation, []string{cut.Blocker})
}

func (s *Postgres) BlockerCutsOn(ctx context.Context, tx pgx.Tx, blockers []string) ([]BlockerCut, error) {
	if len(blockers) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select dependent, blocker, generation, cut_seq from blocker_cuts
		where blocker = any($1::text[]) order by blocker, dependent, generation`, blockers)
	if err != nil {
		return nil, fmt.Errorf("read the cuts on %v: %w", blockers, err)
	}
	defer rows.Close()
	var cuts []BlockerCut
	for rows.Next() {
		var cut BlockerCut
		var generation int64
		if err := rows.Scan(&cut.Dependent, &cut.Blocker, &generation, &cut.Seq); err != nil {
			return nil, fmt.Errorf("read the cuts on %v: %w", blockers, err)
		}
		cut.Generation = uint64(generation)
		cuts = append(cuts, cut)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the cuts on %v: %w", blockers, err)
	}
	return cuts, nil
}

// PutRepositoryDefaultBranch keeps branch as the default branch of repo, compared without case, as
// the read of a linked pull request found it: the branch a recorded blocker's merge in that
// repository must have merged into (DispatchIssuesOf). A later read replaces it.
func (s *Postgres) PutRepositoryDefaultBranch(ctx context.Context, tx pgx.Tx, repo, branch string) error {
	tag, err := tx.Exec(ctx, `insert into repository_default_branches (repo, default_branch) values (lower($1), $2)
		on conflict (repo) do update set default_branch = excluded.default_branch
		where repository_default_branches.default_branch <> excluded.default_branch`, repo, branch)
	if err != nil {
		return fmt.Errorf("keep %s as the default branch of %s: %w", branch, repo, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// scanBlockerMerge is the stored merge read of key from DispatchIssuesOf's columns, nil where the
// row has none (readAt null). trackReopened is the last move from done the mirror's own events
// timed (BlockerTrack.ReopenedAt): a reopen the daemon applied after the read stands above the
// read's own, since the read says nothing of what happened after it. planned is the read's planned
// merges (PlannedMerge), null where its read served no plan.
func scanBlockerMerge(key string, readAt *time.Time, known *bool, pulls []byte, historyKnown *bool, reopened *time.Time, seq *int64,
	status *string, planned []byte, trackReopened *time.Time,
) (*BlockerMerge, error) {
	if readAt == nil {
		return nil, nil
	}
	merge := &BlockerMerge{Issue: key, ReadAt: readAt.UTC(), Known: *known, HistoryKnown: *historyKnown, Seq: *seq, Status: *status}
	if reopened != nil {
		merge.ReopenedAt = reopened.UTC()
	}
	if trackReopened != nil && trackReopened.After(merge.ReopenedAt) {
		merge.ReopenedAt = trackReopened.UTC()
	}
	if err := json.Unmarshal(pulls, &merge.PullRequests); err != nil {
		return nil, fmt.Errorf("decode the pull requests of %s's merge read: %w", key, err)
	}
	if planned != nil {
		if err := json.Unmarshal(planned, &merge.Planned); err != nil {
			return nil, fmt.Errorf("decode the planned merges of %s's merge read: %w", key, err)
		}
	}
	return merge, nil
}

// PlannedMerge is one of a blocker's planned merges: Branch, the branch a task of its plan whose
// work merges by itself works on, "" for a task that has no branch yet, which no pull request is
// from, in Repo, the blocker issue's own repository, where every task of its plan works, "" where
// the read named none, which no pull request is in. A pull request is of it where it is in that
// repository from that branch of it (blockers' workMerged).
type PlannedMerge struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Partner is Repo's other name in a configured repository rename (repository_renames,
	// ghrepo.Renames.Partner), "" for none: a pull request in either name is in Repo. It is never
	// stored, since the pair may change while a read stays; the reader that holds the renames adds
	// it to each read (blockers.WithPartners).
	Partner string `json:"-"`
}

// PlannedTask is one task of a blocker's plan as its planned merges are read from it (Planned):
// its id, the tasks it needs, whether its block says it merges, and its branch, "" for a task that
// has no branch yet.
type PlannedTask struct {
	Task   string   `json:"task"`
	Needs  []string `json:"needs"`
	Merges bool     `json:"merges"`
	Branch string   `json:"branch"`
}

// Planned is each planned merge of a plan of tasks of an issue in repo, the issue's repository:
// each task whose work merges by itself (plan.Merging: its block says so, or no task needs it), by
// its branch, in task order. Nil for a plan of no task, which plans nothing that can be known.
func Planned(repo string, tasks []PlannedTask) []PlannedMerge {
	read := make([]plan.Task, len(tasks))
	branches := make(map[string]string, len(tasks))
	for i, task := range tasks {
		read[i] = plan.Task{ID: task.Task, Needs: task.Needs, Merges: task.Merges}
		branches[task.Task] = task.Branch
	}
	var planned []PlannedMerge
	for _, task := range plan.Merging(read) {
		planned = append(planned, PlannedMerge{Repo: repo, Branch: branches[task]})
	}
	return planned
}

// PlannedOf is the planned merges of issue as Dispatch's read of it serves its plan
// (dispatch.IssuePlan.Planned), each in the repository Dispatch resolves the issue to
// (dispatch.Issue.ResolvedRepo), "" where it resolves it to none. Nil where the read serves no plan
// that can say.
func PlannedOf(issue dispatch.Issue) []PlannedMerge {
	branches := issue.Plan.Planned()
	if branches == nil {
		return nil
	}
	planned := make([]PlannedMerge, len(branches))
	for i, branch := range branches {
		planned[i] = PlannedMerge{Repo: issue.ResolvedRepo, Branch: branch}
	}
	return planned
}

// recordedMerge is the merge of key, an issue the record holds, from what the record keeps rather
// than from a read of the issue's pull requests: each pull request R14 names for it — those the
// record holds of its task branches, those its links name, and those Dispatch attributes to it
// (BlockerTrack.Attributed) — with the state, head branch, base and merge time of the record's row
// of it, which GitHub's events and the link reads keep, and its planned merges from the tasks of its
// current generation's plan, in repo, the issue's GitHub repository (Planned). pulls is
// DispatchIssuesOf's JSON of the pull requests, tasks
// its JSON of the plan's tasks, null for a generation with no plan rows: a task's branch is the one
// its row names (PlanTask.BranchOf), "" for a task that has not started, which has none yet, and the
// issue's own branch for a started task whose row names none, which a release before this one
// started there. attributed is the track's answer of what Dispatch attributes to the issue, nil
// where that is unknown, which holds the wait, as does an unknown history (historyKnown, reopened).
//
// A pull request the record holds a row of has its head in its own repository (HeadRepo is its
// Repo): the record keeps no fork's pull request, since the decoder drops an event whose head
// repository is not the event's (intake's decode) and the read of a link refuses a fork's
// (LinkRefusedFork), keeping no row of it. A pull request the record holds no row of is judged from
// what a read says instead (BlockerPullRequest.Read): the turn's own read of GitHub where stored,
// the issue's merge read, holds one, else Dispatch's attribution answer, which says whether it is
// open but not which branch it is from or merged into, and holds the wait where neither says
// anything.
func recordedMerge(key, repo string, pulls, tasks, attributed []byte, historyKnown bool, reopened *time.Time, stored *BlockerMerge) (*BlockerMerge, error) {
	merge := &BlockerMerge{Issue: key, Known: attributed != nil, HistoryKnown: historyKnown, Recorded: true}
	if reopened != nil {
		merge.ReopenedAt = reopened.UTC()
	}
	var read []struct {
		Repo          string           `json:"repo"`
		Number        *int             `json:"number"`
		State         PullRequestState `json:"state"`
		Branch        string           `json:"branch"`
		Base          string           `json:"base"`
		DefaultBranch string           `json:"defaultBranch"`
		MergedAt      *time.Time       `json:"mergedAt"`
	}
	if err := json.Unmarshal(pulls, &read); err != nil {
		return nil, fmt.Errorf("decode the pull requests recorded for %s: %w", key, err)
	}
	if tasks != nil {
		var rows []struct {
			PlannedTask
			Unstarted bool `json:"unstarted"`
		}
		if err := json.Unmarshal(tasks, &rows); err != nil {
			return nil, fmt.Errorf("decode the plan tasks recorded for %s: %w", key, err)
		}
		planned := make([]PlannedTask, len(rows))
		for i, row := range rows {
			planned[i] = row.PlannedTask
			if row.Branch == "" && !row.Unstarted {
				planned[i].Branch = claim.IssueBranch(key)
			}
		}
		merge.Planned = Planned(repo, planned)
	}
	var named []BlockerPullRequest
	if attributed != nil {
		if err := json.Unmarshal(attributed, &named); err != nil {
			return nil, fmt.Errorf("decode the pull requests Dispatch attributes to %s: %w", key, err)
		}
	}
	for _, pull := range read {
		if pull.Number == nil {
			continue
		}
		recorded := BlockerPullRequest{Repo: pull.Repo, Number: *pull.Number, State: pull.State, Branch: pull.Branch, Base: pull.Base,
			DefaultBranch: pull.DefaultBranch}
		if pull.MergedAt != nil {
			recorded.MergedAt = pull.MergedAt.UTC()
		}
		if recorded.State == "" {
			recorded = outsideTheRecord(recorded, named, stored)
		} else {
			recorded.HeadRepo = recorded.Repo
		}
		merge.PullRequests = append(merge.PullRequests, recorded)
	}
	return merge, nil
}

// outsideTheRecord is pull, a pull request of a recorded blocker the record holds no row of, as a
// read answers it: the turn's own read of GitHub where stored holds one of it, else the state
// Dispatch's attribution answer names, with no branch, which ends no wait and holds none once the
// pull request is not open. Its Read mark is what keeps the turn reading it (BlockerMerge.ReadsAgain).
func outsideTheRecord(pull BlockerPullRequest, named []BlockerPullRequest, stored *BlockerMerge) BlockerPullRequest {
	pull.Read = true
	if stored != nil {
		if held, ok := samePullRequest(stored.PullRequests, pull); ok && held.State != "" {
			held.Read = true
			return held
		}
	}
	if answer, ok := samePullRequest(named, pull); ok {
		pull.State = answer.State
	}
	return pull
}

// samePullRequest is the pull request of pulls that is pull, by repository without case and
// number.
func samePullRequest(pulls []BlockerPullRequest, pull BlockerPullRequest) (BlockerPullRequest, bool) {
	for _, held := range pulls {
		if held.Number == pull.Number && strings.EqualFold(held.Repo, pull.Repo) {
			return held, true
		}
	}
	return BlockerPullRequest{}, false
}
