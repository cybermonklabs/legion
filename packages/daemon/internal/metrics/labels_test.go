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
		r.IntakeMessage(Consumer(a[0]), IntakeOutcome(a[1]), IntakeScope(a[2]))
	}
	r.IntakeWait(Consumer(bad), time.Second)
	r.SetIntakePending(Consumer(bad), 1)
	r.SetIntakeOldest(Consumer(bad), time.Second)
	for i := range 2 {
		a := []string{"hello", "in"}
		a[i] = bad
		r.StreamBytes(FrameClass(a[0]), StreamDirection(a[1]), 1)
	}
	r.StreamDropped(FrameClass(bad))
	r.StreamReconnect(StreamKind(bad))
	r.StreamConnections(StreamKind(bad), 1)
	r.SessionConnections(SessionSide(bad), 1)
	for i := range 2 {
		a := []string{"supervise", "done"}
		a[i] = bad
		r.OutboxEffect(OutboxKind(a[0]), OutboxOutcome(a[1]))
	}
	for i := range 2 {
		a := []string{"supervise", "due"}
		a[i] = bad
		r.OutboxRows(OutboxKind(a[0]), OutboxState(a[1]), 1)
	}
	r.OutboxOldest(OutboxKind(bad), time.Second)
	for i := range 2 {
		a := []string{"implementer", "ended"}
		a[i] = bad
		r.Turn(Role(a[0]), TurnOutcome(a[1]), time.Second)
		r.TurnWithoutDuration(Role(a[0]), TurnOutcome(a[1]))
	}
	r.TurnRefused(Role(bad))
	r.Wake(WakeOutcome(bad))
	r.StepNextStart(Phase(bad), time.Second)
	r.StepFirstTurn(Phase(bad), time.Second)
	r.Launch(StartKind(bad), time.Second)
	r.RoleStart(StartKind(bad), time.Second)
	r.PodStartStage(PodStage(bad), time.Second)
	r.PodStarted(PodOutcome(bad))
	r.AdmissionSlots(AdmissionHolder(bad), 1)
	r.AdmissionWaiting(AdmissionReason(bad), 1)
	r.BootStage(BootStage(bad), time.Second)
	for i := range 2 {
		a := []string{"admission", "planning"}
		a[i] = bad
		r.IssueStranded(StrandedReason(a[0]), Phase(a[1]), 1)
	}
	r.HeadMove(Phase(bad))
	r.PhaseChange(Phase(bad))
	r.HTTPRequest(RoutePattern(bad), "2xx", time.Second, 1)
	r.HTTPRequest("GET /healthz", HTTPStatus(bad), time.Second, 1)
	r.KubeLimiterWait(KubePurpose(bad), time.Second)
	r.LockWaited(bad, time.Second, true)
	r.LockHeld(bad, time.Second)
	r.KubeRequest(KubePurpose(bad), KubeTriggerClock, "get", "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTrigger(bad), "get", "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTriggerClock, KubeVerb(bad), "pods", 200, time.Second)
	r.KubeRequest(KubeLaunch, KubeTriggerClock, "get", KubeResource(bad), 200, time.Second)
	for i := range 4 {
		a := GitHubAnswer{Installation: "1", App: "implement", Caller: "outbox", Bucket: "core", Status: 200, ContentWrite: true}
		switch i {
		case 0:
			a.Installation = Installation(bad)
		case 1:
			a.App = GitHubApp(bad)
		case 2:
			a.Caller = GitHubCaller(bad)
		case 3:
			a.Bucket = GitHubBucket(bad)
		}
		r.GitHubAnswered(a)
	}
	r.GitHubRate(GitHubApp(bad), "1", "core", 1, 2)
	r.GitHubRate("implement", Installation(bad), "core", 1, 2)
	r.GitHubRate("implement", "1", GitHubBucket(bad), 1, 2)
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
						if value != "none" && value != "other" && !installationID.MatchString(value) {
							t.Errorf("%s has invalid installation %q", family.GetName(), value)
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

	t.Run("InstallationLabelsHaveClosedBound", testInstallationLabelsHaveClosedBound)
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
