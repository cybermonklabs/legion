package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MEANING_PREWARM_SCOPE": func(t *testing.T) {
		for value, want := range map[string]core.MeaningPrewarmScope{"": core.MeaningPrewarmGraphs, " ": core.MeaningPrewarmGraphs,
			"graphs": core.MeaningPrewarmGraphs, " rerank ": core.MeaningPrewarmRerank} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_PREWARM_SCOPE": value}); boot.MeaningVectorPrewarm.Scope != want {
				t.Errorf("DISPATCH_MEANING_PREWARM_SCOPE=%q: got %v, want %v", value, boot.MeaningVectorPrewarm.Scope, want)
			}
		}
		for _, value := range []string{"off", "Graphs", "rows", "graphs,rerank"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_PREWARM_SCOPE": value},
				`DISPATCH_MEANING_PREWARM_SCOPE="`+value+`" (expected graphs or rerank)`)
		}
	},
	"DISPATCH_MEANING_PREWARM_SESSIONS": func(t *testing.T) {
		for value, want := range map[string]int{"": core.DefaultMeaningVectorPrewarm.Sessions, " ": core.DefaultMeaningVectorPrewarm.Sessions,
			"1": 1, " 8 ": 8} {
			if boot := resolveWith(t, map[string]string{"DISPATCH_MEANING_PREWARM_SESSIONS": value}); boot.MeaningVectorPrewarm.Sessions != want {
				t.Errorf("DISPATCH_MEANING_PREWARM_SESSIONS=%q: got %d, want %d", value, boot.MeaningVectorPrewarm.Sessions, want)
			}
		}
		for _, value := range []string{"0", "-1", "1.5", "two"} {
			refusedWith(t, map[string]string{"DISPATCH_MEANING_PREWARM_SESSIONS": value},
				`DISPATCH_MEANING_PREWARM_SESSIONS="`+value+`" (expected a positive integer)`)
		}
	},
})
