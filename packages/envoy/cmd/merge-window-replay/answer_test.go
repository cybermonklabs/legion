package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/mergewindowreplay"
)

// answerFixture is a full clone of the fixture repository o/r and a questions file whose answers
// are known: at main, a clean head, a conflicting head, a head that conflicts with the base, a
// layered question whose Below takes x_one's change off its Head, and the same question without
// its Below, which x_one's change conflicts in; at x_one, that question again, clean there since
// the base holds x_one; and three carry questions, the second at x_one between two at main.
type answerFixture struct {
	clone     string
	questions mergewindowreplay.QuestionFile
	// verdicts is the verdict of each conflict question of questions, in the file's order.
	verdicts []mergewindowreplay.Verdict
}

func buildAnswerFixture(t *testing.T) answerFixture {
	t.Helper()
	origin := mergewindowtest.NewOrigin(t)
	clone := origin.Clone(t)
	mainTip, lower := origin.SHA("main"), origin.SHA("x_one")
	upper := origin.Commit(t, clone, lower, "upper adds a file", map[string]string{"upper.txt": "upper\n"})
	protected := origin.Commit(t, clone, mainTip, "protected edits x", map[string]string{"x.txt": "protected\n"})
	merge := origin.SHA("m_new")
	from := origin.Git(t, clone, "rev-parse", merge+"^2")
	return answerFixture{
		clone: clone,
		questions: mergewindowreplay.QuestionFile{
			Repo: "o/r",
			Bases: []mergewindowreplay.BaseQuestions{
				{Base: mainTip, Questions: []mergewindowreplay.Question{
					{Head: origin.SHA("m_new"), Protected: origin.SHA("p11")},
					{Head: origin.SHA("m_conflict"), Protected: origin.SHA("p11")},
					{Head: origin.SHA("p12"), Protected: origin.SHA("p11")},
					{Below: lower, Head: upper, Protected: protected},
					{Head: upper, Protected: protected},
				}},
				{Base: lower, Questions: []mergewindowreplay.Question{{Head: upper, Protected: protected}}},
			},
			Carries: []mergewindowreplay.BaseCarry{
				{Base: mainTip, From: from, To: merge},
				{Base: lower, From: from, To: merge},
				{Base: mainTip, From: merge, To: from},
			},
		},
		verdicts: []mergewindowreplay.Verdict{
			mergewindowreplay.VerdictClean,
			mergewindowreplay.VerdictConflict,
			mergewindowreplay.VerdictChangeConflictsBase,
			mergewindowreplay.VerdictClean,
			mergewindowreplay.VerdictConflict,
			mergewindowreplay.VerdictClean,
		},
	}
}

// executorAnswers asks a LocalExecutor of its own every question of f directly, each base's
// conflict and listing questions in one call and each carry question alone, and answers the answers
// file of those answers, in f's order.
func executorAnswers(t *testing.T, clone string, f mergewindowreplay.QuestionFile) mergewindowreplay.AnswerFile {
	t.Helper()
	e, err := mergewindowreplay.NewLocalExecutor(t.Context(), clone, f.Repo, t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	}()
	want := mergewindowreplay.AnswerFile{Repo: f.Repo, Method: mergewindowreplay.MethodVersion}
	for _, base := range f.Bases {
		r, err := e.Conflicts(t.Context(), base.Base, base.Questions)
		if err != nil || len(r.Answers) != len(base.Questions) {
			t.Fatalf("the reference executor gave %d answers to %d conflict questions: %v", len(r.Answers), len(base.Questions), err)
		}
		for _, a := range r.Answers {
			want.Conflicts = append(want.Conflicts, mergewindowreplay.BaseAnswer{Base: base.Base, Answer: a})
		}
	}
	for _, base := range f.Listing {
		r, err := e.Conflicts(t.Context(), base.Base, base.Questions)
		if err != nil || len(r.Answers) != len(base.Questions) {
			t.Fatalf("the reference executor gave %d answers to %d listing questions: %v", len(r.Answers), len(base.Questions), err)
		}
		for _, a := range r.Answers {
			want.Listing = append(want.Listing, mergewindowreplay.BaseAnswer{Base: base.Base, Answer: a})
		}
	}
	for _, carry := range f.Carries {
		r, err := e.ForwardMerges(t.Context(), carry.Base, []mergewindowreplay.ForwardMergePair{{From: carry.From, To: carry.To}})
		if err != nil || len(r.Answers) != 1 {
			t.Fatalf("the reference executor gave %d answers to one carry question: %v", len(r.Answers), err)
		}
		want.Carries = append(want.Carries, mergewindowreplay.BaseCarryAnswer{Base: carry.Base, Answer: r.Answers[0]})
	}
	return want
}

