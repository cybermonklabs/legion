package api

import (
	"testing"

	"github.com/google/uuid"
)

// The database refuses a row that a key check does not take, so a route that leaves such a row fails here.
func TestEveryKeyedRouteStoresItsWriteBesideTheKeyChecks(t *testing.T) {
	t.Parallel()
	for family, drives := range compatibilityDrives(t) {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			world := newCompatibilityWorld(t, true)
			for _, drive := range drives {
				if !keyedMethod(drive.route) {
					continue
				}
				t.Run(drive.name, func(t *testing.T) {
					sent, key := drive.setup(t, world.tour), uuid.NewString()
					world.server.awaitWork(t)
					response := world.server.serve(t, world.tour.request(t, drive.route, sent, key))
					world.server.awaitWork(t)
					if response.Code != drive.status {
						t.Fatalf("with an Idempotency-Key it answers %d %s, want %d", response.Code, cutBody(response.Body.String()), drive.status)
					}
					var stored int
					if err := world.tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil || stored != 1 {
						t.Errorf("it stored %d requests under its key (%v), want one", stored, err)
					}
				})
			}
		})
	}
}
