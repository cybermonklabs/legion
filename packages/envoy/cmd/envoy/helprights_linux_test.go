package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
)

// TestContractReadsHelpRights runs c-help-rights parts (5) and (7) under the trace of
// TestContractReads, from testdata/script/help_rights_trace.txtar: envoy help reads no held rights
// and opens or tries no path beyond the baseline after the marker, and the help of rightsprog opens
// its file of held rights and no other path.
func TestContractReadsHelpRights(t *testing.T) {
	file := filepath.Join("testdata", "script", "help_rights_trace.txtar")
	if !slices.Contains(straceScripts, filepath.Base(file)) {
		t.Fatalf("%s is not in straceScripts, so TestContractOutputScripts runs it too", file)
	}
	p := testscript.Params{
		Files: []string{file},
		Setup: func(env *testscript.Env) error {
			env.Values[readsKey{}] = &readsState{t: env.T().(scriptT).T, baselines: map[string]map[string]bool{}}
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"tracer":   readsTracer,
			"call":     readsCall,
			"helpcall": readsHelpCall,
		},
	}
	if deadline, ok := t.Deadline(); ok {
		p.Deadline = deadline
	}
	testscript.RunT(scriptT{t}, p)
}

func readsHelpCall(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) < 4 || !slices.Contains([]string{"rig", "none"}, args[2]) {
		ts.Fatalf("usage: helpcall MODE PROGRAM rig|none HELD|- ARGS...")
	}
	modeFlags(ts, args[0])
	c := callCase{mode: args[0], kind: "help", program: args[1], noRig: args[2] == "none", args: args[4:]}
	if args[3] != "-" {
		c.held = []byte(ts.ReadFile(args[3]))
	}
	summary, stdout, problems := state(ts).judgeCase(c)
	fmt.Fprintln(ts.Stdout(), summary)
	fmt.Fprint(ts.Stdout(), stdout)
	report(ts, neg, problems)
}
