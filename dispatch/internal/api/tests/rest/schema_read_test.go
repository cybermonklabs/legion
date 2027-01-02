//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

func schemaReadMembers(t *testing.T, handler http.Handler, target string, trees bool) (map[string]any, int) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	apitest.WantStatus(t, "GET "+target, response, http.StatusOK)
	size := response.Body.Len()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	var members map[string]any
	if err := decoder.Decode(&members); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	return members, size
}

func TestTheSchemaReadAnswersEachMemberAsTheRouteThatServesItAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{LargeFileStorage: "the shelf of the schema test"})
	for _, trees := range []bool{false, true} {
		t.Run(fmt.Sprintf("trees=%t", trees), func(t *testing.T) {
			want, _ := schemaReadMembers(t, handler, "/api/v2/block-schema", trees)
			catalogue, _ := schemaReadMembers(t, handler, "/api/v2/lens-kinds", trees)
			want["lens_kinds"] = catalogue["items"]
			limits, _ := schemaReadMembers(t, handler, "/api/v2/limit-set", trees)
			want["limits"] = limits

			read, size := schemaReadMembers(t, handler, "/api/v2/schema", trees)
			names := slices.Sorted(maps.Keys(read))
			t.Logf("the answer is %d bytes: %s", size, strings.Join(names, ", "))
			if wanted := slices.Sorted(maps.Keys(want)); !slices.Equal(names, wanted) {
				t.Errorf("the schema read answers the members %q, want %q", names, wanted)
			}
			for name, member := range want {
				if !reflect.DeepEqual(read[name], member) {
					t.Errorf("%s differs from the route that serves it alone\n%v\nwant\n%v", name, read[name], member)
				}
			}
			if len(limits) != 12 || !strings.Contains(fmt.Sprint(limits["file_too_large"]), "the shelf of the schema test") {
				t.Errorf("the limits are %v, want all 12, with this server's place for larger files", limits)
			}
			kinds, _ := read["lens_kinds"].([]any)
			if len(kinds) == 0 {
				t.Fatal("the schema read answers no lens kind")
			}
			if _, drawn := kinds[0].(map[string]any)["words_tree"]; drawn != trees {
				t.Errorf("the first lens kind carries words_tree: %t, want %t", drawn, trees)
			}
		})
	}
}

func TestTheSchemaReadKeepsTheOrderOfEachBlocksAttributes(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/schema", nil, "alice")
	apitest.WantStatus(t, "GET /api/v2/schema", response, http.StatusOK)
	orders := func(from string, text []byte) []string {
		var schema pmdoc.BlockSchema
		if err := json.Unmarshal(text, &schema); err != nil {
			t.Fatalf("decode %s as a block schema: %v", from, err)
		}
		var orders []string
		for _, typ := range schema.Types {
			names := []string{typ.Name + ":"}
			for _, attribute := range typ.Attributes {
				names = append(names, attribute.Name)
			}
			orders = append(orders, strings.Join(names, " "))
		}
		return orders
	}
	read, installed := orders("the answer", response.Body.Bytes()), orders("the installed schema", pmdoc.SchemaJSON())
	if !slices.Equal(read, installed) {
		t.Errorf("the schema read answers the blocks and their attributes in the order\n%s\nwant\n%s", strings.Join(read, "\n"), strings.Join(installed, "\n"))
	}
}

func TestTheSchemaReadAnswersALensKindWrittenAfterTheServerStarted(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	before, _ := schemaReadMembers(t, handler, "/api/v2/schema", false)

	kind := graphstore.LensKind{
		ID: "schema-read-kind", Words: "a kind written after the start", Source: "A source after the start", Reference: "Section 1",
	}
	apitest.AccessWrite(t, database, "add a lens kind", func(tx pgx.Tx) error {
		_, err := graphstore.AddLensKind(t.Context(), tx, kind, time.Now().UTC())
		return err
	})

	after, _ := schemaReadMembers(t, handler, "/api/v2/schema", false)
	held, _ := before["lens_kinds"].([]any)
	kinds, _ := after["lens_kinds"].([]any)
	added := slices.DeleteFunc(slices.Clone(kinds), func(item any) bool {
		return slices.ContainsFunc(held, func(old any) bool { return reflect.DeepEqual(old, item) })
	})
	if len(kinds) != len(held)+1 || len(added) != 1 {
		t.Fatalf("the next answer adds the lens kinds %v to %d, want one", added, len(held))
	}
	if read := added[0].(map[string]any); read["id"] != kind.ID || read["words"] != kind.Words {
		t.Errorf("the next answer adds the lens kind %v, want %s, %q", read, kind.ID, kind.Words)
	}
	if after["version"] != before["version"] {
		t.Errorf("the schema version moved from %v to %v", before["version"], after["version"])
	}
}

func TestTheSchemaReadAnswersEverySignedInCallerAndNobodyElse(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	readOnly := apitest.MintPersonalToken(t, handler, "alice", "schema reader", []string{model.ScopeRead}).Token
	for _, caller := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"a person", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/schema", nil, "alice")},
		{"an agent", apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/schema", nil, "agent-token")},
		{"a read-only token", apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/schema", nil, readOnly)},
	} {
		apitest.WantStatus(t, caller.name+"'s read of the schema", caller.response, http.StatusOK)
	}
	for _, refused := range []struct {
		target, login, code string
		status              int
	}{
		{"/api/v2/schema", "", "NO_IDENTITY", http.StatusUnauthorized},
		{"/api/v2/schema?kind=lens", "alice", "QUERY_KEY_UNKNOWN", http.StatusBadRequest},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refused.target, nil, refused.login)
		if code, _ := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code {
			t.Errorf("GET %s as %q: %d %s, want %d %s", refused.target, refused.login, response.Code, response.Body.String(), refused.status, refused.code)
		}
	}
}
