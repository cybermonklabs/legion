package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// Raw JSON keeps the acceptance check runnable against a reader without sub or act fields.
func delegationShapeAnswer(jkt string) map[string]any {
	return map[string]any{
		"active":        true,
		"sub":           "ses_delegated",
		"session":       "ses_delegated",
		"person":        "ada@example.com",
		"act":           map[string]any{"sub": "legion-daemon:ACME"},
		"project_scope": "delegated",
		"projects":      []string{"ACME"},
		"scope":         "",
		"exp":           time.Now().Add(10 * time.Minute).Unix(),
		"client_id":     ciphertoken.ExchangeClientID,
		"jkt":           jkt,
		"valid_for":     8,
	}
}

func delegationShapeJSON(t *testing.T, answer map[string]any) string {
	t.Helper()
	body, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the hand-checked delegation introspection: %v", err)
	}
	return string(body)
}

// An absent opt-in must reach the semantic acceptance assertion on the old build, not skip it.
func serveDelegationShape(options *ciphertoken.Options) {
	field := reflect.ValueOf(options).Elem().FieldByName("ServesDelegation")
	if field.IsValid() && field.Kind() == reflect.Bool {
		field.SetBool(true)
	}
}

func requireDelegationShapeCaller(t *testing.T, got, want ciphertoken.Caller, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("the exact delegated profile was refused: %v", err)
		return
	}
	fields := reflect.ValueOf(&want).Elem()
	delegated, acting := fields.FieldByName("Delegated"), fields.FieldByName("ActingSession")
	if !delegated.IsValid() || delegated.Kind() != reflect.Bool || !acting.IsValid() || acting.Kind() != reflect.String {
		t.Error("an accepted delegation must expose Delegated and ActingSession on its caller")
		return
	}
	delegated.SetBool(true)
	acting.SetString("legion-daemon:ACME")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegated caller = %+v, want %+v", got, want)
	}
}

func requireDelegationShapeRefusal(t *testing.T, operation string, got ciphertoken.Caller, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || !reflect.DeepEqual(got, ciphertoken.Caller{}) {
		t.Errorf("%s = %+v, %v; want no caller and %v", operation, got, err, want)
	}
}

