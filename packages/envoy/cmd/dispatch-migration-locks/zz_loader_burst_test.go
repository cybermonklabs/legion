package main

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func loaderBurstObserver(t *testing.T, tg *target) func(context.Context, *pgx.Conn, string, []int32, uint32) (observation, error) {
	t.Helper()
	set := controlBaseSet(t)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	fired := false
	seenShareOrStronger := false
	return func(ctx context.Context, conn *pgx.Conn, application string, pids []int32, droppedOID uint32) (observation, error) {
		poll, err := observe(ctx, conn, application, pids, droppedOID)
		if err != nil {
			return poll, err
		}
		consumed := time.Now()
		for _, row := range poll.Locks {
			if !row.Granted || row.LockType != "relation" {
				continue
			}
			owner, ok := tg.Catalog.owner(row.Relation)
			if !ok || owner.Name != "things" {
				continue
			}
			if !seenShareOrStronger && shareOrStronger(row.Mode) {
				seenShareOrStronger = true
				fmt.Printf("BURSTOBS kind=first_share_or_stronger mode=%s tx=%s sample_start=%s sample_end=%s sample_client=%s consumed=%s\n",
					row.Mode, row.Transaction,
					poll.Start.UTC().Format(time.RFC3339Nano),
					poll.End.UTC().Format(time.RFC3339Nano),
					poll.Client.UTC().Format(time.RFC3339Nano),
					consumed.UTC().Format(time.RFC3339Nano))
			}
			if !fired && row.Mode == "AccessExclusiveLock" {
				fired = true
				launched := time.Now()
				fmt.Printf("BURSTTRIGGER mode=%s tx=%s sample_start=%s sample_end=%s sample_client=%s consumed=%s launched=%s\n",
					row.Mode, row.Transaction,
					poll.Start.UTC().Format(time.RFC3339Nano),
					poll.End.UTC().Format(time.RFC3339Nano),
					poll.Client.UTC().Format(time.RFC3339Nano),
					consumed.UTC().Format(time.RFC3339Nano),
					launched.UTC().Format(time.RFC3339Nano))
				wg.Go(func() {
					entered := time.Now()
					fmt.Printf("BURSTLAUNCH launched=%s entered=%s\n",
						launched.UTC().Format(time.RFC3339Nano),
						entered.UTC().Format(time.RFC3339Nano))
					for i := 1; i <= 6; i++ {
						start := time.Now()
						migrations, loadErr := pgmigrate.LoadBuilt(set, "migrations")
						end := time.Now()
						errText := ""
						if loadErr != nil {
							errText = loadErr.Error()
						}
						fmt.Printf("BURSTREAD read=%d start=%s end=%s count=%d err=%q\n",
							i, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), len(migrations), errText)
					}
					fmt.Printf("BURSTDONE end=%s\n", time.Now().UTC().Format(time.RFC3339Nano))
				})
				break
			}
		}
		return poll, nil
	}
}
