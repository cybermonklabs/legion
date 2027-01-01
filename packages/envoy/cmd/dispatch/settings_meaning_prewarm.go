package main

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
)

var _ = declareSettingGroup(settingGroup{
	Order: 109,
	Settings: []setting{
		{Name: "DISPATCH_MEANING_PREWARM_SCOPE", Default: "`graphs`", Required: "no",
			Description: "What the meaning vector prewarm reads into shared buffers before it records a graph warm, which each process that has an embedder and whose roles include `worker` starts once the `meaning_vectors` fill is done, whatever `DISPATCH_MEANING_VECTOR_ARMS` says. `graphs` reads each project's meaning graphs, its partition's heap and btrees, the partition's primary key among them, and the keys of the owner tables a walk probes; the owner rows and the vectors' TOAST are read on demand. `rerank` also reads the partitions' TOAST relations and their indexes, which the rerank and the exact reads read, and for each document or comment graph the owner rows a walk of its kind probes, for a database whose cache holds them. It reads the graphs last, keeps its place across passes, and logs `dispatch: meaning vector prewarm session read` once per session at the end of each pass. Changing the scope reads nothing more for a graph already recorded warm until the database restarts or the graph's index file changes. Read at boot; any other value refuses the boot."},
		{Name: "DISPATCH_MEANING_PREWARM_SESSIONS", Default: "`1`", Required: "no", Integer: positiveInteger,
			Description: "How many sessions each worker process runs for the meaning vector prewarm at once, each on a database connection of its own, as a positive whole number. Two worker processes run twice as many sessions. Set the largest count whose combined reads across all worker processes stay within a quarter of the database disk's read IOPS and a quarter of its read throughput; one session reads about 92 MB/s. Read at boot."},
	},
})

func meaningVectorPrewarm(env settingValues, problems *settingProblems) searchkit.MeaningVectorPrewarm {
	prewarm := searchkit.DefaultMeaningVectorPrewarm
	switch value := strings.TrimSpace(env.get("DISPATCH_MEANING_PREWARM_SCOPE")); value {
	case "", "graphs":
	case "rerank":
		prewarm.Scope = searchkit.MeaningPrewarmRerank
	default:
		problems.invalid("DISPATCH_MEANING_PREWARM_SCOPE", fmt.Errorf("DISPATCH_MEANING_PREWARM_SCOPE=%q (expected graphs or rerank)", value))
	}
	sessions, set, err := integerSetting(env, "DISPATCH_MEANING_PREWARM_SESSIONS")
	problems.invalid("DISPATCH_MEANING_PREWARM_SESSIONS", err)
	if set {
		prewarm.Sessions = int(sessions)
	}
	return prewarm
}
