//go:build !race

package api

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	privateListingExtraWalks = map[string]string{
		"unpaged":  listingTextsV1.keyedWalk.unpaged,
		"open":     listingTextsV1.keyedWalk.unpaged,
		"paged-v1": listingTextsV1.keyedWalk.paged,
		"paged-v2": listingTextsV2.keyedWalk.paged,
	}
}

func TestThePrioritiesReadAnswersWithinItsBoundWithAProjectPrivate(t *testing.T) {
	// Not parallel: it measures request latency on the database server's shared machine.
	privateReadStamp(t)
	database := privateReadFilledCorpus(t)
	privateReadMakePrivate(t, database)
	measurePrivatePriorities(t, database, "stored", priorityReadProjectsQuery, prioritySummaryProjectsQuery)
}

func TestAPriorityListAnswersWithinItsBoundWithAProjectPrivate(t *testing.T) {
	// Not parallel: it measures request latency on the database server's shared machine.
	privateReadStamp(t)
	database := privateReadFilledCorpus(t)
	project := privateReadMakePrivate(t, database)
	measurePrivateListings(t, database, false)
	if err := access.WriteWithBucket(context.Background(), database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, _, err := access.SetVisibility(context.Background(), tx, bucket, events.NewBroker(), project, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("make the largest project public for the listing control: %v", err)
	}
	measurePrivateListings(t, database, true)
}

func privateReadFilledCorpus(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenFrom(t, "the exact priorities read corpus with project copies filled", func(databaseURL string) error {
		if err := buildPrioritiesReadCorpus(t, databaseURL); err != nil {
			return err
		}
		ctx := context.Background()
		held, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer held.Pool.Close()
		if err := storetest.MakeCopiesActing(ctx, held, nil); err != nil {
			return err
		}
		privateReadMembershipFill(t, held)
		began := time.Now()
		rows, err := held.FillPriorityMemberProjects(ctx)
		if err != nil {
			return fmt.Errorf("fill priority member projects: %w", err)
		}
		fmt.Printf("private-read-measurement: fill=membership-projects rows=%d duration_ms=%.3f\n", rows, readMilliseconds(time.Since(began)))
		if done, err := held.PriorityMemberProjectsFillDone(ctx); err != nil || !done {
			return fmt.Errorf("priority member projects fill done=%t: %v", done, err)
		}
		settleSpeedCorpus(t, held)
		return nil
	})
	fmt.Println(readCorpusBuilt)
	readCorpusBuilt.hold(t)
	database = withJITOff(t, database)
	var reading bool
	if err := database.Pool.QueryRow(context.Background(), `select reading from public.rule_project_reading where singleton`).Scan(&reading); err != nil || !reading {
		t.Fatalf("before timing, copied-project reading=%t: %v", reading, err)
	}
	fmt.Printf("private-read-measurement: reading=%t machine=%s\n", reading, os.Getenv("DISPATCH_MEASUREMENT_MACHINE"))
	return database
}
