package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func issueLabels(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	var labels []string
	if err := database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatalf("read the issue's labels: %v", err)
	}
	return labels
}

func TestLegionAndALookAlikeLabelAreTwoLabels(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	t.Run("the daemon adds legion to an issue that carries LEG\u0130ON", func(t *testing.T) {
		issue := rig.issue(t, []string{"LEG\u0130ON"}, "", "in_progress")
		added := rig.credential(t, legionDaemonToken).send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels_add": []string{"legion"},
		})
		if added.Code != http.StatusOK {
			t.Fatalf("add legion to %s with the daemon's broker token: status=%d body=%s, want 200",
				issue, added.Code, added.Body.String())
		}
		labels := issueLabels(t, rig.database, issue)
		if want := []string{"LEG\u0130ON", "legion"}; !slices.Equal(labels, want) {
			t.Fatalf("%s after legion was added: labels %q, want %q", issue, labels, want)
		}
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the read of %s: %v", issue, err)
		}
		defer tx.Rollback(t.Context())
		if managed, err := legionManagedStatus(t.Context(), tx, issue); err != nil || !managed {
			t.Errorf("%s carries legion: legionManagedStatus = %t, %v, want a Legion issue", issue, managed, err)
		}
	})
	t.Run("\u00c4 and \u00e4 are one label", func(t *testing.T) {
		issue := rig.issue(t, []string{"\u00c4", "\u00e4"}, "", "")
		if got, want := issueLabels(t, rig.database, issue), []string{"\u00c4"}; !slices.Equal(got, want) {
			t.Errorf("%s made with the labels \u00c4 and \u00e4: labels %q, want %q", issue, got, want)
		}
	})
	t.Run("a person writes legion and LEG\u0130ON", func(t *testing.T) {
		issue := rig.issue(t, nil, "", "")
		written := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels": []string{"legion", "LEG\u0130ON"},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the labels legion and LEG\u0130ON on %s as a person: status=%d body=%s, want 200",
				issue, written.Code, written.Body.String())
		}
		if got, want := issueLabels(t, rig.database, issue), []string{"legion", "LEG\u0130ON"}; !slices.Equal(got, want) {
			t.Errorf("%s after the person's write: labels %q, want %q", issue, got, want)
		}
	})
}
