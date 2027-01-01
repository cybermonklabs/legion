//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type referenceTargetsRoute struct {
	Path, Members string
}

var ReferenceTargetsRoutes = []referenceTargetsRoute{
	{Path: "/api/v1/reference-targets", Members: "targets"},
	{Path: "/api/v2/reference-targets", Members: "items"},
}

func (route referenceTargetsRoute) Target(references ...string) string {
	query := url.Values{}
	for _, reference := range references {
		query.Add("ref", reference)
	}
	return route.Path + "?" + query.Encode()
}

func (route referenceTargetsRoute) Read(t *testing.T, handler http.Handler, references []string, options apitest.ListReadOptions) (*httptest.ResponseRecorder, []displaymodel.ReferenceTarget, []map[string]json.RawMessage) {
	t.Helper()
	response := ListRead(t, handler, route.Target(references...), options)
	if response.Code != http.StatusOK {
		return response, nil, nil
	}
	held, present := apitest.DecodeBody[map[string]json.RawMessage](t, response)[route.Members]
	if !present {
		t.Fatalf("GET %s answered no %s: %s", route.Path, route.Members, response.Body.String())
	}
	var members []displaymodel.ReferenceTarget
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal(held, &members); err != nil {
		t.Fatalf("decode the %s of GET %s: %v: %s", route.Members, route.Path, err, held)
	}
	if err := json.Unmarshal(held, &keys); err != nil {
		t.Fatalf("decode the keys of the %s of GET %s: %v: %s", route.Members, route.Path, err, held)
	}
	if len(members) != len(references) {
		t.Fatalf("GET %s answered %d members for %d references: %s", route.Path, len(members), len(references), held)
	}
	return response, members, keys
}
