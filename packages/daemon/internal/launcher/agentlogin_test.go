package launcher

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestALauncherWithNoRunRefusesTheTwoRequestsOfTheDaemon(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	enrolled := m.agentSecretsEnrollment(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: 9})
	if enrolled.ID != "enr-1" || enrolled.OK || !strings.Contains(enrolled.Error, "no login") {
		t.Errorf("the enrolment of a launcher with no run = %+v, want a refusal that says the run has no login of its own", enrolled)
	}
	token := m.agentSecretsToken(shimwire.AgentSecretsToken{ID: "tok-1", Generation: 9})
	if token.ID != "tok-1" || token.OK || token.PodToken != "" || !strings.Contains(token.Error, "no login") {
		t.Errorf("the token request of a launcher with no run = %+v, want a refusal with no token", token)
	}
	if malformed := m.agentSecretsToken(shimwire.AgentSecretsToken{Generation: 9}); malformed.OK || !strings.Contains(malformed.Error, "id") {
		t.Errorf("a token request without an id = %+v, want a refusal that names the id", malformed)
	}
}

func TestAStartOfTodaysWayGetsNoLoginOfTheLaunchersOwn(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	if login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/opt/legion/bin/legion", "worker-shim"}}); login != nil {
		t.Fatalf("a start with a shim of its own got the login %+v, want none", login)
	}
}

func TestARunOfAnAgentRefusesARequestOfAnotherGeneration(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/bin/sh"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester", Directory: "/workspace"}})
	if login == nil {
		t.Fatal("a start of the new way got no login")
	}
	m.child = &child{generation: 9, login: login}
	for _, tc := range []struct {
		name       string
		generation uint64
	}{{"an older generation", 8}, {"a later generation", 10}, {"the generation of a shim", 0}} {
		enrolled := m.agentSecretsEnrollment(shimwire.AgentSecretsEnrollment{ID: "enr-1", EnrollmentID: "pod-7", Generation: tc.generation})
		token := m.agentSecretsToken(shimwire.AgentSecretsToken{ID: "tok-1", Generation: tc.generation})
		if enrolled.OK || !strings.Contains(enrolled.Error, "generation 9") || token.OK || !strings.Contains(token.Error, "generation 9") {
			t.Errorf("%s: enrolment %+v and token %+v, want both refused by a launcher that names its running generation", tc.name, enrolled, token)
		}
	}
}

func TestTheEnvironmentOfAProgramWhosePodHoldsNoProviderKeys(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", private: t.TempDir(), requests: map[string]request{}}
	login := NewAgentLogin(m, shimwire.LauncherStart{ID: "start-9", Generation: 9, Argv: []string{"/bin/sh"},
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleType: "tester", Directory: "/workspace"}})
	defer login.Close()
	env, err := login.Open(context.Background(), []string{"PATH=/bin", "HOME=/home/legion"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !slices.Equal(env, []string{"PATH=/bin", "HOME=/home/legion"}) {
		t.Errorf("the program's environment = %q, want the order's own", env)
	}
	if hello := login.Identity(); hello != nil {
		t.Errorf("the login of an unenrolled pod = %+v, want none in the child's state", hello)
	}
}
