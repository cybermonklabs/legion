import sys,os; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put,res,W
L='packages/envoy/internal/dispatch/legion/'
f=L+'daemon_state_contract_test.go'
res(f,['@@1\n','@@2\n','@@3\n'])
put(f,'''@@1
	}
	var detail WaitDetail
''','''	var detail WaitDetail
''')
put(f,'''	var differences []string
	for _, reader := range []struct {
		name   string
		read   any
		leaves []string
	}{
@@2
		{"the issue read", detail, nil},
	} {
		selected := daemonContractObject(t, raw)
		for _, field := range reader.leaves {
			delete(selected, field)
		}
		for _, difference := range daemonContractDifferences(path, daemonContractJSON(t, daemonContractEncode(t, selected)), daemonContractJSON(t, daemonContractEncode(t, reader.read))) {
			differences = append(differences, reader.name+": "+fixture+difference)
		}
	}
	return differences
''','''	var differences []string
	for _, difference := range daemonContractDifferences(path, daemonContractJSON(t, raw), daemonContractJSON(t, daemonContractEncode(t, detail))) {
		differences = append(differences, "the issue read: "+fixture+difference)
	}
	return differences
''')
put(f,'''@@3
			if !slices.ContainsFunc(differences, func(difference string) bool {
				return strings.HasPrefix(difference, reader+": state.json/waitingOn/answeredAt_renamed")
			}) {
				t.Errorf("got %v, want %s to lose the renamed field", differences, reader)
			}
		}
''','''		if !slices.ContainsFunc(differences, func(difference string) bool {
			return strings.HasPrefix(difference, "the issue read: state.json/waitingOn/answeredAt_renamed")
		}) {
			t.Errorf("got %v, want the issue read to lose the renamed field", differences)
		}
''')
put(f,'t.Run("the readers of a renamed answer"','t.Run("a renamed answer"')
f=L+'golden_state_test.go'
res(f,['''// state.json. Of each golden, every field one issue's read takes from a read of the daemon survives
// the decode — the settings, the admission block with its number of P0 holders, and each issue's
// phase and claims — and so does every field a whole read needs to be a good read: daemon.project,
// which must name the setting's project, daemon.stateSeq, the cursor's starting point, and the
// dispatch_url of the settings (fetchWhole); so does daemon.stateRun, which a good read takes as the
// cursor's run (recordWhole). Of the pull request the decode keeps nothing, though state.json
// carries one: no reader takes it.
''','O'])
f=L+'issue.go'
s=rd(f); i=s.index('// AdmissionOf is the admission block')
wr(f,s[:i]+'''// ParseSlot is the slot that one `slot` observation records (FieldSlot), nil where the issue holds none. It
// answers false for a value of another shape.
func ParseSlot(value []byte) (*int, bool) {
	var slot *int
	if err := json.Unmarshal(value, &slot); err != nil {
		return nil, false
	}
	return slot, true
}

'''+s[i:])
for n in ('board_rules.go','board_rules_test.go'): os.remove(W+L+n)
S='packages/envoy/cmd/dispatch-seed/write_legion.go'
put(S,'[]string{"", legion.WaitingReady, legion.WaitingSlot, legion.WaitingBlocked, legion.WaitingPerson}','[]string{"", "ready", "slot", "blocked", "person"}')
