package main

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var judgingShares = flag.Int("judging-shares", 1, "number of judging targets sharing the added migrations")

// TestTheAddedMigrationsKeepTheirLocksInBounds is the job: it judges each forward migration that
// the change adds to the staged base.
func TestTheAddedMigrationsKeepTheirLocksInBounds(t *testing.T) {
	for share := range *judgingShares {
		t.Run(fmt.Sprintf("share_%d", share+1), func(t *testing.T) {
			ch, err := readChange(changeBase(t), store.Migrations())
			if err != nil {
				t.Fatal(err)
			}
			c := &checker{out: os.Stdout, share: share, shares: *judgingShares}
			if share < len(ch.Added) {
				c = testChecker(t, os.Stdout)
				c.share, c.shares = share, *judgingShares
			}
			passed, err := c.judgeChange(judgingContext(t), ch)
			switch {
			case err != nil:
				t.Fatalf("NOT OK: the job could not judge the change: %v", err)
			case !passed:
				t.Error("NOT OK: a migration that the change adds does not pass; packages/envoy/internal/dispatch/store/README.md gives each rule and its remedy")
			}
		})
	}
}
