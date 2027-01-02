package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestARegistryWriteOfADaemonOfNoLegionProjectIsRefused(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	for project, want := range map[string]struct {
		refused bool
		project string
	}{
		"INFRA": {project: "infra"},
		"--":    {refused: true},
	} {
		caller := ciphertoken.Caller{Session: ciphertoken.LegionDaemonSessionPrefix + project, Person: "ada@example.com",
			Projects: []string{project}, ProjectScope: ciphertoken.ProjectScopeNamed, LegionStatus: true}
		request := httptest.NewRequest(http.MethodPut, "/v1/legion/projects/infra", nil)
		request = request.WithContext(withBrokerCaller(request.Context(), caller))
		if !daemonCaller(request) {
			t.Fatalf("the caller of project %q is no daemon's own; want daemonCaller to take it, so the rule below decides it", project)
		}
		refusal, writable := registryWriteRule(request, legionKeyObserve, logger)
		if (refusal != "") != want.refused || writable != want.project {
			t.Errorf("the registry write of a daemon of project %q = refusal %q, project %q; want refused %t, project %q",
				project, refusal, writable, want.refused, want.project)
		}
	}
}

func daemonAnswer(project, person, jkt string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "legion-daemon:" + project,
		Person:       person,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{project},
		Scope:        ciphertoken.ScopeLegionStatus,
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}
