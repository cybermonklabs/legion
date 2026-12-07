package capacity

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// controlledEvidence marks the controlled pool fixture in every result: a hand-written
// declaration for neutral repository names, which stand for a second repository's own evidence
// (testdata/policies/CAPTURED.md).
const controlledEvidence = "controlled fixture: a hand-written pool of 40 slots for the neutral repositories acme/infra and acme/builds, no recorded evidence"

// controlledPoolInput is the controlled fixture: acme/infra, a project repository whose one job
// runs on ubuntu-24.04, acme/builds, read for occupancy, whose one job competes for the same pool,
// and the pool the input declares for both.
func controlledPoolInput(t *testing.T) Inputs {
	t.Helper()
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	end := from.Add(48 * time.Hour)
	job := func(run, id int64, label string) raw.Job {
		started, completed, conclusion, runner := from.Add(time.Hour), from.Add(2*time.Hour), "success", "GitHub Actions 1"
		return raw.Job{ID: id, Name: "build", RunID: run, Attempt: 1, Started: &started, Completed: &completed, Status: "completed", Conclusion: &conclusion,
			RunnerName: &runner, Labels: []string{label}, Steps: []raw.Step{{Number: 1, Name: "Set up job", Status: "completed"}}}
	}
	repository := func(name string, occupancy bool, jobs ...raw.Job) *raw.CapacityRepository {
		r := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: name, From: from, End: end, ReadAt: end, OccupancyOnly: occupancy},
			Jobs: map[int64][]raw.Job{}}
		for _, j := range jobs {
			r.Jobs[j.RunID] = append(r.Jobs[j.RunID], j)
		}
		return r
	}
	infra := repository("acme/infra", false, job(1, 11, "ubuntu-24.04"))
	head := strings.Repeat("a", 40)
	infra.Runs = []raw.Run{{ID: 1, Event: "push", Path: ".github/workflows/build.yaml", HeadSHA: head, Attempt: 1, Created: from.Add(time.Hour), Conclusion: "success"}}
	return Inputs{SchemaVersion: InputVersion, SourceDigest: strings.Repeat("a", 64), WindowDigest: strings.Repeat("b", 64), ProducerRevision: strings.Repeat("c", 40),
		From: from, End: end, Missing: []InputGap{}, PullRequestDiscovery: notCollectedDiscovery(),
		OccupancyRepositories: []raw.OccupancyRepository{{Repository: "acme/builds", From: from, End: end}},
		Repositories:          map[string]*raw.CapacityRepository{"acme/infra": infra, "acme/builds": repository("acme/builds", true, job(2, 21, "ubuntu-24.04"))},
		Pools: []PoolDeclaration{{Capacity: 40, Evidence: controlledEvidence, Labels: []string{"ubuntu-24.04"}, PoolID: "acme-infra-hosted",
			Repositories: []string{"acme/builds", "acme/infra"}}},
	}
}

// combinedInput is the fixture capacity input with the controlled repositories and their pool
// beside cybermonklabs/legion's and cybermonklabs/oh-my-pi's.
func combinedInput(t *testing.T) Inputs {
	t.Helper()
	in := policyFixtureInput(t)
	controlled := controlledPoolInput(t)
	for name, r := range controlled.Repositories {
		r.Coverage.From, r.Coverage.End = in.From, in.End
		in.Repositories[name] = r
	}
	in.OccupancyRepositories = append(in.OccupancyRepositories, raw.OccupancyRepository{Repository: "acme/builds", From: in.From, End: in.End})
	in.Pools = controlled.Pools
	return in
}

func poolOf(t *testing.T, p RunnerPolicy, id string) RunnerPool {
	t.Helper()
	i := slices.IndexFunc(p.Pools, func(pool RunnerPool) bool { return pool.PoolID == id })
	if i < 0 {
		t.Fatalf("the runner policy lists no pool %s", id)
	}
	return p.Pools[i]
}

