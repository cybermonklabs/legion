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
		shortRow{"f_changes", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 2, mail: 1}},
		shortRow{"f_closes", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, closes: 1, mail: 1}},
		shortRow{"f_ends", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_handover", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, handovers: 1, live: true, mail: 1}},
		shortRow{"g_handover_resume", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, handovers: 1, ends: 1, resumes: 1, live: true, mail: 1}},
		shortRow{"f_resume", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, ends: 1, resumes: 1, mail: 1}},
		shortRow{"f_backup", bounds{restores: 1, changes: 2, mail: 1}},
		shortRow{"f_backup_closes", bounds{restores: 1, closes: 1}},
		shortRow{"f_low_backup", bounds{restores: 1, changes: 2, mail: 1, lower: true}},
		shortRow{"f_backupends", bounds{restores: 1, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_newlog", bounds{restorelog: 1, changes: 2, mail: 1}},
		shortRow{"f_newlogends", bounds{restorelog: 1, changes: 1, ends: 1, mail: 1}},
		shortRow{"f_newlogrights", bounds{restorelog: 1, rights: 1, unseen: 1, mail: 1}},
		shortRow{"f_rights", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, rights: 1, unseen: 1, mail: 1}},
		shortRow{"f_late_one", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, latesend: 1, mail: 1}},
		shortRow{"f_late_two", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 2, latesend: 1}},
		shortRow{"f_late", bounds{log: 1, rec: 1, deep: 2, recdeep: 4, changes: 1, late: 1, unanswered: 1, mail: 1}},
		shortRow{"f_late_whole_end", bounds{ends: 2, resumes: 1, late: 1}},
		shortRow{"f_late_whole_end_handover", bounds{ends: 2, resumes: 1, late: 1, handovers: 1, live: true}},
		shortRow{"f_late_whole_renewed_end", bounds{ends: 2, resumes: 1, late: 1, renewals: 1}},
		shortRow{"f_late_whole_end_stopped_peer", bounds{ends: 2, resumes: 1, late: 1, stops: true}},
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

func (s St) judging(program int) St {
	if program == 1 {
		s.P[0], s.P[1] = s.P[1], s.P[0]
		s.Ot[0], s.Ot[1], s.Ow[0], s.Ow[1], s.Om[0], s.Om[1] = s.Ot[1], s.Ot[0], s.Ow[1], s.Ow[0], s.Om[1], s.Om[0]
		s.Og[0], s.Og[1], s.Oq[0], s.Oq[1], s.On[0], s.On[1], s.Ox[0], s.Ox[1], s.Oy[0], s.Oy[1] = s.Og[1], s.Og[0], s.Oq[1], s.Oq[0], s.On[1], s.On[0], s.Ox[1], s.Ox[0], s.Oy[1], s.Oy[0]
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
	s.Rp, s.Fl, s.Q, s.H, s.NH = Ent{}, Send{}, [2]Req{}, [8]Copy{}, 0
	s.Ml, s.Ch, s.Re, s.Ho, s.Cs, s.Rn, s.Du, s.Lo, s.Lf, s.Fu, s.Ri, s.Ta, s.Un = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
	return s
}

func TestListShortRuleModelV2(t *testing.T) {
	for _, row := range shortRows(os.Getenv("ENVOY_LIST_RULE_MODEL") == "full") {
		t.Run(row.name, func(t *testing.T) {
			bound = row.bounds
			if bound.over == 0 {
				bound.over = 30
			}
			t.Log("v3 switches: -four -cameback -nolist -outside -oneread -readend -listid -entryid -landgap -addtold -through -translate -byid -againlost -answergap -notnolist; current contract excludes ended answer gaps; rs-v-told rejects untold running endings except the two named cases")
			t.Logf("bounds: two programs; %+v; %d retained log entries; sixteen list identities; six million states; 76 settlement rounds; each program judged with fan-out current, one round behind or stopped and with it alone, both or neither program running", bound, len(St{}.Log))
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
	type endingKey struct {
		program int
		running int
		result  string
	}
	classified := make(map[endingKey]int)
	v3Totals := make(map[string]int)
	rejected := make(map[endingKey]int)
	exceptions := make(map[string]int)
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
							ending := judged.rest(still, who, off)
							key := endingKey{p + 1, who, ending.result}
							classified[key]++
							if ending.result != "" {
								v3Totals[ending.result]++
							}
							if ending.exception != "" {
								exceptions[ending.exception]++
							}
							if ending.rejected {
								rejected[key]++
							}
							if ending.result == "" || strings.HasPrefix(ending.result, "LIMIT ") {
								continue
							}
							if ending.exception == "expired_base" && (strings.HasPrefix(ending.result, "UNTOLD mail ") || strings.HasPrefix(ending.result, "LATER mail ") || strings.HasPrefix(ending.result, "NEWID mail ") || strings.HasPrefix(ending.result, "ELSE mail ")) {
								continue
							}
							fail(at, ending.result, fmt.Sprintf("settlement: judged program %d, fan-out mode %d, running mode %d, first program %d", p+1, still, who, off+1))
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
	t.Logf("states=%d; distinct endings=%d; log-capacity cuts=%d", len(parents), len(done), clipped)
	for p := range distinct {
		t.Logf("program=%d distinct endings=%d settlement endings=%d one-program endings=%d", p+1, distinct[p], endings[p], single[p])
	}
	keys := make([]endingKey, 0, len(classified))
	for key := range classified {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b endingKey) int {
		if a.program != b.program {
			return a.program - b.program
		}
		if a.running != b.running {
			return a.running - b.running
		}
		return strings.Compare(a.result, b.result)
	})
	for _, key := range keys {
		t.Logf("v3 program=%d running=%d classification=%q: %d", key.program, key.running, key.result, classified[key])
		if count := rejected[key]; count != 0 {
			t.Errorf("rs-v-told rejects v3 program=%d running=%d classification=%q: %d", key.program, key.running, key.result, count)
		}
	}
	for _, name := range []string{"same_list_at_old_number", "expired_base"} {
		t.Logf("accepted missed-mail exception=%s: %d", name, exceptions[name])
	}
	labels := make([]string, 0, len(v3Totals))
	for label := range v3Totals {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		t.Logf("v3 total classification=%q: %d", label, v3Totals[label])
	}
}