// runAnswerCommand runs answer with args, and answers what it printed and what it logged.
func runAnswerCommand(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, logged bytes.Buffer
	err = run(t.Context(), append([]string{"answer"}, args...), slog.New(logging.NewCloudHandler(&logged)), &out)
	return out.String(), logged.String(), err
}

// answerSummaryOf decodes stdout, which must be one JSON object of answerSummary's keys that
// names no commit, no fixture file and none of paths.
func answerSummaryOf(t *testing.T, stdout string, paths ...string) answerSummary {
	t.Helper()
	assertNoSensitiveLeaks(t, "answer stdout", stdout)
	for _, path := range paths {
		if strings.Contains(stdout, path) {
			t.Errorf("answer stdout names the path %s: %s", path, stdout)
		}
	}
	var keys map[string]any
	if err := json.Unmarshal([]byte(stdout), &keys); err != nil {
		t.Fatalf("answer stdout is no one JSON object: %v\n%s", err, stdout)
	}
	wantKeys := []string{
		"answered", "batches", "carryQuestions", "conflictQuestions", "cpuSecondsPerAnswer",
		"cpuSystemSeconds", "cpuUserSeconds", "errorAnswers", "listingQuestions", "maxRssKiB", "outputBytes", "repo",
		"wallSeconds", "wallSecondsPerAnswer",
	}
	if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, wantKeys) {
		t.Fatalf("answer stdout keys = %v, want %v", got, wantKeys)
	}
	var summary answerSummary
	if err := json.Unmarshal([]byte(stdout), &summary); err != nil {
		t.Fatalf("decode the answer summary: %v", err)
	}
	return summary
}

// assertAnswerCounts checks the counts and the output size of summary against want's, and its
// times and memory for values a run can have.
func assertAnswerCounts(t *testing.T, summary, want answerSummary) {
	t.Helper()
	counts := summary
	counts.WallSeconds, counts.CPUUserSeconds, counts.CPUSystemSeconds = 0, 0, 0
	counts.WallSecondsPerAnswer, counts.CPUSecondsPerAnswer, counts.MaxRSSKiB = 0, 0, 0
	if counts != want {
		t.Errorf("answer summary counts = %+v, want %+v", counts, want)
	}
	if summary.WallSeconds <= 0 || summary.CPUUserSeconds < 0 || summary.CPUSystemSeconds < 0 || summary.MaxRSSKiB <= 0 {
		t.Errorf("answer summary = %+v, want a positive wall time and peak memory and no negative CPU time", summary)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(1, math.Abs(b)) }
	answered := float64(summary.Answered)
	if !near(summary.WallSecondsPerAnswer, summary.WallSeconds/answered) ||
		!near(summary.CPUSecondsPerAnswer, (summary.CPUUserSeconds+summary.CPUSystemSeconds)/answered) {
		t.Errorf("answer summary = %+v, want each per-answer time to be its time over the %d answers", summary, summary.Answered)
	}
}

