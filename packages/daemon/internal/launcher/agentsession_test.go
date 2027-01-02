package launcher

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

// INFRA-9380: an actor's start whose role runs an agent program, as a controller whose agent program is Oh My
// Pi does, carries the session store's login, and the program reads it from the file that
// OMP_SESSION_SQL_DSN_FILE names, as a shim's start does. The launcher gives the login to the role-init that
// starts the program, which writes it at that file in the program's own memory filesystem. The control is a
// launcher that started the program's role-init with no login: it wrote no file, and the program's session
// store could not open.
func TestAnAgentProgramsRoleInitGetsTheSessionLoginOfItsStart(t *testing.T) {
	t.Parallel()
	fixed := t.TempDir()
	var launched []RoleInitConfig
	m := &manager{role: "tester", namespaced: true, private: t.TempDir(), guard: &pidGuard{}, log: &roleLog{}, requests: map[string]request{},
		cfg: Config{RolesDir: t.TempDir(), StopGrace: time.Second, roleFixedRoot: fixed,
			roleInitLaunch: func(cfg RoleInitConfig) ([]string, []string, error) {
				launched = append(launched, cfg)
				return []string{"/bin/true"}, nil, nil
			}}}
	const login = "postgres://legion_actor:agent-session-password@pooler.example:6432/legion_sessions?sslmode=verify-full&sslnegotiation=direct"
	file := filepath.Join(fixed, "session-store", "dsn")
	host := &agentHost{m: m, generation: 3, active: &child{generation: 3, agent: "/usr/local/bin/omp", sessionLogin: login, sessionFile: file}}
	process, write, read, err := host.start(agentrun.Command{
		Argv: []string{"/usr/local/bin/omp", "--mode", "acp"}, Environment: []string{ompsessions.DSNFileVariable + "=" + file},
	})
	if err != nil {
		t.Fatalf("start the agent program's process: %v", err)
	}
	t.Cleanup(func() {
		_, _ = write.Close(), read.Close()
		for _, held := range []*os.File{process.status, process.write, process.login} {
			if held != nil {
				_ = held.Close()
			}
		}
	})
	if len(launched) != 1 {
		t.Fatalf("the launcher built %d role-init commands for the agent program, want 1", len(launched))
	}
	if got := launched[0]; got.DSNFile != file || got.login != login {
		t.Fatalf("the agent program's role-init writes a login of %d bytes (the start's: %t) to %q; want the start's login at %s",
			len(got.login), got.login == login, got.DSNFile, file)
	}
	if process.login == nil {
		t.Fatal("the agent program's role-init is given no pipe of the login")
	}
	body, err := io.ReadAll(process.login)
	if err != nil || string(body) != login {
		t.Fatalf("the login pipe of the agent program's role-init holds %d bytes (the start's login: %t, %v)", len(body), string(body) == login, err)
	}
}
