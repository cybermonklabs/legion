package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
)

func TestRefusalNamesTheCodeOfACodedBodyAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		body string
		want string
	}{
		{"coded", `{"code":"ISSUE_CHANGED","error":"Dispatch refused the status write"}`, "the daemon answered 409 Conflict (ISSUE_CHANGED): Dispatch refused the status write"},
		{"sentence only", `{"error":"resume refused: the claim is launching"}`, "the daemon answered 409 Conflict: resume refused: the claim is launching"},
		{"not JSON", "upstream connect error\n", "the daemon answered 409 Conflict: upstream connect error"},
		{"not the coded shape", `{"code":"ISSUE_CHANGED","error":7}`, `the daemon answered 409 Conflict: {"code":"ISSUE_CHANGED","error":7}`},
		{"empty", "", "the daemon answered 409 Conflict"},
	} {
		if got := clicmd.Refusal(http.StatusConflict, []byte(row.body)); got != row.want {
			t.Errorf("%s: clicmd.Refusal(409, %q) = %q, want %q", row.name, row.body, got, row.want)
		}
	}
}
