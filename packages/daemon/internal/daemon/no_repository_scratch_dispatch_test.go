package daemon

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A daemon boots and serves for a project with no default repository and no repository mapping.
// The daemon reads no mapping from Dispatch. It uses the repository Dispatch resolves for each
// issue and prepares only repositories its records name. A new project has no records.
//
// The test runs the real Dispatch built from this checkout, which serves no repository mapping
// route. If boot tried to read a mapping, Dispatch would answer 404 and the daemon would stop
// before it serves.
func TestADaemonBootsAndServesForAProjectWithNoRepository(t *testing.T) {
	t.Parallel()
	t.Run("the real Dispatch, a project with no repository", func(t *testing.T) {
		// The NATS server is taken first: testnats.URL empties it of every stream, and Dispatch
		// reconciles ENVOY_NOTIFICATIONS on it on its first connection.
		natsURL := testnats.URL(t)
		baseURL, token := startScratchDispatchWithNATS(t, natsURL)
		cfg := workflowConfig(t, natsURL)
		// Dispatch takes a project key of at most ten characters; workflowConfig's is longer.
		cfg.Project = "N" + randomSuffix(t)[:9]
		cfg.Projects = map[string]config.Project{cfg.Project: {}}
		cfg.PostgresDSN = blockersDatabase(t)
		cfg.DispatchURL = baseURL
		if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
			t.Fatalf("write the scratch Dispatch bearer: %v", err)
		}
		// Create the project without a default repository, so Dispatch resolves no repository for it.
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "No repository"}, nil)
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = blockersGitHub(t)
		servesWithNoRepository(t, startDaemon(t, cfg, o))
	})
}

// servesWithNoRepository waits for d to answer /readyz 200 and requires its state to list no
// repository: a project with no record names none.
func servesWithNoRepository(t *testing.T, d *daemon) {
	t.Helper()
	if !testwait.Holds(testwait.Bounded(t, 30*time.Second, 10*time.Second), 20*time.Millisecond, func() bool {
		status, _ := d.request(http.MethodGet, "/readyz", nil, false)
		return status == http.StatusOK
	}) {
		status, body := d.request(http.MethodGet, "/readyz", nil, false)
		t.Fatalf("GET /readyz = %d %s, want 200: the daemon serves a project with no repository", status, body)
	}
	state, _ := settled(t, d, "answer its own state", func(api.State) bool { return true })
	if len(state.Repositories.Live) != 0 {
		t.Fatalf("the state's repositories.live = %+v, want none: no record names a repository", state.Repositories.Live)
	}
}