func runnerPolicy(t *testing.T, in Inputs) RunnerPolicy {
	t.Helper()
	p, err := BuildRunnerPolicy(in, strings.Repeat("d", 64), nil, selection.WorkloadHistorical, fixtureProducer)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTheRunnerPolicyNamesThePoolAndItsCoverage(t *testing.T) {
	in, digest := fixturePolicyInput(t)
	policy, err := BuildRunnerPolicy(in, digest, nil, selection.WorkloadHistorical, fixtureProducer)
	if err != nil {
		t.Fatal(err)
	}
	checkExpected(t, "runner-policy.json", func(path string) (string, int64, error) { return WriteRunnerPolicy(path, policy) })

	t.Run("cybermonklabs/legion's pool is 360 slots with oh-my-pi's covered occupancy", func(t *testing.T) {
		from, end := utc("2026-12-06T00:00:00Z"), utc("2026-12-08T00:00:00Z")
		// Hand-worked from the captured jobs: legion's run on ubuntu-24.04 and ubuntu-24.04-arm;
		// oh-my-pi's run 47613889484 on macos-15, ubuntu-22.04, ubuntu-24.04 and windows-2025.
		want := RunnerPolicy{AssignmentOrder: []string{"ready_time", "job_identity"}, CapacityInputDigest: digest, Incomplete: []PolicyGap{},
			ProducerRevision: fixtureProducer, RecordEnd: end, RecordFrom: from, Release: ReleaseAtEffectiveEnd, SchemaVersion: RunnerPolicyVersion,
			Status: PolicyComplete, Workload: selection.WorkloadHistorical, WorkloadRevisions: policy.WorkloadRevisions,
			Pools: []RunnerPool{{Capacity: 360, Evidence: StandardHostedPool.Evidence, Labels: StandardHostedLabels, PoolID: "cybermonklabs-standard-hosted",
				Repositories:       []string{legionRepo, ohMyPiRepo},
				CompetingOccupancy: []OccupancyCoverage{{End: &end, From: &from, Repository: ohMyPiRepo, Status: OccupancyCovered}},
				Decisions: []LabelDecision{{Label: "ubuntu-24.04", Repository: legionRepo}, {Label: "ubuntu-24.04-arm", Repository: legionRepo},
					{Label: "macos-15", Repository: ohMyPiRepo}, {Label: "ubuntu-22.04", Repository: ohMyPiRepo}, {Label: "ubuntu-24.04", Repository: ohMyPiRepo},
					{Label: "windows-2025", Repository: ohMyPiRepo}},
				Status: PolicyComplete}}}
		if !reflect.DeepEqual(policy, want) {
			t.Fatalf("the fixture's runner policy\n  %+v\nwant\n  %+v", policy, want)
		}
		read, _, err := ReadRunnerPolicy(filepath.Join(policyFixtures, "runner-policy.json"))
		if err != nil || !reflect.DeepEqual(read, policy) {
			t.Fatalf("the checked-in runner policy reads back as another policy: %v", err)
		}
	})

	t.Run("a controlled second repository's pool is its own", func(t *testing.T) {
		p := runnerPolicy(t, controlledPoolInput(t))
		pool := poolOf(t, p, "acme-infra-hosted")
		if len(p.Pools) != 1 || pool.Capacity != 40 || pool.Evidence != controlledEvidence || pool.Status != PolicyComplete || p.Status != PolicyComplete ||
			!reflect.DeepEqual(pool.Decisions, []LabelDecision{{Label: "ubuntu-24.04", Repository: "acme/builds"}, {Label: "ubuntu-24.04", Repository: "acme/infra"}}) {
			t.Fatalf("the controlled policy reads as %+v", p)
		}
		if !strings.Contains(pool.Evidence, "controlled") {
			t.Fatal("the controlled pool's result does not say it is controlled")
		}
	})

	t.Run("the same standard label maps to each repository's own pool", func(t *testing.T) {
		p := runnerPolicy(t, combinedInput(t))
		standard, acme := poolOf(t, p, StandardHostedPool.PoolID), poolOf(t, p, "acme-infra-hosted")
		if !slices.Contains(standard.Decisions, LabelDecision{Label: "ubuntu-24.04", Repository: legionRepo}) ||
			!slices.Contains(acme.Decisions, LabelDecision{Label: "ubuntu-24.04", Repository: "acme/infra"}) ||
			slices.ContainsFunc(standard.Decisions, func(d LabelDecision) bool { return strings.HasPrefix(d.Repository, "acme/") }) {
			t.Fatalf("ubuntu-24.04 is decided as %+v and %+v", standard.Decisions, acme.Decisions)
		}
		pools, err := declaredPools(combinedInput(t))
		if err != nil {
			t.Fatal(err)
		}
		if a, b := PoolDecisionFor(pools, legionRepo, "ubuntu-24.04"), PoolDecisionFor(pools, "acme/infra", "ubuntu-24.04"); a.Kind != PoolShared ||
			a.PoolID != StandardHostedPool.PoolID || a.Capacity != 360 || b.Kind != PoolShared || b.PoolID != "acme-infra-hosted" || b.Capacity != 40 {
			t.Fatalf("legion's ubuntu-24.04 is %+v and acme/infra's %+v", a, b)
		}
	})

	t.Run("one pool's occupancy changes that pool alone", func(t *testing.T) {
		whole := runnerPolicy(t, combinedInput(t))
		for name, row := range map[string]struct{ dropped, changed, kept string }{
			"acme/builds not read": {"acme/builds", "acme-infra-hosted", StandardHostedPool.PoolID},
			"oh-my-pi not read":    {ohMyPiRepo, StandardHostedPool.PoolID, "acme-infra-hosted"},
		} {
			t.Run(name, func(t *testing.T) {
				in := combinedInput(t)
				delete(in.Repositories, row.dropped)
				in.OccupancyRepositories = slices.DeleteFunc(in.OccupancyRepositories, func(o raw.OccupancyRepository) bool { return o.Repository == row.dropped })
				p := runnerPolicy(t, in)
				changed := poolOf(t, p, row.changed)
				if changed.Status != PolicyIncomplete || changed.CompetingOccupancy[0].Status != OccupancyNotCollected || changed.CompetingOccupancy[0].From != nil ||
					p.Status != PolicyIncomplete {
					t.Fatalf("pool %s with %s unread reads as %+v", row.changed, row.dropped, changed)
				}
				if kept := poolOf(t, p, row.kept); !reflect.DeepEqual(kept, poolOf(t, whole, row.kept)) {
					t.Fatalf("pool %s changed with the other pool's occupancy: %+v", row.kept, kept)
				}
			})
		}
	})

	t.Run("an unknown label, capacity or coverage is incomplete", func(t *testing.T) {
		// acme/infra's pool declares ubuntu-24.04 alone: its job on ubuntu-24.04-arm, a standard
		// label, has no pool, and never cybermonklabs/legion's.
		in := controlledPoolInput(t)
		r := in.Repositories["acme/infra"]
		arm := r.Jobs[1][0]
		arm.ID, arm.Labels = 12, []string{"ubuntu-24.04-arm"}
		r.Jobs[1] = append(r.Jobs[1], arm)
		p := runnerPolicy(t, in)
		if want := []PolicyGap{{Reason: `no pool declares runner label "ubuntu-24.04-arm" for acme/infra's jobs`, Repository: "acme/infra", Subject: "runner label ubuntu-24.04-arm"}}; !reflect.DeepEqual(p.Incomplete, want) ||
			p.Status != PolicyIncomplete || len(p.Pools) != 1 {
			t.Fatalf("the unknown label reads as %+v", p)
		}
		// A repository no pool declares: no pool is made for it.
		in = controlledPoolInput(t)
		in.Pools = nil
		p = runnerPolicy(t, in)
		if len(p.Pools) != 0 || !slices.Contains(p.Incomplete, PolicyGap{Reason: "no pool declares the repository", Repository: "acme/infra", Subject: "runner pool"}) {
			t.Fatalf("an undeclared repository reads as %+v", p)
		}
		// A pool whose capacity is not known is not declared: the input refuses it.
		in = controlledPoolInput(t)
		in.Pools[0].Capacity = 0
		if _, _, err := WriteInputs(filepath.Join(t.TempDir(), "in.json.gz"), in); err == nil {
			t.Fatal("an input declared a pool of no capacity")
		}
		// A declaration may not move a job of cybermonklabs/legion's out of its pool.
		in = combinedInput(t)
		in.Pools[0].Repositories = []string{"acme/builds", "acme/infra", legionRepo}
		if _, err := BuildRunnerPolicy(in, strings.Repeat("d", 64), nil, selection.WorkloadHistorical, fixtureProducer); err == nil {
			t.Fatal("an input's pool took cybermonklabs/legion's ubuntu-24.04 jobs")
		}
	})

	t.Run("the writer and the reader keep each outcome", func(t *testing.T) {
		in := controlledPoolInput(t)
		delete(in.Repositories, "acme/builds")
		in.OccupancyRepositories = nil
		for name, p := range map[string]RunnerPolicy{"complete": runnerPolicy(t, controlledPoolInput(t)), "incomplete": runnerPolicy(t, in)} {
			path := filepath.Join(t.TempDir(), name+".json")
			if _, _, err := WriteRunnerPolicy(path, p); err != nil {
				t.Fatal(err)
			}
			if read, _, err := ReadRunnerPolicy(path); err != nil || !reflect.DeepEqual(read, p) {
				t.Fatalf("%s: the policy reads back as another: %v", name, err)
			}
		}
		data, err := os.ReadFile(filepath.Join(policyFixtures, "runner-policy.json"))
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string][]byte{
			"an unknown member":              bytes.Replace(data, []byte("{\n"), []byte("{\n  \"unknown\": true,\n"), 1),
			"a missing member":               bytes.Replace(data, []byte("  \"release\": \"effective_end\",\n"), nil, 1),
			"a null where none is due":       bytes.Replace(data, []byte(`"capacity": 360`), []byte(`"capacity": null`), 1),
			"no workload revision":           regexp.MustCompile(`(?s)"workload_revisions": \[.*?\]`).ReplaceAll(data, []byte(`"workload_revisions": []`)),
			"a pool of no capacity":          bytes.Replace(data, []byte(`"capacity": 360`), []byte(`"capacity": 0`), 1),
			"a status its gaps do not give":  bytes.Replace(data, []byte(`"status": "complete"`), []byte(`"status": "incomplete"`), 1),
			"a slot released at the request": bytes.Replace(data, []byte(`"release": "effective_end"`), []byte(`"release": "cancel_request"`), 1),
			"a label taken the pool lacks":   bytes.Replace(data, []byte(`"label": "macos-15"`), []byte(`"label": "self-hosted"`), 1),
		} {
			t.Run(name, func(t *testing.T) {
				if bytes.Equal(text, data) {
					t.Fatal("the case changed nothing")
				}
				path := filepath.Join(t.TempDir(), "policy.json")
				if err := os.WriteFile(path, text, 0o644); err != nil {
					t.Fatal(err)
				}
				if _, _, err := ReadRunnerPolicy(path); err == nil {
					t.Fatal("accepted it")
				}
			})
		}
	})
}

// poolDecisionOf is the runner inventory's member under production's pool decision
// (PoolDecisionFor over the pools a capacity input with no declaration of its own reads): a head
// workflow's job is cybermonklabs/legion's, and a captured job's repository is the one its origin
// names.
func poolDecisionOf(member runnerMember) (poolDecision, error) {
	repository := legionRepo
	if !strings.HasPrefix(member.Origin, ".github/workflows/") {
		_, rest, _ := strings.Cut(member.Origin, ":")
		repository, _, _ = strings.Cut(rest, "/job-")
	}
	pools, err := declaredPools(Inputs{})
	if err != nil {
		return poolDecision{}, err
	}
	d := PoolDecisionFor(pools, repository, member.Label)
	return poolDecision{Kind: d.Kind, PoolID: d.PoolID, Limit: d.Capacity, Reason: d.Reason}, nil
}
