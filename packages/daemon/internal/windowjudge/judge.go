// Package windowjudge observes the recorded-history replay with the merge window's own rules: at
// every moment of an observed repository it evaluates the recorded facts with the canonical
// evaluator through the public mergewindowreplay bridge, under each repository's configured
// queue cap and in review mode, and judges the verdicts against the rule judge (CheckRules).
// GitHubRule alone changes the queue; missing observations remain unread.
package windowjudge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	bridge "github.com/sjawhar/envoy/mergewindowreplay"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/sim/windowfeed"
)

// Rule observes all subjects at every moment of an observed repository's replay, immediately
// before each recorded stay enters the run's queue, and, once the run has ended, at every moment
// after the repository's last step (ObserveEnd). Queue heads come from actual run entries.
// Other pull facts are read at each pull's Reached moment, and repository facts at the moment
// itself. Prepare derives delivery rank from raw issue records. Captured clones are read only by canonical local
// executors in owned scratch; an answers file stands in for a repository's clone. It keeps the
// entering pull request's own verdict and counts every other verdict by kind, counts the Git
// questions of each observed repository in its book, and judges each evaluation against the
// merge window's rules (judgeRules). A non-nil repos observes only those repositories; the
// queue of every repository still runs.
type Rule struct {
	github        *queue.GitHubRule
	repos         []string
	feeds         map[string]*windowfeed.Feed
	gaps          map[string]*gaps
	books         map[string]*questionBook
	created       map[string]map[int]time.Time
	merged        map[string]map[int]time.Time
	seen          map[string]map[int]enteredHead
	from          time.Time
	reachStart    time.Time
	reachEnd      time.Time
	verdicts      []sim.EntryVerdict
	others        map[string]int
	err           error
	readers       map[string]*gitReader
	scratchParent string
	// caps is the queue cap of each repository the snapshots are prepared with, a setting of the
	// replay (capsNamed), 0 for a repository it does not name, and capsGiven whether the rule's
	// name gave them.
	caps      map[string]uint
	capsGiven bool
	// base is the evaluator's rank as ProbeRank found it, before the first moment; reads is each
	// observed repository's complete reads; issues is the window's issues and blocking their
	// blocked_by links by blocker, which recordFacts reads beside the feed; judged is the rule
	// judge's account of the moments it judged.
	base     RankBase
	reads    map[string][]time.Time
	issues   map[string]*window.Issue
	blocking map[string][]blockLink
	judged   *judgement
	// plant, set by a test alone, changes each evaluation as a faulty evaluator would before any
	// row or judgement reads it.
	plant func(in bridge.SnapshotInput, at time.Time, e bridge.Evaluation) bridge.Evaluation
}

type projectedPull struct {
	headSHA, recordedBase string
	open                  *bool
	merged                *time.Time
	issueKey              string
	issueFacts            *bridge.IssueFacts
	missing               []windowfeed.Missing
	facts                 bridge.PullRequest
	reviewsRead           bool
}

// gitReader is one repository's source of Git answers: a captured clone's executor, which
// answers what the memos lack, or an answers file, whose answers fill the memos and which has
// no executor, so a question the file lacks stays unanswered.
type gitReader struct {
	executor  *bridge.LocalExecutor
	carry     map[bridge.CarryQuestion]bridge.ForwardMergeAnswer
	conflicts bridge.Answers
}

type enteredHead struct {
	head string
	at   time.Time
}

var (
	_ sim.WindowObserver   = (*Rule)(nil)
	_ sim.GitDirsObserver  = (*Rule)(nil)
	_ sim.AnswersObserver  = (*Rule)(nil)
	_ sim.EntryObserver    = (*Rule)(nil)
	_ sim.QuestionObserver = (*Rule)(nil)
	_ sim.RuleJudge        = (*Rule)(nil)
	_ sim.EndObserver      = (*Rule)(nil)
	_ sim.GroupsBuilt      = (*Rule)(nil)
	_ io.Closer            = (*Rule)(nil)
)

// ObserveWindow reads the run-safe window once before any queue step: the evaluator's rank by
// the run-time probe (ProbeRank), a feed of each observed repository, what that repository's read
// gaps leave unknown (classifyGaps), an empty book of its Git questions, its complete reads, and
// the window's blocked_by links. It refuses a repos or caps name that is no repository the window
// records, and fails with the probe's own refusal where the probe finds no rank.
func (r *Rule) ObserveWindow(w *window.Window) error {
	repos := r.repos
	if repos == nil {
		repos = slices.Sorted(maps.Keys(w.Repositories))
	}
	for _, repo := range repos {
		if w.Repositories[repo] == nil {
			return fmt.Errorf("recorded-window repos: %s is no repository the window records; it records %s",
				repo, strings.Join(slices.Sorted(maps.Keys(w.Repositories)), ", "))
		}
	}
	if r.capsGiven {
		for _, repo := range slices.Sorted(maps.Keys(r.caps)) {
			if w.Repositories[repo] == nil {
				return fmt.Errorf("recorded-window caps: %s is no repository the window records; it records %s",
					repo, strings.Join(slices.Sorted(maps.Keys(w.Repositories)), ", "))
			}
		}
	}
	base, err := ProbeRank(context.Background())
	if err != nil {
		return fmt.Errorf("recorded-window: the run-time rank probe found no rank of the evaluator, so no verdict difference can be classified: %w", err)
	}
	r.base = base
	r.from = w.From
	r.reachStart = w.From.Add(-time.Duration(w.Before)).UTC()
	r.reachEnd = w.End().UTC()
	r.feeds = make(map[string]*windowfeed.Feed, len(repos))
	r.gaps = make(map[string]*gaps, len(repos))
	r.books = make(map[string]*questionBook, len(repos))
	r.created = make(map[string]map[int]time.Time, len(repos))
	r.merged = make(map[string]map[int]time.Time, len(repos))
	r.reads = make(map[string][]time.Time, len(repos))
	for _, repo := range repos {
		feed, err := windowfeed.New(w, []string{repo})
		if err != nil {
			return err
		}
		// A read gap has no observation time, so one view holds the repository's gaps at every moment.
		view, err := feed.Select(repo, w.From, nil, nil)
		if err != nil {
			return err
		}
		r.feeds[repo], r.gaps[repo] = feed, classifyGaps(repo, view.Unreadable)
		r.books[repo] = newQuestionBook()
		pulls := w.Repositories[repo].PullRequests
		created, merged := make(map[int]time.Time, len(pulls)), make(map[int]time.Time)
		for i := range pulls {
			p := &pulls[i]
			if !p.Created.IsZero() {
				created[p.Number] = p.Created.UTC()
			}
			if !p.Merged.IsZero() {
				merged[p.Number] = p.Merged.UTC()
			}
		}
		r.created[repo], r.merged[repo] = created, merged
		r.reads[repo] = w.Repositories[repo].CompleteReads
	}
	r.issues, r.blocking = w.Issues, blockingOf(w.Issues)
	r.judged = newJudgement()
	r.seen = make(map[string]map[int]enteredHead)
	r.others = make(map[string]int)
	return nil
}

