package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestForceStartGrantsListsEveryStoredHolderWithOnlyAuditFields(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	for _, owner := range []string{forceStartOwner, "second-owner@example.com"} {
		if _, err := rig.database.SeedForceStartOwner(t.Context(), owner); err != nil {
			t.Fatal(err)
		}
	}
	first := mintPersonalToken(t, rig.handler, forceStartOwner, "first delegated grant", []string{model.ScopeForceStart})
	second := mintPersonalToken(t, rig.handler, "second-owner@example.com", "second delegated grant", []string{model.ScopeForceStart})
	ordinary := personalTokenOwnedBy(t, rig.database, forceStartOwner, model.ScopePerson)
	reader := mintPersonalToken(t, rig.handler, forceStartOwner, "audit reader", []string{model.ScopeRead})
	storedRows, _, err := rig.database.ForceStartGrants(t.Context(), 4, 0)
	stored := make([]model.ForceStartGrant, len(storedRows))
	for index, row := range storedRows {
		stored[index] = model.ForceStartGrant{GrantedBy: row.GrantedBy, GrantedAt: row.GrantedAt}
		if row.Person != "" {
			stored[index].Holder.Person = row.Person
		} else {
			stored[index].Holder.Token = &model.ForceStartGrantToken{ID: row.TokenID, Owner: row.TokenOwner}
		}
	}
	if err != nil || len(stored) != 4 {
		t.Fatalf("stored grants: %+v, %v", stored, err)
	}
	before := forceStartState(t, rig)
	for _, row := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"non-holder browser", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants", nil, "alice")
		}},
		{"non-holder personal credential", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants", nil, ordinary)
		}},
		{"read-only credential", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants", nil, reader.Token)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := row.send()
			requireTaken(t, "authenticated grant inventory", response, http.StatusOK)
			got := decodeBody[page[model.ForceStartGrant]](t, response)
			if got.Total != len(stored) || len(got.Items) != got.Total || !reflect.DeepEqual(got.Items, stored) {
				t.Fatalf("inventory omitted or synthesized a row: %+v, want %+v", got, stored)
			}
			var wire struct {
				Items []map[string]json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			for _, entry := range wire.Items {
				requireJSONFields(t, entry, "granted_at", "granted_by", "holder")
				var holder map[string]json.RawMessage
				if err := json.Unmarshal(entry["holder"], &holder); err != nil {
					t.Fatal(err)
				}
				if token, held := holder["token"]; held {
					requireJSONFields(t, holder, "token")
					var identity map[string]json.RawMessage
					if err := json.Unmarshal(token, &identity); err != nil {
						t.Fatal(err)
					}
					requireJSONFields(t, identity, "id", "owner")
				} else {
					requireJSONFields(t, holder, "person")
				}
			}
			for _, secret := range []string{first.Token, second.Token, "token_hash", "secret", "prefix"} {
				if strings.Contains(response.Body.String(), secret) {
					t.Fatalf("grant inventory exposed %q: %s", secret, response.Body.String())
				}
			}
			if after := forceStartState(t, rig); after != before {
				t.Fatalf("grant read changed grants or token scopes: before=%s after=%s", before, after)
			}
		})
	}
	paged := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants?limit=1&offset=1", nil, "alice")
	requireTaken(t, "read a grants page", paged, http.StatusOK)
	if got := decodeBody[page[model.ForceStartGrant]](t, paged); got.Total != 4 || got.Limit != 1 || got.Offset != 1 || len(got.Items) != 1 || !reflect.DeepEqual(got.Items[0], stored[1]) {
		t.Fatalf("grant page differs from stored order: %+v", got)
	}
}

func requireJSONFields(t *testing.T, got map[string]json.RawMessage, fields ...string) {
	t.Helper()
	keys := make([]string, 0, len(got))
	for key := range got {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	slices.Sort(fields)
	if !slices.Equal(keys, fields) {
		t.Fatalf("wire fields=%v, want exactly %v", keys, fields)
	}
}

func TestForceStartGrantsCannotCreateOrChangeAGrant(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	if _, err := rig.database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
		t.Fatal(err)
	}
	before := forceStartState(t, rig)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		answer := dispatchRequest(t, rig.handler, method, "/api/v2/force-start-grants", map[string]any{
			"person": "forged@example.com", "scope": "force-start", "granted_by": forceStartOwner,
		}, forceStartOwner)
		if answer.Code < 400 || answer.Code >= 500 {
			t.Fatalf("mutation method %s reached the inventory: %d %s", method, answer.Code, answer.Body.String())
		}
		if after := forceStartState(t, rig); after != before {
			t.Fatalf("%s changed a grant: %s", method, after)
		}
	}
	withBody := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants", map[string]any{
		"person": "forged@example.com", "scope": "force-start", "grant": true,
	}, forceStartOwner)
	if withBody.Code >= 500 {
		t.Fatalf("body on grants read: %d %s", withBody.Code, withBody.Body.String())
	}
	withQuery := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants?person=forged%40example.com&grant=true", nil, forceStartOwner)
	requireRefused(t, withQuery, http.StatusBadRequest, apicode.QueryKeyUnknown.Name())
	if after := forceStartState(t, rig); after != before {
		t.Fatalf("GET body or query changed a grant: %s", after)
	}
	missingIdentity := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants", nil, "")
	if missingIdentity.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated inventory: %d %s", missingIdentity.Code, missingIdentity.Body.String())
	}
}

