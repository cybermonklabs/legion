//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func init() {
	for _, name := range []string{"fresh-201", "new-recovery", "empty-refusal", "historical-answer", "historical-recovery", "session-id-fallback-guard"} {
		registerR4Case(r4Case{
			Name: "broadcast-title/" + name, PRow: "P11", DRows: []string{"D20", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedBroadcast(t, h, name) },
		})
	}
}

func r4PreparedRegister(t *testing.T, s *r4PreparedStack, sessionID string, fields map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{
		"session_id": sessionID, "dir": "/work/r4", "host": "r4-machine", "title": "R4 session",
		"topics": []string{"notifications.agent." + sessionID}, "capabilities": []string{"aside"},
		"delivery": map[string]bool{"consumer": true},
	}
	for key, value := range fields {
		body[key] = value
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/interests/subscribe"), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, string(encoded))
	if ans.status != http.StatusOK {
		t.Fatalf("native registration refused: status=%d response_sha=%s", ans.status, r4PreparedDigest(string(ans.body)))
	}
	var registered map[string]any
	if err := json.Unmarshal(ans.body, &registered); err != nil {
		t.Fatal(err)
	}
	return registered
}

func r4PreparedListenerRead(t *testing.T, s *r4PreparedStack, path string) httpAnswer {
	t.Helper()
	return doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Listener.url(path), "",
		http.Header{"Authorization": {"Bearer " + idRefListenerAPIToken}}, "")
}

