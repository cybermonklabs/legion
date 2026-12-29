package natshold

import "time"

func WithEffectiveForTest(store Store, evaluate func(Row, time.Time) Effective) Store {
	store.effective = evaluate
	return store
}
