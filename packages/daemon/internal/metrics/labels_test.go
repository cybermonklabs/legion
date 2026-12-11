package metrics

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Each labelled entry exercises its public recorder with every argument bad in
// turn, including labels normally supplied by other daemon packages.
func exerciseInvalidRecorders(r *Registry, bad string) {
	for i := range 3 {
		a := []string{"dispatch", "delivered", "own"}
		a[i] = bad
		r.IntakeMessage(a[0], a[1], a[2])
	}
	r.IntakeWait(bad, time.Second)
	r.SetIntakeLag(bad, 1, time.Second)
	for i := range 2 {
		a := []string{"hello", "in"}
		a[i] = bad
		r.StreamBytes(a[0], a[1], 1)
	}
	r.StreamDropped(bad)
	r.StreamReconnect(bad)
	r.StreamConnections(bad, 1)
	r.SessionConnections(bad, 1)
	for i := range 2 {
		a := []string{"supervise", "done"}
		a[i] = bad
		r.OutboxEffect(a[0], a[1])
	}
	for i := range 2 {
		a := []string{"supervise", "due"}
		a[i] = bad
		r.OutboxRows(a[0], a[1], 1)
	}
	r.OutboxOldest(bad, time.Second)
	for i := range 2 {
		a := []string{"implementer", "ended"}
		a[i] = bad
		r.Turn(a[0], a[1], time.Second)
		r.TurnWithoutDuration(a[0], a[1])
	}
	r.TurnRefused(bad)
	r.Wake(bad)
	r.StepNextStart(bad, time.Second)
	r.StepFirstTurn(bad, time.Second)
	r.Launch(bad, time.Second)
	r.RoleStart(bad, time.Second)
	r.PodStartStage(bad, time.Second)
	r.PodStarted(bad)
	r.AdmissionSlots(bad, 1)
	r.AdmissionWaiting(bad, 1)
	r.BootStage(bad, time.Second)
	for i := range 2 {
		a := []string{"admission", "planning"}
		a[i] = bad
		r.IssueStranded(a[0], a[1], 1)
	}
	r.HeadMove(bad)
	r.PhaseChange(bad)
	r.HTTPRequest(bad, "2xx", time.Second, 1)
	r.HTTPRequest("GET /healthz", bad, time.Second, 1)
	r.KubeLimiterWait(bad, time.Second)
	r.LockWaited(bad, time.Second, true)
	r.LockHeld(bad, time.Second)
	r.LockWaitStarted(bad)(true)
	r.KubeRequest(KubePurpose(bad), KubeTriggerClock, "get", "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTrigger(bad), "get", "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTriggerClock, bad, "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTriggerClock, "get", bad, 200, time.Second)
	for i := range 4 {
		a := GitHubAnswer{Installation: "1", App: "implement", Caller: "outbox", Bucket: "core", Status: 200, ContentWrite: true}
		switch i {
		case 0:
			a.Installation = bad
		case 1:
			a.App = bad
		case 2:
			a.Caller = bad
		case 3:
			a.Bucket = bad
		}
		r.GitHubAnswered(a)
	}
	r.GitHubRate(bad, "1", "core", 1, 2)
	r.GitHubRate("implement", bad, "core", 1, 2)
	r.GitHubRate("implement", "1", bad, 1, 2)
}

func TestLabelsAreClosedSets(t *testing.T) {
	forbidden := map[string]bool{"issue": true, "key": true, "token": true, "session": true, "path": true, "user": true, "person": true, "login": true, "email": true}
	declarations := map[string]Family{}
	for _, family := range Catalogue() {
		declarations[family.Name] = family
		for _, label := range family.Labels {
			if forbidden[label.Name] {
				t.Errorf("%s has forbidden label %s", family.Name, label.Name)
			}
			if label.Bound <= 0 || (len(label.Values) == 0 && label.FromSet == "") || (len(label.Values) != 0 && label.FromSet != "") {
				t.Errorf("%s: %s has no single bounded vocabulary", family.Name, label.Name)
			}
		}
	}
	s := testSets()
	s.Roles = append(s.Roles, "INFRA-1", "private/person", strings.Repeat("x", 65))
	s.GitHubCallers = append(s.GitHubCallers, "INFRA-1", "private/person", strings.Repeat("x", 65))
	s.Routes = append(s.Routes, "GET /issues/INFRA-1")
	r := New("TEST", BuildInfo{Version: "v0.0.0", Commit: "0123"}, s)
	populateInventory(r, testSets())
	for _, invalid := range []string{"INFRA-1", "private/person", strings.Repeat("x", 65), "not_in_the_set"} {
		exerciseInvalidRecorders(r, invalid)
	}
	families, err := r.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) == 0 {
		t.Fatal("the registry returned no families")
	}
	issue := regexp.MustCompile(`^[A-Z][A-Z0-9]*-\d+$`)
	for _, family := range families {
		decl, own := declarations[family.GetName()]
		for _, metric := range family.GetMetric() {
			project := false
			for _, pair := range metric.GetLabel() {
				name, value := pair.GetName(), pair.GetValue()
				if name == "project" {
					project = value == "TEST"
					continue
				}
				if forbidden[name] || issue.MatchString(value) || len(value) > 64 || (name != "route" && strings.Contains(value, "/")) {
					t.Errorf("%s contains unsafe label %s=%q", family.GetName(), name, value)
				}
				if name == "route" {
					for _, part := range strings.Split(value, "/") {
						if issue.MatchString(part) {
							t.Errorf("%s exposes issue in route %q", family.GetName(), value)
						}
					}
				}
				if !own {
					continue
				}
				found := false
				for _, label := range decl.Labels {
					if label.Name != name {
						continue
					}
					found = true
					allowed := r.sets.values(label, r.build)
					if label.FromSet == "installation" {
						if value != "none" && !installationID.MatchString(value) {
							t.Errorf("%s has invalid installation %q", family.GetName(), value)
						}
						continue
					}
					if label.FromSet == "status" {
						if value != "error" && !regexp.MustCompile(`^[1-5][0-9][0-9]$`).MatchString(value) {
							t.Errorf("%s has invalid status %q", family.GetName(), value)
						}
						continue
					}
					if !slices.Contains(allowed, value) {
						t.Errorf("%s: %s=%q is outside its declared set", family.GetName(), name, value)
					}
				}
				if !found {
					t.Errorf("%s exposes undeclared label %s", family.GetName(), name)
				}
			}
			if !project {
				t.Errorf("%s has no project TEST label", family.GetName())
			}
		}
	}
}

func TestUnsafeProjectIsRefused(t *testing.T) {
	for _, project := range []string{"INFRA-1", "private/project", strings.Repeat("x", 65)} {
		t.Run(project, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("unsafe project was accepted")
				}
			}()
			New(project, BuildInfo{}, testSets())
		})
	}
}
