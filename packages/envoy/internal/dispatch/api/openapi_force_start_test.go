package api

import (
	"net/http"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestForceStartResponseSchemasKeepOutcomeArmsDistinct(t *testing.T) {
	t.Parallel()
	tree, _ := readOpenAPITreeOf(t, apiV2)
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	location := "https://dispatch.test/openapi"
	if err := compiler.AddResource(location, tree); err != nil {
		t.Fatal(err)
	}
	contract := &tourContract{location: location, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
	create := contract.schemaAt(t, "paths", "/api/v2/issues/{key}/force-start-requests", "post", "responses", "201", "content", "application/json", "schema")
	decision := contract.schemaAt(t, "paths", "/api/v2/issues/{key}/force-start-requests/{request_id}/state", "put", "responses", "200", "content", "application/json", "schema")
	recipients := map[string]any{"known": false, "items": []any{}, "event_ids": []any{float64(42)}}
	for _, row := range []struct {
		name   string
		state  string
		fields map[string]any
		valid  bool
	}{
		{"started", "started", nil, true},
		{"started generation", "started", map[string]any{"generation": float64(3)}, true},
		{"refused", "refused", map[string]any{"code": "DESIGN_GATE_CLOSED", "message": "design approval is required"}, true},
		{"pending", "pending", nil, true},
		{"started with write recipients", "started", map[string]any{"write_recipients": recipients}, true},
		{"refused with write recipients", "refused", map[string]any{"code": "DESIGN_GATE_CLOSED", "message": "design approval is required", "write_recipients": recipients}, true},
		{"pending with write recipients", "pending", map[string]any{"write_recipients": recipients}, true},
		{"refused without prerequisite", "refused", nil, false},
		{"refused without message", "refused", map[string]any{"code": "DESIGN_GATE_CLOSED"}, false},
		{"refused without code", "refused", map[string]any{"message": "design approval is required"}, false},
		{"empty prerequisite", "refused", map[string]any{"code": "", "message": ""}, false},
		{"started with refusal", "started", map[string]any{"code": "DESIGN_GATE_CLOSED", "message": "design approval is required"}, false},
		{"pending with outcome", "pending", map[string]any{"outcome": "started"}, false},
		{"pending with generation", "pending", map[string]any{"generation": float64(3)}, false},
		{"pending with refusal", "pending", map[string]any{"code": "EXPIRED", "message": "expired"}, false},
		{"unknown state", "acknowledged", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"request_id": "01234567-0000-4000-8000-000000000001", "issue": "CORE-1", "state": row.state}
			for key, value := range row.fields {
				body[key] = value
			}
			if err := create.Validate(body); (err == nil) != row.valid {
				t.Errorf("POST %d accepts %s = %t, want %t: %v", http.StatusCreated, row.name, err == nil, row.valid, err)
			}
			wantDecision := row.valid && row.state != "pending"
			if err := decision.Validate(body); (err == nil) != wantDecision {
				t.Errorf("PUT %d accepts %s = %t, want %t: %v", http.StatusOK, row.name, err == nil, wantDecision, err)
			}
		})
	}
}

func TestForceStartResponseSchemasDeclareRequestUUIDs(t *testing.T) {
	t.Parallel()
	read, _ := readOpenAPITreeOf(t, apiV2)
	tree, ok := read.(map[string]any)
	if !ok {
		t.Fatal("OpenAPI document is no object")
	}
	for _, name := range []string{"ForceStartRequest", "ForceStartResult", "ForceStartResponse", "ForceStartStarted", "ForceStartRefused", "ForceStartPending"} {
		field := openAPIAt(tree, "components", "schemas", name, "properties", "request_id")
		if field["type"] != "string" || field["format"] != "uuid" {
			t.Errorf("%s.request_id must declare a UUID string, got %v", name, field)
		}
	}
}