// ConfigureGitDirs opens one canonical executor per captured repository.
// A partial failure closes every executor already opened and removes the owned parent.
func (r *Rule) ConfigureGitDirs(dirs map[string]string) error {
	if len(dirs) == 0 {
		return nil
	}
	parent, err := os.MkdirTemp("", "windowjudge-*")
	if err != nil {
		return fmt.Errorf("create recorded-window scratch: %w", err)
	}
	r.scratchParent = parent
	if r.readers == nil {
		r.readers = make(map[string]*gitReader, len(dirs))
	}
	for _, repo := range slices.Sorted(maps.Keys(dirs)) {
		if r.readers[repo] != nil {
			return errors.Join(oneSource(repo), r.Close())
		}
		executor, err := bridge.NewLocalExecutor(context.Background(), dirs[repo], repo, parent, 0)
		if err != nil {
			return errors.Join(fmt.Errorf("open captured clone of %s: %w", repo, err), r.Close())
		}
		r.readers[repo] = &gitReader{
			executor: executor, carry: make(map[bridge.CarryQuestion]bridge.ForwardMergeAnswer),
			conflicts: make(bridge.Answers),
		}
	}
	return nil
}

// ConfigureAnswers reads the answers file of each repository paths names (bridge.ReadAnswerFile)
// and loads it in place of a captured clone (LoadAnswers).
func (r *Rule) ConfigureAnswers(paths map[string]string) error {
	for _, repo := range slices.Sorted(maps.Keys(paths)) {
		file, err := bridge.ReadAnswerFile(paths[repo], repo)
		if err != nil {
			return fmt.Errorf("read the answers file of %s: %w", repo, err)
		}
		if err := r.LoadAnswers(repo, file); err != nil {
			return err
		}
	}
	return nil
}

// LoadAnswers makes f repo's source of Git answers: its conflict and listing answers, by their base
// and question, and its carry answers, by their base and pair, fill the memos of a reader with no
// executor, so a question f lacks stays unanswered. The entry-base questions and the merge
// lister's are looked up in the one memo (gitReader.ask), so a question both families list reads
// one answer. Recorded Git gaps still withhold the answers they cover. It refuses a repository
// that has a captured clone or another answers file.
func (r *Rule) LoadAnswers(repo string, f bridge.AnswerFile) error {
	if f.Repo != repo {
		return fmt.Errorf("the answers file of %s holds another repository's answers", repo)
	}
	if r.readers[repo] != nil {
		return oneSource(repo)
	}
	reader := &gitReader{
		carry:     make(map[bridge.CarryQuestion]bridge.ForwardMergeAnswer, len(f.Carries)),
		conflicts: make(bridge.Answers, len(f.Conflicts)+len(f.Listing)),
	}
	for _, family := range [][]bridge.BaseAnswer{f.Conflicts, f.Listing} {
		for _, conflict := range family {
			reader.conflicts[bridge.ConflictKeyOf(conflict.Base, conflict.Answer.Question)] = conflict.Answer
		}
	}
	for _, carry := range f.Carries {
		reader.carry[bridge.CarryQuestion{Base: carry.Base, Pair: carry.Answer.Pair}] = carry.Answer
	}
	if r.readers == nil {
		r.readers = make(map[string]*gitReader)
	}
	r.readers[repo] = reader
	return nil
}

// oneSource refuses a second source of Git answers for repo.
func oneSource(repo string) error {
	return fmt.Errorf("%s has a source of Git answers already: a repository takes one captured clone or one answers file", repo)
}

// Close removes only owned executors and their scratch parent. Repeated calls are harmless.
func (r *Rule) Close() error {
	var err error
	for _, repo := range slices.Sorted(maps.Keys(r.readers)) {
		if executor := r.readers[repo].executor; executor != nil {
			err = errors.Join(err, executor.Close())
		}
	}
	r.readers = nil
	r.created, r.merged = nil, nil
	if r.scratchParent != "" {
		err = errors.Join(err, os.RemoveAll(r.scratchParent))
		r.scratchParent = ""
	}
	return err
}

// EntryVerdicts returns the observations the simulator copies before closing the rule.
func (r *Rule) EntryVerdicts() []sim.EntryVerdict { return r.verdicts }

// OtherVerdictCounts returns the count by kind of every verdict no row keeps.
func (r *Rule) OtherVerdictCounts() map[string]int { return r.others }

// ObservationErr returns the first fatal observation error, including a retained-row refusal.
func (r *Rule) ObservationErr() error { return r.err }

// QuestionReports returns each observed repository's account of its Git questions, in the
// order of their names, with its merge list (listingBook.report), the second family apart.
func (r *Rule) QuestionReports() []sim.QuestionReport {
	reports := make([]sim.QuestionReport, 0, len(r.books))
	for _, repo := range slices.Sorted(maps.Keys(r.books)) {
		b := r.books[repo]
		reports = append(reports, sim.QuestionReport{
			Repo: repo, Steps: b.steps, Between: b.between, Unplanned: b.unplanned, Asked: b.asked, BetweenAsked: b.betweenAsked,
			Distinct: len(b.conflicts), DistinctCapped: b.conflictsCapped, Covered: b.covered,
			Unanswered: b.unanswered, MaxPerStep: b.maxPerStep, CarryAsked: b.carryAsked,
			CarryDistinct: len(b.carries), CarryDistinctCapped: b.carriesCapped,
			Listing: b.listing.report(b.conflictsCapped),
		})
	}
	return reports
}

// RecordQuestions keeps the distinct questions of each repository paths names, for
// WriteQuestions to write to its path. It refuses a repository the rule does not observe, a path
// whose directory is missing or no directory, and a path that exists already, before any step,
// rather than after the run.
func (r *Rule) RecordQuestions(paths map[string]string) error {
	for _, repo := range slices.Sorted(maps.Keys(paths)) {
		book := r.books[repo]
		if book == nil {
			return fmt.Errorf("recorded-window observes no repository %s, so it records none of its questions", repo)
		}
		path := paths[repo]
		if info, err := os.Stat(filepath.Dir(path)); err != nil {
			return fmt.Errorf("the questions file %s of %s has no directory to be written in: %w", path, repo, err)
		} else if !info.IsDir() {
			return fmt.Errorf("the questions file %s of %s has no directory to be written in: %s is no directory", path, repo,
				filepath.Dir(path))
		}
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("the questions file %s of %s exists already, and it is never overwritten", path, repo)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("check the questions file of %s: %w", repo, err)
		}
		book.file, book.bases, book.path = &bridge.QuestionFile{Repo: repo}, make(map[string]int), path
	}
	return nil
}

// Questions returns the distinct questions recorded for repo, in the order the run first listed
// them, and false for a repository whose questions the rule does not record.
func (r *Rule) Questions(repo string) (bridge.QuestionFile, bool) {
	book := r.books[repo]
	if book == nil || book.file == nil {
		return bridge.QuestionFile{}, false
	}
	return *book.file, true
}

// WriteQuestions writes each recorded repository's questions to the new file RecordQuestions
// named for it (bridge.WriteQuestionFile).
func (r *Rule) WriteQuestions() error {
	for _, repo := range slices.Sorted(maps.Keys(r.books)) {
		if book := r.books[repo]; book.file != nil {
			if err := bridge.WriteQuestionFile(book.path, *book.file); err != nil {
				return fmt.Errorf("write the questions of %s: %w", repo, err)
			}
		}
	}
	return nil
}

// RebuiltGroups delegates the queue's rebuild accounting unchanged.
func (r *Rule) RebuiltGroups(repo string) []time.Time { return r.github.RebuiltGroups(repo) }

