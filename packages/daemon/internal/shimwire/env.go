package shimwire

import "strings"

const ReviewRoundVariable = "LEGION_REVIEW_ROUND_ID"

const WarmCodegraphEnv = "LEGION_WARM_CODEGRAPH"

const OpWarmCodegraphPodRun = "warm-codegraph-pod-run"

func EnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

func WithoutEnv(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
entries:
	for _, entry := range env {
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				continue entries
			}
		}
		out = append(out, entry)
	}
	return out
}
