package store

import "testing"

func TestAPublishedKeyIsKeptForSevenDays(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	keys := map[string]string{
		"a notice's":      "legion-outbox:7:1797000000000000",
		"an update ask's": "legion-update-ask:legion-infra-infra-12-architect:7:1797000000000000",
	}
	for _, age := range []struct {
		hours int
		kept  bool
	}{{167, true}, {169, false}} {
		for whose, key := range keys {
			if err := KeepPublishedNoticeKey(t.Context(), st.Pool(), key); err != nil {
				t.Fatalf("keep %s key: %v", whose, err)
			}
		}
		if _, err := st.Pool().Exec(t.Context(), "update processed_events set processed_at = now() - make_interval(hours => $1)", age.hours); err != nil {
			t.Fatalf("make the keys %d hours old: %v", age.hours, err)
		}
		if err := KeepPublishedNoticeKey(t.Context(), st.Pool(), "legion-outbox:8:1797000000000000"); err != nil {
			t.Fatalf("keep a later key: %v", err)
		}
		for whose, key := range keys {
			if kept, err := PublishedNoticeKeyKept(t.Context(), st.Pool(), key); err != nil || kept != age.kept {
				t.Errorf("%s key is kept %d hours after its send: %t (%v), want %t", whose, age.hours, kept, err, age.kept)
			}
		}
	}
}
