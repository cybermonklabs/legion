package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A pull request whose words are unread is for a reader of every project alone, and says so by a key that no project has.
// Without that key a copy of its words is for each reader of the copy's own project.
func TestACopyKeepsTheKeyOfWhatOnlyAReaderOfEveryProjectReads(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	createTestProject(t, handler, "COPIED")
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"COPIED"}, Open: true})
	ctx = store.WithOwnerRules(ctx, "copy protection test", []store.OwnerRule{store.OwnerFindsCopiedProjects})
	for _, row := range []struct {
		name         string
		source, want []string
	}{
		{"a project and one that was removed", []string{"REMOVED", "COPIED"}, []string{"COPIED"}},
		{"a source for a reader of every project", []string{store.EveryProjectTarget, "COPIED"}, []string{"COPIED", store.EveryProjectTarget}},
		{"such a source without a project", []string{store.EveryProjectTarget}, []string{store.EveryProjectTarget}},
	} {
		protection := goingCopyProtection{projects: row.source}
		if got, err := protection.existingProjects(ctx, served.deps.Store.Pool); err != nil || !slices.Equal(got, row.want) {
			t.Errorf("%s: the copy keeps the projects %q (%v), want %q", row.name, got, err, row.want)
		}
	}
}
