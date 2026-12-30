package oauthwire_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestTheAnswerOverHTTPShowsThePathFieldsAloneAndOnlyWhereTheyAreSet(t *testing.T) {
	inProcess := oauthwire.Introspection{
		Active: true, Session: "ada-box-1",
		Path:    oauthwire.SessionPath{Path: "native", Problem: "program_too_old", Programs: []string{"legacy"}},
		Records: oauthwire.TokenRecords{Request: "example-request", Credential: "example-credential", SignIn: "example-sign-in", Registration: `["pod","example-pod","example-session"]`, Binding: "example-binding"},
	}
	asked := inProcess
	asked.StoredPath, asked.PathProblem, asked.PathInstall = "native", "program_too_old", "example-program 1.2.3 or later"
	unread := inProcess
	unread.StoredPath, unread.OnlyPath, unread.PathProblem = "unknown", "legacy", "try_again"
	neverMoved := inProcess
	neverMoved.StoredPath, neverMoved.StoredPathPlace = "legacy", new(int64(0))
	for _, row := range []struct {
		name   string
		answer oauthwire.Introspection
		want   string
	}{
		{"an answer that nobody asked the path of", inProcess, `{"active":true,"session":"ada-box-1"}`},
		{"an answer that was asked it", asked, `{"active":true,"session":"ada-box-1","envoy_stored_path":"native",` +
			`"envoy_path_problem":"program_too_old","envoy_path_install":"example-program 1.2.3 or later"}`},
		{"a path that could not be read", unread, `{"active":true,"session":"ada-box-1","envoy_stored_path":"unknown","envoy_only_path":"legacy","envoy_path_problem":"try_again"}`},
		{"a session that never moved", neverMoved, `{"active":true,"session":"ada-box-1","envoy_stored_path":"legacy","envoy_stored_path_place":0}`},
	} {
		raw, err := json.Marshal(row.answer)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got, want := decodeObject(t, raw), decodeObject(t, []byte(row.want)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s encodes as %s, want %s", row.name, raw, row.want)
		}
	}
}

func TestATokenWithoutThePathClaimsReadsAsOneThatWasToldNothing(t *testing.T) {
	read, err := oauthwire.ReadClaims(map[string]any{"session": "ada-box-1", "credential_id": "11111111-2222-4333-8444-555555555555", "example_later_claim": "example"})
	want := oauthwire.Claims{Session: "ada-box-1", CredentialID: "11111111-2222-4333-8444-555555555555"}
	if err != nil || !reflect.DeepEqual(read, want) {
		t.Fatalf("the claims of an older broker's token beside a later broker's claim read as %#v, %v; want %#v", read, err, want)
	}
}
