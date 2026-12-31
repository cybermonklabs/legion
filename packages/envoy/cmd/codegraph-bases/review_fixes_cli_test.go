package main

import (
	"net/http"
	"strings"
	"testing"
)

// TestReviewFixesLagUnreadableLineControl fails if lag, after a refused read of
// central's index, does not give exactly one line equal to the index-unreadable
// reason naming that index object, adds other text to that reason, or stops
// measuring west, whose index it read.
func TestReviewFixesLagUnreadableLineControl(t *testing.T) {
	t.Run("refused_index_read", func(t *testing.T) {
		store := newLagWithdrawalStore(t)
		store.index(t, "central", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		store.index(t, "west", nil, lagWithdrawalOlder, lagWithdrawalNewest)
		key := lagWithdrawalKey{lagWithdrawalBuckets["central"], lagWithdrawalIndexName(t), ""}
		wrap := func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+key.bucket+"/o/") == key.object && r.URL.Query().Get("alt") == "media" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"error":{"code":403,"message":"storage permission denied"}}`))
					return
				}
				next.ServeHTTP(w, r)
			})
		}
		lines, err := indexReadLagSample(t, store, wrap)
		if err != nil {
			lines = append(lines, strings.Split(err.Error(), "\n")...)
		}
		want := "index-unreadable: gs://" + key.bucket + "/" + key.object
		count := 0
		for _, line := range lines {
			switch {
			case line == want:
				count++
			case strings.Contains(line, "index-unreadable"):
				t.Errorf("lag line %q holds index-unreadable with other text, want only %q", line, want)
			}
		}
		if count != 1 {
			t.Errorf("lag gave %d lines %q, want exactly 1:\n%s", count, want, strings.Join(lines, "\n"))
		}
		if got := lagWithdrawalGeneration(t, lines, "west"); got != lagWithdrawalNewest {
			t.Errorf("lag in west measured generation %s, want %s:\n%s", got, lagWithdrawalNewest, strings.Join(lines, "\n"))
		}
	})
}
