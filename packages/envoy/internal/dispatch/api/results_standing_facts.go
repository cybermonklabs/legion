package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// standingFacts reads the stored facts that a visible issue's checks are compared with. For a full
// member from whom rows are hidden it reads as the owner (store.OwnerJudgesCheckStanding) each
// repository the source rule does not close to them, including an unnamed repository; for a limited
// member it reads as the owner only each repository that a project the caller sees opens; every
// other repository is read as the caller. Every other caller's facts, and the server's own, are
// read as they are asked.
type standingFacts struct {
	server *server
	opened map[string]bool
}

func (f *standingFacts) hidingViewer(ctx context.Context) (model.Viewer, bool, error) {
	viewer, err := f.server.requestViewer(ctx)
	return viewer, err == nil && !access.SeesEveryRow(viewer), err
}

var openedRepositoriesQuery = `with ` + store.RepositoryOpeningSQL("$1::text[]") + `
	select distinct regexp_replace(repository, '\.git$', '') from opening where project = any($2::text[])`

const unclosedRepositoriesQuery = `select repo from unnest($1::text[]) repo
	where not (repo = any((select public.dispatch_viewer_closed_repositories())::text[]))`

func (f *standingFacts) learnOpened(ctx context.Context, q store.Queryer, viewer model.Viewer, repos []string) error {
	var asked, names []string
	for _, repo := range repos {
		key := refs.RepoKey(repo)
		if _, known := f.opened[key]; known || slices.Contains(asked, key) {
			continue
		}
		asked, names = append(asked, key), append(names, key, key+".git")
	}
	if len(asked) == 0 {
		return nil
	}
	var (
		rows pgx.Rows
		err  error
	)
	if viewer.Open {
		rows, err = q.Query(ctx, unclosedRepositoriesQuery, asked)
	} else {
		rows, err = q.Query(ctx, openedRepositoriesQuery, names, viewer.Sees)
	}
	if err != nil {
		return fmt.Errorf("read which repositories the caller's checks judge as owner: %w", err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which repositories the caller's checks judge as owner: %w", err)
	}
	if f.opened == nil {
		f.opened = make(map[string]bool, len(asked))
	}
	for _, key := range asked {
		f.opened[key] = slices.Contains(opened, key)
	}
	return nil
}

func (f *standingFacts) opens(repo string) bool { return f.opened[refs.RepoKey(repo)] }

// covers says whether the owner reads repo's facts for the caller of ctx.
func (f *standingFacts) covers(ctx context.Context, q store.Queryer, repo string) (bool, error) {
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil || !hides {
		return false, err
	}
	err = f.learnOpened(ctx, q, viewer, []string{repo})
	return err == nil && f.opens(repo), err
}

func judgedRead[T any](ctx context.Context, q store.Queryer, read func(store.Queryer) (T, error)) (T, error) {
	var answer T
	err := store.AsOwnerIn(ctx, q, store.OwnerJudgesCheckStanding, func(q store.Queryer) error {
		var err error
		answer, err = read(q)
		return err
	})
	return answer, err
}

func standingRead[T any](ctx context.Context, f *standingFacts, q store.Queryer, repo string, read func(store.Queryer) (T, error)) (T, error) {
	covered, err := f.covers(ctx, q, repo)
	if err != nil {
		var none T
		return none, err
	}
	if !covered {
		return read(q)
	}
	return judgedRead(ctx, q, read)
}

// standingRows reads rows of several repositories: the owner's of each repository that a project
// the caller sees opens, and the caller's own of every other. combined says that both were read,
// and rows then holds no order. match tells whether judged is own's row, and can keep in judged
// what the caller's read says otherwise.
func standingRows[T any](
	ctx context.Context, f *standingFacts, q store.Queryer, repoOf func(T) string, read func(store.Queryer) ([]T, error),
	match func(own T, judged *T) bool,
) (rows []T, combined bool, err error) {
	own, err := read(q)
	if err != nil {
		return nil, false, err
	}
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil || !hides {
		return own, false, err
	}
	judged, err := judgedRead(ctx, q, read)
	if err != nil {
		return nil, false, err
	}
	repos := make([]string, 0, len(own)+len(judged))
	for _, row := range slices.Concat(own, judged) {
		repos = append(repos, repoOf(row))
	}
	if err := f.learnOpened(ctx, q, viewer, repos); err != nil {
		return nil, false, err
	}
	rows = slices.DeleteFunc(judged, func(row T) bool { return !f.opens(repoOf(row)) })
	covered := len(rows)
	for _, row := range own {
		held := false
		for i := range rows[:covered] {
			held = held || match(row, &rows[i])
		}
		if !held {
			rows = append(rows, row)
		}
	}
	return rows, true, nil
}

func (f *standingFacts) heads(
	ctx context.Context, q store.Queryer, issue string, answers delivery.HeadAnswers, proposed *delivery.ProposedHeadBasis,
) ([]delivery.AttributedHead, error) {
	heads, combined, err := standingRows(ctx, f, q, delivery.AttributedHead.RowRepo,
		func(q store.Queryer) ([]delivery.AttributedHead, error) {
			return f.server.deps.Attributor.HeadsAttributedTo(ctx, q, issue, answers, proposed, nil)
		},
		func(own delivery.AttributedHead, judged *delivery.AttributedHead) bool {
			if own.Number != judged.Number || !strings.EqualFold(own.RowRepo(), judged.RowRepo()) {
				return false
			}
			// An ancestor hidden from the caller can resolve the issue to another repository.
			judged.LinkedRepo = own.LinkedRepo
			return true
		})
	if err != nil || !combined {
		return heads, err
	}
	orderAttributedHeads(heads)
	return heads, nil
}

// orderAttributedHeads gives combined heads the ranks and the order that
// delivery.Attributor.HeadsAttributedTo gives the rows of one read.
func orderAttributedHeads(heads []delivery.AttributedHead) {
	byName := func(a, b delivery.AttributedHead) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.PullRepo, b.PullRepo))
	}
	slices.SortStableFunc(heads, func(a, b delivery.AttributedHead) int {
		return cmp.Or(newerMerge(a.MergeTime(), b.MergeTime()), byName(a, b))
	})
	ranks := map[bool]int{}
	for i := range heads {
		ranks[heads[i].Open]++
		heads[i].MergeRank = ranks[heads[i].Open]
	}
	learned := func(head delivery.AttributedHead) *time.Time {
		if head.CheckedAt == nil || head.EventAt != nil && head.EventAt.After(*head.CheckedAt) {
			return head.EventAt
		}
		return head.CheckedAt
	}
	slices.SortStableFunc(heads, func(a, b delivery.AttributedHead) int {
		newest := newerMerge(
			delivery.MergeTime{Number: a.Number, MergedAt: learned(a)}, delivery.MergeTime{Number: b.Number, MergedAt: learned(b)})
		return cmp.Or(newest, byName(a, b))
	})
}