// Step judges the moments of an observed repository without filtering entries or scheduling
// extra passes: first each recorded merge boundary and read transition that fell since the
// repository's last judged moment (catchUp), and then the step's own moment, once for each
// instant and again for each further step at it that asks to enter the queue, whose entering
// pull requests' own verdicts it keeps (record) and whose recorded merges the merge lister reads
// (list). A step at an instant judged already with no pull request waiting to enter is not
// judged again. Each pull request's work clock as a step that read the pull requests left it is
// kept for the moments after that step (pullsAt).
func (r *Rule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	if r.feeds == nil || !r.observes(q.Repo) {
		return r.github.Step(q, at)
	}
	if r.err != nil {
		return sim.MergeStep{}
	}
	seen := r.seen[q.Repo]
	if seen == nil {
		seen = make(map[int]enteredHead)
		r.seen[q.Repo] = seen
	}
	var pulls []sim.QueuePull
	last, judged := r.judged.last[q.Repo]
	fresh := !judged || !at.Equal(last)
	if fresh || len(q.Waiting) > 0 {
		pulls = q.Pulls()
		if fresh {
			r.catchUp(q, pulls, seen, at, betweenSteps)
		}
		if r.err == nil {
			in, missing := r.snapshot(q, pulls, seen, at, nil)
			evaluation, answers := r.evaluate(in, at, atStep)
			if r.err == nil && len(q.Waiting) > 0 {
				r.record(q, pulls, evaluation, missing, at)
			}
			if r.err == nil {
				s := r.judgeRules(in, evaluation, answers, at, fresh, atStep)
				if r.err == nil && len(q.Waiting) > 0 {
					r.list(s, q.Record, q.Waiting, at)
				}
			}
		}
		if r.err != nil {
			return sim.MergeStep{}
		}
		r.judged.clocks[q.Repo] = clocksOf(r.judged.clocks[q.Repo], pulls)
	}
	step := r.github.Step(q, at)
	for _, number := range step.Enters {
		waiting := slices.IndexFunc(q.Waiting, func(e sim.QueueEntry) bool { return e.PullRequest == number })
		if waiting < 0 || q.Waiting[waiting].RecordedEntered.Before(r.from) {
			// A stay already standing before the run has no observed entry head.
			continue
		}
		for _, p := range pulls {
			if p.Number == number && p.Head != "" {
				seen[number] = enteredHead{head: p.Head, at: at}
				break
			}
		}
	}
	return step
}

// observes reports whether the rule observes repo's moments: every repository without repos.
func (r *Rule) observes(repo string) bool {
	if r.repos == nil {
		return true
	}
	_, found := slices.BinarySearch(r.repos, repo)
	return found
}

// noVerdict is the kind of the row of an entering pull request the evaluation gave no verdict.
const noVerdict = "no-verdict"

// record keeps one row for each waiting entry: the entering pull request's own verdict, or a
// no-verdict row where the evaluation holds none. Every other verdict only adds to its kind's
// count; no other row or nested slice is retained. A row past sim.MaxEntryVerdicts sets r.err,
// which stops the run rather than dropping or truncating rows.
func (r *Rule) record(q sim.Queue, pulls []sim.QueuePull, evaluation bridge.Evaluation, missing map[int][]string, at time.Time) {
	atText := at.UTC().Format(time.RFC3339Nano)
	for _, entry := range q.Waiting {
		if len(r.verdicts) >= sim.MaxEntryVerdicts {
			r.err = fmt.Errorf("entry verdict rows reached their bound of %d at %s %s: a run keeps no more rows and drops none",
				sim.MaxEntryVerdicts, q.Repo, atText)
			return
		}
		row := sim.EntryVerdict{
			Repo: q.Repo, At: atText, Entry: entry.PullRequest, PullRequest: entry.PullRequest,
			Kind: noVerdict, Missing: slices.Clone(missing[entry.PullRequest]),
			Line: "the entering pull request is in no verdict of the snapshot", QueueCap: r.caps[q.Repo], ApprovalMode: "review",
		}
		own := false
		for _, head := range evaluation.Heads {
			for _, v := range head.PullRequests {
				if own || v.Number != entry.PullRequest {
					r.others[bridge.Name(v.Kind)]++
					continue
				}
				own = true
				row.Head, row.Kind, row.Unread, row.Line = head.Head, bridge.Name(v.Kind), slices.Clone(v.Unread), v.Line
				if v.Kind != bridge.NotJudged && len(v.Unread) == 0 &&
					!slices.Contains(row.Missing, "reviewer_permission") && !slices.Contains(row.Missing, "review_observations") {
					// A settled verdict with read reviews has no unproved carry.
					row.Missing = slices.DeleteFunc(row.Missing, func(field string) bool { return field == "forward_merge_carry" })
				}
			}
		}
		if !own {
			if len(r.reads[q.Repo]) == 0 && !slices.Contains(row.Missing, readTimes.Field) {
				row.Missing = append(row.Missing, readTimes.Field)
			}
			for _, p := range pulls {
				if p.Number == entry.PullRequest {
					row.Head = p.Head
					break
				}
			}
		}
		r.verdicts = append(r.verdicts, row)
	}
}

// judge prepares once, with the repository's queue cap (caps), so carry proof, conflict
// planning and evaluation share one snapshot. It lists the snapshot's carry questions, and its
// movable conflict questions where it has a read moment and a base, whatever source of Git answers
// the repository has, and counts them in the repository's book, apart for a recorded moment rather
// than a step (between). Answers the repository's Git gaps cover are never asked and stay
// unanswered; a clone is asked only what its memo lacks, and an answers file is never asked. It
// answers the evaluation and the directional answers the evaluation read: those of the
// snapshot's own questions where a Git gap covers any commit.
func (r *Rule) judge(in bridge.SnapshotInput, at time.Time, between bool) (bridge.Evaluation, bridge.Answers) {
	if r.err != nil {
		return bridge.Evaluation{}, nil
	}
	prepared, err := bridge.Prepare(in, r.caps[in.Repo], at)
	if err != nil {
		r.err = fmt.Errorf("prepare %s at %s: %w", in.Repo, at.Format(time.RFC3339Nano), err)
		return bridge.Evaluation{}, nil
	}
	reader, book := r.readers[in.Repo], r.books[in.Repo]
	unknown := r.gaps[in.Repo].answers(in.PullRequests)
	lookups := bridge.CarryLookups{}
	carryQuestions := prepared.CarryQuestions()
	if reader != nil && len(carryQuestions) > 0 {
		memo := reader.carry
		if reader.executor != nil {
			var byBase map[string][]bridge.ForwardMergePair
			for _, q := range carryQuestions {
				if _, held := memo[q]; !held && !unknown.carry(q.Pair) {
					if byBase == nil {
						byBase = make(map[string][]bridge.ForwardMergePair)
					}
					byBase[q.Base] = append(byBase[q.Base], q.Pair)
				}
			}
			for _, base := range slices.Sorted(maps.Keys(byBase)) {
				for batch := range slices.Chunk(byBase[base], bridge.MaxBatchSize) {
					response, err := reader.executor.ForwardMerges(context.Background(), base, batch)
					if err != nil {
						r.err = fmt.Errorf("forward merges of %s at %s: %w", in.Repo, base, err)
						return bridge.Evaluation{}, nil
					}
					for _, answer := range response.Answers {
						memo[bridge.CarryQuestion{Base: base, Pair: answer.Pair}] = answer
					}
				}
			}
		}
		lookups.Answer = func(base string, pair bridge.ForwardMergePair) (bridge.ForwardMergeAnswer, bool) {
			if unknown.carry(pair) {
				return bridge.ForwardMergeAnswer{}, false
			}
			answer, ok := memo[bridge.CarryQuestion{Base: base, Pair: pair}]
			return answer, ok
		}
	}
	preparedWindow := prepared.ProveCarry(lookups)
	planned := in.ReadAt != nil && in.BaseSHA != ""
	var questions []bridge.Question
	if planned {
		questions = preparedWindow.MovableQuestions()
	}
	if err := book.count(in.BaseSHA, planned, questions, carryQuestions, between); err != nil {
		r.err = err
		return bridge.Evaluation{}, nil
	}
	var answers bridge.Answers
	if reader != nil && planned {
		if err := reader.ask(in.BaseSHA, questions, unknown); err != nil {
			r.err = fmt.Errorf("conflicts of %s at %s: %w", in.Repo, in.BaseSHA, err)
			return bridge.Evaluation{}, nil
		}
		answers = reader.conflicts
		if unknown.any() {
			// The memo may hold a covered question another snapshot asked under other pull
			// requests' heads, or an answers file may hold it; the evaluation and the rule judge
			// read only this snapshot's answered, uncovered questions.
			known := make(bridge.Answers, len(questions))
			for _, q := range questions {
				key := bridge.ConflictKeyOf(in.BaseSHA, q)
				if answer, held := answers[key]; held && !unknown.conflict(q) {
					known[key] = answer
				}
			}
			answers = known
		}
	}
	book.settle(in.BaseSHA, questions, unknown, answers)
	return preparedWindow.Judge(answers), answers
}

