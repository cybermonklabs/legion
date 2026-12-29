package mailrules_test

import (
	"fmt"
	"hash/maphash"
	"os"
	"slices"
	"strings"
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
	}
	if !full {
		return rows
	}
	return append(rows,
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

func (s St) judging(program int) St {
	if program == 1 {
		s.P[0], s.P[1] = s.P[1], s.P[0]
		s.Ot[0], s.Ot[1], s.Ow[0], s.Ow[1], s.Om[0], s.Om[1] = s.Ot[1], s.Ot[0], s.Ow[1], s.Ow[0], s.Om[1], s.Om[0]
		swap := func(value *int8) {
			if *value == 1 || *value == 2 {
				*value = 3 - *value
			}
		}
		for list := range s.UT {
			swap(&s.UT[list])
			swap(&s.By[list])
		}
		swap(&s.C.W.Pr)
	}
	s.Rp, s.Q, s.H, s.NH = Ent{}, [2]Req{}, [5]Copy{}, 0
	s.Ml, s.Ch, s.Re, s.Ho, s.Cs, s.Rn, s.Du, s.Lo, s.Fu, s.Ri, s.Ta, s.Un = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
	return s
}

func TestListShortRuleModelV2(t *testing.T) {
	for _, row := range shortRows(os.Getenv("ENVOY_LIST_RULE_MODEL") == "full") {
		t.Run(row.name, func(t *testing.T) {
			bound = row.bounds
			if bound.over == 0 {
				bound.over = 30
			}
			t.Logf("bounds: two programs; %+v; nine retained log entries; sixteen list identities; six million states; 76 settlement rounds; each program judged with fan-out current, one round behind or stopped and with it alone, both or neither program running", bound)
			searchShortRule(t)
		})
	}
}

func searchShortRule(t *testing.T) {
	t.Helper()
	seed := maphash.MakeSeed()
	initial := firstState()
	type branch struct {
		state St
		index int32
	}
	type parent struct {
		from int32
		step int16
	}
	frontier, following := []branch{{initial, 0}}, []branch(nil)
	parents := []parent{{-1, 0}}
	seen := map[uint64]struct{}{maphash.Comparable(seed, initial): {}}
	done := make(map[uint64]struct{})
	var distinct [2]int
	var endings, single [2]int
	type limitKey struct {
		program int
		running int
		result  string
	}
	limits := make(map[limitKey]int)
	clipped := 0
	fail := func(at int32, reason, action string) {
		var path []int16
		for parents[at].from >= 0 {
			path = append(path, parents[at].step)
			at = parents[at].from
		}
		state := initial
		t.Logf("start: %+v", state)
		for _, step := range slices.Backward(path) {
			i := int16(0)
			from := state
			from.steps(func(label modelAction, next St, _ fault) {
				if i == step {
					state = next
					t.Logf("%s: %+v", label, next)
				}
				i++
			})
		}
		t.Fatalf("%s: %s", action, reason)
	}
	for len(frontier) != 0 {
		following = following[:0]
		for i := range frontier {
			node := &frontier[i]
			state, at := &node.state, node.index
			for p := range state.P {
				judged := state.judging(p)
				hash := maphash.Comparable(seed, judged)
				if _, found := done[hash]; found {
					continue
				}
				done[hash] = struct{}{}
				distinct[p]++
				for still := range 3 {
					for who := range 3 {
						for off := range 2 {
							if off == 1 && who != 1 {
								continue
							}
							endings[p]++
							if who == 0 {
								single[p]++
							}
							result := judged.rest(still, who, off)
							if result == "" {
								continue
							}
							if strings.HasPrefix(result, "LIMIT ") {
								limits[limitKey{p + 1, who, result}]++
								continue
							}
							fail(at, result, fmt.Sprintf("settlement: judged program %d, fan-out mode %d, running mode %d, first program %d", p+1, still, who, off+1))
						}
					}
				}
			}
			step := int16(-1)
			if state.steps(func(action modelAction, next St, f fault) {
				step++
				if f == "" && next.Gap != 0 && next.Ll == 0 && next.Rs == 0 {
					f = "FALSE a gap, and the log has lost nothing"
				}
				if f != "" {
					fail(at, string(f), action.String())
				}
				hash := maphash.Comparable(seed, next)
				if _, found := seen[hash]; !found {
					seen[hash] = struct{}{}
					index := int32(len(parents))
					parents = append(parents, parent{at, step})
					following = append(following, branch{next, index})
				}
			}) {
				clipped++
			}
			if len(parents) > 6000000 {
				t.Fatalf("search did not finish its bounds: %d states", len(parents))
			}
		}
		frontier, following = following, frontier
	}
	t.Logf("states=%d; log-capacity cuts=%d", len(parents), clipped)
	for p := range distinct {
		t.Logf("program=%d distinct endings=%d settlement endings=%d one-program endings=%d", p+1, distinct[p], endings[p], single[p])
	}
	keys := make([]limitKey, 0, len(limits))
	for key := range limits {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b limitKey) int {
		if a.program != b.program {
			return a.program - b.program
		}
		if a.running != b.running {
			return a.running - b.running
		}
		return strings.Compare(a.result, b.result)
	})
	for _, key := range keys {
		t.Logf("program=%d running=%d %s: %d", key.program, key.running, key.result, limits[key])
	}
}
