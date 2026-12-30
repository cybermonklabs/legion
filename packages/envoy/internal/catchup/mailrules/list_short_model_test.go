package mailrules_test

import (
	"fmt"
	"hash/maphash"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type shortRow struct {
	name string
	bounds
}

func shortRows(full bool) []shortRow {
	rows := []shortRow{
		{"own_end", bounds{changes: 1, ends: 1, resumes: 1}},
		{"handover", bounds{changes: 1, handovers: 1, resumes: 1, live: true}},
		{"service_list", bounds{changes: 1, closes: 1, renewals: 1, full: 1}},
		{"returned_right", bounds{rights: 1, unseen: 1}},
		{"one_loss_in_each_store", bounds{log: 1, rec: 1, deep: 1, recdeep: 1, changes: 1}},
		{"a_new_log", bounds{restorelog: 1}},
		{"backup_closes", bounds{restores: 1, closes: 1}},
		{"whole_after_end", bounds{ends: 2, resumes: 1}},
	}
	if !full {
		return rows
	}
	return append(rows,
		shortRow{"f_changes", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 2, mail: 1}},
		shortRow{"f_closes", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, closes: 1, mail: 1}},
		shortRow{"f_ends", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_handover", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, handovers: 1, live: true, mail: 1}},
		shortRow{"g_handover_resume", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, handovers: 1, ends: 1, resumes: 1, live: true, mail: 1}},
		shortRow{"f_resume", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, ends: 1, resumes: 1, mail: 1}},
		shortRow{"f_backup", bounds{restores: 1, changes: 2, mail: 1}},
		shortRow{"f_low_backup", bounds{restores: 1, changes: 2, mail: 1, lower: true}},
		shortRow{"f_backupends", bounds{restores: 1, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_newlog", bounds{restorelog: 1, changes: 2, mail: 1}},
		shortRow{"f_newlogends", bounds{restorelog: 1, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_newlogrights", bounds{restorelog: 1, rights: 1, unseen: 1, mail: 1}},
		shortRow{"f_rights", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, rights: 1, unseen: 1, mail: 1}},
		shortRow{"f_late_one", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, latesend: 1, mail: 1}},
		shortRow{"f_late_two", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 2, latesend: 1}},
		shortRow{"f_late", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, late: 1, unanswered: 1, mail: 1}},
		shortRow{"f_whole_after_handover", bounds{ends: 2, resumes: 1, handovers: 1, live: true}},
		shortRow{"f_whole_after_renewed_end", bounds{restores: 1, changes: 1, ends: 1, renewals: 1}},
		shortRow{"f_late_whole_end", bounds{ends: 2, resumes: 1, late: 1}},
		shortRow{"f_late_whole_end_handover", bounds{ends: 2, resumes: 1, late: 1, handovers: 1, live: true}},
		shortRow{"m_log2", bounds{log: 2, rec: 1, deep: 1, recdeep: 4, changes: 1, mail: 1}},
		shortRow{"m_rec2", bounds{log: 1, rec: 2, deep: 1, recdeep: 4, changes: 1, mail: 1}},
		shortRow{"m_rec8", bounds{log: 1, rec: 1, deep: 1, recdeep: 8, changes: 1, ends: 1, mail: 1}},
		shortRow{"k_plain", bounds{rights: 2, unseen: 1, mail: 1}},
		shortRow{"k_closes", bounds{rights: 2, unseen: 1, closes: 1, renewals: 1, mail: 1}},
		shortRow{"k_ends", bounds{rights: 2, unseen: 1, ends: 1, mail: 1}},
		shortRow{"k_handover", bounds{rights: 2, unseen: 1, handovers: 1, resumes: 1, live: true, mail: 1}},
		shortRow{"k_late", bounds{rights: 2, unseen: 1, late: 1, unanswered: 1, mail: 1}},
		shortRow{"k_newlog", bounds{rights: 2, unseen: 1, restorelog: 1, mail: 1}},
		shortRow{"k_taken", bounds{rights: 2, taken: 1, changes: 1, mail: 1}},
		shortRow{"expired_base", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, changes: 2, mail: 1, expire: true}},
		shortRow{"log_loses_twice", bounds{log: 2, rec: 1, deep: 1, recdeep: 2, changes: 1, mail: 1}},
		shortRow{"records_lose_twice", bounds{log: 1, rec: 2, deep: 1, recdeep: 2, changes: 1, mail: 1}},
		shortRow{"both_changes_with_mail", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, changes: 2, mail: 1}},
		shortRow{"both_end_with_mail", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, changes: 1, ends: 1, resumes: 1, mail: 1}},
		shortRow{"both_handover_with_mail", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, handovers: 1, resumes: 1, live: true, mail: 1}},
		shortRow{"log_own_end", bounds{log: 1, deep: 3, changes: 1, ends: 1, resumes: 1}},
		shortRow{"records_own_end", bounds{rec: 1, recdeep: 5, changes: 1, ends: 1, resumes: 1}},
		shortRow{"log_handover", bounds{log: 1, deep: 3, changes: 1, handovers: 1, resumes: 2, live: true, stops: true}},
		shortRow{"records_handover", bounds{rec: 1, recdeep: 5, changes: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"log_service_list", bounds{log: 1, deep: 2, changes: 1, closes: 1, renewals: 1, full: 1}},
		shortRow{"records_service_list", bounds{rec: 1, recdeep: 4, changes: 1, closes: 1, renewals: 1, full: 1}},
		shortRow{"both_changes", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 2}},
		shortRow{"both_own_end", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, ends: 1, resumes: 1}},
		shortRow{"both_handover", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"both_service_list", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, closes: 1, renewals: 1}},
		shortRow{"both_late_call", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, changes: 1, mail: 1, late: 1, unanswered: 1}},
		shortRow{"both_end_handover", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, ends: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"new_log_handover", bounds{restorelog: 1, changes: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"new_log_own_end", bounds{restorelog: 1, changes: 1, ends: 1, resumes: 1}},
		shortRow{"backups_handover", bounds{restores: 1, changes: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"backups_own_end", bounds{restores: 1, changes: 1, ends: 1, resumes: 1}},
		shortRow{"new_log_then_losses", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, changes: 1, restorelog: 1}},
		shortRow{"backups_then_losses", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, changes: 1, restores: 1}},
		shortRow{"new_log_handover_then_losses", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, restorelog: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"new_log_own_end_then_losses", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, restorelog: 1, ends: 1, resumes: 1}},
		shortRow{"backups_service_list_then_losses", bounds{log: 1, rec: 1, deep: 1, recdeep: 2, restores: 1, closes: 1}},
		shortRow{"rights_taken", bounds{changes: 1, rights: 2, taken: 1}},
		shortRow{"rights_returned", bounds{changes: 1, rights: 2, unseen: 1}},
		shortRow{"rights_own_end", bounds{changes: 1, rights: 1, unseen: 1, ends: 1, resumes: 1}},
		shortRow{"rights_handover", bounds{rights: 1, unseen: 1, handovers: 1, resumes: 1, live: true}},
		shortRow{"rights_service_list", bounds{rights: 2, unseen: 1, closes: 1, renewals: 1}},
		shortRow{"rights_late_call", bounds{rights: 2, unseen: 1, late: 1, unanswered: 1}},
		shortRow{"rights_log", bounds{log: 1, deep: 2, rights: 2, unseen: 1}},
		shortRow{"rights_records", bounds{rec: 1, recdeep: 4, rights: 2, unseen: 1}},
		shortRow{"rights_both", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, changes: 1, rights: 1}},
		shortRow{"rights_two_changes", bounds{log: 1, rec: 1, deep: 2, recdeep: 2, changes: 2, rights: 1, unseen: 1}},
		shortRow{"rights_differ_for_good", bounds{changes: 1, rights: 1, resumes: 1, forever: true, stops: true, over: 18}},
	)
}