func TestForceStartGrantsAdmitsLimitedCredentialsWithoutOpeningOtherRoutes(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	if _, err := rig.database.SeedForceStartOwner(t.Context(), forceStartOwner); err != nil {
		t.Fatal(err)
	}
	rig.broker.Says("approve-audit", approveOnlyAnswer(caller.jkt))
	rig.broker.Says("results-audit", resultsOnlyToken(caller.jkt, resultsTokenProject))
	rig.broker.Says("read-audit", readOnlyToken(caller.jkt))
	for _, row := range []struct {
		token   string
		refusal apicode.Code
	}{
		{"approve-audit", apicode.ApproveOnlyToken},
		{"results-audit", apicode.ResultsOnlyToken},
		{"read-audit", apicode.ReadOnlyToken},
	} {
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/force-start-grants", row.token, nil))
		requireTaken(t, "limited credential reads audit", response, http.StatusOK)
		grants := decodeBody[page[model.ForceStartGrant]](t, response)
		if grants.Total != 1 || len(grants.Items) != 1 || grants.Items[0].Holder.Person != forceStartOwner {
			t.Fatalf("limited credential saw a different inventory: %s", response.Body.String())
		}
		write := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/projects", row.token, map[string]any{"key": "NOPE", "name": "must not be created"}))
		requireRefused(t, write, http.StatusForbidden, row.refusal.Name())
		if row.token != "read-audit" {
			read := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/projects", row.token, nil))
			requireRefused(t, read, http.StatusForbidden, row.refusal.Name())
		}
	}
	var projects int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from projects where key = 'NOPE'`).Scan(&projects); err != nil || projects != 0 {
		t.Fatalf("audit exception opened unrelated writes: count=%d err=%v", projects, err)
	}
}

func TestForceStartGrantsEnumeratesEveryRowAcrossBoundedPages(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	const extraRows = 3
	total := maxListLimit + extraRows
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into explicit_scope_grants (person, scope, granted_by)
		select 'holder-' || lpad(g::text, 4, '0') || '@example.com', $2, 'giver@example.com'
		from generate_series(1, $1::integer) g
	`, total, model.ScopeForceStart); err != nil {
		t.Fatal(err)
	}
	read := func(query string) page[model.ForceStartGrant] {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/force-start-grants"+query, nil, "alice")
		requireTaken(t, "read bounded grant page", response, http.StatusOK)
		return decodeBody[page[model.ForceStartGrant]](t, response)
	}
	first := read("")
	if first.Limit != defaultListLimit || first.Offset != 0 || first.Total != total || len(first.Items) != defaultListLimit {
		t.Fatalf("grant list did not use the existing collection defaults: %+v", first)
	}
	seen := map[string]bool{}
	for offset := 0; offset < total; offset += maxListLimit {
		paged := read(fmt.Sprintf("?limit=%d&offset=%d", maxListLimit, offset))
		if paged.Total != total || paged.Limit != maxListLimit || paged.Offset != offset ||
			len(paged.Items) != min(maxListLimit, total-offset) {
			t.Fatalf("bounded grant page dropped rows: %+v", paged)
		}
		for _, grant := range paged.Items {
			if seen[grant.Holder.Person] {
				t.Fatalf("grant appeared on two pages: %+v", grant)
			}
			seen[grant.Holder.Person] = true
		}
	}
	for number := 1; number <= total; number++ {
		if person := fmt.Sprintf("holder-%04d@example.com", number); !seen[person] {
			t.Fatalf("bounded enumeration omitted the actual grant for %s", person)
		}
	}
	for _, limit := range []int{0, maxListLimit + 1} {
		refused := dispatchRequest(t, rig.handler, http.MethodGet,
			fmt.Sprintf("/api/v2/force-start-grants?limit=%d", limit), nil, "alice")
		requireRefused(t, refused, http.StatusBadRequest, apicode.InvalidLimit.Name())
	}
}
