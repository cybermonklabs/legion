package main

import (
	"path/filepath"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
)

// TestContractReadsHelpRights is c-help-rights part (c): under the strace harness of
// TestContractReads, envoy help, -h, help --json, the three help topics and help PATH for one leaf
// each read nothing beyond the baseline (c-contract-reads part (3)), from
// testdata/strace/help_rights.txtar.
func TestContractReadsHelpRights(t *testing.T) {
	p := testscript.Params{
		Files: []string{filepath.Join("testdata", "strace", "help_rights.txtar")},
		Setup: func(env *testscript.Env) error {
			env.Values[readsKey{}] = &readsState{t: env.T().(scriptT).T, baselines: map[string]map[string]bool{}}
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){
			"tracer": readsTracer,
			"call":   readsCall,
		},
	}
	if deadline, ok := t.Deadline(); ok {
		p.Deadline = deadline
	}
	testscript.RunT(scriptT{t}, p)
}