func (f *standingFacts) merges(
	ctx context.Context, q store.Queryer, read func(store.Queryer) ([]delivery.MergedPullRequest, error),
) ([]delivery.MergedPullRequest, error) {
	pulls, combined, err := standingRows(ctx, f, q, func(pull delivery.MergedPullRequest) string { return pull.Repo }, read,
		func(own delivery.MergedPullRequest, judged *delivery.MergedPullRequest) bool {
			return own.Number == judged.Number && strings.EqualFold(own.Repo, judged.Repo)
		})
	if combined {
		slices.SortStableFunc(pulls, func(a, b delivery.MergedPullRequest) int {
			return cmp.Or(newerMerge(a.MergeTime(), b.MergeTime()), cmp.Compare(a.Repo, b.Repo))
		})
	}
	return pulls, err
}

type newestIssueHead struct {
	head  delivery.NewestHead
	key   delivery.PullRequestKey
	found bool
}

func (f *standingFacts) newestHead(ctx context.Context, q store.Queryer, issue string, answers delivery.HeadAnswers) (newestIssueHead, error) {
	read := func(q store.Queryer) (newest newestIssueHead, err error) {
		newest.head, newest.key, newest.found, err = delivery.NewestPullRequestItemHead(ctx, q, issue, answers)
		return newest, err
	}
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil {
		return newestIssueHead{}, err
	}
	if !hides {
		return read(q)
	}
	newest, err := judgedRead(ctx, q, read)
	if err != nil || !newest.found {
		return newest, err
	}
	if err := f.learnOpened(ctx, q, viewer, []string{newest.key.Repo}); err != nil {
		return newestIssueHead{}, err
	}
	if f.opens(newest.key.Repo) {
		return newest, nil
	}
	return read(q)
}

