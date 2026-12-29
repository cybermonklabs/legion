package api

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// plantOn reports whether the comma list in B_ROUTES_PLANT names the plant. Scratch only.
func plantOn(name string) bool {
	// Scratch: DP-tmpl-prose is on in this commit, for a hosted run.
	return name == "DP-tmpl-prose" || strings.Contains(","+os.Getenv("B_ROUTES_PLANT")+",", ","+name+",")
}

func plantSkip(name string) int {
	if plantOn(name) {
		return 1
	}
	return 0
}

func plantPick(name string, planted, clean func(*testing.T)) func(*testing.T) {
	if plantOn(name) {
		return planted
	}
	return clean
}

// plantDelayedWrite starts a writer the server does not register: after B_ROUTES_PLANT_DELAY
// (1.5s unset) it deletes nothing from session_owners through the world's traced pool, on a
// context no request marks, as an unregistered server worker would.
func plantDelayedWrite(t *testing.T, w *driveWorld, after string) {
	delay := 1500 * time.Millisecond
	if raw := os.Getenv("B_ROUTES_PLANT_DELAY"); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			t.Fatalf("PLANT: B_ROUTES_PLANT_DELAY: %v", err)
		}
		delay = parsed
	}
	pool := w.rig.database.Pool
	t.Logf("PLANT: an unregistered writer deletes from session_owners %v after %s", delay, after)
	go func() {
		time.Sleep(delay)
		_, err := pool.Exec(context.Background(), `delete from session_owners where false`)
		fmt.Fprintf(os.Stderr, "PLANT: the delayed write %v after %s: %v\n", delay, after, err)
	}()
}

// plantRow reports whether DP-delay-row is on and name is the row B_ROUTES_PLANT_ROW names.
func plantRow(name string) bool {
	return plantOn("DP-delay-row") && name == os.Getenv("B_ROUTES_PLANT_ROW")
}

// plantDropRoute leaves the first route out of the server's list of the routes it mounts.
func plantDropRoute(t *testing.T, routes []apiRoute) []apiRoute {
	if !plantOn("SP-mount") {
		return routes
	}
	t.Logf("PLANT: the server's list leaves out %s %s, which it mounts", routes[0].Method, routes[0].Pattern)
	return routes[1:]
}

// plantStoredTrees runs read, which reads a text no tree of the store holds, and holds the plant
// to the read's tree being stored before the template is cloned: it waits for the server's
// detached tree stores before and after the read, and wants more trees after than before.
func plantStoredTrees(t *testing.T, w *driveWorld, read func()) {
	count := func() int {
		if err := w.rig.served.detached.WaitContext(t.Context()); err != nil {
			t.Fatalf("PLANT: wait for the detached tree stores: %v", err)
		}
		var trees int
		if err := w.raw.Pool.QueryRow(context.Background(), `select count(*) from text_trees`).Scan(&trees); err != nil {
			t.Fatalf("PLANT: count the stored trees: %v", err)
		}
		return trees
	}
	before := count()
	read()
	if after := count(); after <= before {
		t.Fatalf("PLANT: the read stored no tree: %d trees before it, %d after", before, after)
	} else {
		t.Logf("PLANT: the read stored %d trees before the template is cloned", after-before)
	}
}

// plantFreshRoster sets the route roster to expire an hour from now, so the pre-check's read finds
// it fresh: the roster's own expiry is 5 seconds (routeRosterTTL), so leaving it alone is no plant.
func plantFreshRoster(t *testing.T, w *driveWorld) {
	tag, err := w.raw.Pool.Exec(context.Background(), `update route_roster set expires_at = now() + interval '1 hour'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("PLANT: make the route roster fresh: %v, %d rows", err, tag.RowsAffected())
	}
	t.Logf("PLANT: the pre-check reads a roster that is fresh for an hour")
}

func init() {
	if plants := os.Getenv("B_ROUTES_PLANT"); plants != "" {
		fmt.Fprintf(os.Stderr, "PLANT: B_ROUTES_PLANT=%s\n", plants)
	}
	if plantOn("SP-leak") {
		delete(sightKnownLeaks, "GET /api/v1/issues/{key}")
		delete(sightKnownLeaks, "GET /api/v2/issues/{key}/map")
	}
	if plantOn("SP-blind") {
		reason := sightBlindExempt["GET /api/v2/merge-bot/groups"]
		delete(sightBlindExempt, "GET /api/v2/merge-bot/groups")
		sightBlindExempt["GET /api/v2/merge-bot/groups-PLANT"] = reason
	}
}
