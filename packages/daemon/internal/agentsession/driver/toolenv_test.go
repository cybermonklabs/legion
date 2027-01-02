package driver

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestAToolWritesToDispatchAsItsOwnConversation(t *testing.T) {
	id := uuid.MustParse("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	for _, row := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"the host is set", map[string]string{"DISPATCH_HOST": "omp"}, id.String()},
		{"another session is named", map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "01a28f97-0939-70c3-b97b-68e606db41a3"}, id.String()},
		{"no host", map[string]string{"DISPATCH_SESSION_ID": "kept"}, "kept"},
		{"no env", nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := &session{d: &Driver{cfg: Config{ToolEnv: row.env}}, id: id}
			if got := s.toolEnv()["DISPATCH_SESSION_ID"]; got != row.want {
				t.Fatalf("DISPATCH_SESSION_ID = %q, want %q", got, row.want)
			}
		})
	}
}

func TestASecretNamesNoOtherConversation(t *testing.T) {
	id := uuid.MustParse("0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b")
	other := "01a28f97-0939-70c3-b97b-68e606db41a3"
	for _, row := range []struct {
		name       string
		env        map[string]string
		want       string
		wantSecret []string
	}{
		{"the host is set", map[string]string{"DISPATCH_HOST": "omp"}, id.String(), []string{"CRED"}},
		{"no host", nil, other, []string{"CRED", "DISPATCH_SESSION_ID"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			secrets := map[string]string{"CRED": "private", "DISPATCH_SESSION_ID": other}
			s := &session{d: &Driver{cfg: Config{ToolEnv: row.env, ToolSecrets: secrets}}, id: id}
			env, secret := s.runEnv()
			if got := env["DISPATCH_SESSION_ID"]; got != row.want {
				t.Fatalf("DISPATCH_SESSION_ID = %q, want %q", got, row.want)
			}
			if env["CRED"] != "private" || !slices.Equal(secret, row.wantSecret) {
				t.Fatalf("CRED = %q and the secret names are %v, want the secret and %v", env["CRED"], secret, row.wantSecret)
			}
		})
	}
}
