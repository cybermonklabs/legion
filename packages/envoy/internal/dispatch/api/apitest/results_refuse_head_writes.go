//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RefuseHeadWrites makes the test's own database refuse every write of a pull_request_heads row of
// one pull request number.
func RefuseHeadWrites(t *testing.T, database *store.Store, number int) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_head_write() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of pull request %', new.number;
		end $$`,
		fmt.Sprintf(`create trigger refuse_head_write before insert or update on pull_request_heads
			for each row when (new.number = %d) execute function refuse_head_write()`, number),
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse the writes of pull request %d: %v", number, err)
		}
	}
}
