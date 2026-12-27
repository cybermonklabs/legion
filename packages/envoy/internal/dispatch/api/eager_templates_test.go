package api

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The top-level tests that open each template eagerTemplates makes. A test that opens one names
// itself in its list (requireEagerUser), so a run that selects it has TestMain make the template.
var (
	walkTwinBaseUsers = []string{
		"TestAColdGraphsWalkEndsAtItsShare",
		"TestATimedOutItemRunsOnTheFirstHelper",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoInlineRelatedMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
		"TestTheSwitchOffTakesTheBeforeFillPath",
	}
	walkTwinHiddenUsers = []string{
		"TestHiddenVectorsChangeNoFilteredCommentMeaningResult",
		"TestHiddenVectorsChangeNoFilteredDocumentMeaningResult",
		"TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk",
	}
	walkTwinRelatedUsers = []string{
		"TestHiddenVectorsChangeNoInlineRelatedMeaningResult",
	}
	filteredBaseUsers = []string{
		"TestAFilteredDocumentOrCommentArmChoosesItsPathByCountAndMarksBudgetLoss",
		"TestEachDegradedReasonAndCauseIsOnTheRecordAndTheCounter",
		"TestFilteredFallbackCannotRefreshItsAllowance",
		"TestFilteredPassAndExactReadTimeoutsRecover",
		"TestFilteredSearchAdmissionCoversBothKindsAndReleases",
		"TestFilteredSliceUsesRemainingDeadlineShare",
		"TestFilteredSlicesShareOnePreparationPass",
	}
)

// eagerTemplates are the templates TestMain makes before the tests (storetest.RunEager): each one
// whose users this run selects. Each takes from seconds to more than a minute to fill, which the
// first test to open it would otherwise spend inside its own case, past the case's time cap
// (bazel/test-case-exceptions.tsv). A run that selects none of a template's users, as most of
// api_test's shards do, does not make it.
func eagerTemplates() []storetest.Filled {
	if !flag.Parsed() {
		flag.Parse()
	}
	base := filledInMain(walkTwinBaseFilled)
	hidden := filledInMain(func(t testing.TB) storetest.Filled { return walkTwinHiddenFilled(t, base) })
	filtered := filledInMain(filteredBaseFilled)
	var made []storetest.Filled
	for _, template := range []struct {
		filled storetest.Filled
		users  []string
	}{{base, walkTwinBaseUsers}, {hidden, walkTwinHiddenUsers}, {filtered, filteredBaseUsers}} {
		if slices.ContainsFunc(template.users, selectedTopLevel) {
			made = append(made, template.filled)
		}
	}
	if slices.ContainsFunc(walkTwinRelatedUsers, selectedTopLevel) {
		for _, labelled := range []bool{true, false} {
			for _, hidden := range []bool{false, true} {
				made = append(made, filledInMain(func(t testing.TB) storetest.Filled {
					return walkTwinRelatedFilled(t, labelled, hidden)
				}))
			}
		}
	}
	return made
}

// requireEagerUser fails t unless its top-level test is among users, the tests whose selection has
// TestMain make the template t opens (eagerTemplates): a test left out would pay for the
// template inside its own case whenever the run selects none of them.
func requireEagerUser(t testing.TB, users []string) {
	t.Helper()
	if _, filling := t.(*fillTB); filling {
		return
	}
	if top, _, _ := strings.Cut(t.Name(), "/"); !slices.Contains(users, top) {
		t.Fatalf("%s opens a template TestMain makes only for the tests named beside it in eager_templates_test.go: name %s there", top, top)
	}
}

// selectedTopLevel reports whether this run of the test binary runs the top-level test name. A
// Bazel shard runs only the tests bazel/go/wrapper.sh lists in GO_TEST_SHARD_TESTS: rules_go's test
// main gives m only those, and m does not tell TestMain which. -test.run and -test.skip select as
// go test does (testing's matcher): a top-level name meets the first element of each of their
// alternatives, and a skip only of one element skips it.
func selectedTopLevel(name string) bool {
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	if shard, listed := shardTests(); listed && !shard[name] {
		return false
	}
	if run := flag.Lookup("test.run").Value.String(); run != "" && !slices.ContainsFunc(testNamePatterns(run), func(elements []string) bool {
		return nameMatches(elements[0], name)
	}) {
		return false
	}
	skip := flag.Lookup("test.skip").Value.String()
	return skip == "" || !slices.ContainsFunc(testNamePatterns(skip), func(elements []string) bool {
		return len(elements) == 1 && nameMatches(elements[0], name)
	})
}

var shardTests = sync.OnceValues(func() (map[string]bool, bool) {
	path := os.Getenv("GO_TEST_SHARD_TESTS")
	if path == "" {
		return nil, false
	}
	listed, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api tests: read this shard's tests from %s: %v; TestMain makes the templates of every test the flags select, in any shard\n", path, err)
		return nil, false
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(listed)) {
		names[name] = true
	}
	return names, true
})

// testNamePatterns splits a -test.run or -test.skip value as testing's splitRegexp does: into
// alternatives at each '|', and each alternative into the elements of a test's name at each '/',
// neither inside brackets or parentheses.
func testNamePatterns(pattern string) [][]string {
	var alternatives [][]string
	var elements []string
	brackets, parentheses := 0, 0
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '[':
			brackets++
		case ']':
			brackets = max(brackets-1, 0)
		case '(':
			if brackets == 0 {
				parentheses++
			}
		case ')':
			if brackets == 0 {
				parentheses--
			}
		case '\\':
			i++
		case '/', '|':
			if brackets == 0 && parentheses == 0 {
				elements = append(elements, pattern[:i])
				if pattern[i] == '|' {
					alternatives, elements = append(alternatives, elements), nil
				}
				pattern, i = pattern[i+1:], 0
				continue
			}
		}
		i++
	}
	return append(alternatives, append(elements, pattern))
}