// ask asks the executor of reader, a captured clone's, each of questions at base that no recorded
// Git gap covers (unknown) and the memo lacks, and keeps each answer in the memo, by its question
// and base. Both families of conflict questions, the entry-base questions (judge) and the merge
// lister's (list), are looked up through it, so a question of either is asked once. A reader of
// an answers file has no executor and is asked nothing: a question its file lacks stays
// unanswered.
func (reader *gitReader) ask(base string, questions []bridge.Question, unknown unknownAnswers) error {
	if reader.executor == nil {
		return nil
	}
	var pending []bridge.Question
	for _, q := range questions {
		if _, held := reader.conflicts[bridge.ConflictKeyOf(base, q)]; !held && !unknown.conflict(q) {
			pending = append(pending, q)
		}
	}
	for batch := range slices.Chunk(pending, bridge.MaxBatchSize) {
		response, err := reader.executor.Conflicts(context.Background(), base, batch)
		if err != nil {
			return err
		}
		for _, answer := range response.Answers {
			reader.conflicts[bridge.ConflictKeyOf(base, answer.Question)] = answer
		}
	}
	return nil
}

// distinctQuestionBound is the most distinct keys a book holds of either kind of question: past
// it the count stops growing and says it is a lower bound. recordedQuestionBound is the most
// distinct questions of either kind a recorded repository's questions file keeps: a run that
// plans more fails, since a file that lost some questions would leave them unanswered unseen.
const (
	distinctQuestionBound = 4_000_000
	recordedQuestionBound = 3_000_000
)

// distinctBound and recordBound are distinctQuestionBound and recordedQuestionBound, which a
// test lowers. fileBound is bridge.MaxFileEntries, the most questions of every family together one
// questions file holds, which a test lowers too: each family's own bound alone would let a run keep
// more than WriteQuestionFile writes.
var (
	distinctBound = distinctQuestionBound
	recordBound   = recordedQuestionBound
	fileBound     = bridge.MaxFileEntries
)

// questionBook is one observed repository's account of the Git questions its judgements listed
// (sim.QuestionReport), and, for a repository RecordQuestions names, those questions themselves.
// listing is the merge lister's account (sim.ListingReport): its second family of questions,
// counted apart from the entry-base questions the other fields count.
type questionBook struct {
	steps      int
	unplanned  int
	asked      int
	covered    int
	unanswered int
	maxPerStep int
	carryAsked int
	// between and betweenAsked count the judgements at a recorded moment rather than at a step,
	// and the conflict questions listed at them, among steps and asked.
	between, betweenAsked int
	// conflicts and carries hold a key of each distinct question listed (keyOf, insert), and
	// their Capped fields say the set reached distinctBound and stopped growing.
	conflicts, carries             map[[16]byte]struct{}
	conflictsCapped, carriesCapped bool
	// key is the buffer each question's key is hashed from.
	key []byte
	// file is a recorded repository's distinct questions in the order first listed: bases is
	// the place of each base in file.Bases, kept counts the questions of each kind file holds,
	// and path is where WriteQuestions writes it. file is nil for every other repository.
	file                       *bridge.QuestionFile
	bases                      map[string]int
	keptConflicts, keptCarries int
	path                       string
	listing                    listingBook
}

// newQuestionBook is an empty book of one observed repository's questions.
func newQuestionBook() *questionBook {
	return &questionBook{conflicts: make(map[[16]byte]struct{}), carries: make(map[[16]byte]struct{})}
}

// count adds one judgement to the book: the conflict questions listed at base, none where the
// snapshot has no read moment or no base (planned false), and its carry questions, the judgement
// and its conflict questions counted apart too where it is of a recorded moment (between). A
// recorded repository keeps each question the first time it is listed, and fails past
// recordBound or once a distinct set stops growing, since its file would then lose questions.
func (b *questionBook) count(base string, planned bool, questions []bridge.Question, carries []bridge.CarryQuestion, between bool) error {
	if b == nil {
		return nil
	}
	b.steps++
	if !planned {
		b.unplanned++
	}
	b.asked += len(questions)
	if between {
		b.between++
		b.betweenAsked += len(questions)
	}
	b.maxPerStep = max(b.maxPerStep, len(questions))
	b.carryAsked += len(carries)
	for _, q := range questions {
		key := b.keyOf(base, q.Below, q.Head, q.Protected)
		if !insert(b.conflicts, &b.conflictsCapped, key) {
			continue
		}
		if _, listed := b.listing.questions[key]; listed {
			b.listing.overlap++
		}
		if b.file != nil {
			if err := b.keepQuestion("conflict", &b.keptConflicts, b.bases, &b.file.Bases, base, q); err != nil {
				return err
			}
		}
	}
	for _, carry := range carries {
		if insert(b.carries, &b.carriesCapped, b.keyOf(carry.Base, carry.Pair.From, carry.Pair.To)) && b.file != nil {
			if err := b.keepCarry(carry); err != nil {
				return err
			}
		}
	}
	if b.file != nil && (b.conflictsCapped || b.carriesCapped) {
		return fmt.Errorf("the distinct questions of %s passed the %d keys a count holds, so its questions file would lose some",
			b.file.Repo, distinctBound)
	}
	return nil
}

// keyOf is the key of a question of parts: the first 16 bytes of the SHA-256 of the parts joined
// by NUL bytes.
func (b *questionBook) keyOf(parts ...string) [16]byte {
	b.key = b.key[:0]
	for i, part := range parts {
		if i > 0 {
			b.key = append(b.key, 0)
		}
		b.key = append(b.key, part...)
	}
	sum := sha256.Sum256(b.key)
	return [16]byte(sum[:16])
}

