package driver

import (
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
	s := &session{d: &Driver{cfg: Config{ToolEnv: map[string]string{"DISPATCH_HOST": "omp"}}}, id: id}
	env := s.toolEnv()
	env["DISPATCH_SESSION_ID"] = "01a28f97-0939-70c3-b97b-68e606db41a3"
	s.ownSession(env)
	if got := env["DISPATCH_SESSION_ID"]; got != id.String() {
		t.Fatalf("DISPATCH_SESSION_ID = %q, want %q", got, id.String())
	}
}