func (s *St) exchanges() {
	s.P[0], s.P[1] = s.P[1], s.P[0]
	for _, each := range []*[2]int16{&s.Ot, &s.Oq} {
		each[0], each[1] = each[1], each[0]
	}
	for _, each := range []*[2]int8{&s.Ow, &s.Om, &s.Og, &s.Ox, &s.Oy, &s.On} {
		each[0], each[1] = each[1], each[0]
	}
	for list := range s.UT {
		s.UT[list], s.By[list] = otherProgram(s.UT[list]), otherProgram(s.By[list])
	}
	s.C.W.Pr = otherProgram(s.C.W.Pr)
}

func (s St) judging(program int) St {
	if program == 1 {
		s.exchanges()
	}
	s.Rp, s.Fl, s.Q, s.H, s.NH = Ent{}, Send{}, [2]Req{}, [8]Copy{}, 0
	s.Ml, s.Ch, s.Re, s.Ho, s.Cs, s.Rn, s.Du, s.Lo, s.Lf, s.Fu, s.Ri, s.Ta, s.Un = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
	return s
}

func TestListShortRuleModel(t *testing.T) {
	limit := 6000000
	if text := os.Getenv("ENVOY_LIST_RULE_STATES"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil {
			t.Fatal(err)
		}
		limit = n
	}
	mirror := os.Getenv("ENVOY_LIST_RULE_MIRROR")
	if !slices.Contains([]string{"", "off", "check"}, mirror) {
		t.Fatalf("ENVOY_LIST_RULE_MIRROR=%q, want off, check or nothing", mirror)
	}
	for _, row := range shortRows(os.Getenv("ENVOY_LIST_RULE_MODEL") == "full") {
		t.Run(row.name, func(t *testing.T) {
			bound = row.bounds
			if bound.over == 0 {
				bound.over = 30
			}
			t.Logf("bounds: two programs; %+v; %d retained log entries; sixteen list identities; at most %d states; mirror=%q; 76 settlement rounds; each program judged with fan-out current, one round behind or stopped and with it alone, both or neither program running", bound, len(St{}.Log), limit, mirror)
			searchShortRule(t, limit, mirror)
		})
	}
}

