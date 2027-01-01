package experiment

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func twoArms(mode config.ExperimentMode) config.Experiment {
	return config.Experiment{
		Name:      "memory",
		Mode:      mode,
		Unit:      config.ExperimentTree,
		OnVariant: "memory",
		Variants: []config.Variant{
			{Name: "memory", Weight: 1},
			{Name: "none", Weight: 1},
		},
	}
}

func TestEachModeDrawsTheVariantItsWordNames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    config.ExperimentMode
		answers []uint64
		want    string
		reads   int
	}{
		{name: "off", mode: config.ExperimentOff, want: "", reads: 0},
		{name: "on", mode: config.ExperimentOn, want: "memory", reads: 0},
		{name: "random, the value in the first arm", mode: config.ExperimentRandom, answers: []uint64{0}, want: "memory", reads: 1},
		{name: "random, the value in the second arm", mode: config.ExperimentRandom, answers: []uint64{1}, want: "none", reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &seededSource{answers: tc.answers}
			got, err := Draw(twoArms(tc.mode), "", source.draw)
			if err != nil {
				t.Fatalf("draw under mode %q: %v", tc.mode, err)
			}
			if got != tc.want {
				t.Fatalf("draw under mode %q = %q, want %q", tc.mode, got, tc.want)
			}
			if source.reads != tc.reads {
				t.Fatalf("draw under mode %q read the source %d times, want %d", tc.mode, source.reads, tc.reads)
			}
		})
	}

	for _, unknown := range []config.ExperimentMode{"sometimes", ""} {
		source := &seededSource{answers: []uint64{0}}
		variant, err := Draw(twoArms(unknown), "", source.draw)
		if err == nil || !strings.Contains(err.Error(), `"`+string(unknown)+`"`) {
			t.Fatalf("draw under the unknown mode %q = %q, %v; want an error naming it", unknown, variant, err)
		}
		if variant != "" || source.reads != 0 {
			t.Fatalf("draw under the unknown mode %q = %q over %d reads; want no variant and no read",
				unknown, variant, source.reads)
		}
	}

	refused := errors.New("the random source is closed")
	source := &seededSource{err: refused}
	variant, err := Draw(twoArms(config.ExperimentRandom), "", source.draw)
	if !errors.Is(err, refused) || variant != "" {
		t.Fatalf("draw over a failing source = %q, %v; want no variant and the source's own error", variant, err)
	}
	if !strings.Contains(err.Error(), `"memory"`) {
		t.Fatalf("the failing source's error is %q, want it to name the experiment", err)
	}
}

func TestTheCumulativeWalkNamesTheArmEachBoundaryValueFallsIn(t *testing.T) {
	experiment := config.Experiment{
		Name: "overlays",
		Mode: config.ExperimentRandom,
		Unit: config.ExperimentIssue,
		Variants: []config.Variant{
			{Name: "control", Weight: 2},
			{Name: "notes", Weight: 3},
			{Name: "notes-and-overlays", Weight: 5},
		},
	}
	for _, tc := range []struct {
		drawn uint64
		want  string
	}{
		{drawn: 0, want: "control"},
		{drawn: 1, want: "control"},
		{drawn: 2, want: "notes"},
		{drawn: 4, want: "notes"},
		{drawn: 5, want: "notes-and-overlays"},
		{drawn: 9, want: "notes-and-overlays"},
	} {
		source := &seededSource{answers: []uint64{tc.drawn}}
		got, err := Draw(experiment, "", source.draw)
		if err != nil {
			t.Fatalf("draw over the source value %d: %v", tc.drawn, err)
		}
		if got != tc.want {
			t.Fatalf("the source value %d drew %q, want %q", tc.drawn, got, tc.want)
		}
		if len(source.bounds) != 1 || source.bounds[0] != 10 {
			t.Fatalf("the source value %d was asked for under the bounds %v, want one draw below 10",
				tc.drawn, source.bounds)
		}
	}

	beyond := &seededSource{answers: []uint64{10}}
	if got, err := Draw(experiment, "", beyond.draw); err == nil || got != "" {
		t.Fatalf("a source answering 10 below the bound 10 drew %q, %v; want no variant and an error", got, err)
	}
}

