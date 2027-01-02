package legionkit

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func ProbeForgotten(ctx context.Context, q store.Queryer, issue string, merged []workflowstore.LegacyMergedPull, answer any, texts ...string) error {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
	if err != nil {
		return nil
	}
	observations, err := workflow.ReadAnswerPullObservations(ctx, q)
	if err != nil {
		return nil
	}
	asked := map[string]bool{}
	for _, o := range observations {
		asked[strings.ToLower(fmt.Sprintf("%s#%d", o.Repository, o.Number))] = true
	}
	for _, m := range merged {
		asked[strings.ToLower(fmt.Sprintf("%s#%d", m.Repository, m.Number))] = true
	}
	found := map[string]bool{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			repo, _ := v["repository"].(string)
			if r, is := v["repo"].(string); is {
				repo = r
			}
			for _, k := range []string{"number", "pull_request"} {
				if n, is := v[k].(float64); is && n > 0 {
					if at := strings.ToLower(fmt.Sprintf("%s#%d", repo, int(n))); !asked[at] && (repo != "" || k == "pull_request") {
						found[path+"."+k+"="+at] = true
					}
				}
			}
			for k, x := range v {
				walk(path+"."+k, x)
			}
		case []any:
			for _, x := range v {
				walk(path+"[]", x)
			}
		}
	}
	if answer != nil {
		raw, _ := json.Marshal(answer)
		var v any
		_ = json.Unmarshal(raw, &v)
		walk("answer", v)
	}
	for _, text := range texts {
		for _, p := range pullsNamedIn(text) {
			if at := strings.ToLower(fmt.Sprintf("%s#%d", p.Repository, p.Number)); !asked[at] {
				found["notice "+at+" in "+text] = true
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	var all []string
	for k := range found {
		all = append(all, k)
	}
	sort.Strings(all)
	return fmt.Errorf("FORGOTTEN-PULL %s", strings.Join(all, " ;; "))
}