func TestDelegationTokenShape(t *testing.T) {
	caller := newSigner(t)
	person := ciphertoken.Caller{Session: "ses_delegated", Person: "ada@example.com", Projects: []string{"ACME"}, ProjectScope: "named"}
	service := ciphertoken.Caller{Session: "ses_delegated", Service: "system:serviceaccount:example-agents:worker", Projects: []string{"ACME"}, ProjectScope: "named"}
	profiles := []struct {
		name string
		want ciphertoken.Caller
	}{
		{name: "person", want: person},
		{name: "service", want: service},
	}
	answerFor := func(profile string) map[string]any {
		answer := delegationShapeAnswer(caller.jkt)
		if profile == "service" {
			delete(answer, "person")
			answer["service"] = "system:serviceaccount:example-agents:worker"
		}
		return answer
	}

	for _, mode := range []string{"without_opt_in", "other_limited_opt_ins"} {
		t.Run(mode, func(t *testing.T) {
			rig := newRig(t, func(options *ciphertoken.Options) {
				if mode == "other_limited_opt_ins" {
					options.ServesReadOnly, options.ServesResults, options.ServesApproveOnly = true, true, true
				}
			})
			for _, profile := range profiles {
				t.Run(profile.name, func(t *testing.T) {
					token := "delegation-shape-" + profile.name
					rig.broker.SaysRaw(token, delegationShapeJSON(t, answerFor(profile.name)))
					got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
					requireDelegationShapeRefusal(t, "Verify", got, err, ciphertoken.ErrNotASession)
					got, _, err = rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
					requireDelegationShapeRefusal(t, "LiveUntil", got, err, ciphertoken.ErrNotASession)
				})
			}
		})
	}

	t.Run("SessionCaller", func(t *testing.T) {
		for _, profile := range profiles {
			t.Run(profile.name, func(t *testing.T) {
				var answer ciphertoken.Introspection
				if err := json.Unmarshal([]byte(delegationShapeJSON(t, answerFor(profile.name))), &answer); err != nil {
					t.Fatalf("decode the exact delegation introspection: %v", err)
				}
				got, err := ciphertoken.SessionCaller(answer)
				requireDelegationShapeRefusal(t, "SessionCaller", got, err, ciphertoken.ErrNotASession)
			})
		}
	})

	t.Run("serves_delegation", func(t *testing.T) {
		rig := newRig(t, serveDelegationShape)
		for _, profile := range profiles {
			t.Run(profile.name, func(t *testing.T) {
				token := "delegation-shape-" + profile.name
				rig.broker.SaysRaw(token, delegationShapeJSON(t, answerFor(profile.name)))
				got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				requireDelegationShapeCaller(t, got, profile.want, err)
				got, _, err = rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
				requireDelegationShapeCaller(t, got, profile.want, err)
			})
		}
		t.Run("omitted_empty_oauth_scope", func(t *testing.T) {
			answer := delegationShapeAnswer(caller.jkt)
			delete(answer, "scope")
			const token = "delegation-shape-no-oauth-scope"
			rig.broker.SaysRaw(token, delegationShapeJSON(t, answer))
			got, err := decides(t, rig, caller, token)
			requireDelegationShapeCaller(t, got, person, err)
		})

		rows := []struct {
			name      string
			set       map[string]any
			omit      string
			malformed bool
			wantErr   error
		}{
			{name: "missing_sub", omit: "sub"},
			{name: "null_sub", set: map[string]any{"sub": nil}},
			{name: "empty_sub", set: map[string]any{"sub": ""}},
			{name: "different_sub", set: map[string]any{"sub": "ses_someone_else"}},
			{name: "malformed_sub", set: map[string]any{"sub": 42}, malformed: true},
			{name: "missing_session", omit: "session"},
			{name: "null_session", set: map[string]any{"session": nil}},
			{name: "empty_session", set: map[string]any{"session": ""}},
			{name: "different_session", set: map[string]any{"session": "ses_someone_else"}},
			{name: "malformed_session", set: map[string]any{"session": []string{"ses_delegated"}}, malformed: true},
			{name: "missing_act", omit: "act"},
			{name: "null_act", set: map[string]any{"act": nil}},
			{name: "empty_act", set: map[string]any{"act": map[string]any{}}},
			{name: "empty_act_sub", set: map[string]any{"act": map[string]any{"sub": ""}}},
			{name: "null_act_sub", set: map[string]any{"act": map[string]any{"sub": nil}}},
			{name: "malformed_act_sub", set: map[string]any{"act": map[string]any{"sub": 42}}, malformed: true},
			{name: "string_act", set: map[string]any{"act": "legion-daemon:ACME"}, malformed: true},
			{name: "array_act", set: map[string]any{"act": []any{map[string]any{"sub": "legion-daemon:ACME"}}}, malformed: true},
			{name: "non_daemon_act", set: map[string]any{"act": map[string]any{"sub": "ses_another_agent"}}},
			{name: "daemon_without_project", set: map[string]any{"act": map[string]any{"sub": "legion-daemon:"}}},
			{name: "another_daemon_project", set: map[string]any{"act": map[string]any{"sub": "legion-daemon:OTHER"}}},
			{name: "nested_actor_chain", set: map[string]any{"act": map[string]any{"sub": "legion-daemon:ACME", "act": map[string]any{"sub": "legion-daemon:OTHER"}}}},
			{name: "empty_nested_actor_chain", set: map[string]any{"act": map[string]any{"sub": "legion-daemon:ACME", "act": map[string]any{}}}},
			{name: "missing_project_scope", omit: "project_scope"},
			{name: "empty_project_scope", set: map[string]any{"project_scope": ""}},
			{name: "mixed_project_scope", set: map[string]any{"project_scope": "delegated named"}},
			{name: "missing_projects", omit: "projects"},
			{name: "null_projects", set: map[string]any{"projects": nil}},
			{name: "empty_projects", set: map[string]any{"projects": []string{}}},
			{name: "different_project", set: map[string]any{"projects": []string{"OTHER"}}},
			{name: "extra_project", set: map[string]any{"projects": []string{"ACME", "OTHER"}}},
			{name: "duplicate_project", set: map[string]any{"projects": []string{"ACME", "ACME"}}},
			{name: "empty_project", set: map[string]any{"projects": []string{""}, "act": map[string]any{"sub": "legion-daemon:"}}},
			{name: "malformed_projects", set: map[string]any{"projects": "ACME"}, malformed: true},
			{name: "cut", set: map[string]any{"as_of": "2026-10-01T00:00:00.000000Z"}},
			{name: "malformed_cut", set: map[string]any{"as_of": "not-a-time"}},
			{name: "ci_run", set: map[string]any{"ci": resultsRun()}},
			{name: "empty_ci_run", set: map[string]any{"ci": map[string]any{}}},
			{name: "sign_in", set: map[string]any{"sign_in": "example-sign-in"}},
			{name: "person_and_service", set: map[string]any{"service": "system:serviceaccount:example-agents:worker"}},
			{name: "no_person_or_service", omit: "person"},
			{name: "blank_person", set: map[string]any{"person": " \t "}},
			{name: "malformed_person", set: map[string]any{"person": 42}, malformed: true},
			{name: "missing_client", omit: "client_id"},
			{name: "another_client", set: map[string]any{"client_id": "agent-secrets-helper"}},
			{name: "missing_key", omit: "jkt", wantErr: ciphertoken.ErrKeyMismatch},
			{name: "empty_key", set: map[string]any{"jkt": ""}, wantErr: ciphertoken.ErrKeyMismatch},
			{name: "inactive", set: map[string]any{"active": false}, wantErr: ciphertoken.ErrNotActive},
		}
		for _, scope := range []string{"read", "person", "approve", "results", "p0", "legion-status", "issue-create", "dispatch", "machine", "dispatch.write", "delegated", "read approve", "delegated delegated"} {
			rows = append(rows, struct {
				name      string
				set       map[string]any
				omit      string
				malformed bool
				wantErr   error
			}{name: "oauth_scope_" + scope, set: map[string]any{"scope": scope}})
		}
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				answer := delegationShapeAnswer(caller.jkt)
				for key, value := range row.set {
					answer[key] = value
				}
				delete(answer, row.omit)
				token := "delegation-shape-" + row.name
				rig.broker.SaysRaw(token, delegationShapeJSON(t, answer))
				wantErr := row.wantErr
				if wantErr == nil {
					wantErr = ciphertoken.ErrNotASession
				}
				check := func(operation string, got ciphertoken.Caller, err error) {
					t.Helper()
					if row.malformed && errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
						if !reflect.DeepEqual(got, ciphertoken.Caller{}) {
							t.Errorf("%s returned a caller for an unreadable introspection", operation)
						}
						return
					}
					requireDelegationShapeRefusal(t, operation, got, err, wantErr)
				}
				got, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
				check("Verify", got, err)
				got, _, err = rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
				check("LiveUntil", got, err)
			})
		}

		t.Run("ordinary_controls", func(t *testing.T) {
			named := liveToken(caller.jkt, time.Hour)
			named.Person, named.Projects, named.Scope = "ada@example.com", []string{"ACME"}, ""
			machinePerson := liveToken(caller.jkt, time.Hour)
			machinePerson.Person, machinePerson.ProjectScope, machinePerson.Projects, machinePerson.Scope = "ada@example.com", "person", nil, "person approve"
			machinePerson.Machine = "example-machine@example.iam.gserviceaccount.com"
			for _, row := range []struct {
				name   string
				answer ciphertoken.Introspection
				want   ciphertoken.Caller
			}{
				{name: "named_person", answer: named, want: ciphertoken.Caller{Session: "ses_a1b2c3", Person: "ada@example.com", Projects: []string{"ACME"}, ProjectScope: "named"}},
				{name: "named_service", answer: jobToken(caller.jkt, time.Hour, "named", "ACME"), want: ciphertoken.Caller{Session: "ses_job", Service: jobService, Projects: []string{"ACME"}, ProjectScope: "named"}},
				{name: "person_machine_trade", answer: machinePerson, want: ciphertoken.Caller{Session: "ses_a1b2c3", Person: "ada@example.com", ProjectScope: "person", Approve: true}},
			} {
				t.Run(row.name, func(t *testing.T) {
					token := "delegation-ordinary-control-" + row.name
					rig.broker.Says(token, row.answer)
					got, err := decides(t, rig, caller, token)
					if err != nil || !reflect.DeepEqual(got, row.want) {
						t.Errorf("ordinary caller = %+v, %v; want %+v, nil", got, err, row.want)
					}
				})
			}
		})
	})

	t.Run("proof_and_expiry", func(t *testing.T) {
		rig := newRig(t, serveDelegationShape)
		t.Run("different_key", func(t *testing.T) {
			const token = "delegation-proof-key"
			rig.broker.SaysRaw(token, delegationShapeJSON(t, delegationShapeAnswer(caller.jkt)))
			if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
				t.Fatalf("the bound-key control was refused: %v", err)
			}
			got, err := rig.verifier.Verify(t.Context(), newSigner(t).at(resourcePath, token))
			requireDelegationShapeRefusal(t, "Verify another key", got, err, ciphertoken.ErrKeyMismatch)
		})
		t.Run("spent_proof", func(t *testing.T) {
			const token = "delegation-proof-replay"
			rig.broker.SaysRaw(token, delegationShapeJSON(t, delegationShapeAnswer(caller.jkt)))
			request := caller.at(resourcePath, token)
			if _, err := rig.verifier.Verify(t.Context(), request); err != nil {
				t.Fatalf("the fresh-proof control was refused: %v", err)
			}
			got, err := rig.verifier.Verify(t.Context(), request)
			requireDelegationShapeRefusal(t, "Verify spent proof", got, err, ciphertoken.ErrProofInvalid)
		})
		t.Run("expiry_bounds_cached_answer", func(t *testing.T) {
			const token = "delegation-cache-expiry"
			answer := delegationShapeAnswer(caller.jkt)
			answer["exp"] = rig.clock.now().Add(2 * time.Second).Unix()
			// The broker counts an answer's validity no later than a second before the token
			// expires, and the verifier holds a kept answer to that validity alone.
			answer["valid_for"] = 1
			rig.broker.SaysRaw(token, delegationShapeJSON(t, answer))
			if _, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); err != nil {
				t.Fatalf("the unexpired control was refused: %v", err)
			}
			answer["active"] = false
			rig.broker.SaysRaw(token, delegationShapeJSON(t, answer))
			rig.clock.advance(3 * time.Second)
			got, _, err := rig.verifier.LiveUntil(t.Context(), caller.at(resourcePath, token))
			requireDelegationShapeRefusal(t, "LiveUntil after expiry", got, err, ciphertoken.ErrNotActive)
		})
	})
}