func nameMatches(pattern, name string) bool {
	matched, err := regexp.MatchString(pattern, name)
	return err == nil && matched
}

// filledInMain is the template filled makes, its Fill run under a fillTB of its own, for TestMain
// to make before any test exists.
func filledInMain(filled func(testing.TB) storetest.Filled) storetest.Filled {
	tb := new(fillTB)
	made := filled(tb)
	tb.name = fmt.Sprintf("the Fill of template %q", made.Key)
	fill := made.Fill
	made.Fill = func(ctx context.Context, database *store.Store) error {
		return tb.run(func() error { return fill(ctx, database) })
	}
	return made
}

// fillTB is the testing.TB of a template's Fill that TestMain runs, so a Fill can call the helpers
// a test calls. Like testing, it runs the Fill on a goroutine of its own, which FailNow ends, then
// cancels its Context and runs its cleanups, last first. It keeps what the Fill logs and writes it
// to stderr only where the Fill failed.
type fillTB struct {
	testing.TB // nil: fillTB defines each of its methods
	name       string

	mu       sync.Mutex
	ctx      context.Context
	cleanups []func()
	failed   bool
	failures []string
	log      bytes.Buffer
}

// run answers fill's error, or the failures fill and its cleanups reported. Each cleanup runs on a
// goroutine of its own too, so one that calls FailNow ends only itself.
func (f *fillTB) run(fill func() error) error {
	ctx, cancel := context.WithCancel(context.Background())
	f.mu.Lock()
	f.ctx = ctx
	f.mu.Unlock()
	var err error
	onGoroutine(func() { err = fill() })
	cancel()
	for cleanup := f.lastCleanup(); cleanup != nil; cleanup = f.lastCleanup() {
		onGoroutine(cleanup)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil && !f.failed {
		return nil
	}
	fmt.Fprintf(os.Stderr, "dispatch api tests: %s failed; it logged:\n%s", f.name, f.log.Bytes())
	if f.failed {
		err = errors.Join(err, fmt.Errorf("%s failed: %s", f.name, strings.Join(f.failures, "; ")))
	}
	return err
}

func onGoroutine(body func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		body()
	}()
	<-done
}

func (f *fillTB) lastCleanup() func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cleanups) == 0 {
		return nil
	}
	last := f.cleanups[len(f.cleanups)-1]
	f.cleanups = f.cleanups[:len(f.cleanups)-1]
	return last
}

func (f *fillTB) write(text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.WriteString(strings.TrimSuffix(text, "\n") + "\n")
}

func (f *fillTB) failWith(text string) {
	f.write(text)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
	f.failures = append(f.failures, strings.TrimSuffix(text, "\n"))
}

func (f *fillTB) Name() string { return f.name }
func (f *fillTB) Helper()      {}

func (f *fillTB) Context() context.Context {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ctx
}

func (f *fillTB) Cleanup(cleanup func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanups = append(f.cleanups, cleanup)
}

func (f *fillTB) Log(args ...any)                 { f.write(fmt.Sprintln(args...)) }
func (f *fillTB) Logf(format string, args ...any) { f.write(fmt.Sprintf(format, args...)) }
func (f *fillTB) Attr(key, value string)          { f.Logf("%s: %s", key, value) }
func (f *fillTB) Output() io.Writer               { return fillOutput{f} }

func (f *fillTB) Error(args ...any)                 { f.failWith(fmt.Sprintln(args...)) }
func (f *fillTB) Errorf(format string, args ...any) { f.failWith(fmt.Sprintf(format, args...)) }

func (f *fillTB) Fail() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed = true
}

func (f *fillTB) FailNow() {
	f.Fail()
	runtime.Goexit()
}

func (f *fillTB) Failed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

func (f *fillTB) Fatal(args ...any) {
	f.Error(args...)
	f.FailNow()
}

func (f *fillTB) Fatalf(format string, args ...any) {
	f.Errorf(format, args...)
	f.FailNow()
}

func (f *fillTB) Skip(args ...any) {
	f.Fatal(append([]any{"a template's Fill cannot skip:"}, args...)...)
}
func (f *fillTB) Skipf(format string, args ...any) {
	f.Fatalf("a template's Fill cannot skip: "+format, args...)
}
func (f *fillTB) SkipNow()      { f.Fatal("a template's Fill cannot skip") }
func (f *fillTB) Skipped() bool { return false }

func (f *fillTB) Setenv(key, _ string) {
	f.Fatalf("a template's Fill cannot set %s: the environment is every test's", key)
}

func (f *fillTB) Chdir(dir string) {
	f.Fatalf("a template's Fill cannot change the working directory to %s: it is every test's", dir)
}

func (f *fillTB) TempDir() string {
	dir, err := os.MkdirTemp("", "dispatch-api-fill-")
	if err != nil {
		f.Fatalf("make a temporary directory: %v", err)
	}
	f.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			f.Errorf("remove the temporary directory %s: %v", dir, err)
		}
	})
	return dir
}

func (f *fillTB) ArtifactDir() string { return f.TempDir() }

type fillOutput struct{ tb *fillTB }

func (o fillOutput) Write(p []byte) (int, error) {
	o.tb.mu.Lock()
	defer o.tb.mu.Unlock()
	return o.tb.log.Write(p)
}