// Not parallel: it lowers answerBatchSize, which every run of answer reads.
func TestAnswerWritesTheExecutorsAnswersInTheQuestionsOrder(t *testing.T) {
	defer func(size int) { answerBatchSize = size }(answerBatchSize)
	// Calls of two questions split main's five conflict questions over three calls, and main's two
	// carry questions, between which the file asks x_one's, share one.
	answerBatchSize = 2

	fx := buildAnswerFixture(t)
	dir := t.TempDir()
	questionsPath, outPath := filepath.Join(dir, "questions.json.gz"), filepath.Join(dir, "answers.json.gz")
	if err := mergewindowreplay.WriteQuestionFile(questionsPath, fx.questions); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runAnswerCommand(t, "--questions", questionsPath, "--git", fx.clone, "--out", outPath, "--parallel", "1")
	if err != nil {
		t.Fatalf("answer failed: %v\nstderr=%s", err, stderr)
	}

	got, err := mergewindowreplay.ReadAnswerFile(outPath, fx.questions.Repo)
	if err != nil {
		t.Fatal(err)
	}
	// Each answer stands at its question's place in the questions file, with its question's base.
	k := 0
	for _, base := range fx.questions.Bases {
		for _, q := range base.Questions {
			if k >= len(got.Conflicts) || got.Conflicts[k].Base != base.Base || got.Conflicts[k].Answer.Question != q {
				t.Fatalf("conflict answer %d does not answer conflict question %d: %+v", k, k, got.Conflicts)
			}
			k++
		}
	}
	if k != len(got.Conflicts) {
		t.Fatalf("the answers file holds %d conflict answers, want %d", len(got.Conflicts), k)
	}
	if len(got.Carries) != len(fx.questions.Carries) {
		t.Fatalf("the answers file holds %d carry answers, want %d", len(got.Carries), len(fx.questions.Carries))
	}
	for i, carry := range fx.questions.Carries {
		a := got.Carries[i]
		if a.Base != carry.Base || a.Answer.Pair != (mergewindowreplay.ForwardMergePair{From: carry.From, To: carry.To}) {
			t.Fatalf("carry answer %d does not answer carry question %d: %+v", i, i, got.Carries)
		}
	}

	verdicts := make([]mergewindowreplay.Verdict, len(got.Conflicts))
	for i, c := range got.Conflicts {
		verdicts[i] = c.Answer.Verdict
	}
	if !slices.Equal(verdicts, fx.verdicts) {
		t.Fatalf("verdicts = %v, want %v", verdicts, fx.verdicts)
	}
	// Each carry question is answered: the first pair only merges main into its From, and the
	// same pair the other way round carries nothing.
	for i, c := range got.Carries {
		if c.Answer.Error != "" || c.Answer.ConflictMerges == nil {
			t.Fatalf("carry answer %d = %+v, want a complete answer", i, c.Answer)
		}
	}
	if !got.Carries[0].Answer.ForwardMergeOnly || got.Carries[2].Answer.ForwardMergeOnly {
		t.Fatalf("carry answers = %+v, want the first to carry and the third not", got.Carries)
	}

	if want := executorAnswers(t, fx.clone, fx.questions); !reflect.DeepEqual(got, want) {
		t.Fatalf("the answers file differs from the executor's answers to the same questions:\n got %+v\nwant %+v", got, want)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		t.Fatal("the answers file at a .gz path is not gzipped")
	}
	summary := answerSummaryOf(t, stdout, dir, fx.clone)
	assertNoSensitiveLeaks(t, "answer stderr", stderr)
	// main's five conflict questions take three calls and x_one's one a fourth; main's two carry
	// questions take a fifth and x_one's one a sixth.
	assertAnswerCounts(t, summary, answerSummary{
		Repo: "o/r", ConflictQuestions: 6, CarryQuestions: 3, Answered: 9, Batches: 6, OutputBytes: int64(len(data)),
	})
}

