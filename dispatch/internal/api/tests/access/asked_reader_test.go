//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestAQuestionWaitsOnlyOnAPersonWhoReadsItsProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	asks := "/api/v2/issues/" + f.Issue + "/asks"
	apitest.NamedPersonStatus(t, "assign the issue to a person off the list", f.Send(t, http.MethodPatch, "/api/v2/issues/"+f.Issue,
		map[string]string{"assignee": apitest.NamedPersonUnlisted}, apitest.AccessOwner), http.StatusOK)
	stored := func() string {
		t.Helper()
		var rows string
		if err := f.Database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(a) order by a.id), '[]')::text from asks a`).Scan(&rows); err != nil {
			t.Fatalf("read the asks: %v", err)
		}
		return rows
	}
	question := map[string]string{"question": "Where are the notes?"}
	asking := func(login string) map[string]string {
		return map[string]string{"question": "Where are the notes?", "asked_of": login}
	}
	before := stored()
	refused := func(what, path string, body map[string]string, by string) string {
		t.Helper()
		answer := f.Send(t, http.MethodPost, path, body, by)
		apitest.NamedPersonStatus(t, what, answer, http.StatusBadRequest)
		if !strings.Contains(answer.Body.String(), "ASSIGNEE_NOT_ALLOWED") {
			t.Errorf("%s answers %s, want ASSIGNEE_NOT_ALLOWED", what, answer.Body.String())
		}
		return answer.Body.String()
	}
	refused("a question that would wait on them as the assignee", asks, question, apitest.AccessOwner)
	limited := refused("a limited member's question to them", asks, asking(apitest.NamedPersonUnlisted), apitest.AccessRestricted)
	unknown := refused("a limited member's question to nobody known", asks, asking(apitest.NamedPersonUnknown), apitest.AccessRestricted)
	if limited != strings.ReplaceAll(unknown, apitest.NamedPersonUnknown, apitest.NamedPersonUnlisted) {
		t.Errorf("a limited member reads %s of the person off the list and %s of an unknown one, want the same words", limited, unknown)
	}
	if unnamed := refused("a limited member's question to nobody", asks, question, apitest.AccessRestricted); strings.Contains(unnamed, apitest.NamedPersonUnlisted) {
		t.Errorf("a limited member who named nobody reads %s, which names the assignee", unnamed)
	}
	var spec string
	if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, f.Issue).Scan(&spec); err != nil {
		t.Fatalf("read the issue's spec: %v", err)
	}
	approval := "/api/v2/artifacts/" + spec + "/approval-requests"
	refused("an approval request that would wait on the assignee", approval, map[string]string{}, apitest.AccessOwner)
	if after := stored(); after != before {
		t.Errorf("the refused questions left the asks %s, want %s", after, before)
	}
	apitest.NamedPersonStatus(t, "a question to a person on the list", f.Send(t, http.MethodPost, asks, asking(apitest.NamedPersonSilent), apitest.AccessOwner), http.StatusCreated)
	apitest.NamedPersonStatus(t, "a person's question to agents", f.Send(t, http.MethodPost, asks,
		map[string]string{"question": "Where are the notes?", "under": "dispatch://" + f.Issue}, apitest.AccessOwner), http.StatusCreated)
	apitest.NamedPersonStatus(t, "assign the issue to a person on the list", f.Send(t, http.MethodPatch, "/api/v2/issues/"+f.Issue,
		map[string]string{"assignee": apitest.NamedPersonSilent}, apitest.AccessOwner), http.StatusOK)
	apitest.NamedPersonStatus(t, "an approval request that waits on them", f.Send(t, http.MethodPost, approval, map[string]string{}, apitest.AccessOwner), http.StatusCreated)
}