// insert puts key in set, and reports whether set lacked it. A set of distinctBound keys takes no
// more, and capped then says its count is a lower bound.
func insert(set map[[16]byte]struct{}, capped *bool, key [16]byte) bool {
	if _, held := set[key]; held {
		return false
	}
	if len(set) >= distinctBound {
		*capped = true
		return false
	}
	set[key] = struct{}{}
	return true
}

// keepQuestion adds q, listed at base for the first time, to family, the recorded file's questions
// of kind: bases is the place of each base in family, and kept how many questions family holds.
func (b *questionBook) keepQuestion(kind string, kept *int, bases map[string]int, family *[]bridge.BaseQuestions, base string, q bridge.Question) error {
	if *kept >= recordBound {
		return b.pastRecordBound(kind)
	}
	if err := b.fileFull(); err != nil {
		return err
	}
	at, held := bases[base]
	if !held {
		at = len(*family)
		bases[base] = at
		*family = append(*family, bridge.BaseQuestions{Base: base})
	}
	(*family)[at].Questions = append((*family)[at].Questions, q)
	*kept++
	return nil
}

// keepCarry adds carry, listed for the first time, to the recorded file.
func (b *questionBook) keepCarry(carry bridge.CarryQuestion) error {
	if b.keptCarries >= recordBound {
		return b.pastRecordBound("carry")
	}
	if err := b.fileFull(); err != nil {
		return err
	}
	b.file.Carries = append(b.file.Carries, bridge.BaseCarry{Base: carry.Base, From: carry.Pair.From, To: carry.Pair.To})
	b.keptCarries++
	return nil
}

// pastRecordBound refuses one more distinct question of kind for the recorded file.
func (b *questionBook) pastRecordBound(kind string) error {
	return fmt.Errorf("recorded-window keeps at most %d distinct %s questions of %s for its questions file, and the run plans more: "+
		"a file that lost some would leave them unanswered unseen", recordBound, kind, b.file.Repo)
}

// fileFull refuses one more question of any family for the recorded file where it holds fileBound
// questions of every family together already: WriteQuestionFile would refuse the whole file, so
// the run fails now, naming the bound, rather than once the run has ended.
func (b *questionBook) fileFull() error {
	if b.keptConflicts+b.keptCarries+b.listing.kept < fileBound {
		return nil
	}
	return fmt.Errorf("recorded-window keeps at most %d questions of every family together for the questions file of %s, the most one file holds, "+
		"and the run plans more: a file that lost some would leave them unanswered unseen", fileBound, b.file.Repo)
}

// settle counts, of one step's conflict questions listed at base, those unknown covers, and of
// the others those answers holds no answer to, or only an error answer, which the evaluator
// reads as none.
func (b *questionBook) settle(base string, questions []bridge.Question, unknown unknownAnswers, answers bridge.Answers) {
	if b == nil {
		return
	}
	for _, q := range questions {
		if unknown.conflict(q) {
			b.covered++
			continue
		}
		if answer, held := answers[bridge.ConflictKeyOf(base, q)]; !held || answer.Verdict == bridge.VerdictError {
			b.unanswered++
		}
	}
}

// gaps classifies one repository view's untimed unreadable entries once.
type gaps struct {
	unread  bool
	missing []windowfeed.Missing
	pulls   map[int]pullGap
	commits map[string]bool
	pairs   map[[2]int]bool
}

// pullGap distinguishes a missing whole pull read from missing timeline facts.
type pullGap struct{ read, timeline bool }

func classifyGaps(repo string, unreadable []window.UnreadableInput) *gaps {
	g := &gaps{}
	for _, gap := range unreadable {
		subject, owned := strings.CutPrefix(gap.Subject, repo)
		switch gap.Kind {
		case "pull-request", "timeline":
			if number, ok := pullOf(subject); owned && ok {
				if g.pulls == nil {
					g.pulls = make(map[int]pullGap)
				}
				p := g.pulls[number]
				if gap.Kind == "pull-request" {
					p.read = true
				} else {
					p.timeline = true
				}
				g.pulls[number] = p
			}
		case "git":
			pull, head, hasHead := strings.Cut(subject, "@")
			if _, ok := pullOf(pull); owned && ok && hasHead && head != "" {
				if g.commits == nil {
					g.commits = make(map[string]bool)
				}
				g.commits[head] = true
			}
			// A bare repository names a recorded base-commit path read; this consumer
			// reads no recorded paths, so that gap covers no Git question.
		case "git-pair":
			first, second, _ := strings.Cut(subject, "+")
			n, okN := pullOf(first)
			m, okM := pullOf(second)
			if owned && okN && okM {
				if g.pairs == nil {
					g.pairs = make(map[[2]int]bool)
				}
				g.pairs[[2]int{min(n, m), max(n, m)}] = true
			}
		case "repository":
			if gap.Reason != "renamed" && gap.Subject == repo {
				g.unread = true
			}
		case "commits", "commit-pulls":
			// The feed's base_sha missing field describes the base course.
		case "branch-rules", "ruleset", "ruleset-history":
			// These legacy inputs describe queue settings. Required contexts
			// are independently rebuilt from rules and audit history;
			// their failures are required-checks spans, not this route's refusal.
		case window.FactDraft, window.FactHead, window.FactBase, window.FactStack, window.FactChecks, window.FactStatuses,
			window.FactRequiredChecks, window.FactReviewerPermission:
			// Recorded-fact failures are scoped and timed in Repository.UnreadSpans.
			// Their feed entries affect the named fact, never the whole repository.
		case "audit":
			// An owner's audit log unread in full, or for want of its admin grant, leaves that
			// owner's reconstructions unknown: the builder records them as timed required-checks
			// and reviewer-permission UnreadSpans of the owner's repositories, or records no such
			// fact course, which the feed names missing. The entry names an owner, not a
			// repository, so it never makes this or any other repository unread.
		case "base-branch":
			// The feed's base_branch missing field already makes pull bases unknown.
		case "ancestor":
			// The feed carries inherited-priority provenance in issue missing fields.
		case "gate-history":
			// No merge-window input.
		default:
			if strings.HasPrefix(gap.Kind, "unplaced-") {
				continue
			}
			g.unread = true
			field := "unreadable_kind:" + gap.Kind
			if !slices.ContainsFunc(g.missing, func(m windowfeed.Missing) bool { return m.Field == field }) {
				g.missing = append(g.missing, windowfeed.Missing{
					Field: field, Reason: "the observer has no input mapping for this unreadable kind",
				})
			}
		}
	}
	return g
}

// pullOf reads "#N" as pull request N.
func pullOf(text string) (int, bool) {
	digits, ok := strings.CutPrefix(text, "#")
	if !ok {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	return number, err == nil && number > 0
}

func (g *gaps) pull(number int) pullGap {
	if g == nil {
		return pullGap{}
	}
	return g.pulls[number]
}

// unknownAnswers resolves commit gaps and pull-pair gaps against this snapshot's current heads.
type unknownAnswers struct {
	commits map[string]bool
	pairs   map[[2]string]bool
}

func (g *gaps) answers(pulls []bridge.SnapshotPullRequest) unknownAnswers {
	if g == nil {
		return unknownAnswers{}
	}
	u := unknownAnswers{commits: g.commits}
	if len(g.pairs) == 0 {
		return u
	}
	heads := make(map[int]string, len(pulls))
	for _, p := range pulls {
		heads[p.Number] = p.Head
	}
	for pair := range g.pairs {
		if a, b := heads[pair[0]], heads[pair[1]]; a != "" && b != "" {
			if u.pairs == nil {
				u.pairs = make(map[[2]string]bool, len(g.pairs))
			}
			u.pairs[commitPair(a, b)] = true
		}
	}
	return u
}

func (u unknownAnswers) conflict(q bridge.Question) bool {
	return u.commits[q.Below] || u.commits[q.Head] || u.commits[q.Protected] ||
		u.pairs[commitPair(q.Below, q.Head)]
}

func (u unknownAnswers) carry(pair bridge.ForwardMergePair) bool {
	return u.commits[pair.From] || u.commits[pair.To]
}

// any is whether a Git gap covers some commit or pair of this snapshot, so a memo may hold an
// answer the record says is unknown.
func (u unknownAnswers) any() bool {
	return len(u.commits) > 0 || len(u.pairs) > 0
}

// commitPair gives either order of two commits the same key.
func commitPair(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}
	return [2]string{a, b}
}