func (f *standingFacts) subjects(ctx context.Context, q store.Queryer, heads []delivery.AttributedHead) ([]checkStateSubject, error) {
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil {
		return nil, err
	}
	if !hides {
		return checkStateSubjects(ctx, q, heads)
	}
	repos := make([]string, len(heads))
	for i, head := range heads {
		repos[i] = head.RowRepo()
	}
	if err := f.learnOpened(ctx, q, viewer, repos); err != nil {
		return nil, err
	}
	var covered, others []delivery.AttributedHead
	for _, head := range heads {
		if f.opens(head.RowRepo()) {
			covered = append(covered, head)
		} else {
			others = append(others, head)
		}
	}
	subjects, err := judgedRead(ctx, q, func(q store.Queryer) ([]checkStateSubject, error) {
		return checkStateSubjects(ctx, q, covered)
	})
	if err != nil || len(others) == 0 {
		return subjects, err
	}
	own, err := checkStateSubjects(ctx, q, others)
	if err != nil {
		return nil, err
	}
	for _, subject := range own {
		at := slices.IndexFunc(subjects, func(held checkStateSubject) bool {
			return held.repo == subject.repo && held.head == subject.head
		})
		if at < 0 {
			subjects = append(subjects, subject)
			continue
		}
		held := &subjects[at]
		held.current = held.current || subject.current
		held.pullRequests = append(held.pullRequests, subject.pullRequests...)
		slices.SortStableFunc(held.pullRequests, func(a, b checkStatePullRequest) int { return a.number - b.number })
	}
	slices.SortFunc(subjects, func(a, b checkStateSubject) int {
		return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.head, b.head))
	})
	return subjects, nil
}

func (f *standingFacts) answeredCommitPulls(ctx context.Context, q store.Queryer, shas []string, now time.Time) (map[[2]string]bool, error) {
	read := func(q store.Queryer) (map[[2]string]bool, error) {
		return delivery.AnsweredCommitPulls(ctx, q, shas, now)
	}
	own, err := read(q)
	if err != nil {
		return nil, err
	}
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil || !hides {
		return own, err
	}
	judged, err := judgedRead(ctx, q, read)
	if err != nil {
		return nil, err
	}
	repos := make([]string, 0, len(judged))
	for pair := range judged {
		repos = append(repos, pair[0])
	}
	if err := f.learnOpened(ctx, q, viewer, repos); err != nil {
		return nil, err
	}
	for pair, held := range judged {
		if f.opens(pair[0]) {
			own[pair] = held
		}
	}
	return own, nil
}

// hiddenHeadElsewhere says whether tested's commit is also the head of a pull request of issue in another repository,
// for a caller from whom rows are hidden. It reads every repository, also one that is closed to the caller, since their
// result would else be recorded for one repository where the commit names two.
func (f *standingFacts) hiddenHeadElsewhere(ctx context.Context, issue string, tested checkStateSubject) (bool, error) {
	if _, hides, err := f.hidingViewer(ctx); err != nil || !hides {
		return false, err
	}
	subjects, err := judgedRead(ctx, f.server.deps.Store.Pool, func(q store.Queryer) ([]checkStateSubject, error) {
		heads, err := f.server.deps.Attributor.HeadsAttributedTo(ctx, q, issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return nil, err
		}
		return checkStateSubjects(ctx, q, heads)
	})
	return slices.ContainsFunc(subjects, func(subject checkStateSubject) bool {
		return subject.head == tested.head && subject.repo != tested.repo
	}), err
}

