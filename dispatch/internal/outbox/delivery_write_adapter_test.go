package outbox

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func deliveryWriteEvents(t *testing.T, database *store.Store, written []model.Event) map[int64][3]string {
	t.Helper()
	found := map[int64][3]string{}
	for _, event := range written {
		var value [3]string
		if err := database.Pool.QueryRow(t.Context(), `select xmin::text, ctid::text, to_jsonb(e)::text from events e where id = $1`, event.ID).Scan(&value[0], &value[1], &value[2]); err != nil {
			t.Fatal(err)
		}
		found[event.ID] = value
	}
	return found
}

func deliveryWriteAssertEvents(t *testing.T, database *store.Store, before map[int64][3]string, written []model.Event) {
	t.Helper()
	if after := deliveryWriteEvents(t, database, written); !reflect.DeepEqual(after, before) {
		t.Fatalf("a delivery changed a committed event's xmin, ctid or value: before=%v after=%v", before, after)
	}
}