// effect is the bridge input a missing field prevents us from asserting. Zero means
// the evaluator reads no such input here, not that the missing observation became known.
type effect uint16

const (
	state effect = 1 << iota
	stack
	reviews
	checks
	approvalCheck
	baseRef
	factsHead
	issueRank
	attribution
	queueHead
	baseSHA
	headRef
)

// missingFields maps feed fields and named observer unknowns to their evaluator-input effects.
// Unknown fields fail closed. Run queue state replaces recorded stays and groups.
var missingFields = map[string]effect{
	"draft_course":                          state,
	"head_ref":                              headRef,
	"base_ref_course":                       state,
	"stack_course":                          stack,
	"reviewer_permission":                   reviews,
	"merger_write_permission":               0, // not an evaluator input
	"forward_merge_carry":                   0, // ProveCarry answers this, not a loader fact
	"required_check_contexts_course":        checks | approvalCheck,
	"required_check_context_results":        checks | approvalCheck,
	"directional_base_below_conflicts":      0, // only canonical local Git may answer these
	"issue_attribution_and_rank":            attribution,
	"other_project_attribution_rank":        attribution,
	"project":                               issueRank,
	"resolved_priority":                     0, // optional metadata never orders delivery rank
	"board_rank":                            issueRank,
	"issue_created_at":                      0, // raw issue metadata remains named unknown
	"issue_status":                          0,
	"blocked_by":                            0,
	"head_sha":                              factsHead | baseRef | state,
	"base_branch":                           factsHead | baseRef | state,
	"open":                                  factsHead | baseRef | state,
	"queue_head_sha":                        queueHead,
	"base_sha":                              baseSHA,
	"review_observations":                   reviews,
	"workflow_observations":                 checks | approvalCheck,
	"workflow_status_course":                checks | approvalCheck,
	"unreadable_inputs":                     0, // each gap's kind decides its effect (classifyGaps)
	"repository_read_times":                 0, // with no complete reads, the snapshot reads the repository at its moment
	"complete_read":                         0, // the snapshot's ReadAt is nil then: GitHub not read yet
	"own_priority":                          0, // BuildSnapshot reads resolved priority
	"created":                               0, // open is independently nullable
	"merge_commit":                          0,
	"queue_membership":                      0, // membership is the run's
	"queue_entry":                           0,
	"queue_exit_cause":                      0,
	"queue_merge_commit":                    0,
	"end":                                   0, // recorded groups are not the run's groups
	"conclusion":                            0,
	"head_branch":                           0,
	"merge_after_completion_coverage_peers": 0, // no such bridge input
	"queue_cap_read_gaps":                   0, // the cap is a setting of the replay (caps); queue reads come from the run
	"queue_capacity":                        0, // the cap is a setting of the replay (caps), never recorded history
	"queue_settings_history":                0, // no evaluator cap is inferred
	"observation_coverage":                  0, // individual missing facts remain unread
}

// readTimes names what a window whose record holds no complete reads of a repository
// (window.Repository.CompleteReads) lacks: when a complete read of the repository's queue and
// approvals was made. The snapshot reads such a repository at its moment instead, so the live
// window's give-way after 15 minutes with no such read stays unknown, by this name, and the rule
// judge names R8's give-way unjudged (RecordFacts.ReadTimesRecorded).
var readTimes = windowfeed.Missing{
	Field:  "repository_read_times",
	Reason: "the record holds no complete-read times of the repository's queue and approvals, so R8's give-way and its 15-minute bound are unknown here",
}

// applyMissing applies repository fields to all pulls, and pull/issue fields to their pull.
func applyMissing(in *bridge.SnapshotInput, p *bridge.SnapshotPullRequest, fields []windowfeed.Missing, headSeen bool) {
	for _, missing := range fields {
		e, known := missingFields[missing.Field]
		if strings.HasPrefix(missing.Field, "unread:") {
			// A named span retains its source reason. The accompanying scoped
			// fact entry supplies the effect; applying it here would widen a
			// reviewer's or another pull's failure to the whole repository.
			kind, _, _ := strings.Cut(strings.TrimPrefix(missing.Field, "unread:"), ":")
			if window.IsFactKind(kind) {
				e, known = 0, true
			}
		}
		if !known {
			in.ReadAt = nil
		}
		if e&baseSHA != 0 {
			in.BaseSHA = ""
		}
		if missing.Field == "required_check_contexts_course" {
			in.RequiredChecks = nil
		}
		if p == nil {
			if e&baseRef != 0 {
				in.DefaultBranch = ""
			}
			continue
		}
		add := func(field string) {
			if !slices.Contains(p.Unread, field) {
				p.Unread = append(p.Unread, field)
			}
		}
		if e&state != 0 {
			add(bridge.UnreadState)
		}
		if e&stack != 0 {
			add(bridge.UnreadStack)
			p.Stack, p.StackKnown = nil, false
		}
		if e&headRef != 0 {
			p.HeadRef = ""
		}
		if e&reviews != 0 {
			add(bridge.UnreadReviews)
		}
		if e&checks != 0 {
			add(bridge.UnreadChecks)
		}
		if e&approvalCheck != 0 {
			add(bridge.UnreadApprovalCheck)
		}
		if e&baseRef != 0 {
			p.BaseRef = ""
			add(bridge.UnreadState)
		}
		if e&factsHead != 0 {
			p.FactsHead = ""
		}
		if e&issueRank != 0 {
			if p.IssueKey != "" {
				issue := in.Issues[p.IssueKey]
				issue.Unread = missing.Field + " was not recorded"
				in.Issues[p.IssueKey] = issue
			}
		}
		if e&attribution != 0 && p.IssueKey == "" {
			p.CheckedAt = nil
		}
		if e&queueHead != 0 && p.Queued && !headSeen {
			add(bridge.UnreadQueue)
		}
	}
}

// projectPulls keeps the first projected entry per pull number with its derived issue facts.
func projectPulls(view windowfeed.View) map[int]projectedPull {
	pulls := view.PullRequests
	if len(pulls) == 0 {
		return nil
	}
	var courses []windowfeed.Missing
	for _, m := range view.Missing {
		if pullCourse(m.Field) {
			courses = append(courses, m)
		}
	}
	out := make(map[int]projectedPull, len(pulls))
	for i := range pulls {
		p := &pulls[i]
		if _, held := out[p.Number]; held {
			continue
		}
		projected := projectedPull{
			headSHA: p.HeadSHA, recordedBase: p.RecordedBase,
			open: p.Open, merged: p.Merged, missing: slices.Concat(p.Missing, courses),
			facts: snapshotFacts(p), reviewsRead: p.ReviewsRead,
		}
		if p.BaseRef != "" {
			projected.recordedBase = p.BaseRef
		} else if slices.ContainsFunc(p.Missing, func(m windowfeed.Missing) bool { return m.Field == "base_ref_course" }) {
			projected.recordedBase = ""
		}
		if p.Issue != nil {
			facts, missing := issueFacts(p.Issue)
			projected.issueKey, projected.issueFacts = p.Issue.Key, &facts
			if len(missing) > 0 {
				projected.missing = slices.Concat(projected.missing, missing)
			}
		}
		out[p.Number] = projected
	}
	return out
}

