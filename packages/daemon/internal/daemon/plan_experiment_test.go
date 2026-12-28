package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheExperimentSetsHowEachIssueIsDone(t *testing.T) {
	t.Parallel()
	t.Run("children", func(t *testing.T) {
		t.Parallel()
		declared := planningExperiment(config.ExperimentRandom, "")
		issues := childrenUnder(t, declared)
		if err := drawnAsTheSeed(issues, declared, 11); err != nil {
			t.Fatal(err)
		}
		t.Logf("the root %s and its ten children were drawn %+v, the seed's own draws in the order of creation", issues[0].key, issues)
	})
}

func seeded(seed uint64) func(uint64) (uint64, error) {
	var mu sync.Mutex
	values := rand.New(rand.NewPCG(seed, seed))
	return func(bound uint64) (uint64, error) {
		mu.Lock()
		defer mu.Unlock()
		return values.Uint64N(bound), nil
	}
}

func planningExperiment(mode config.ExperimentMode, onVariant string) config.Experiment {
	return config.Experiment{Name: "planning", Mode: mode, Unit: config.ExperimentIssue, OnVariant: onVariant,
		Variants: []config.Variant{
			{Name: "a", Weight: 1, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault},
		}}
}

var experimentTitles = [...]string{
	"Ledger reconciles nightly",
	"Billing exports quarterly totals",
	"Search ranks fresher pages",
	"Onboarding emails welcome newcomers",
	"Cache evicts stale entries",
	"Uploads resume after drops",
	"Audit trail captures logins",
	"Dashboard charts weekly revenue",
	"Webhooks retry failed deliveries",
	"Profiles show avatar thumbnails",
}

type drawnIssue struct {
	key           string
	drawn         bool
	variant, plan string
}

type planAnswer struct {
	status  int
	failure api.Failure
}

func childrenUnder(t *testing.T, declared config.Experiment) []drawnIssue {
	t.Helper()
	r := newPersonHandoverRig(t, len(experimentTitles)+1)
	r.cfg.Projects[r.cfg.Project] = config.Project{Experiments: []config.Experiment{declared}}
	r.experimentSource = seeded(11)
	r.boot()
	root := r.create(asSession, "Platform migration umbrella", map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	issues := []drawnIssue{{key: root.Key}}
	for _, title := range experimentTitles {
		child := r.create(asPerson, title, map[string]any{"labels": []string{"legion"}, "parent": root.Key})
		r.setStatus(child.Key, "todo")
		settled(t, r.d, "record the child "+child.Key, func(s api.State) bool {
			recorded, ok := s.Issues[child.Key]
			return ok && recorded.Tree == root.Key
		})
		issues = append(issues, drawnIssue{key: child.Key})
	}
	for i := range issues {
		r.readGroup(&issues[i])
	}
	return issues
}

func (r *personHandoverRig) givePlan(key, document string, grant func() string) planAnswer {
	r.t.Helper()
	var answer planAnswer
	testwait.Eventually(r.t, "Dispatch to show version 1 of "+document+" to register_plan on "+key, func() bool {
		status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: key, ArtifactID: document, Version: 1,
		}, false)
		answer = planAnswer{status: status}
		if status != http.StatusOK {
			if err := json.Unmarshal(body, &answer.failure); err != nil {
				r.t.Fatalf("decode the refusal of the plan of %s from %s: %v", key, body, err)
			}
		}
		return answer.failure.Code != "VERSION_NOT_IN_DISPATCH"
	})
	return answer
}

func (r *personHandoverRig) readGroup(issue *drawnIssue) {
	r.t.Helper()
	err := r.pool.QueryRow(r.t.Context(), `select variant, plan from experiment_assignments where issue_key = $1 and experiment = 'planning'`,
		issue.key).Scan(&issue.variant, &issue.plan)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		r.t.Fatalf("read the row of the experiment planning of %s: %v", issue.key, err)
	default:
		issue.drawn = true
	}
}

func drawnAsTheSeed(issues []drawnIssue, declared config.Experiment, seed uint64) error {
	source := seeded(seed)
	for _, issue := range issues {
		want, err := experiment.Draw(declared, issue.key, source)
		if err != nil {
			return err
		}
		if !issue.drawn {
			return fmt.Errorf("%s holds no row of the experiment %s, where the source seeded %d draws the arm %s for it", issue.key, declared.Name, seed, want)
		}
		if issue.variant != want {
			return fmt.Errorf("%s was drawn into the arm %s of the experiment %s, where the source seeded %d draws the arm %s for it", issue.key, issue.variant, declared.Name, seed, want)
		}
	}
	return nil
}
