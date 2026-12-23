package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

var _ = declareSettingGroup(settingGroup{
	Order: 99,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_PREWARM_SCOPE", Default: "`graphs`", Required: "no",
			Description: "What the meaning vector prewarm reads into shared buffers before it records a graph warm, which each process with an embedder starts once the `meaning_vectors` fill is done, whatever `DISPATCH_MEANING_VECTOR_ARMS` says. `graphs` reads each project's meaning graphs, its partition's heap and btrees, the partition's primary key among them, and the keys of the owner tables a walk probes; the owner rows and the vectors' TOAST are read on demand. `rerank` also reads the partitions' TOAST relations and their indexes, which the rerank and the exact reads read, and for each document or comment graph the owner rows a walk of its kind probes, for a database whose cache holds them. It reads the graphs last, keeps its place across passes, and logs `dispatch: meaning vector prewarm session read` once per session at the end of each pass. Read at boot; any other value refuses the boot."},
		{Name: "DISPATCH_MEANING_PREWARM_SESSIONS", Default: "`1`", Required: "no",
			Description: "How many sessions the meaning vector prewarm reads with at once, each on a database connection of its own, as a positive whole number. Set the largest count whose reads stay within a quarter of the database disk's read IOPS and a quarter of its read throughput; one session reads about 92 MB/s. Read at boot."},
	},
})

// meaningVectorPrewarm reads DISPATCH_MEANING_PREWARM_SCOPE and DISPATCH_MEANING_PREWARM_SESSIONS,
// each api.DefaultMeaningVectorPrewarm's value when unset or blank. A value it cannot read is a
// problem under its own setting, so config check names each setting that is wrong.
func meaningVectorPrewarm(env settingValues, problems *settingProblems) api.MeaningVectorPrewarm {
	prewarm := api.DefaultMeaningVectorPrewarm
	switch value := strings.TrimSpace(env.get("DISPATCH_MEANING_PREWARM_SCOPE")); value {
	case "", "graphs":
	case "rerank":
		prewarm.Scope = api.MeaningPrewarmRerank
	default:
		problems.invalid("DISPATCH_MEANING_PREWARM_SCOPE", fmt.Errorf("DISPATCH_MEANING_PREWARM_SCOPE=%q (expected graphs or rerank)", value))
	}
	sessions, err := positiveSetting(env, "DISPATCH_MEANING_PREWARM_SESSIONS")
	problems.invalid("DISPATCH_MEANING_PREWARM_SESSIONS", err)
	if sessions > 0 {
		prewarm.Sessions = sessions
	}
	return prewarm
}