type storedHead struct{ stored, unattributed bool }

func (f *standingFacts) headStoredAt(
	ctx context.Context, q store.Queryer, repo, sha, issue string, answers delivery.HeadAnswers,
) (storedHead, error) {
	return standingRead(ctx, f, q, repo, func(q store.Queryer) (head storedHead, err error) {
		head.stored, head.unattributed, err = delivery.HeadStoredAt(ctx, q, repo, sha, issue, answers)
		return head, err
	})
}

func (f *standingFacts) currentDeploys(ctx context.Context, q store.Queryer, repo string) ([]displaymodel.Deploy, error) {
	return standingRead(ctx, f, q, repo, func(q store.Queryer) ([]displaymodel.Deploy, error) {
		return delivery.CurrentDeploys(ctx, q, repo)
	})
}

// ciMaps reads the CI checks maps of repos as the judgement takes them, and as the caller reads them.
func (f *standingFacts) ciMaps(ctx context.Context, q store.Queryer, repos []string) (judged, own map[string]cichecks.Map, err error) {
	own, err = cichecks.ReadHeads(ctx, q, repos)
	if err != nil {
		return nil, nil, err
	}
	viewer, hides, err := f.hidingViewer(ctx)
	if err != nil || !hides {
		return own, own, err
	}
	if err := f.learnOpened(ctx, q, viewer, repos); err != nil {
		return nil, nil, err
	}
	covered := slices.DeleteFunc(slices.Clone(repos), func(repo string) bool { return !f.opens(repo) })
	held, err := judgedRead(ctx, q, func(q store.Queryer) (map[string]cichecks.Map, error) {
		return cichecks.ReadHeads(ctx, q, covered)
	})
	if err != nil {
		return nil, nil, err
	}
	judged = maps.Clone(own)
	maps.Copy(judged, held)
	return judged, own, nil
}

// standingCIRecord is the CI record of one head, hidden where the caller may not read all of its rows, or the error that kept
// that head's record unread.
type standingCIRecord struct {
	cievents.Head
	hidden bool
	err    error
}

func (f *standingFacts) ciRecord(ctx context.Context, repo, sha string) (recorded cievents.Head, hidden bool, err error) {
	record := f.ciRecords(ctx, []cievents.HeadRef{{Repo: repo, SHA: sha}})[0]
	return record.Head, record.hidden, record.err
}

// ciRecords reads the CI record of each of heads, in their order.
func (f *standingFacts) ciRecords(ctx context.Context, heads []cievents.HeadRef) []standingCIRecord {
	evidence := f.server.deps.ciEvidence()
	stored, ok := evidence.(cievents.StoreReader)
	records := make([]standingCIRecord, len(heads))
	var own, judged []int
	for i, head := range heads {
		covered := false
		if ok {
			covered, records[i].err = f.covers(ctx, stored.Queryer, head.Repo)
		}
		switch {
		case records[i].err != nil:
		case covered:
			judged = append(judged, i)
		default:
			own = append(own, i)
		}
	}
	readInto(records, heads, own, func(refs []cievents.HeadRef) ([]standingCIRecord, error) {
		read, err := evidence.ReadHeads(ctx, refs)
		if err != nil {
			return nil, err
		}
		answers := make([]standingCIRecord, len(read))
		for i := range read {
			answers[i].Head = read[i]
		}
		return answers, nil
	})
	readInto(records, heads, judged, func(refs []cievents.HeadRef) ([]standingCIRecord, error) { return f.judgedCIRecords(ctx, refs) })
	return records
}

// readInto reads the heads at places in one call and puts each answer, or the call's error, at its place in records.
func readInto(records []standingCIRecord, heads []cievents.HeadRef, places []int, read func([]cievents.HeadRef) ([]standingCIRecord, error)) {
	if len(places) == 0 {
		return
	}
	refs := make([]cievents.HeadRef, len(places))
	for i, place := range places {
		refs[i] = heads[place]
	}
	answers, err := read(refs)
	for i, place := range places {
		if err != nil {
			records[place].err = err
			continue
		}
		records[place] = answers[i]
	}
}

