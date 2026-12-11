package daemon

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var retiredRecencyBackfill = regexp.MustCompile(`(?m)^\s*select token, updated_at from claims where retired and updated_at >= now\(\) - interval '([0-9]+) days';$`)

func checkRetiredRecencyWindow(sql string, want time.Duration) error {
	matches := retiredRecencyBackfill.FindAllStringSubmatch(sql, -1)
	if len(matches) != 1 {
		return fmt.Errorf("found %d inclusive retired-recency backfills, want one", len(matches))
	}
	days, err := strconv.ParseInt(matches[0][1], 10, 64)
	if err != nil || days <= 0 || days > int64((1<<63-1)/int64(24*time.Hour)) {
		return fmt.Errorf("invalid backfill interval %q", matches[0][1])
	}
	got := time.Duration(days) * 24 * time.Hour
	if got != want {
		return fmt.Errorf("backfill interval %s, want %s", got, want)
	}
	return nil
}

func TestRetiredRecencyBackfillCoversPublicationWindowAndClockMargin(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Name == "20261211122808_retired_claim_recency.up.sql" {
			if sql != "" {
				t.Fatal("the retired-recency migration was found twice")
			}
			sql = migration.SQL
		}
	}
	if sql == "" {
		t.Fatal("the retired-recency migration was not embedded")
	}
	const clockMargin = 24 * time.Hour
	want := roleHoldersPublishWindow + clockMargin
	if err := checkRetiredRecencyWindow(sql, want); err != nil {
		t.Fatal(err)
	}
	for _, mutant := range []string{
		strings.Replace(sql, "interval '8 days'", "interval '7 days'", 1),
		strings.Replace(sql, "updated_at >= now()", "updated_at > now()", 1),
	} {
		if err := checkRetiredRecencyWindow(mutant, want); err == nil {
			t.Error("an incorrect or exclusive backfill interval passed")
		}
	}
}