// snapshot reads repository facts at the moment at and each pull's facts at its reached moment.
// A repository whose record holds complete reads is read at the newest of them by at, its queue
// too, and not read yet before the first (windowfeed's CompleteRead); any other repository stays
// read at the moment itself, and every pull names repository_read_times missing (readTimes). A
// read gap leaves the repository unread whatever its reads (classifyGaps). A pull request outside
// the run's queue and waiting entries whose recorded merge falls at or before the replay's start
// is no subject: the run never merges it, so the record's merge stands at every moment. A pull
// request unread names is one whose work clock does not place it at at (pullsAt): its head,
// whether it is open and its queue head are not read, it stays in the snapshot, and no creation
// time, close or merge takes it out. A pull request whose work clock reached a moment outside the
// input reach while at lies inside it is not read either, and names observation_coverage: the
// repository and every other pull request stay read.
func (r *Rule) snapshot(q sim.Queue, pulls []sim.QueuePull, seen map[int]enteredHead, at time.Time, unread map[int]bool) (bridge.SnapshotInput, map[int][]string) {
	type candidate struct {
		pull    sim.QueuePull
		reached time.Time
		queued  int
		waiting bool
	}
	entryAt := at.UTC().Round(0)
	kept := make([]candidate, 0, len(pulls))
	var atNumbers []int
	var otherNumbers map[time.Time][]int
	lacks := r.gaps[q.Repo]
	for _, pull := range pulls {
		reached := pull.Reached(at).UTC().Round(0)
		queued := slices.IndexFunc(q.Entries, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		waiting := slices.ContainsFunc(q.Waiting, func(e sim.QueueEntry) bool { return e.PullRequest == pull.Number })
		if queued < 0 && !waiting {
			if pull.Merged {
				continue
			}
			// A merge the record holds at or before the replay's start stands for the whole run;
			// a pull read or timeline gap or an unplaced work clock leaves it unread.
			gap := lacks.pull(pull.Number)
			if merged := r.merged[q.Repo][pull.Number]; !unread[pull.Number] && !gap.read && !gap.timeline && !merged.IsZero() && !merged.After(r.from) {
				continue
			}
			// Outside input reach, missing observations must remain unknown.
			if created := r.created[q.Repo][pull.Number]; !unread[pull.Number] && !created.IsZero() && created.After(reached) && !reached.IsZero() &&
				!reached.Before(r.reachStart) && !reached.After(r.reachEnd) {
				continue
			}
		}
		kept = append(kept, candidate{pull: pull, reached: reached, queued: queued, waiting: waiting})
		if reached == entryAt {
			atNumbers = append(atNumbers, pull.Number)
		} else {
			if otherNumbers == nil {
				otherNumbers = make(map[time.Time][]int)
			}
			otherNumbers[reached] = append(otherNumbers[reached], pull.Number)
		}
	}
	in := bridge.SnapshotInput{Repo: q.Repo, ReadAt: &at, QueueReadAt: &at, Issues: map[string]bridge.IssueFacts{}}
	repoMissing := []windowfeed.Missing{readTimes}
	feed := r.feeds[q.Repo]
	if feed != nil {
		// An error here is a moment outside the input reach, which the views below refuse too.
		if read, recorded, err := feed.CompleteRead(q.Repo, at); err == nil && recorded {
			in.ReadAt, in.QueueReadAt, repoMissing = read, read, nil
		}
	}
	if lacks != nil {
		repoMissing = append(repoMissing, lacks.missing...)
		if lacks.unread {
			in.ReadAt = nil
		}
	}
	byMoment := make(map[time.Time]map[int]projectedPull, 1+len(otherNumbers))
	var unreached map[time.Time]bool
	if feed == nil {
		in.ReadAt = nil
		repoMissing = append(repoMissing, windowfeed.Missing{Field: "observation_coverage"})
	} else {
		if view, err := feed.Select(q.Repo, at, atNumbers, nil); err != nil {
			in.ReadAt = nil
			repoMissing = append(repoMissing, windowfeed.Missing{Field: "observation_coverage"})
		} else {
			in.DefaultBranch, in.BaseSHA = view.BaseBranch, view.BaseSHA
			if contexts, known := view.RequiredChecks[view.BaseBranch]; known {
				in.RequiredChecks = slices.Clone(contexts)
				if in.RequiredChecks == nil {
					in.RequiredChecks = []string{}
				}
			}
			repoMissing = append(repoMissing, view.Missing...)
			applyMissing(&in, nil, repoMissing, false)
			byMoment[entryAt] = projectPulls(view)
		}
		// A moment the feed refuses lies outside the input reach: only the pull requests read at
		// it go unread (unreached), not the repository read at at.
		for m, numbers := range otherNumbers {
			view, err := feed.Select(q.Repo, m, numbers, nil)
			if err != nil {
				if unreached == nil {
					unreached = make(map[time.Time]bool, len(otherNumbers))
				}
				unreached[m] = true
				continue
			}
			byMoment[m] = projectPulls(view)
		}
	}
	missing := make(map[int][]string)
	for _, c := range kept {
		observed, held := byMoment[c.reached][c.pull.Number]
		gap := lacks.pull(c.pull.Number)
		if gap.read {
			// No read of the pull request was made, so the record holds none of its facts.
			held = false
		}
		// A run's merge wins over a recorded merge after the replay's start. Only an observed
		// non-merge close, or an observed merge at or before that start, removes a pull outside
		// the run's queue and waiting entries.
		unplaced := unread[c.pull.Number]
		if c.queued < 0 && !c.waiting && held && !gap.timeline && !unplaced && observed.open != nil && !*observed.open &&
			(observed.merged == nil || !observed.merged.After(r.from)) {
			continue
		}
		p := bridge.SnapshotPullRequest{PullRequest: observed.facts}
		p.Number, p.Head, p.Queued = c.pull.Number, c.pull.Head, c.queued >= 0
		fields := slices.DeleteFunc(slices.Clone(repoMissing), func(m windowfeed.Missing) bool { return pullCourse(m.Field) })
		if !held {
			p.PullRequest = bridge.PullRequest{Number: c.pull.Number, Head: c.pull.Head, Queued: c.queued >= 0}
			for _, m := range repoMissing {
				if pullCourse(m.Field) {
					fields = append(fields, m)
				}
			}
			if observed.reviewsRead || !slices.ContainsFunc(repoMissing, func(m windowfeed.Missing) bool { return m.Field == "reviewer_permission" }) {
				fields = append(fields, windowfeed.Missing{Field: "review_observations"})
			}
			fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "base_branch"},
				windowfeed.Missing{Field: "open"}, windowfeed.Missing{Field: "issue_attribution_and_rank"}, windowfeed.Missing{Field: "queue_head_sha"})
			if unreached[c.reached] {
				fields = append(fields, windowfeed.Missing{Field: "observation_coverage"})
			}
		} else {
			p.FactsHead, p.BaseRef = observed.headSHA, observed.recordedBase
			fields = append(fields, observed.missing...)
			if gap.timeline || unplaced {
				// The timeline holds the pull request's heads, merge and queue entries; a work
				// clock that does not place the pull request at at reads none of them.
				fields = append(fields, windowfeed.Missing{Field: "head_sha"}, windowfeed.Missing{Field: "open"},
					windowfeed.Missing{Field: "queue_head_sha"})
				p.Approvals = nil
				if observed.reviewsRead {
					fields = append(fields, windowfeed.Missing{Field: "review_observations"})
				}
			}
			if observed.issueFacts != nil {
				p.IssueKey, p.CheckedAt = observed.issueKey, &at
				in.Issues[observed.issueKey] = *observed.issueFacts
			}
		}
		if observed.reviewsRead && !slices.ContainsFunc(p.Approvals, func(a bridge.Approval) bool { return a.Commit != p.Head }) {
			fields = slices.DeleteFunc(fields, func(m windowfeed.Missing) bool { return m.Field == "forward_merge_carry" })
		}
		headSeen := false
		if c.queued >= 0 {
			if entry, held := seen[p.Number]; held && entry.at.Equal(q.Entries[c.queued].Entered) {
				p.QueueHead, headSeen = entry.head, entry.head == c.pull.Head && !unplaced
			}
			in.Queue = append(in.Queue, bridge.QueueEntry{Number: p.Number, Head: p.QueueHead, Position: c.queued + 1})
		}
		applied := fields
		if held && observed.reviewsRead && slices.ContainsFunc(fields, func(m windowfeed.Missing) bool { return m.Field == "reviewer_permission" }) {
			// The adapter marks unread authority only for a standing opinion. Older reviews
			// do not affect readiness, but their missing source facts remain named.
			applied = slices.DeleteFunc(slices.Clone(fields), func(m windowfeed.Missing) bool { return m.Field == "reviewer_permission" })
		}
		applyMissing(&in, &p, applied, headSeen)
		if p.FactsHead == "" || p.FactsHead != p.Head || p.BaseRef == "" {
			// As the live loader's StackKnown, a stack is known only as read at the
			// head and base: a recorded stack read beside an unread head or base
			// would otherwise place the trunk at the empty base and drop the pull
			// request from the evaluator's subjects instead of leaving it unread.
			p.Stack, p.StackKnown = nil, false
		}
		in.PullRequests = append(in.PullRequests, p)
		for _, field := range fields {
			missing[p.Number] = append(missing[p.Number], field.Field)
		}
		slices.Sort(missing[p.Number])
		missing[p.Number] = slices.Compact(missing[p.Number])
	}
	// Keep the full raw closure, including issues whose pull requests have closed.
	// Own board/priority observations retain each projected pull's reached clock.
	for key, issue := range r.issues {
		if issue != nil && !issue.Created.IsZero() && issue.Created.After(at) {
			continue
		}
		if facts, held := issueFactsAt(issue, at); held {
			if previous, projected := in.Issues[key]; projected {
				facts.Project, facts.Rank, facts.Priority, facts.Unread = previous.Project, previous.Rank, previous.Priority, previous.Unread
			}
			in.Issues[key] = facts
		}
	}
	for _, p := range in.PullRequests {
		if p.IssueKey == "" {
			continue
		}
		facts, held := in.Issues[p.IssueKey]
		if !held {
			facts.Unread = "the referenced issue was not recorded"
			in.Issues[p.IssueKey] = facts
		}
		for field, absent := range map[string]bool{
			"issue_created_at": facts.CreatedAt.IsZero(), "issue_status": facts.Status == "", "blocked_by": facts.BlockedBy == nil,
		} {
			if absent {
				missing[p.Number] = append(missing[p.Number], field)
			}
		}
		slices.Sort(missing[p.Number])
		missing[p.Number] = slices.Compact(missing[p.Number])
	}
	// Pulls follows record order, not queue order. Keep the run's queue front first.
	slices.SortFunc(in.Queue, func(a, b bridge.QueueEntry) int { return a.Position - b.Position })
	return in, missing
}

