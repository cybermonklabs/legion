package main

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const judgingShares = 4

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare1(t *testing.T) { judgeShare(t, 0) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare2(t *testing.T) { judgeShare(t, 1) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare3(t *testing.T) { judgeShare(t, 2) }

func TestTheAddedMigrationsKeepTheirLocksInBoundsShare4(t *testing.T) { judgeShare(t, 3) }

func judgeShare(t *testing.T, share int) {
	t.Helper()
	ch, err := readChange(changeBase(t), store.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	c := &checker{out: os.Stdout, share: share, shares: judgingShares}
	if share < len(ch.Added) {
		c = testChecker(t, os.Stdout)
		c.share, c.shares = share, judgingShares
	}
	passed, err := c.judgeChange(judgingContext(t), ch)
	switch {
	case err != nil:
		t.Fatalf("NOT OK: the job could not judge the change: %v", err)
	case !passed:
		t.Error("NOT OK: a migration that the change adds does not pass; packages/envoy/internal/dispatch/store/README.md gives each rule and its remedy")
	}
}