func (f *standingFacts) judgedCIRecords(ctx context.Context, refs []cievents.HeadRef) ([]standingCIRecord, error) {
	ctx, tx, _, err := f.server.beginItemRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	own, err := cievents.ReadHeads(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	judged, err := judgedRead(ctx, tx, func(q store.Queryer) ([]cievents.Head, error) { return cievents.ReadHeads(ctx, q, refs) })
	if err != nil {
		return nil, err
	}
	records := make([]standingCIRecord, len(refs))
	for i := range records {
		// The record's gaps also come from server-only tables, which tell the caller's read nothing.
		if own[i].Known == judged[i].Known && reflect.DeepEqual(own[i].Runs, judged[i].Runs) && reflect.DeepEqual(own[i].Suites, judged[i].Suites) {
			records[i].Head = own[i]
			continue
		}
		records[i].Head, records[i].hidden = judged[i], true
	}
	return records, nil
}

// branchCommits reads the stored membership of shas on branch, and nothing where covers refuses repo.
func (f *standingFacts) branchCommits(
	ctx context.Context, q store.Queryer, repo, branch string, shas []string,
) (map[string]delivery.BranchCommit, error) {
	covered, err := f.covers(ctx, q, repo)
	if err != nil || !covered {
		return nil, err
	}
	return judgedRead(ctx, q, func(q store.Queryer) (map[string]delivery.BranchCommit, error) {
		rows, err := q.Query(ctx, `
			select sha, on_branch, checked_at from branch_commits
			where repo = lower($1) and branch = $2 and sha = any($3::text[])`, repo, branch, shas)
		if err != nil {
			return nil, fmt.Errorf("read which commits of %s are on %s: %w", repo, branch, err)
		}
		commits := map[string]delivery.BranchCommit{}
		var sha string
		var commit delivery.BranchCommit
		if _, err := pgx.ForEachRow(rows, []any{&sha, &commit.OnBranch, &commit.CheckedAt}, func() error {
			commits[sha] = commit
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read which commits of %s are on %s: %w", repo, branch, err)
		}
		return commits, nil
	})
}

func branchCommitAnswer(commit delivery.BranchCommit, found bool, now time.Time) delivery.BranchAnswer {
	switch {
	case !found:
		return delivery.BranchUnknown
	case commit.OnBranch:
		return delivery.BranchCarries
	case now.Sub(commit.CheckedAt) < delivery.BranchCommitStaleAfter:
		return delivery.BranchDoesNotCarry
	}
	return delivery.BranchUnknown
}

// commitHolds reads the stored answer, and HoldUnknown where none is stored or covers refuses repo.
func (f *standingFacts) commitHolds(ctx context.Context, q store.Queryer, repo, commit, merge string) (delivery.HoldAnswer, error) {
	covered, err := f.covers(ctx, q, repo)
	if err != nil || !covered {
		return delivery.HoldUnknown, err
	}
	return judgedRead(ctx, q, func(q store.Queryer) (delivery.HoldAnswer, error) {
		var holds bool
		err := q.QueryRow(ctx, `select holds from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3`,
			repo, commit, merge).Scan(&holds)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return delivery.HoldUnknown, nil
		case err != nil:
			return delivery.HoldUnknown, fmt.Errorf("read whether %s of %s holds %s: %w", commit, repo, merge, err)
		case holds:
			return delivery.Holds, nil
		}
		return delivery.DoesNotHold, nil
	})
}

// stillCurrent compares with the stored membership only, read as the comparison read it.
func (compared comparedBranchCommit) stillCurrent(
	ctx context.Context, facts *standingFacts, q store.Queryer, key [3]string, now time.Time,
) (bool, error) {
	if !compared.judged {
		return compared.stored.StillCurrent(ctx, q, key[0], key[2], now)
	}
	commits, err := facts.branchCommits(ctx, q, key[0], key[1], []string{key[2]})
	commit, found := commits[key[2]]
	return compared.answer == branchCommitAnswer(commit, found, now), err
}

func (c *comparisonReader) learnBranchCommits(ctx context.Context, repo, branch string, shas []string) {
	commits, err := c.facts.branchCommits(ctx, c.server.deps.Store.Pool, repo, branch, shas)
	if err != nil {
		slog.Warn("dispatch: read which compared commits a branch carries", "repo", repo, "branch", branch, "error", err)
		return
	}
	now := c.server.resultsNow()
	for sha, commit := range commits {
		answer := branchCommitAnswer(commit, true, now)
		// A read-only request can have learned from GitHub a merge that the stored no predates.
		if answer == delivery.BranchUnknown || answer == delivery.BranchDoesNotCarry && c.readOnly {
			continue
		}
		c.commits[[3]string{repo, branch, sha}] = comparedBranchCommit{answer: answer, judged: true}
	}
}

func (c *comparisonReader) liveRepository(ctx context.Context, check displaymodel.CheckBlock) (string, bool) {
	repo, answered := c.repositoryOf(ctx, check.IssueKey)
	if !answered || repo == nil {
		return "", false
	}
	return cmp.Or(ciRepoScope(check), *repo), true
}

// judgeLiveDeploys keeps the deploys that withLiveDeploy compares check with, and which of them the
// caller may not read.
func (c *comparisonReader) judgeLiveDeploys(ctx context.Context, check displaymodel.CheckBlock) {
	if !readsTheLiveDeploy(check) {
		return
	}
	repo, resolved := c.liveRepository(ctx, check)
	if _, held := c.deploys[repo]; held || !resolved {
		return
	}
	_, hides, err := c.facts.hidingViewer(ctx)
	if err == nil && !hides {
		return
	}
	var deploys []displaymodel.Deploy
	if err == nil {
		deploys, err = c.readLiveDeploys(ctx, repo)
	}
	if c.deploys == nil {
		c.deploys = map[string]currentDeploysAnswer{}
	}
	c.deploys[repo] = currentDeploysAnswer{deploys: deploys, err: err}
}

func (c *comparisonReader) readLiveDeploys(ctx context.Context, repo string) ([]displaymodel.Deploy, error) {
	ctx, tx, viewer, err := c.server.beginItemRead(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	deploys, err := c.facts.currentDeploys(ctx, tx, repo)
	if err != nil || len(deploys) == 0 || !c.captureItemIdentities {
		return deploys, err
	}
	readable, err := c.server.currentDeploysOn(ctx, tx, viewer, repo)
	if err != nil {
		return nil, err
	}
	for _, deploy := range deploys {
		if slices.ContainsFunc(readable, func(own displaymodel.Deploy) bool { return own.ID == deploy.ID }) {
			continue
		}
		if c.hiddenDeploys == nil {
			c.hiddenDeploys = map[[2]string]bool{}
		}
		c.hiddenDeploys[[2]string{repo, deploy.Program}] = true
	}
	return deploys, nil
}

// notCountedByAHiddenDeploy is one text for both reasons of markNotCounted, since telling them apart
// would confirm a hidden deploy's commit and bound its time.
const notCountedByAHiddenDeploy = "it is no result of the current deploy of the program this check reads"

func (c *comparisonReader) withholdHiddenDeploy(ctx context.Context, check *displaymodel.CheckBlock, compared comparison) {
	if compared.deploy == nil {
		return
	}
	repo, _ := c.liveRepository(ctx, *check)
	if !c.hiddenDeploys[[2]string{repo, compared.program}] {
		return
	}
	check.PassStands.Deploy, check.PassStands.Commit = nil, ""
	for i := range check.Results {
		result := &check.Results[i]
		if result.CommitSHA != compared.deploy.Commit || result.CreatedAt.Before(compared.deploy.DeployedAt) {
			result.NotCounted = notCountedByAHiddenDeploy
		}
	}
}

func (c *comparisonReader) hideCI(head delivery.NewestHead) {
	if c.hiddenCI == nil {
		c.hiddenCI = map[ciHeadKey]bool{}
	}
	c.hiddenCI[ciHeadKeyOf(head.Repo, head.HeadSHA)] = true
}
