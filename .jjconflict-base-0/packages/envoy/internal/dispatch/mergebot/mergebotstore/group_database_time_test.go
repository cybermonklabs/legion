package mergebotstore_test

import (
	"strings"
	"testing"
	"time"
)

func TestNewJudgementRequiresItsDatabasePassAt(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	g := group(t, pool, "acme/widgets", day)
	g.Judgement = 1
	g.PassAt = time.Time{}
	if inserted, err := s.RecordGroup(t.Context(), g); err == nil || inserted || !strings.Contains(err.Error(), g.Repo) || !strings.Contains(err.Error(), "1") {
		t.Fatalf("new judgement with missing PassAt was not refused: inserted=%t error=%v", inserted, err)
	}
	if latest, err := s.LatestJudgement(t.Context(), g.Repo); err != nil || latest != 0 {
		t.Fatalf("invalid judgement advanced the marker: %d, %v", latest, err)
	}
}

func TestChangedRecheckUsesDatabaseTimeWithoutBackdatingTheCut(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first := group(t, pool, "acme/widgets", day)
	first.Judgement = 1
	if err := pool.QueryRow(t.Context(), `select clock_timestamp() - interval '10 minutes'`).Scan(&first.PassAt); err != nil {
		t.Fatal(err)
	}
	record(t, s, first)
	unchanged := first
	unchanged.ID = newID(t)
	unchanged.PassAt = first.PassAt.Add(time.Hour)
	if inserted, err := s.RecordGroup(t.Context(), unchanged); err != nil || inserted {
		t.Fatalf("unchanged recheck inserted=%t error=%v", inserted, err)
	}
	var cut, before, after time.Time
	if err := pool.QueryRow(t.Context(), `select clock_timestamp() - interval '5 minutes', clock_timestamp()`).Scan(&cut, &before); err != nil {
		t.Fatal(err)
	}
	changed := first
	changed.ID = newID(t)
	changed.BaseSHA = "rechecked base"
	// This stale timestamp must be ignored for a recheck of the held judgement.
	if inserted, err := s.RecordGroup(t.Context(), changed); err != nil || !inserted {
		t.Fatalf("changed recheck inserted=%t error=%v", inserted, err)
	}
	if err := pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	latest, held, err := s.LastGroup(t.Context(), first.Repo)
	if err != nil || !held || latest.Judgement != first.Judgement || latest.PassAt.Before(before) || latest.PassAt.After(after) {
		t.Fatalf("recheck was backdated or used a pod clock: %+v database bracket=[%v,%v] held=%t error=%v", latest, before, after, held, err)
	}
	atCut, held, err := s.GroupAtOrBefore(t.Context(), first.Repo, cut, nil, nil)
	if err != nil || !held || atCut.ID != first.ID {
		t.Fatalf("a later recheck changed the earlier comparison: %+v, %t, %v", atCut, held, err)
	}
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from merge_bot_groups where repo=$1`, first.Repo).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("unchanged recheck added a row: count=%d error=%v", rows, err)
	}
}