// issueFacts reads the issue's latest rank and priority without guessing missing values.
func issueFacts(issue *windowfeed.Issue) (bridge.IssueFacts, []windowfeed.Missing) {
	facts := bridge.IssueFacts{Project: issue.Project}
	var rankAt, priorityAt time.Time
	for _, value := range issue.BoardRank {
		if !value.At.Before(rankAt) {
			facts.Rank, rankAt = value.Rank, value.At
		}
	}
	var missing []windowfeed.Missing
	for _, value := range issue.ResolvedPriority {
		if value.At.Before(priorityAt) {
			continue
		}
		priorityAt, facts.Priority = value.At, nil
		if value.Priority == "" {
			continue
		}
		number, err := strconv.Atoi(strings.TrimPrefix(value.Priority, "P"))
		if err != nil {
			missing = append(missing, windowfeed.Missing{Field: "resolved_priority"})
			continue
		}
		facts.Priority = &number
	}
	if len(missing) == 0 {
		return facts, issue.Missing
	}
	return facts, append(missing, issue.Missing...)
}

// reposNamed reads the repos parameter: owner/name repositories separated by commas, each named
// once, sorted. ObserveWindow refuses a name that is no repository the window records.
func reposNamed(text string) ([]string, error) {
	var repos []string
	for name := range strings.SplitSeq(text, ",") {
		switch {
		case name == "":
			return nil, fmt.Errorf("repos %q names an empty repository", text)
		case slices.Contains(repos, name):
			return nil, fmt.Errorf("repos %q names %s twice", text, name)
		}
		repos = append(repos, name)
	}
	slices.Sort(repos)
	return repos, nil
}

func init() {
	var params []sim.Param
	for _, description := range sim.Rules.Describe(sim.Merge) {
		if description.Name == "github-queue" {
			params = slices.Clip(description.Params)
			break
		}
	}
	params = append(params, sim.Param{
		Name: "repos",
		Doc:  "the recorded repositories whose moments are observed, as owner/name separated by commas; every queue still runs",
	}, sim.Param{
		Name: "caps",
		Doc:  "the queue cap of each repository as owner/name:n separated by commas, or none; no cap where not given, enforced only while the recorded base requires merge-window",
	})
	if err := sim.Register(sim.Rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "recorded-window", Doc: "observe canonical merge-window verdicts at every moment and judge them against the window's rules, without gating GitHub's queue; configured caps, review mode",
		Params: params,
		New: func(given sim.Params) (sim.MergeRule, error) {
			name := "github-queue"
			for _, key := range slices.Sorted(maps.Keys(given)) {
				if key != "repos" && key != "caps" {
					name += "+" + key + "=" + given[key]
				}
			}
			built, err := sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, name)
			if err != nil {
				return nil, err
			}
			rule := &Rule{github: built.(*queue.GitHubRule)}
			if text, held := given["repos"]; held {
				if rule.repos, err = reposNamed(text); err != nil {
					return nil, err
				}
			}
			if text, held := given["caps"]; held {
				if rule.caps, err = capsNamed(text); err != nil {
					return nil, err
				}
				rule.capsGiven = true
			}
			return rule, nil
		},
	}); err != nil {
		panic(err)
	}
}
