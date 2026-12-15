package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
	"gopkg.in/yaml.v3"
)

// Each workflow_dispatch of ci.yaml that the merge bot sends must pass the step of ci.yaml that
// refuses a dispatch no route admits: main's scope step, or the graph CI's route step. GitHub
// accepts a dispatch that step refuses, and the run then fails before any test, so the merge-bot
// check follows a failure no test caused. Each case sends its dispatch through the method the bot
// calls (LandWrites.StartCI in staging CI mode, StagingDispatch.Start in dispatch CI mode), then
// runs that step, as ci.yaml at this checkout holds it, with the inputs the dispatch carried.
func TestMergeBotDispatchesPassTheWorkflowsGuard(t *testing.T) {
	guard := readDispatchGuard(t, runtimeSource(t))
	const (
		base   = "1111111111111111111111111111111111111111"
		intent = "019404f0-0000-7000-8000-000000000001"
		group  = "refs/heads/gh-readonly-queue/main/pr-7-2222222222222222222222222222222222222222"
	)
	writes, sent := botDispatchWrites(t)
	for _, tc := range []struct {
		name string
		send func() error
	}{
		{"staging CI mode's final merge group", func() error {
			return writes.StartCI(t.Context(), "acme/widgets", group, base, intent)
		}},
		{"dispatch CI mode's final merge group", func() error {
			_, err := writes.Start(t.Context(), "acme/widgets", group, base, intent)
			return err
		}},
		{"dispatch CI mode's staging", func() error {
			_, err := writes.Start(t.Context(), "acme/widgets", "automation/merge-bot/"+intent+"/1", base, intent)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.send(); err != nil {
				t.Fatal(err)
			}
			d := sent(t)
			if out, err := guard.run(t, d.Ref, d.Inputs); err != nil {
				t.Fatalf("%s refuses the bot's dispatch of %s with %v: %v\n%s", guard.where, d.Ref, d.Inputs, err, out)
			}
		})
	}
	// The control: the inputs staging CI mode sent for a final merge group before it carried
	// merge-bot-staging. The step must refuse them, or a step that refuses nothing, or inputs that
	// never reach it, would pass every case above.
	out, err := guard.run(t, group, map[string]string{"migration-base": base, "merge-bot-intent": intent})
	if err == nil || !strings.Contains(out, "merge-bot-staging") {
		t.Fatalf("%s admits merge-bot-intent without merge-bot-staging (err=%v):\n%s", guard.where, err, out)
	}
}

// dispatchGuard is the one step of ci.yaml whose env reads the merge-bot-intent input, with the
// env it runs with and the default of each workflow_dispatch input, which GitHub gives an input a
// dispatch leaves out.
type dispatchGuard struct {
	root, where, script string
	env                 []map[string]string // the workflow's, the job's, then the step's
	defaults            map[string]string
}