func TestTheWeightsDecideTheSharesOfManyDraws(t *testing.T) {
	const units = 2000
	t.Run("two arms of weights 1 and 3", func(t *testing.T) {
		experiment := config.Experiment{
			Name: "overlays",
			Mode: config.ExperimentRandom,
			Variants: []config.Variant{
				{Name: "control", Weight: 1},
				{Name: "overlays", Weight: 3},
			},
		}
		drawn := drawMany(t, experiment, units)
		share := float64(drawn["overlays"]) / units * 100
		if share < 70 || share > 80 {
			t.Errorf("the arm of weight 3 took %d of %d draws (%.1f%%), want between 70%% and 80%%",
				drawn["overlays"], units, share)
		}
		if drawn["control"]+drawn["overlays"] != units {
			t.Errorf("%d draws fell in the two arms %d and %d times, want every draw in an arm",
				units, drawn["control"], drawn["overlays"])
		}
	})
	t.Run("three arms of equal weight", func(t *testing.T) {
		experiment := config.Experiment{
			Name: "instructions",
			Mode: config.ExperimentRandom,
			Variants: []config.Variant{
				{Name: "control", Weight: 1},
				{Name: "short", Weight: 1},
				{Name: "long", Weight: 1},
			},
		}
		drawn := drawMany(t, experiment, units)
		for _, name := range []string{"control", "short", "long"} {
			share := float64(drawn[name]) / units * 100
			if share < 29 || share > 38 {
				t.Errorf("the arm %q took %d of %d draws (%.1f%%), want between 29%% and 38%%",
					name, drawn[name], units, share)
			}
		}
	})
}

func drawMany(t *testing.T, experiment config.Experiment, units int) map[string]int {
	t.Helper()
	drawn := map[string]int{}
	for range units {
		variant, err := Draw(experiment, "", CryptoSource)
		if err != nil {
			t.Fatalf("draw the experiment %q: %v", experiment.Name, err)
		}
		drawn[variant]++
	}
	return drawn
}

func TestAZeroTotalWeightAndAnOverflowingWeightSumAreRefused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		variants []config.Variant
		message  string
	}{
		{
			name:     "no variant at all",
			variants: nil,
			message:  "declares no variant to draw among",
		},
		{
			name:     "a total weight of zero",
			variants: []config.Variant{{Name: "control", Weight: 0}, {Name: "overlays", Weight: 0}},
			message:  "the variants' weights total zero",
		},
		{
			name: "a total weight that does not fit",
			variants: []config.Variant{
				{Name: "control", Weight: math.MaxInt},
				{Name: "overlays", Weight: math.MaxInt},
				{Name: "instructions", Weight: math.MaxInt},
			},
			message: fmt.Sprintf("the variants' weights total more than %d", uint64(math.MaxUint64)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &seededSource{answers: []uint64{0}}
			experiment := config.Experiment{Name: "overlays", Mode: config.ExperimentRandom, Variants: tc.variants}
			variant, err := Draw(experiment, "", source.draw)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("draw over %s = %q, %v; want an error saying %q", tc.name, variant, err, tc.message)
			}
			if variant != "" || source.reads != 0 {
				t.Fatalf("draw over %s = %q over %d reads; want no variant and no read",
					tc.name, variant, source.reads)
			}
		})
	}
}

