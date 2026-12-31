package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// At the start of a rate window the roster reads GitHub's rate limit through the first selected
// admission's repository, and through the next repository when that repository's token or rate
// read fails. So one repository that the App can no longer read does not stop the grades of the
// others: on each of three rosters over six admissions in two repositories, the readable
// repository's rows get their tickets and their tip reads, and only the first roster reads the
// rate.
func TestOrdinaryGradeRosterReadsTheRateThroughTheNextRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// gone is the repository whose token and rate read fail, or 0 for none.
		gone      int64
		ticketed  int
		reads     int
		rateReads map[int64]int
	}{
		{name: "every repository readable", ticketed: 6, reads: 6, rateReads: map[int64]int{42: 1}},
		{name: "repository 42 no longer readable", gone: 42, ticketed: 3, reads: 3, rateReads: map[int64]int{42: 1, 43: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			rateReads := map[int64]int{}
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.RepositoryToken = func(_ context.Context, _, repositoryID int64) (string, string, error) {
					if repositoryID == tc.gone {
						return "", "", errors.New("installation token request failed")
					}
					return transportToken, rosterRepository(repositoryID), nil
				}
				sources.ReadRate = func(_ context.Context, installationID, repositoryID int64) (store.OrdinaryGradeRateReading, error) {
					mu.Lock()
					rateReads[repositoryID]++
					mu.Unlock()
					if repositoryID == tc.gone {
						return store.OrdinaryGradeRateReading{}, errors.New("rate reading needs that repository's token")
					}
					now := time.Now().UTC().Add(-time.Second)
					return store.OrdinaryGradeRateReading{InstallationID: installationID, Remaining: 9000, ObservedAt: now,
						ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)}, nil
				}
			})
			f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-time.Hour), 6)
			for roster := 1; roster <= 3; roster++ {
				before := len(f.callsSince(0))
				out := f.do(t, http.MethodGet, rosterInstalls, nil)
				var answer OrdinaryGradeRoster
				if out.Code != http.StatusOK || json.Unmarshal(out.Body.Bytes(), &answer) != nil {
					t.Fatalf("roster %d = %d %s; want 200", roster, out.Code, out.Body)
				}
				ticketed := 0
				for _, row := range answer.Rows {
					if row.ReadID == "" {
						continue
					}
					ticketed++
					if row.Install.RepositoryID == tc.gone {
						t.Errorf("roster %d gave run %s of unreadable repository %d a ticket", roster, row.Install.RunUUID, tc.gone)
					}
				}
				if ticketed != tc.ticketed {
					t.Errorf("roster %d: %d of %d rows have a ticket; want %d", roster, ticketed, len(answer.Rows), tc.ticketed)
				}
				calls := f.callsSince(before)
				if len(calls) != tc.reads {
					t.Errorf("roster %d made %d GitHub reads %v; want %d", roster, len(calls), calls, tc.reads)
				}
				for _, call := range calls {
					if tc.gone == 42 && !strings.HasPrefix(call, "/repos/example/second/git/ref/heads/") {
						t.Errorf("roster %d read %s; want only the tips of repository 43", roster, call)
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !maps.Equal(rateReads, tc.rateReads) {
				t.Errorf("rate reads by repository over three rosters = %v; want %v: the first roster seeds the window", rateReads, tc.rateReads)
			}
		})
	}
}
