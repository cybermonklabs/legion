package api

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func corpusFilled(key string, write func(testing.TB, *store.Store) error) storetest.Filled {
	return corpusFilledFrom(key, nil, write)
}

func corpusFilledFrom(key string, from *storetest.Filled, write func(testing.TB, *store.Store) error) storetest.Filled {
	return storetest.Filled{Key: key, From: from, Fill: func(ctx context.Context, database *store.Store) error {
		return writeCorpus(ctx, key, func(t testing.TB) error { return write(t, database) })
	}}
}

func writeCorpus(ctx context.Context, key string, write func(testing.TB) error) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t := &corpusFillTB{key: key, ctx: ctx}
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(corpusFillFailure); !ok {
				panic(recovered)
			}
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		err = errors.Join(err, t.err)
	}()
	defer t.runCleanups()
	return write(t)
}

func (t *corpusFillTB) runCleanups() {
	for {
		t.mu.Lock()
		if len(t.cleanups) == 0 {
			t.mu.Unlock()
			return
		}
		last := len(t.cleanups) - 1
		cleanup := t.cleanups[last]
		t.cleanups = t.cleanups[:last]
		t.mu.Unlock()
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					if _, ok := recovered.(corpusFillFailure); !ok {
						panic(recovered)
					}
				}
			}()
			cleanup()
		}()
	}
}

type corpusFillTB struct {
	testing.TB
	key      string
	ctx      context.Context
	mu       sync.Mutex
	err      error
	cleanups []func()
}

type corpusFillFailure struct{}

func (*corpusFillTB) Helper() {}

func (t *corpusFillTB) Name() string { return "corpus " + t.key }

func (t *corpusFillTB) Context() context.Context { return t.ctx }

func (*corpusFillTB) Deadline() (time.Time, bool) { return testwait.MainDeadline() }

func (*corpusFillTB) Output() io.Writer { return os.Stderr }

func (t *corpusFillTB) Logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "corpus %q: %s\n", t.key, fmt.Sprintf(format, args...))
}

func (t *corpusFillTB) Log(args ...any) { t.Logf("%s", fmt.Sprint(args...)) }

func (t *corpusFillTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.err = errors.Join(t.err, fmt.Errorf(format, args...))
}

func (t *corpusFillTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *corpusFillTB) Fail() { t.Errorf("corpus %q failed", t.key) }

func (t *corpusFillTB) FailNow() {
	if !t.Failed() {
		t.Fail()
	}
	panic(corpusFillFailure{})
}

func (t *corpusFillTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(corpusFillFailure{})
}

func (t *corpusFillTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *corpusFillTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err != nil
}

func (t *corpusFillTB) Skipf(format string, args ...any) {
	t.Fatalf("corpus %q skipped: %s", t.key, fmt.Sprintf(format, args...))
}

func (t *corpusFillTB) Skip(args ...any) { t.Skipf("%s", fmt.Sprint(args...)) }

func (t *corpusFillTB) SkipNow() { t.Fatalf("corpus %q skipped", t.key) }

func (*corpusFillTB) Skipped() bool { return false }

func (t *corpusFillTB) TempDir() string {
	dir, err := os.MkdirTemp("", "corpus-fill-*")
	if err != nil {
		t.Fatalf("create temporary directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *corpusFillTB) ArtifactDir() string { return t.TempDir() }

func (t *corpusFillTB) Attr(key, value string) { t.Logf("attribute %s=%s", key, value) }

func (t *corpusFillTB) Setenv(key, _ string) {
	t.Fatalf("corpus %q cannot set process environment %s", t.key, key)
}

func (t *corpusFillTB) Chdir(dir string) {
	t.Fatalf("corpus %q cannot change working directory to %s", t.key, dir)
}

func (t *corpusFillTB) Cleanup(cleanup func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, cleanup)
}

func eagerCorpusTemplates() []storetest.Filled {
	if !flag.Parsed() {
		flag.Parse()
	}
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return nil
	}
	path := os.Getenv("GO_TEST_SHARD_TESTS")
	if path == "" {
		return nil
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("read the tests of this shard from %s: %v", path, err))
	}
	shard := strings.Fields(string(contents))
	var filled []storetest.Filled
	selected := func(names ...string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(shard, name) })
	}
	if selected(
		"TestASearchAtACutKeepsMainsWindowsAndAnswersWithNoChanges",
		"TestASearchAtACutKeepsMainsWindowsAndAnswersAfterOneInTwentyChanges",
		"TestASearchAtACutKeepsMainsWindowsAndAnswersAfterOneInTwoChanges",
	) {
		filled = append(filled, cutScenarioFilled(false))
	}
	if selected(
		"TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCap",
		"TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCapAfterOneInTwentyChanges",
		"TestASearchAtACutKeepsMainsWindowsAndAnswersWhenAMessageCrossesTheCapAfterOneInTwoChanges",
	) {
		filled = append(filled, cutScenarioFilled(true))
	}
	if selected("TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent", "TestASearchAtACutReadsNoMoreThanMainWhenNearestItemsFail") {
		filled = append(filled, cutReadsCorpusFilled(cutReadsCounts, false))
	}
	if selected(
		"TestAPriorityListAnswersAsTheMergeBaseAnswers",
		"TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns",
		"TestAPriorityListAnswersWithinItsBoundOnEveryPlan",
		"TestAPriorityListAnswersWhileAWriterHoldsItsTables",
		"TestTheListsBufferBoundFailsEachPlantedRead",
		"TestNoListingRequestReadsMoreOnTheGenericPlan",
		"TestNoListingShapeReadsMoreThanMainsText",
		"TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex",
		"TestAPriorityPageAnswersAsTheGeneralListing",
	) {
		filled = append(filled, listCorpusFilled)
	}
	return filled
}

