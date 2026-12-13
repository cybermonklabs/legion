package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func closingRegressionConfirmers() map[string]string {
	return map[string]string{
		"session-watch": "system:serviceaccount:closing-regression:watch",
		"store-fence":   "system:serviceaccount:closing-regression:fence",
	}
}

func stageClosingRegressionProofs(t *testing.T, database *store.Store, key string, confirmers map[string]string) {
	t.Helper()
	for stopper, subject := range confirmers {
		if _, err := database.Pool.Exec(t.Context(), `insert into project_closing_confirmations(project_key,stopper,closing_since,confirmed_by)
   select key,$2,closing_since,$3 from projects where key=$1 and closing_since is not null
   on conflict(project_key,stopper) do update set closing_since=excluded.closing_since,confirmed_by=excluded.confirmed_by,confirmed_at=statement_timestamp()`, key, stopper, subject); err != nil {
			t.Fatal(err)
		}
	}
}

func answerClosingRegressionFence(t *testing.T, w http.ResponseWriter, r *http.Request, unavailable bool) bool {
	t.Helper()
	if r.Method != "POST" || r.URL.Path != "/v1/admin/closing-fences" {
		return false
	}
	if r.Header.Get("Authorization") != "Bearer "+credentialTestAccountToken {
		t.Error("fence did not present Dispatch's account bearer")
	}
	if unavailable {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	var input struct {
		Project string    `json:"project"`
		Since   time.Time `json:"closing_since"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		t.Error(err)
		w.WriteHeader(400)
		return true
	}
	WriteJSON(w, 200, map[string]any{"project": input.Project, "closing_since": input.Since, "fenced_at": time.Now().UTC(), "daemon_listed": false})
	return true
}
