package accountroll_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type message struct {
	sequence uint64
	number   int
}

type delivery struct {
	sequence uint64
	first    bool
}

type revision struct {
	key      string
	sequence uint64
}

type record struct {
	acknowledged     map[int]uint64
	stored           []message
	given            map[string][]delivery
	updates, counter int
	put, kept        map[string]uint64
	watched          []revision
	made, found      map[string]time.Time
}

func (r record) problems() []string {
	return slices.Concat(r.messageProblems(), r.durableProblems(), r.bucketProblems(), r.streamProblems())
}

func (r record) messageProblems() []string {
	var problems []string
	at, highest := map[int]uint64{}, 0
	for _, m := range r.stored {
		if first, again := at[m.number]; again {
			problems = append(problems, fmt.Sprintf("message %d is stored at %d and again at %d", m.number, first, m.sequence))
			continue
		}
		at[m.number] = m.sequence
		if m.number < highest {
			problems = append(problems, fmt.Sprintf("message %d is stored after message %d", m.number, highest))
		}
		highest = max(highest, m.number)
	}
	for _, number := range slices.Sorted(maps.Keys(r.acknowledged)) {
		acknowledged := r.acknowledged[number]
		switch sequence, stored := at[number]; {
		case !stored:
			problems = append(problems, fmt.Sprintf("message %d was acknowledged at %d and is not stored", number, acknowledged))
		case sequence != acknowledged:
			problems = append(problems, fmt.Sprintf("message %d is stored at %d and its acknowledgement says %d", number, sequence, acknowledged))
		}
	}
	return problems
}

func (r record) durableProblems() []string {
	var problems []string
	for _, durable := range slices.Sorted(maps.Keys(r.given)) {
		times, asNew := map[uint64]int{}, map[uint64]int{}
		for _, d := range r.given[durable] {
			times[d.sequence]++
			if d.first {
				asNew[d.sequence]++
			}
		}
		for _, m := range r.stored {
			if times[m.sequence] == 0 {
				problems = append(problems, fmt.Sprintf("durable %s was never given the message at %d", durable, m.sequence))
			}
			if asNew[m.sequence] > 1 {
				problems = append(problems, fmt.Sprintf("durable %s was given the message at %d as a new one %d times", durable, m.sequence, asNew[m.sequence]))
			}
		}
	}
	return problems
}

func (r record) bucketProblems() []string {
	var problems []string
	if r.counter != r.updates {
		problems = append(problems, fmt.Sprintf("%d updates of the counter succeeded and it holds %d", r.updates, r.counter))
	}
	last, watched := uint64(0), map[string]uint64{}
	for _, w := range r.watched {
		if w.sequence <= last {
			problems = append(problems, fmt.Sprintf("the watch gave revision %d after revision %d", w.sequence, last))
		}
		last = max(last, w.sequence)
		watched[w.key] = max(watched[w.key], w.sequence)
	}
	for _, key := range slices.Sorted(maps.Keys(r.put)) {
		if r.kept[key] < r.put[key] {
			problems = append(problems, fmt.Sprintf("%s holds revision %d and a put was acknowledged at %d", key, r.kept[key], r.put[key]))
		}
		if watched[key] < r.put[key] {
			problems = append(problems, fmt.Sprintf("the watch gave %s up to revision %d and a put was acknowledged at %d", key, watched[key], r.put[key]))
		}
	}
	return problems
}

func (r record) streamProblems() []string {
	var problems []string
	for _, stream := range slices.Sorted(maps.Keys(r.made)) {
		if !r.found[stream].Equal(r.made[stream]) {
			problems = append(problems, fmt.Sprintf("stream %s was made again", stream))
		}
	}
	return problems
}

var faults = []struct {
	name  string
	plant func(*record)
	want  string
}{
	{"a message is lost", func(r *record) {
		r.stored = slices.Delete(r.stored, 1, 2)
	}, "message 2 was acknowledged at 12 and is not stored"},
	{"a message is stored twice", func(r *record) {
		next := r.stored[len(r.stored)-1].sequence + 1
		r.stored = append(r.stored, message{next, r.stored[1].number})
		for durable := range r.given {
			r.given[durable] = append(r.given[durable], delivery{next, true})
		}
	}, "message 2 is stored at 12 and again at 14"},
	{"a message is stored elsewhere than its acknowledgement says", func(r *record) {
		r.acknowledged[r.stored[1].number]++
	}, "message 2 is stored at 12 and its acknowledgement says 13"},
	{"the order of the messages changed", func(r *record) {
		second, third := &r.stored[1], &r.stored[2]
		second.number, third.number = third.number, second.number
		r.acknowledged[second.number], r.acknowledged[third.number] = second.sequence, third.sequence
	}, "message 2 is stored after message 3"},
	{"a durable skipped a message", func(r *record) {
		skipped := r.stored[1].sequence
		r.given["pull"] = slices.DeleteFunc(r.given["pull"], func(d delivery) bool { return d.sequence == skipped })
	}, "durable pull was never given the message at 12"},
	{"a durable lost its position", func(r *record) {
		r.given["push"] = append(r.given["push"], delivery{r.stored[1].sequence, true})
	}, "durable push was given the message at 12 as a new one 2 times"},
	{"an update is lost", func(r *record) {
		r.counter--
	}, "3 updates of the counter succeeded and it holds 2"},
	{"a put is lost", func(r *record) {
		r.kept["key-1"]--
	}, "key-1 holds revision 22 and a put was acknowledged at 23"},
	{"the watch missed a put", func(r *record) {
		missed := r.put["key-1"]
		r.watched = slices.DeleteFunc(r.watched, func(w revision) bool { return w.sequence == missed })
	}, "the watch gave key-1 up to revision 21 and a put was acknowledged at 23"},
	{"the watch went back", func(r *record) {
		r.watched = append(r.watched, r.watched[0])
	}, "the watch gave revision 21 after revision 23"},
	{"a stream was made again", func(r *record) {
		r.found["EVENTS"] = r.found["EVENTS"].Add(time.Second)
	}, "stream EVENTS was made again"},
}

func sound() record {
	made := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	return record{
		acknowledged: map[int]uint64{1: 11, 2: 12, 3: 13},
		stored:       []message{{11, 1}, {12, 2}, {13, 3}},
		given: map[string][]delivery{
			"pull": {{11, true}, {12, true}, {13, true}},
			"push": {{11, true}, {12, true}, {12, false}, {13, true}},
		},
		updates: 3,
		counter: 3,
		put:     map[string]uint64{"key-1": 23, "key-2": 22},
		kept:    map[string]uint64{"key-1": 23, "key-2": 22},
		watched: []revision{{"key-1", 21}, {"key-2", 22}, {"key-1", 23}},
		made:    map[string]time.Time{"EVENTS": made},
		found:   map[string]time.Time{"EVENTS": made},
	}
}

func TestASoundRecordHasNoProblem(t *testing.T) {
	t.Parallel()
	if problems := sound().problems(); len(problems) > 0 {
		t.Errorf("problems %q, want none", problems)
	}
}

func TestEachFaultIsNamed(t *testing.T) {
	t.Parallel()
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			r := sound()
			fault.plant(&r)
			if problems := r.problems(); !slices.Equal(problems, []string{fault.want}) {
				t.Errorf("problems %q, want only %q", problems, fault.want)
			}
		})
	}
}