type shortBranch struct {
	state St
	index int32
}

type shortParent struct {
	from int32
	step int16
}

type shortEndingKey struct {
	program int
	running int
	result  string
}

// shortTally is what one worker counted, so that no worker writes into another's maps.
type shortTally struct {
	clipped            int
	distinct           [2]int
	endings, single    [2]int
	classified         map[shortEndingKey]int
	rejected           map[shortEndingKey]int
	totals             map[string]int
	exceptions         map[string]int
	following          []shortBranch
	parents            []shortParent
	at                 int32
	reason, lastAction string
}

func newShortTally() *shortTally {
	return &shortTally{classified: map[shortEndingKey]int{}, rejected: map[shortEndingKey]int{}, totals: map[string]int{}, exceptions: map[string]int{}}
}

func (w *shortTally) fails(at int32, reason, action string) {
	if w.reason == "" || at < w.at {
		w.at, w.reason, w.lastAction = at, reason, action
	}
}

const shortShards = 256

// shortSearch counts a state and the state with its two programs exchanged as one if mirror is set.
// The two have the same steps and the same endings, except where bounds.forever sets the programs apart.
// With the mirror, two of 62 million states share a key with a chance of about 1 in 7,000.
type shortSearch struct {
	seed       maphash.Seed
	mirror     bool
	compare    bool
	seen, done *shortSeen
}

func (r *shortSearch) key(s *St) uint64 {
	key := maphash.Comparable(r.seed, *s)
	if !r.mirror {
		return key
	}
	return min(key, maphash.Comparable(r.seed, s.mirrored()))
}

func (s St) mirrored() St {
	s.exchanges()
	for i := range s.H {
		s.H[i].W.Pr = otherProgram(s.H[i].W.Pr)
	}
	for i := range s.Q {
		s.Q[i].Pr = otherProgram(s.Q[i].Pr)
	}
	return s
}

