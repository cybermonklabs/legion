package main

// The INFRA-7307 tester's served drive of the daemon's notice route under the fence. Scratch: never
// committed.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestZZTesterNoticeRoute raises P's fence to 2 and posts a daemon's notice to
// POST /api/v2/issues/{key}/notice-comments. At P/1, with no Legion-Epoch and at P/3 it is refused and
// stores nothing, not even a row of its key, with the daemon's own token and with a token of the same
// session that lacks legion-status. The new leader's repeat of a refused notice under the same key at
// P/2 is stored, and its second repeat stores no other.
func TestZZTesterNoticeRoute(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	const narrow = "the-served-daemon-token-without-legion-status"
	answer := servedDaemonAnswer(s.daemon.JKT(), P)
	answer.Scope = "dispatch.write"
	s.broker.Says(narrow, answer)
	p.createProject(t, P, "Tester's project "+P)
	issue, _ := p.createIssueIn(t, P, "Tester: an issue the daemon posts notices on", "Body.\n")
	s.raise(t, P, 2)
	path := "/api/v2/issues/" + issue + "/notice-comments"
	body := func(row int) string {
		return tJSON(t, map[string]any{"actor": servedDaemonActor(P), "body": fmt.Sprintf("A notice of the tester, row %d.\n\n<!-- legion-outbox:%d -->", row, row)})
	}
	post := func(token string, row int, key, epoch string) httpAnswer {
		signed := s.daemon.Signed(t, http.MethodPost, servedFenceOrigin+path, token)
		header := http.Header{}
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
		header.Set("Idempotency-Key", key)
		if epoch != "" {
			header.Set(contracts.LegionEpochHeader, epoch)
		}
		return p.send(t, http.MethodPost, path, body(row), header)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := s.database.Pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	stored := func(row int) int {
		return count(`select count(*) from comments where issue_key = $1 and body like $2`, issue, fmt.Sprintf("%%<!-- legion-outbox:%d -->%%", row))
	}
	keyRows := func(key string) int {
		return count(`select count(*) from request_keys where idempotency_key = $1`, key)
	}

	tokens := map[string]string{"own token": servedDaemonToken(P), "token without legion-status": narrow}
	row := 40
	for _, name := range slices.Sorted(maps.Keys(tokens)) {
		row++
		first := row
		if live := post(tokens[name], first, fmt.Sprintf("tester-notice-%d", first), P+"/2"); live.status != http.StatusCreated || stored(first) != 1 {
			t.Fatalf("INCONCLUSIVE %s: a notice at the fence answered %s and stored %d comments, want 201 and 1", name, live, stored(first))
		}
		before := tSettled(t, s.database)
		var refused []int
		for _, sent := range []struct{ label, epoch, code string }{
			{"P/1", P + "/1", "STALE_EPOCH"}, {"no header", "", "STALE_EPOCH"}, {"P/3", P + "/3", "EPOCH_NOT_RAISED"},
		} {
			row++
			key := fmt.Sprintf("tester-notice-%d", row)
			got := post(tokens[name], row, key, sent.epoch)
			judged, _, detail := tDiff(before, tSnap(t, s.database))
			ok := got.status == http.StatusConflict && got.code() == sent.code && len(judged) == 0 && stored(row) == 0 && keyRows(key) == 0
			t.Logf("OBS %s at %s -> %d %s judged-changed %v comments %d key rows %d ok=%v", name, sent.label, got.status, got.code(), judged, stored(row), keyRows(key), ok)
			if !ok {
				t.Errorf("FAIL %s: a notice at %s answered %s, want 409 %s with nothing stored; judged tables %v, comments %d, key rows %d\n%s",
					name, sent.label, got, sent.code, judged, stored(row), keyRows(key), detail)
			}
			refused = append(refused, row)
		}
		again := refused[0]
		key := fmt.Sprintf("tester-notice-%d", again)
		ids := map[string]bool{}
		for repeat := range 2 {
			got := post(tokens[name], again, key, P+"/2")
			var comment struct {
				ID string `json:"id"`
			}
			err := json.Unmarshal(got.body, &comment)
			ids[comment.ID] = true
			t.Logf("OBS %s: the new leader's send %d under the refused key -> %d id %s comments %d", name, repeat+1, got.status, comment.ID, stored(again))
			if err != nil || got.status != http.StatusCreated || stored(again) != 1 || comment.ID == "" || len(ids) != 1 {
				t.Errorf("FAIL %s: the new leader's send %d of the refused notice answered %s (%v), with %d comments and ids %v, want 201 and one comment", name, repeat+1, got, err, stored(again), ids)
			}
		}
	}
}
