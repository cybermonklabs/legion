package agenthistory

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// legionProject is the Legion project token of a `legion.yaml` whose project is sjawhar/legion,
// whose issues are the Dispatch project LEGION's: a token built from the Dispatch project would
// read legion-legion-..., and fail every assertion below.
const legionProject = "sjawharlegion"

// backfillNow is the moment the boot's backfill of the history runs (Recorder.Restore).
var backfillNow = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

func token(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	tok, err := claim.NewToken(legionProject, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// ompHarness puts every role on Oh My Pi (Recorder.Harness).
func ompHarness(context.Context, string, claim.Role) runtime.Backend { return runtime.BackendOmp }

// logs is a logger's output, safe to read while the logger writes.
type logs struct{ testlog.Buffer }

// lines is every line holding each of fragments.
func (l *logs) lines(fragments ...string) []string {
	var found []string
	for _, line := range strings.Split(l.String(), "\n") {
		matched := line != ""
		for _, fragment := range fragments {
			matched = matched && strings.Contains(line, fragment)
		}
		if matched {
			found = append(found, line)
		}
	}
	return found
}

func (l *logs) logger() *slog.Logger { return slog.New(slog.NewTextHandler(l, nil)) }

func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_agenthistory_test", m.Run)) }

// migratedStore is a migrated clone opened as the daemon's store.
func migratedStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), testpg.Clone(t, "legion_agenthistory_test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// registerFirst records ses-registered as a registration, as a claim's registration before the
// boot's backfill would: the backfill must leave it as the registration wrote it.
func registerFirst(t *testing.T, st *store.Store) store.AgentConversation {
	t.Helper()
	registeredAt := backfillNow.Add(-time.Hour)
	row, err := st.RegisterConversation(context.Background(), store.AgentConversation{
		Session: "ses-registered", Project: legionProject, Issue: "LEGION-7", Role: claim.RoleTester, Token: token(t, "LEGION-7", claim.RoleTester),
		Harness: runtime.BackendOmp, Location: "/registered/where.jsonl", StartedAt: registeredAt, RecordedAt: registeredAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}