func otherProgram(p int8) int8 {
	if p == 1 || p == 2 {
		return 3 - p
	}
	return p
}

// shortSeen keeps a hash for each state, in shards so that the workers seldom wait for one another.
type shortSeen struct {
	shards [shortShards]struct {
		sync.Mutex
		hashes map[uint64]struct{}
	}
}

func newShortSeen() *shortSeen {
	s := &shortSeen{}
	for i := range s.shards {
		s.shards[i].hashes = map[uint64]struct{}{}
	}
	return s
}

func (s *shortSeen) first(hash uint64) bool {
	shard := &s.shards[hash%shortShards]
	shard.Lock()
	defer shard.Unlock()
	if _, found := shard.hashes[hash]; found {
		return false
	}
	shard.hashes[hash] = struct{}{}
	return true
}

func (s *shortSeen) count() int {
	n := 0
	for i := range s.shards {
		n += len(s.shards[i].hashes)
	}
	return n
}

func (w *shortTally) settles(judged *St, p int, at int32) {
	w.distinct[p]++
	for still := range 3 {
		for who := range 3 {
			for off := range 2 {
				if off == 1 && who != 1 {
					continue
				}
				w.endings[p]++
				if who == 0 {
					w.single[p]++
				}
				ending := judged.rest(still, who, off)
				key := shortEndingKey{p + 1, who, ending.result}
				w.classified[key]++
				if ending.result != "" {
					w.totals[ending.result]++
				}
				if ending.exception != "" {
					w.exceptions[ending.exception]++
				}
				if ending.rejected {
					w.rejected[key]++
				}
				if ending.result == "" || strings.HasPrefix(ending.result, "LIMIT ") {
					continue
				}
				if ending.exception == "expired_base" && (strings.HasPrefix(ending.result, "UNTOLD mail ") || strings.HasPrefix(ending.result, "LATER mail ") || strings.HasPrefix(ending.result, "NEWID mail ") || strings.HasPrefix(ending.result, "ELSE mail ")) {
					continue
				}
				w.fails(at, ending.result, fmt.Sprintf("settlement: judged program %d, fan-out mode %d, running mode %d, first program %d", p+1, still, who, off+1))
			}
		}
	}
}

func searchShortRule(t *testing.T, limit int, mirror string) {
	t.Helper()
	initial := firstState()
	frontier := []shortBranch{{initial, 0}}
	parents := []shortParent{{-1, 0}}
	run := &shortSearch{seed: maphash.MakeSeed(), mirror: mirror != "off" && !bound.forever, compare: mirror == "check" && !bound.forever, seen: newShortSeen(), done: newShortSeen()}
	run.seen.first(run.key(&initial))
	workers := make([]*shortTally, runtime.GOMAXPROCS(0))
	for i := range workers {
		workers[i] = newShortTally()
	}
	for len(frontier) != 0 {
		var next atomic.Int64
		var running sync.WaitGroup
		for _, w := range workers {
			running.Go(func() {
				for {
					i := next.Add(1) - 1
					if i >= int64(len(frontier)) {
						return
					}
					w.expands(&frontier[i], run)
				}
			})
		}
		running.Wait()
		var failed *shortTally
		size := 0
		for _, w := range workers {
			size += len(w.following)
			if w.reason != "" && (failed == nil || w.at < failed.at) {
				failed = w
			}
		}
		if failed != nil {
			tellShortFailure(t, initial, parents, failed)
		}
		frontier = slices.Grow(frontier[:0], size)
		for _, w := range workers {
			for i := range w.following {
				w.following[i].index = int32(len(parents))
				parents = append(parents, w.parents[i])
				frontier = append(frontier, w.following[i])
			}
			w.following, w.parents = w.following[:0], w.parents[:0]
		}
		if len(parents) > limit {
			t.Fatalf("search did not finish its bounds: %d states", len(parents))
		}
	}
	sum := newShortTally()
	for _, w := range workers {
		sum.clipped += w.clipped
		for p := range sum.distinct {
			sum.distinct[p] += w.distinct[p]
			sum.endings[p] += w.endings[p]
			sum.single[p] += w.single[p]
		}
		for key, n := range w.classified {
			sum.classified[key] += n
		}
		for key, n := range w.rejected {
			sum.rejected[key] += n
		}
		for key, n := range w.totals {
			sum.totals[key] += n
		}
		for key, n := range w.exceptions {
			sum.exceptions[key] += n
		}
	}
	tellShortSearch(t, sum, len(parents), run.done.count())
}

