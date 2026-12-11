package metrics

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestRequestCodesHaveClosedBounds(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	for code := 100; code <= 599; code++ {
		r.KubeRequest(KubeCredential, KubeTriggerClock, "update", "secrets", code, time.Second)
		r.GitHubAnswered(GitHubAnswer{Installation: "1", App: "implement", Caller: "outbox", Bucket: "core", Status: code})
	}
	r.KubeRequest(KubeCredential, KubeTriggerClock, "update", "secrets", 0, time.Second)
	r.GitHubAnswered(GitHubAnswer{Installation: "1", App: "implement", Caller: "outbox", Bucket: "core", Status: 0})
	families, err := r.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, family := range families {
		if family.GetName() != "legion_kube_requests_total" && family.GetName() != "legion_github_requests_total" {
			continue
		}
		seen[family.GetName()] = true
		codes := map[string]bool{}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "code" {
					codes[label.GetValue()] = true
				}
			}
		}
		if len(codes) != 7 || !codes["other"] || !codes["error"] {
			t.Errorf("%s has codes %v, want seven including other and error", family.GetName(), codes)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("saw %d request families, want two", len(seen))
	}
}

func TestInstallationLabelsHaveClosedBound(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	for i := 1; i <= 20; i++ {
		r.GitHubAnswered(GitHubAnswer{Installation: Installation(fmt.Sprint(i)), App: "implement", Caller: "outbox", Bucket: "core", Status: 200})
	}
	r.GitHubAnswered(GitHubAnswer{App: "implement", Caller: "outbox", Bucket: "core", Status: 200})
	requireSamples(t, r,
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="200",installation="1",project="TEST"} 1`,
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="200",installation="4",project="TEST"} 1`,
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="200",installation="other",project="TEST"} 16`,
		`legion_github_requests_total{app="implement",bucket="core",caller="outbox",code="200",installation="none",project="TEST"} 1`,
	)
	families, err := r.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, family := range families {
		if family.GetName() != "legion_github_requests_total" {
			continue
		}
		found = true
		ids := map[string]bool{}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "installation" {
					ids[label.GetValue()] = true
				}
			}
		}
		if len(ids) != 6 || !ids["none"] || !ids["other"] {
			t.Errorf("installation labels %v, want four identities plus none and other", ids)
		}
	}
	if !found {
		t.Fatal("GitHub requests family was not exposed")
	}
}

func TestOwnedLabelSetsHaveClosedBounds(t *testing.T) {
	sets := tenfoldSets()
	sets.OutboxKinds = append(sets.OutboxKinds, "extra")
	sets.Phases = append(sets.Phases, "extra")
	sets.Roles = append(sets.Roles, "extra")
	sets.Routes = append(sets.Routes, "GET /extra")
	sets.FrameClasses = append(sets.FrameClasses, "extra")
	sets.ClaimStates = append(sets.ClaimStates, "extra")
	sets.GitHubCallers = append(sets.GitHubCallers, "extra")
	sets.Apps = append(sets.Apps, "extra")
	r := New("TEST", BuildInfo{}, sets)
	for _, tc := range []struct {
		name      string
		got, want int
	}{
		{"kind", len(r.sets.OutboxKinds), 44},
		{"phase", len(r.sets.Phases), 14},
		{"role", len(r.sets.Roles), 8},
		{"route", len(r.sets.Routes), 65},
		{"class", len(r.sets.FrameClasses), 44},
		{"state", len(r.sets.ClaimStates), 11},
		{"caller", len(r.sets.GitHubCallers), 11},
		{"app", len(r.sets.Apps), 3},
	} {
		if tc.got != tc.want {
			t.Errorf("%s has %d labels, want %d", tc.name, tc.got, tc.want)
		}
	}
	for _, tc := range []struct {
		name     string
		values   []string
		fallback string
	}{
		{"class", r.sets.FrameClasses, "raw"},
		{"caller", r.sets.GitHubCallers, "other"},
		{"app", r.sets.Apps, "other"},
	} {
		if !slices.Contains(tc.values, tc.fallback) {
			t.Errorf("%s lost fallback %q", tc.name, tc.fallback)
		}
	}
}