func TestCorpusPreparationKeepsFailuresAndRunsCleanup(t *testing.T) {
	t.Parallel()
	for _, fatal := range []bool{false, true} {
		t.Run(fmt.Sprintf("fatal=%t", fatal), func(t *testing.T) {
			var cleanups []int
			returned := false
			err := writeCorpus(t.Context(), "a failed fixture", func(tb testing.TB) error {
				tb.Cleanup(func() { cleanups = append(cleanups, 1) })
				tb.Cleanup(func() { cleanups = append(cleanups, 2) })
				if fatal {
					tb.Fatalf("the fixture could not write row %d", 7)
				} else {
					tb.Errorf("the fixture could not write row %d", 7)
				}
				returned = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "the fixture could not write row 7") {
				t.Fatalf("the failed fixture returned %v, want its row error", err)
			}
			if returned == fatal || !slices.Equal(cleanups, []int{2, 1}) {
				t.Fatalf("returned=%t cleanups=%v, want returned=%t and cleanups [2 1]", returned, cleanups, !fatal)
			}
		})
	}
	t.Run("cleanup fatal keeps remaining cleanups", func(t *testing.T) {
		var cleanups []int
		err := writeCorpus(t.Context(), "a failing cleanup", func(tb testing.TB) error {
			tb.Cleanup(func() { cleanups = append(cleanups, 1) })
			tb.Cleanup(func() {
				cleanups = append(cleanups, 2)
				tb.Fatalf("cleanup step 2 failed")
			})
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "cleanup step 2 failed") {
			t.Fatalf("the failing cleanup returned %v, want its error", err)
		}
		if !slices.Equal(cleanups, []int{2, 1}) {
			t.Fatalf("cleanups ran in order %v, want [2 1]", cleanups)
		}
	})
	t.Run("failure methods preserve cleanup", func(t *testing.T) {
		for _, fail := range []struct {
			name string
			run  func(testing.TB)
		}{
			{"Error", func(tb testing.TB) { tb.Error("fixture error") }},
			{"Fail", func(tb testing.TB) { tb.Fail() }},
			{"FailNow", func(tb testing.TB) { tb.FailNow() }},
			{"Skip", func(tb testing.TB) { tb.Skip("fixture unavailable") }},
			{"SkipNow", func(tb testing.TB) { tb.SkipNow() }},
		} {
			t.Run(fail.name, func(t *testing.T) {
				cleaned := false
				err := writeCorpus(t.Context(), fail.name, func(tb testing.TB) error {
					tb.Cleanup(func() { cleaned = true })
					fail.run(tb)
					return nil
				})
				if err == nil || !cleaned {
					t.Fatalf("preparation returned %v, cleanup=%t; want failure and cleanup", err, cleaned)
				}
			})
		}
	})
	t.Run("temporary files last through cleanup", func(t *testing.T) {
		var dir string
		err := writeCorpus(t.Context(), "temporary files", func(tb testing.TB) error {
			dir = tb.TempDir()
			path := dir + "/fixture"
			if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
				return err
			}
			tb.Cleanup(func() {
				if contents, err := os.ReadFile(path); err != nil || string(contents) != "fixture" {
					tb.Errorf("fixture during cleanup = %q, %v", contents, err)
				}
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("temporary directory after preparation: %v, want removed", err)
		}
	})
	failure := errors.New("write refused")
	if err := writeCorpus(t.Context(), "a refused fixture", func(testing.TB) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("the refused fixture returned %v, want %v", err, failure)
	}
}