func readDispatchGuard(t *testing.T, root string) dispatchGuard {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type step struct {
		ID   string            `yaml:"id"`
		Name string            `yaml:"name"`
		Env  map[string]string `yaml:"env"`
		Run  string            `yaml:"run"`
	}
	var workflow struct {
		On struct {
			WorkflowDispatch struct {
				Inputs map[string]struct {
					Default any `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_dispatch"`
		} `yaml:"on"`
		Env  map[string]string `yaml:"env"`
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []step            `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(b, &workflow); err != nil {
		t.Fatalf("read ci.yaml: %v", err)
	}
	var found []dispatchGuard
	for job, j := range workflow.Jobs {
		for _, s := range j.Steps {
			for _, value := range s.Env {
				if name, ok := inputExpression(value); ok && name == "merge-bot-intent" && s.Run != "" {
					found = append(found, dispatchGuard{root: root, where: fmt.Sprintf("ci.yaml's job %s, step %q (%s)", job, s.Name, s.ID),
						script: s.Run, env: []map[string]string{workflow.Env, j.Env, s.Env}})
					break
				}
			}
		}
	}
	if len(found) != 1 {
		var where []string
		for _, g := range found {
			where = append(where, g.where)
		}
		t.Fatalf("ci.yaml holds %d steps that read inputs.merge-bot-intent and run a script, want the one that refuses a dispatch no route admits: %v", len(found), where)
	}
	g := found[0]
	g.defaults = map[string]string{}
	for name, input := range workflow.On.WorkflowDispatch.Inputs {
		switch v := input.Default.(type) {
		case nil:
			g.defaults[name] = ""
		case bool:
			g.defaults[name] = strconv.FormatBool(v)
		default:
			g.defaults[name] = fmt.Sprint(v)
		}
	}
	if _, ok := g.defaults["merge-bot-intent"]; !ok {
		t.Fatal("ci.yaml declares no merge-bot-intent workflow_dispatch input")
	}
	return g
}

var (
	inputExpressionPattern = regexp.MustCompile(`^\$\{\{\s*inputs\.([A-Za-z0-9_-]+)\s*\}\}$`)
	stepsExpressionPattern = regexp.MustCompile(`^\$\{\{\s*steps\.[A-Za-z0-9_-]+\.outputs\.[A-Za-z0-9_-]+\s*\}\}$`)
)

func inputExpression(value string) (string, bool) {
	m := inputExpressionPattern.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// run runs the step's script as GitHub runs a `run:` with no shell named (`bash -e {0}`), from the
// checkout's root, for a workflow_dispatch of ref with inputs. An `inputs.<name>` expression reads
// the dispatched input, or the input's default when the dispatch left it out; a step output reads
// empty, since no earlier step ran and every case's ref is off main. Any other expression fails the
// test, so the step never runs with a value this test made up.
func (g dispatchGuard) run(t *testing.T, ref string, inputs map[string]string) (string, error) {
	t.Helper()
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "step.sh")
	if err := os.WriteFile(script, []byte(g.script), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": dir, "RUNNER_TEMP": dir,
		"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": ref, "GITHUB_REF_NAME": strings.TrimPrefix(ref, "refs/heads/"),
		"GITHUB_OUTPUT": filepath.Join(dir, "output"), "GITHUB_ENV": filepath.Join(dir, "env"),
		"GITHUB_ACTOR": "legion-implementer[bot]", "GITHUB_TRIGGERING_ACTOR": "legion-implementer[bot]",
	}
	for _, layer := range g.env {
		for name, value := range layer {
			switch input, ok := inputExpression(value); {
			case ok:
				v, sent := inputs[input]
				if !sent {
					v = g.defaults[input]
				}
				env[name] = v
			case stepsExpressionPattern.MatchString(strings.TrimSpace(value)):
				env[name] = ""
			case strings.Contains(value, "${{"):
				t.Fatalf("%s sets %s to %q, an expression this test does not evaluate", g.where, name, value)
			default:
				env[name] = value
			}
		}
	}
	cmd := exec.Command("bash", "-e", script)
	cmd.Dir = g.root
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	slices.Sort(cmd.Env)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

type botDispatch struct {
	Ref              string            `json:"ref"`
	Inputs           map[string]string `json:"inputs"`
	ReturnRunDetails bool              `json:"return_run_details"`
}

// botDispatchWrites is the bot's GitHub writes against a stand-in that mints the Actions: write
// token and answers a dispatch as GitHub does: the run's id when the dispatch asks for it, and 204
// otherwise. sent returns the last dispatch.
func botDispatchWrites(t *testing.T) (mergebotgithub.LandWrites, func(*testing.T) botDispatch) {
	t.Helper()
	var (
		mu         sync.Mutex
		dispatches []botDispatch
	)
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app":
			_, _ = fmt.Fprint(w, `{"id":42,"slug":"merge-bot-guard"}`)
		case r.URL.Path == "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"write","metadata":"read"}}`)
		case r.URL.Path == "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case r.URL.Path == "/app/installations/7/access_tokens":
			var grant struct {
				Permissions map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "actions-write-token", "expires_at": time.Now().Add(time.Hour),
				"permissions": grant.Permissions, "repositories": []map[string]any{{"id": 11, "full_name": "acme/widgets"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/actions/workflows/ci.yaml/dispatches":
			var d botDispatch
			if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
				t.Error(err)
			}
			mu.Lock()
			dispatches = append(dispatches, d)
			mu.Unlock()
			if !d.ReturnRunDetails {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = fmt.Fprint(w, `{"workflow_run_id":801}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-bot-guard", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return mergebotgithub.NewLandWrites(client, nil), func(t *testing.T) botDispatch {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(dispatches) == 0 {
			t.Fatal("the bot sent no dispatch")
		}
		d := dispatches[len(dispatches)-1]
		dispatches = nil
		return d
	}
}