// answer answers the merge lister's family (Listing) beside the entry-base questions, each answer
// in Listing at its question's place, as the executor answers the same questions: at main, a head
// that cannot land on the base, which the worker decides before it reads the protected head, and a
// head that lands on it cleanly.
func TestAnswerAnswersTheListingFamily(t *testing.T) {
	t.Parallel()
	origin := mergewindowtest.NewOrigin(t)
	clone := origin.Clone(t)
	mainTip := origin.SHA("main")
	cannot, can := origin.SHA("p12"), origin.SHA("m_new")
	questions := mergewindowreplay.QuestionFile{
		Repo:  "o/r",
		Bases: []mergewindowreplay.BaseQuestions{{Base: mainTip, Questions: []mergewindowreplay.Question{{Head: can, Protected: origin.SHA("p11")}}}},
		Listing: []mergewindowreplay.BaseQuestions{{Base: mainTip, Questions: []mergewindowreplay.Question{
			{Head: cannot, Protected: cannot}, {Head: can, Protected: can},
		}}},
	}
	dir := t.TempDir()
	questionsPath, outPath := filepath.Join(dir, "questions.json"), filepath.Join(dir, "answers.json")
	if err := mergewindowreplay.WriteQuestionFile(questionsPath, questions); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runAnswerCommand(t, "--questions", questionsPath, "--git", clone, "--out", outPath, "--parallel", "1")
	if err != nil {
		t.Fatalf("answer failed: %v\nstderr=%s", err, stderr)
	}
	got, err := mergewindowreplay.ReadAnswerFile(outPath, questions.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Conflicts) != 1 || len(got.Listing) != 2 {
		t.Fatalf("the answers file holds %d conflict and %d listing answers; want 1 and 2", len(got.Conflicts), len(got.Listing))
	}
	for i, q := range questions.Listing[0].Questions {
		if got.Listing[i].Base != mainTip || got.Listing[i].Answer.Question != q {
			t.Fatalf("listing answer %d does not answer listing question %d: %+v", i, i, got.Listing)
		}
	}
	if v := got.Listing[0].Answer.Verdict; v != mergewindowreplay.VerdictChangeConflictsBase {
		t.Errorf("the head that cannot land on main is %s; want change_conflicts_base", v)
	}
	if v := got.Listing[1].Answer.Verdict; v == mergewindowreplay.VerdictChangeConflictsBase || v == mergewindowreplay.VerdictError {
		t.Errorf("the head that lands on main cleanly is %s; want clean or conflict", v)
	}
	// The file has no carry question, so only its conflict and listing answers are compared.
	if want := executorAnswers(t, clone, questions); !reflect.DeepEqual(got.Conflicts, want.Conflicts) || !reflect.DeepEqual(got.Listing, want.Listing) {
		t.Fatalf("the answers file differs from the executor's answers to the same questions:\n got %+v\nwant %+v", got, want)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	summary := answerSummaryOf(t, stdout, dir, clone)
	assertAnswerCounts(t, summary, answerSummary{
		Repo: "o/r", ConflictQuestions: 1, ListingQuestions: 2, Answered: 3, Batches: 2, OutputBytes: int64(len(data)),
	})
	// A file that holds only the listing family is answered too, with the same answers.
	only := questions
	only.Bases = nil
	onlyPath, onlyOut := filepath.Join(dir, "listing-only.json"), filepath.Join(dir, "listing-only-answers.json")
	if err := mergewindowreplay.WriteQuestionFile(onlyPath, only); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runAnswerCommand(t, "--questions", onlyPath, "--git", clone, "--out", onlyOut, "--parallel", "1"); err != nil {
		t.Fatalf("answer refused a file that holds only listing questions: %v\nstderr=%s", err, stderr)
	}
	gotOnly, err := mergewindowreplay.ReadAnswerFile(onlyOut, questions.Repo)
	if err != nil || len(gotOnly.Conflicts) != 0 || !reflect.DeepEqual(gotOnly.Listing, got.Listing) {
		t.Fatalf("the answers to a listing-only file are %+v, %v; want no conflict answer and the listing answers %+v", gotOnly, err, got.Listing)
	}
}

func TestAnswerKeepsAndCountsErrorAnswers(t *testing.T) {
	t.Parallel()
	clone := mergewindowtest.NewOrigin(t).Clone(t)
	// The clone holds none of these commits, so the worker judges no question and carries no pair.
	commit := func(d byte) string { return strings.Repeat(string(d), 40) }
	questions := mergewindowreplay.QuestionFile{
		Repo: "o/other",
		Bases: []mergewindowreplay.BaseQuestions{
			{Base: commit('a'), Questions: []mergewindowreplay.Question{
				{Head: commit('1'), Protected: commit('2')},
				{Below: commit('1'), Head: commit('3'), Protected: commit('2')},
			}},
			{Base: commit('b'), Questions: []mergewindowreplay.Question{{Head: commit('1'), Protected: commit('2')}}},
		},
		Carries: []mergewindowreplay.BaseCarry{{Base: commit('a'), From: commit('a'), To: commit('1')}},
	}
	dir := t.TempDir()
	questionsPath, outPath := filepath.Join(dir, "questions.json"), filepath.Join(dir, "answers.json")
	if err := mergewindowreplay.WriteQuestionFile(questionsPath, questions); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runAnswerCommand(t, "--questions", questionsPath, "--git", clone, "--out", outPath, "--parallel", "1")
	if err != nil {
		t.Fatalf("answer failed on questions the clone cannot answer: %v\nstderr=%s", err, stderr)
	}

	got, err := mergewindowreplay.ReadAnswerFile(outPath, questions.Repo)
	if err != nil {
		t.Fatal(err)
	}
	k := 0
	for _, base := range questions.Bases {
		for _, q := range base.Questions {
			if k >= len(got.Conflicts) {
				t.Fatalf("the answers file holds %d conflict answers, want one for each of the questions", len(got.Conflicts))
			}
			a := got.Conflicts[k]
			if a.Base != base.Base || a.Answer.Question != q || a.Answer.Verdict != mergewindowreplay.VerdictError ||
				a.Answer.Error == "" || a.Answer.Method != mergewindowreplay.MethodVersion {
				t.Fatalf("conflict answer %d = %+v, want the worker's error answer to conflict question %d", k, a, k)
			}
			k++
		}
	}
	if k != len(got.Conflicts) {
		t.Fatalf("the answers file holds %d conflict answers, want %d", len(got.Conflicts), k)
	}
	pair := mergewindowreplay.ForwardMergePair{From: commit('a'), To: commit('1')}
	if len(got.Carries) != 1 || got.Carries[0].Base != commit('a') || got.Carries[0].Answer.Pair != pair ||
		got.Carries[0].Answer.Error == "" || got.Carries[0].Answer.ConflictMerges != nil {
		t.Fatalf("carry answers = %+v, want the worker's one error answer to the carry question", got.Carries)
	}

	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatal(err)
	}
	summary := answerSummaryOf(t, stdout, dir, clone)
	assertNoSensitiveLeaks(t, "answer stderr", stderr)
	assertAnswerCounts(t, summary, answerSummary{
		Repo: "o/other", ConflictQuestions: 3, CarryQuestions: 1, Answered: 4, ErrorAnswers: 4, Batches: 3, OutputBytes: info.Size(),
	})
}

func TestAnswerRefusesAnExistingOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	commit := strings.Repeat("a", 40)
	questionsPath := filepath.Join(dir, "questions.json")
	if err := mergewindowreplay.WriteQuestionFile(questionsPath, mergewindowreplay.QuestionFile{
		Repo:  "o/r",
		Bases: []mergewindowreplay.BaseQuestions{{Base: commit, Questions: []mergewindowreplay.Question{{Head: commit, Protected: commit}}}},
	}); err != nil {
		t.Fatal(err)
	}
	file, directory, link := filepath.Join(dir, "file"), filepath.Join(dir, "directory"), filepath.Join(dir, "link")
	if err := os.WriteFile(file, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// A dangling link exists too: a write through it would create its target.
	if err := os.Symlink(filepath.Join(dir, "target"), link); err != nil {
		t.Fatal(err)
	}
	// No clone: the refusal comes before answer opens one.
	notAClone := t.TempDir()
	for _, out := range []string{file, directory, link} {
		stdout, _, err := runAnswerCommand(t, "--questions", questionsPath, "--git", notAClone, "--out", out)
		if err == nil || !strings.Contains(err.Error(), "exists already") {
			t.Fatalf("answer to the existing %s was not refused: %v", filepath.Base(out), err)
		}
		if stdout != "" {
			t.Errorf("a refused answer printed %q", stdout)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "kept" {
		t.Fatalf("the existing file changed: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 4 {
		t.Fatalf("the refused runs left %d entries, %v; want the questions file and the three that stood", len(entries), err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Fatalf("the refused run wrote %d entries into the existing directory, %v", len(entries), err)
	}
}

// cancelOn passes every record to its Handler, and cancels a run's context as it logs message.
type cancelOn struct {
	slog.Handler
	message string
	cancel  context.CancelFunc
}

func (c cancelOn) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == c.message {
		c.cancel()
	}
	return c.Handler.Handle(ctx, r)
}

// Not parallel: it sets TMPDIR, under which answer makes its scratch.
func TestAnswerCancelledWritesNoFileAndLeavesNoScratch(t *testing.T) {
	fx := buildAnswerFixture(t)
	questionsPath := filepath.Join(t.TempDir(), "questions.json")
	if err := mergewindowreplay.WriteQuestionFile(questionsPath, fx.questions); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		// message is the log record whose logging cancels the run; "" cancels it before it starts.
		message string
	}{
		{"before the executor starts", ""},
		{"once the executor has started", "answer started"},
	} {
		t.Run(row.name, func(t *testing.T) {
			temp, outDir := t.TempDir(), t.TempDir()
			t.Setenv("TMPDIR", temp)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var stdout, stderr bytes.Buffer
			var handler slog.Handler = logging.NewCloudHandler(&stderr)
			if row.message == "" {
				cancel()
			} else {
				handler = cancelOn{Handler: handler, message: row.message, cancel: cancel}
			}
			err := run(ctx, []string{
				"answer",
				"--questions", questionsPath,
				"--git", fx.clone,
				"--out", filepath.Join(outDir, "answers.json"),
				"--parallel", "1",
			}, slog.New(handler), &stdout)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled answer returned %v, want context.Canceled\nstderr=%s", err, stderr.String())
			}
			for label, dir := range map[string]string{"the output directory": outDir, "the temporary directory": temp} {
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Errorf("%s holds %d entries after a cancelled answer, %v; want none", label, len(entries), err)
				}
			}
			if stdout.Len() != 0 {
				t.Errorf("a cancelled answer printed %q", stdout.String())
			}
		})
	}
}
