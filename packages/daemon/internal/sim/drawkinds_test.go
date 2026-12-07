package sim

import (
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// newDrawKinds are the kinds the flake and held-out models and the capacity job model's choice of a
// template and of a cancelled job's stop delay draw, registered after the kinds a run already drew.
var newDrawKinds = []DrawKind{DrawFlakeIntroduction, DrawFlakePlacement, DrawFlakeLifetime, DrawFlakeFailure,
	DrawHeldoutDuration, DrawHeldoutOutcome, DrawJobTemplate, DrawCancelDelay}

// oldDrawKinds are the kinds a run drew before the new ones were registered.
var oldDrawKinds = []DrawKind{DrawAdmission, DrawMerge, DrawConflict, DrawScenario, DrawLoop, DrawSegment,
	DrawSendBack, DrawStay, DrawAnswer}

// fnvQuestion is the source of a question whose identity is parts, as keyedDraw's comment gives it:
// the PCG of seed on the FNV-1a hash of the parts, each followed by a zero byte, hashed here by
// hash/fnv apart from the package's own hash.
func fnvQuestion(seed uint64, parts ...string) *rand.Rand {
	h := fnv.New64a()
	for _, part := range parts {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return rand.New(rand.NewPCG(seed, h.Sum64()))
}

// At one seed, a run's conflict and stay draws (a stay and a re-entry wait read the stay stream)
// and a capacity run's keyed re-entry, conflict and job draws, read in one order, give the same
// values whether or not draws of each new kind, from its stream and keyed by a question of its own,
// are read before each of them; and each keyed one is still the draw of the identity it had, its
// re-entry, conflict or job word and its parts. The new kinds' streams give the same values
// whether or not the old draws are read between them. Every kind has a stream no other kind reads,
// a keyed question of a new kind draws the same value however often and in whatever order it is
// asked, and it never draws as the same identity of another kind does, as the identity unnamed
// does, or as a re-entry, conflict or job question of the same parts does. A kind with no stream
// draws nothing.
func TestNewDrawKindsKeepExistingStreams(t *testing.T) {
	t.Parallel()
	const seed = 7
	const copyID, group, workflow, job = "cybermonklabs/legion#6201/2", "group-3", "ci.yaml", "go-test"
	const question = "cybermonklabs/legion:6201@6201620162016201620162016201620162016201:6202@6202620262026202620262026202620262026202"
	// The old draws of one step, by the step's ordinal: a draw of a run's stream has no identity,
	// and a keyed draw's identity is drawn again by fnvQuestion.
	old := []struct {
		name     string
		draw     func(d draws, ordinal string) float64
		identity func(ordinal string) float64
	}{
		{"conflict stream", func(d draws, _ string) float64 { return d.of(DrawConflict).Float64() }, nil},
		{"stay stream", func(d draws, _ string) float64 { return float64(d.of(DrawStay).IntN(1 << 20)) }, nil},
		{"re-entry wait on the stay stream", func(d draws, _ string) float64 { return float64(d.of(DrawStay).IntN(97)) }, nil},
		{"keyed re-entry",
			func(_ draws, ordinal string) float64 {
				return float64(keyedDraw(seed, "reentry", copyID, ordinal).IntN(97))
			},
			func(ordinal string) float64 { return float64(fnvQuestion(seed, "reentry", copyID, ordinal).IntN(97)) }},
		{"keyed conflict",
			func(_ draws, ordinal string) float64 { return keyedDraw(seed, "conflict", question+ordinal).Float64() },
			func(ordinal string) float64 { return fnvQuestion(seed, "conflict", question+ordinal).Float64() }},
		{"keyed job",
			func(_ draws, ordinal string) float64 {
				return keyedDraw(seed, "job", copyID, group, workflow, job, ordinal).Float64()
			},
			func(ordinal string) float64 {
				return fnvQuestion(seed, "job", copyID, group, workflow, job, ordinal).Float64()
			}},
	}
	// run reads 40 steps of old draws, and where interleave is set, before each one, each new
	// kind's stream once more than the kind before it and a keyed question of each new kind. It
	// answers the old draws in order and the new kinds' stream values.
	run := func(interleave bool) ([]float64, map[DrawKind][]uint64) {
		d := newDraws(seed)
		for _, kind := range newDrawKinds {
			if d.of(kind) == nil {
				t.Fatalf("the new kind %s has no source in a run's draws", kind)
			}
		}
		var got []float64
		drawn := map[DrawKind][]uint64{}
		for i := range 40 {
			ordinal := strconv.Itoa(i)
			for _, o := range old {
				if interleave {
					for k, kind := range newDrawKinds {
						for range k + 1 {
							drawn[kind] = append(drawn[kind], d.of(kind).Uint64())
						}
						keyedKindDraw(seed, kind, copyID, ordinal).Uint64()
					}
				}
				got = append(got, o.draw(d, ordinal))
			}
		}
		return got, drawn
	}
	alone, _ := run(false)
	interleaved, drawn := run(true)
	for i := range alone {
		o, ordinal := old[i%len(old)], strconv.Itoa(i/len(old))
		if alone[i] != interleaved[i] {
			t.Errorf("step %s, %s: %v alone and %v with the new kinds' draws between", ordinal, o.name, alone[i], interleaved[i])
		}
		if o.identity != nil {
			if want := o.identity(ordinal); alone[i] != want {
				t.Errorf("step %s, %s: %v, and its identity draws %v", ordinal, o.name, alone[i], want)
			}
		}
	}
	for _, kind := range newDrawKinds {
		d := newDraws(seed)
		own := make([]uint64, len(drawn[kind]))
		for i := range own {
			own[i] = d.of(kind).Uint64()
		}
		if len(own) == 0 || !slices.Equal(own, drawn[kind]) {
			t.Errorf("the %s stream drew other values with the old draws between, or none", kind)
		}
	}

	// Each kind's stream, and each kind's keyed question of one identity, is its own.
	d := newDraws(seed)
	firsts := map[uint64]DrawKind{}
	keyed := map[uint64]DrawKind{}
	for _, kind := range append(slices.Clone(oldDrawKinds), newDrawKinds...) {
		first := d.of(kind).Uint64()
		if other, held := firsts[first]; held {
			t.Errorf("the %s and %s streams both begin %d", kind, other, first)
		}
		firsts[first] = kind
		value := keyedKindDraw(seed, kind, copyID, "1").Uint64()
		if other, held := keyed[value]; held {
			t.Errorf("the %s and %s questions of one identity both draw %d", kind, other, value)
		}
		keyed[value] = kind
	}

	// A new kind's keyed question draws one value however often and in whatever order it is
	// asked, another identity draws another, and its kind is part of what it asks.
	for _, kind := range newDrawKinds {
		first := keyedKindDraw(seed, kind, copyID, group, "1").Float64()
		other := keyedKindDraw(seed, kind, copyID, group, "2").Float64()
		if again := keyedKindDraw(seed, kind, copyID, group, "1").Float64(); again != first {
			t.Errorf("the %s question drew %v, then %v", kind, first, again)
		}
		if other == first {
			t.Errorf("the %s questions of two identities both drew %v", kind, first)
		}
		for _, parts := range [][]string{{copyID, group, "1"}, {"reentry", copyID, group, "1"},
			{"conflict", copyID, group, "1"}, {"job", copyID, group, "1"}} {
			if unnamed := keyedDraw(seed, parts...).Float64(); unnamed == first {
				t.Errorf("the %s question of %s, %s and 1 draws as the question %v does", kind, copyID, group, parts)
			}
		}
	}

	defer func() {
		if recover() == nil {
			t.Error("a kind with no stream drew a value")
		}
	}()
	keyedKindDraw(seed, DrawKind("unregistered"), copyID)
}
