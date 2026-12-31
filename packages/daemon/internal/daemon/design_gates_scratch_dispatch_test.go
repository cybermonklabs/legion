package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheMergeBotReadsTheGateStateThatTheDaemonPublishedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	before, err := client.IssueRow(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	database, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(context.Background()) })
	mergeBotReads := func(when string, want *bool) {
		t.Helper()
		var open *bool
		var stated bool
		if err := database.QueryRow(t.Context(), `select open, open_present from design_gate_publications where issue = $1`, issue).Scan(&open, &stated); err != nil {
			t.Fatalf("read the gate of %s %s: %v", issue, when, err)
		}
		if !stated || (open == nil) != (want == nil) || open != nil && *open != *want {
			t.Fatalf("the merge bot reads the gate %s as %s, stated %t; want %s", when, shownBool(open), stated, shownBool(want))
		}
	}
	gates := []issues.DesignGate{{Step: "spec", ArtifactID: before.PrimaryArtifactID, Holds: new(true)}}
	for _, step := range []struct {
		when string
		open *bool
	}{
		{"while its document waits for approval", new(false)},
		{"once its document is approved", new(true)},
		{"once the daemon no longer knows", nil},
		{"once a new version closed it again", new(false)},
	} {
		if err := client.PutDesignGates(t.Context(), issue, gates, step.open); err != nil {
			t.Fatalf("publish the gate %s: %v", step.when, err)
		}
		mergeBotReads(step.when, step.open)
	}
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"design_gates": gates, "design_gates_open": true}, nil, asPerson)
	mergeBotReads("after a person sent it open", new(false))

	after, err := client.IssueRow(t.Context(), issue)
	if err != nil || after.Title != before.Title || after.Status != before.Status || after.HandedOver != before.HandedOver {
		t.Fatalf("the issue after its gate's publications = %+v, %v; want nothing else changed of %+v", after, err, before)
	}
}

func shownBool(value *bool) string {
	switch {
	case value == nil:
		return "unknown"
	case *value:
		return "open"
	}
	return "closed"
}