func TestAKeyWithNoIssueRecordIsDrawnForNothing(t *testing.T) {
	ctx := context.Background()
	drawnAt := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	declared := []config.Experiment{twoArms(config.ExperimentRandom)}
	records := &fakeRecords{issues: map[string]record.Issue{"LEGION-1": {Key: "LEGION-1"}}}

	failing := &seededSource{err: errors.New("the random source is closed")}
	if err := DrawAndRecord(ctx, nil, records, "LEGION-404", declared, config.ExperimentTree, failing.draw, drawnAt, time.Time{}); err != nil {
		t.Fatalf("the draw for a key with no record over a failing source = %v, want nil: nothing is drawn for it", err)
	}
	if failing.reads != 0 || len(records.puts) != 0 {
		t.Fatalf("the draw for a key with no record read the source %d times and wrote %v, want no read and no write",
			failing.reads, records.puts)
	}

	working := &seededSource{answers: []uint64{1}}
	if err := DrawAndRecord(ctx, nil, records, "LEGION-1", declared, config.ExperimentTree, working.draw, drawnAt, time.Time{}); err != nil {
		t.Fatalf("the draw for a recorded key: %v", err)
	}
	if working.reads != 1 {
		t.Fatalf("the draw for a recorded key read the source %d times, want once", working.reads)
	}
	want := []recordedPut{{issue: "LEGION-1", rows: []record.Assignment{
		{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "random", DrawnAt: &drawnAt},
	}}}
	if !reflect.DeepEqual(records.puts, want) {
		t.Fatalf("the draw for a recorded key wrote %+v, want its one row %+v", records.puts, want)
	}
}

func TestASeededDrawRecordsEachIssueInOneOfThreePlanGroupsByTheirWeights(t *testing.T) {
	ctx := context.Background()
	drawnAt := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	planning := config.Experiment{Name: "planning", Mode: config.ExperimentRandom, Unit: config.ExperimentIssue,
		Variants: []config.Variant{
			{Name: "a", Weight: 2, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault},
			{Name: "c", Weight: 1, Plan: config.PlanGroupOwnerAlone},
		}}
	answers := []uint64{3, 0, 2, 1, 3, 2, 0, 1}
	arms := map[uint64]struct{ variant, plan string }{
		0: {"a", "owner"}, 1: {"a", "owner"}, 2: {"b", "default"}, 3: {"c", "owner-alone"},
	}
	records := &fakeRecords{issues: map[string]record.Issue{}}
	for i := range answers {
		key := fmt.Sprintf("LEGION-%d", i+1)
		records.issues[key] = record.Issue{Key: key}
	}
	source := &seededSource{answers: slices.Clone(answers)}
	for i, answer := range answers {
		key := fmt.Sprintf("LEGION-%d", i+1)
		if err := DrawAndRecord(ctx, nil, records, key, []config.Experiment{planning}, config.ExperimentIssue, source.draw, drawnAt, time.Time{}); err != nil {
			t.Fatalf("the draw of %s: %v", key, err)
		}
		want := []record.Assignment{{Experiment: "planning", Unit: "issue", Variant: arms[answer].variant, Mode: "random",
			DrawnAt: &drawnAt, Plan: arms[answer].plan}}
		if len(records.puts) != i+1 || records.puts[i].issue != key || !reflect.DeepEqual(records.puts[i].rows, want) {
			t.Fatalf("the draw of %s over the seeded value %d left the writes %+v, want its row %+v last", key, answer, records.puts, want)
		}
	}
	if !slices.Equal(source.bounds, slices.Repeat([]uint64{4}, len(answers))) {
		t.Fatalf("the source was asked under the bounds %v, want each draw below the weights' total 4", source.bounds)
	}
}

