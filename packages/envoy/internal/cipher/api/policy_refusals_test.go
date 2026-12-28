package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policywrite"
)

// policyRefusalStatuses is the status this route answers each of the write path's refusal codes
// with. It is the same list writePolicyError switches on, read back, so a code added to one and
// not the other fails here as well as in the generated reference's own check.
var policyRefusalStatuses = map[string]int{
	"POLICY_INVALID":                  http.StatusBadRequest,
	"POLICY_REVISION_INPUT":           http.StatusBadRequest,
	"POLICY_AUTHOR_UNKNOWN":           http.StatusForbidden,
	"POLICY_BROWSER_SESSION_REQUIRED": http.StatusForbidden,
	"POLICY_NOT_ADMINISTERED":         http.StatusForbidden,
	"POLICY_NOT_AUTHOR":               http.StatusForbidden,
	"POLICY_SESSION_LOGIN_DIFFERS":    http.StatusForbidden,
	"POLICY_REVISION_NOT_FOUND":       http.StatusNotFound,
	"POLICY_CHANGE_NOT_PENDING":       http.StatusConflict,
	"POLICY_CONFIGURATION_MOVED":      http.StatusConflict,
	"POLICY_NO_CHANGE":                http.StatusConflict,
	"POLICY_NOT_CONVERTED":            http.StatusConflict,
	"POLICY_OWNERS_WAITING":           http.StatusConflict,
	"POLICY_REPORT_STALE":             http.StatusConflict,
	"POLICY_GROUP_UNREAD":             http.StatusServiceUnavailable,
}

func policyAnswer(t *testing.T, err error) (int, policyRefusal) {
	t.Helper()
	w := httptest.NewRecorder()
	writePolicyError(w, "answer the policy change", err)
	var body policyRefusal
	if decoded := json.Unmarshal(w.Body.Bytes(), &body); decoded != nil {
		t.Fatalf("the refusal's body is not readable: %v\n%s", decoded, w.Body.Bytes())
	}
	return w.Code, body
}

// TestPolicyRefusalsAnswerTheirCodeStatusAndItems holds each refusal of the write path to the
// answer its caller reads: the status of its code, the code itself, the write path's own words,
// and the problems and items the refusal names. The control is the last case, an unknown code,
// which must answer 500 and name no policy code: without it a route that answered 500 to
// everything would pass every case above.
func TestPolicyRefusalsAnswerTheirCodeStatusAndItems(t *testing.T) {
	t.Parallel()
	problems := []policywrite.Problem{{Item: "policy team/x", Reason: "policy-invalid", Detail: "it does not parse"}}
	items := []string{"credential WIDGETS_APP"}
	for code, status := range policyRefusalStatuses {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			refusal := &policywrite.Refusal{Status: status, Code: code, Detail: "the write path's own words", Problems: problems, Items: items}
			got, body := policyAnswer(t, refusal)
			if got != status || body.Code != code || body.Error != "the write path's own words" {
				t.Fatalf("%s answered %d %+v, want %d with its own code and words", code, got, body, status)
			}
			if !slices.Equal(body.Items, items) || len(body.Problems) != 1 || body.Problems[0] != problems[0] {
				t.Fatalf("%s answered problems %+v and items %v, want the refusal's own", code, body.Problems, body.Items)
			}
		})
	}

	t.Run("a refusal naming neither", func(t *testing.T) {
		t.Parallel()
		got, body := policyAnswer(t, &policywrite.Refusal{Status: http.StatusConflict, Code: "POLICY_NO_CHANGE", Detail: "nothing to do"})
		if got != http.StatusConflict || len(body.Problems) != 0 || len(body.Items) != 0 {
			t.Fatalf("a refusal naming no problem and no item answered %d %+v, want neither field in its body", got, body)
		}
		if raw := policyRawBody(t, &policywrite.Refusal{Status: http.StatusConflict, Code: "POLICY_NO_CHANGE", Detail: "nothing to do"}); raw["problems"] != nil || raw["items"] != nil {
			t.Fatalf("a refusal naming no problem and no item answered %v, want the body the broker answered before: code and error alone", raw)
		}
	})

	t.Run("a code this route does not name", func(t *testing.T) {
		t.Parallel()
		got, body := policyAnswer(t, &policywrite.Refusal{Status: http.StatusConflict, Code: "POLICY_INVENTED", Detail: "a code the write path added"})
		if got != http.StatusInternalServerError || body.Code == "POLICY_INVENTED" {
			t.Fatalf("a code this route does not name answered %d %+v; want 500 and no policy code, so the reference can never miss one a caller reads", got, body)
		}
	})
}

func policyRawBody(t *testing.T, err error) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	writePolicyError(w, "answer the policy change", err)
	var raw map[string]any
	if decoded := json.Unmarshal(w.Body.Bytes(), &raw); decoded != nil {
		t.Fatalf("the refusal's body is not readable: %v", decoded)
	}
	return raw
}

// TestPolicyAnswersKeepTheirBytes holds the policy routes' answers to the exact JSON their own
// types marshal to. The route names policyfile.File and policyfile.Change under local aliases so
// the generated reference can document them; an alias names the same type, and this reads the
// bytes back to show it. The control is the second half: a value of another shape marshals to
// other bytes, so a comparison that passed on anything would fail here.
func TestPolicyAnswersKeepTheirBytes(t *testing.T) {
	t.Parallel()
	file := policyfile.File{
		Format:   "cipher-policy/1",
		Revision: "412",
		Policies: []policyfile.Policy{{ID: "team/widgets", Text: `permit (principal, action, resource);`}},
		Remove:   policyfile.Remove{Credentials: []string{"WIDGETS_APP"}},
	}
	change := policyfile.Change{
		ID: uuid.MustParse("0b3e2f10-0000-4000-8000-000000000009"), State: "pending", Author: "ada@example.com",
		Via: "command", BaseRevision: 412, File: file, ReportHash: "sha256:abc",
		Report: json.RawMessage(`{"counts":{}}`), ConfirmURL: "https://cipher.example/policy/changes/0b3e2f10",
		OwnersWaiting: []string{"group:eng@example.com"},
	}

	var answeredFile policyFileResponse = file
	var answeredChange policyChangeResponse = change
	for _, c := range []struct {
		name   string
		status int
		answer any
		want   any
	}{
		{"the policy file", http.StatusOK, answeredFile, file},
		{"a change proposed", http.StatusCreated, answeredChange, change},
		{"a change read", http.StatusOK, answeredChange, change},
	} {
		w := httptest.NewRecorder()
		writeJSON(w, c.status, c.answer)
		want, err := json.Marshal(c.want)
		if err != nil {
			t.Fatal(err)
		}
		if w.Code != c.status || w.Body.String() != string(want)+"\n" {
			t.Fatalf("%s answered %d %s, want %d %s", c.name, w.Code, w.Body.String(), c.status, want)
		}
	}

	w := httptest.NewRecorder()
	writeJSON(w, http.StatusOK, policyfile.File{Format: "cipher-policy/1"})
	if other, err := json.Marshal(file); err != nil || w.Body.String() == string(other)+"\n" {
		t.Fatalf("the control, a file of another shape, answered the same bytes as %s; this comparison cannot fail", other)
	}
}