func r4PreparedJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func r4PreparedExcludedTitle(t *testing.T, body []byte) string {
	t.Helper()
	var read struct {
		Excluded []struct {
			Title string `json:"title"`
		} `json:"excluded"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Excluded) != 1 {
		t.Fatalf("excluded count=%d, want 1", len(read.Excluded))
	}
	return read.Excluded[0].Title
}

func r4PreparedKeySnapshot(t *testing.T, s *r4PreparedStack, key string) string {
	t.Helper()
	var row string
	if err := s.Pool.QueryRow(context.Background(), `select row_to_json(k)::text from request_keys k where idempotency_key=$1`, key).Scan(&row); err != nil {
		t.Fatalf("read request key snapshot: %v", err)
	}
	return row
}

func r4PreparedBroadcast(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	if strings.HasPrefix(name, "historical-") {
		if roles.Base == nil {
			t.Fatal("historical broadcast fixture requires an actual B producer")
		}
		base := r4PreparedStart(t, h, *roles.Base, r4PreparedStackOptions{Listener: true, Label: name})
		r4PreparedRegister(t, base, "r4p-bc-ok", nil)
		r4PreparedRegister(t, base, "r4p-bc-no", map[string]any{"title": "R4HISTA\rR4HISTB", "capabilities": []string{"btw"}})
		body := r4PreparedJSON(t, map[string]any{"body": "R4 historical broadcast", "delivery": "aside", "session_ids": []string{"r4p-bc-ok", "r4p-bc-no"}})
		key := "r4p-broadcast-" + name
		first := base.call(t, credPersonalPerson, http.MethodPost, "/api/v2/broadcasts", body, http.Header{"Idempotency-Key": {key}})
		if first.status != http.StatusCreated {
			t.Fatalf("B broadcast status=%d", first.status)
		}
		title := r4PreparedExcludedTitle(t, first.body)
		if !r4PreparedHoldsLoneCR(title) {
			t.Fatal("B historical broadcast title fixture holds no lone CR")
		}
		if name == "historical-recovery" {
			if _, err := base.Pool.Exec(context.Background(), `update request_keys set status=null,headers=null,response=null,leased_at=now()-interval '1 hour' where idempotency_key=$1`, key); err != nil {
				t.Fatal(err)
			}
		}
		before := r4PreparedKeySnapshot(t, base, key)
		head := r4PreparedStart(t, h, roles.Head, r4PreparedStackOptions{Peer: base, Label: name + "-head"})
		for _, prefer := range []string{"", "return=representation"} {
			header := http.Header{"Idempotency-Key": {key}}
			if prefer != "" {
				header.Set("Prefer", prefer)
			}
			replay := head.call(t, credPersonalPerson, http.MethodPost, "/api/v2/broadcasts", body, header)
			if replay.status != http.StatusCreated {
				t.Errorf("historical broadcast replay status=%d", replay.status)
				continue
			}
			if got := r4PreparedExcludedTitle(t, replay.body); got != title {
				t.Errorf("historical broadcast exclusion title changed: got %s want %s", r4PreparedShape(got), r4PreparedShape(title))
			}
		}
		after := r4PreparedKeySnapshot(t, base, key)
		if name == "historical-answer" && before != after {
			t.Error("historical kept request-key row changed during replay")
		}
		return
	}

	run := func(role r4PreparedRole) map[string]string {
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: true, Label: "broadcast-" + name})
		defer s.stop(t)
		out := map[string]string{}
		titles := []string{"R4BCTITLEA\rR4BCTITLEB", "R4BCPLAIN", "R4BCLF\nTAIL", "R4BCCRLF\r\nTAIL", "R4BCMIX\r\r\nTAIL", `R4BCLIT\rTAIL`}
		if name == "session-id-fallback-guard" {
			titles = []string{""}
		}
		for index, title := range titles {
			okID, noID := fmt.Sprintf("r4p-bc-ok-%d", index), fmt.Sprintf("r4p-bc-no-%d", index)
			r4PreparedRegister(t, s, okID, nil)
			r4PreparedRegister(t, s, noID, map[string]any{"title": title, "capabilities": []string{"btw"}})
			ids := []string{okID, noID}
			if name == "empty-refusal" || name == "session-id-fallback-guard" {
				ids = []string{noID}
			}
			key := fmt.Sprintf("r4p-bc-%s-%d", name, index)
			body := r4PreparedJSON(t, map[string]any{"body": "R4 broadcast fixture", "delivery": "aside", "session_ids": ids})
			answer := s.call(t, credPersonalPerson, http.MethodPost, "/api/v2/broadcasts", body, http.Header{"Idempotency-Key": {key}})
			if name == "empty-refusal" || name == "session-id-fallback-guard" {
				if answer.status != http.StatusBadRequest || answer.code() != "BROADCAST_EMPTY" {
					t.Fatalf("%s broadcast empty status=%d code=%s", role.Name, answer.status, answer.code())
				}
				var refusal struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(answer.body, &refusal); err != nil {
					t.Fatal(err)
				}
				out[fmt.Sprint(index)] = refusal.Error
				if name == "session-id-fallback-guard" && !strings.Contains(refusal.Error, noID) {
					t.Error("empty-title fallback lost exact session ID")
				}
			} else {
				if answer.status != http.StatusCreated {
					t.Fatalf("%s broadcast create status=%d code=%s", role.Name, answer.status, answer.code())
				}
				out[fmt.Sprint(index)] = r4PreparedExcludedTitle(t, answer.body)
				var recovery []byte
				if err := s.Pool.QueryRow(context.Background(), `select recovery from request_keys where idempotency_key=$1`, key).Scan(&recovery); err != nil {
					t.Fatal(err)
				}
				if got := r4PreparedExcludedTitle(t, recovery); got != out[fmt.Sprint(index)] {
					t.Error("new recovery exclusion title differs from first response")
				}
				if name == "new-recovery" {
					if _, err := s.Pool.Exec(context.Background(), `update request_keys set status=null,headers=null,response=null,leased_at=now()-interval '1 hour' where idempotency_key=$1`, key); err != nil {
						t.Fatal(err)
					}
					// The resume reads the listener for the owed recipients, so a changed title is what
					// tells a replay of the saved exclusion from one prepared again from a fresh read.
					r4PreparedRegister(t, s, noID, map[string]any{"title": "R4 replacement title", "capabilities": []string{"btw"}})
					replay := s.call(t, credPersonalPerson, http.MethodPost, "/api/v2/broadcasts", body, http.Header{"Idempotency-Key": {key}})
					if replay.status != http.StatusCreated {
						t.Fatalf("new recovery replay status=%d", replay.status)
					}
					if got := r4PreparedExcludedTitle(t, replay.body); got != out[fmt.Sprint(index)] {
						t.Error("new recovery re-prepared its saved title")
					}
					r4PreparedRegister(t, s, noID, map[string]any{"title": title, "capabilities": []string{"btw"}})
				}
			}
			storedListener := r4PreparedListenerRead(t, s, "/v1/registry/"+url.PathEscape(noID))
			if storedListener.status != http.StatusOK {
				t.Fatalf("native registry read status=%d", storedListener.status)
			}
			var native struct {
				Title string `json:"title"`
			}
			if err := json.Unmarshal(storedListener.body, &native); err != nil {
				t.Fatal(err)
			}
			if name != "session-id-fallback-guard" && native.Title != title {
				t.Error("broadcast changed native listener title")
			}
		}
		if name == "session-id-fallback-guard" {
			key := "r4p-bc-invalid-id"
			body := r4PreparedJSON(t, map[string]any{"body": "R4 bad id", "delivery": "aside", "session_ids": []string{"R4BCIDA\rR4BCIDB"}})
			ans := s.call(t, credPersonalPerson, http.MethodPost, "/api/v2/broadcasts", body, http.Header{"Idempotency-Key": {key}})
			if role.Name != "B" && role.Name != "W" {
				if ans.status != http.StatusBadRequest || ans.code() != "BROADCAST_INPUT" {
					t.Errorf("invalid session_ids must be refused before claim: status=%d code=%s", ans.status, ans.code())
				}
				var count int
				if err := s.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key=$1`, key).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Errorf("invalid session_ids claimed %d request-key rows", count)
				}
			}
		}
		return out
	}
	if roles.Warning != nil {
		run(*roles.Warning)
	}
	var base map[string]string
	if roles.Base != nil {
		base = run(*roles.Base)
	}
	head := run(roles.Head)
	for index, got := range head {
		if base == nil {
			if r4PreparedHoldsLoneCR(got) {
				t.Error("new broadcast title contains lone CR")
			}
			continue
		}
		if name == "session-id-fallback-guard" {
			r4PreparedRequireSame(t, "broadcast fallback", base[index], got)
		} else if index == "0" || index == "4" {
			r4PreparedRequirePrepared(t, "broadcast title", base[index], got)
		} else {
			r4PreparedRequireSame(t, "broadcast title control", base[index], got)
		}
	}
}