func TestTheDefaultSourceReadsCryptoRandAndNotMathRand(t *testing.T) {
	const bound = 7
	answers := map[uint64]int{}
	for range 400 {
		drawn, err := CryptoSource(bound)
		if err != nil {
			t.Fatalf("draw below %d over the default source: %v", bound, err)
		}
		if drawn >= bound {
			t.Fatalf("the default source answered %d below the bound %d, want a value under it", drawn, bound)
		}
		answers[drawn]++
	}
	if len(answers) != bound {
		t.Fatalf("400 draws below %d gave %d of the %d values, want every one: the source is no uniform draw",
			bound, len(answers), bound)
	}

	original := rand.Reader
	t.Cleanup(func() { rand.Reader = original })
	source := &countingReader{}
	rand.Reader = source
	for _, byteCase := range []struct {
		give byte
		want uint64
	}{{give: 0x2A, want: 42}, {give: 0x00, want: 0}, {give: 0xFF, want: 255}} {
		source.give = byteCase.give
		drawn, err := CryptoSource(256)
		if err != nil {
			t.Fatalf("CryptoSource over a reader of bytes %#x: %v", byteCase.give, err)
		}
		if drawn != byteCase.want {
			t.Fatalf("CryptoSource over a reader of bytes %#x = %d, want %d: it read some other source",
				byteCase.give, drawn, byteCase.want)
		}
	}
	if source.reads != 3 {
		t.Fatalf("CryptoSource read crypto/rand.Reader %d times in three draws, want one read each: it reads another source",
			source.reads)
	}

	source.err = errors.New("no entropy here")
	if drawn, err := CryptoSource(256); !errors.Is(err, source.err) || drawn != 0 {
		t.Fatalf("CryptoSource over a refusing reader = %d, %v; want no value and the reader's own error", drawn, err)
	}

	if drawn, err := CryptoSource(0); err == nil || drawn != 0 {
		t.Fatalf("CryptoSource below the bound 0 = %d, %v; want no value and an error rather than a panic", drawn, err)
	}
}

type seededSource struct {
	answers []uint64
	bounds  []uint64
	err     error
	reads   int
}

func (s *seededSource) draw(bound uint64) (uint64, error) {
	s.reads++
	s.bounds = append(s.bounds, bound)
	if s.err != nil {
		return 0, s.err
	}
	if len(s.answers) == 0 {
		return 0, fmt.Errorf("the source was read %d times, more often than it has answers", s.reads)
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer, nil
}

type countingReader struct {
	give  byte
	err   error
	reads int
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.reads++
	if r.err != nil {
		return 0, r.err
	}
	for i := range p {
		p[i] = r.give
	}
	return len(p), nil
}

var _ io.Reader = (*countingReader)(nil)

type fakeRecords struct {
	issues map[string]record.Issue
	puts   []recordedPut
}

type recordedPut struct {
	issue string
	rows  []record.Assignment
}

func (r *fakeRecords) Issue(_ context.Context, _ pgx.Tx, key string) (*record.Issue, error) {
	issue, ok := r.issues[key]
	if !ok {
		return nil, nil
	}
	return &issue, nil
}

func (r *fakeRecords) PutAssignments(_ context.Context, _ pgx.Tx, issue string, rows []record.Assignment) (int, error) {
	r.puts = append(r.puts, recordedPut{issue: issue, rows: rows})
	return len(rows), nil
}

var _ Records = (*fakeRecords)(nil)

func TestGroupOfIsTheRowThatSetsPlan(t *testing.T) {
	memory := record.Assignment{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random"}
	planning := record.Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "random", Plan: "default"}
	if got := GroupOf([]record.Assignment{memory, planning}); !reflect.DeepEqual(got, planning) {
		t.Errorf("GroupOf(memory, planning) = %+v, want the planning row %+v", got, planning)
	}
	other := record.Assignment{Experiment: "review-depth", Unit: "issue", Variant: "deep", Mode: "on"}
	if got := GroupOf([]record.Assignment{memory, other}); !reflect.DeepEqual(got, record.Assignment{}) {
		t.Errorf("GroupOf of rows that name no plan = %+v, want the zero row", got)
	}
	if got := GroupOf(nil); !reflect.DeepEqual(got, record.Assignment{}) {
		t.Errorf("GroupOf of no row = %+v, want the zero row", got)
	}
}