func (w *shortTally) expands(node *shortBranch, run *shortSearch) {
	state, at := &node.state, node.index
	for p := range state.P {
		if judged := state.judging(p); run.done.first(maphash.Comparable(run.seed, judged)) {
			w.settles(&judged, p, at)
		}
	}
	if run.compare && !mirrorsAlike(run.seed, state) {
		w.fails(at, "the two programs are not treated alike", "mirror")
	}
	step := int16(-1)
	if state.steps(func(action modelAction, next St, f fault) {
		step++
		if f == "" && next.Gap != 0 && next.Ll == 0 && next.Rs == 0 {
			f = "FALSE a gap, and the log has lost nothing"
		}
		if f != "" {
			w.fails(at, string(f), action.String())
		}
		if run.seen.first(run.key(&next)) {
			w.parents = append(w.parents, shortParent{at, step})
			w.following = append(w.following, shortBranch{next, 0})
		}
	}) {
		w.clipped++
	}
}

func tellShortFailure(t *testing.T, initial St, parents []shortParent, w *shortTally) {
	t.Helper()
	var path []int16
	for at := w.at; parents[at].from >= 0; at = parents[at].from {
		path = append(path, parents[at].step)
	}
	state := initial
	t.Logf("start: %+v", state)
	for _, step := range slices.Backward(path) {
		i := int16(0)
		from := state
		from.steps(func(label modelAction, next St, _ fault) {
			if i == step {
				state = next
				t.Logf("%s: %+v", label.String(), state)
			}
			i++
		})
	}
	t.Fatalf("%s: %s", w.lastAction, w.reason)
}

func tellShortSearch(t *testing.T, w *shortTally, states, done int) {
	t.Helper()
	t.Logf("states=%d; distinct endings=%d; log-capacity cuts=%d", states, done, w.clipped)
	for p := range w.distinct {
		t.Logf("program=%d distinct endings=%d settlement endings=%d one-program endings=%d", p+1, w.distinct[p], w.endings[p], w.single[p])
	}
	keys := make([]shortEndingKey, 0, len(w.classified))
	for key := range w.classified {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b shortEndingKey) int {
		if a.program != b.program {
			return a.program - b.program
		}
		if a.running != b.running {
			return a.running - b.running
		}
		return strings.Compare(a.result, b.result)
	})
	for _, key := range keys {
		t.Logf("program=%d running=%d classification=%q: %d", key.program, key.running, key.result, w.classified[key])
		if count := w.rejected[key]; count != 0 {
			t.Errorf("rs-v-told rejects program=%d running=%d classification=%q: %d", key.program, key.running, key.result, count)
		}
	}
	for _, name := range []string{"same_list_at_old_number", "expired_base"} {
		t.Logf("accepted missed-mail exception=%s: %d", name, w.exceptions[name])
	}
	labels := make([]string, 0, len(w.totals))
	for label := range w.totals {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		t.Logf("total classification=%q: %d", label, w.totals[label])
	}
}

// mirrorsAlike compares the steps of a state with those of its mirror image.
func mirrorsAlike(seed maphash.Seed, s *St) bool {
	type found struct {
		next uint64
		f    fault
	}
	here, there := map[found]int{}, map[found]int{}
	s.steps(func(_ modelAction, next St, f fault) { here[found{maphash.Comparable(seed, next.mirrored()), f}]++ })
	other := s.mirrored()
	other.steps(func(_ modelAction, next St, f fault) { there[found{maphash.Comparable(seed, next), f}]++ })
	return maps.Equal(here, there)
}
