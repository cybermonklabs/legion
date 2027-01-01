package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestABucketTakesNoWriteOfAKeyThatItsGuardRefuses(t *testing.T) {
	t.Parallel()
	_, base := leaderReadBucket(t, "kv_guarded_writes")
	value := []byte("written")
	revised := func(_ uint64, err error) error { return err }
	writes := map[string]struct {
		free bool
		do   func(ctx context.Context, kv KeyValue, key string, last uint64) error
	}{
		"Put": {do: func(_ context.Context, kv KeyValue, key string, _ uint64) error { return revised(kv.Put(key, value)) }},
		"PutString": {do: func(_ context.Context, kv KeyValue, key string, _ uint64) error {
			return revised(kv.PutString(key, string(value)))
		}},
		"PutWithin": {do: func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			return revised(kv.PutWithin(ctx, key, value))
		}},
		"Create": {free: true, do: func(_ context.Context, kv KeyValue, key string, _ uint64) error {
			return revised(kv.Create(key, value))
		}},
		"CreateWithin": {free: true, do: func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			return revised(kv.CreateWithin(ctx, key, value))
		}},
		"Update": {do: func(_ context.Context, kv KeyValue, key string, last uint64) error {
			return revised(kv.Update(key, value, last))
		}},
		"UpdateWithin": {do: func(ctx context.Context, kv KeyValue, key string, last uint64) error {
			return revised(kv.UpdateWithin(ctx, key, value, last))
		}},
		"Delete": {do: func(_ context.Context, kv KeyValue, key string, last uint64) error {
			return kv.Delete(key, nats.LastRevision(last))
		}},
		"DeleteWithin": {do: func(ctx context.Context, kv KeyValue, key string, _ uint64) error { return kv.DeleteWithin(ctx, key) }},
		"DeleteWithHeader": {do: func(ctx context.Context, kv KeyValue, key string, last uint64) error {
			return kv.DeleteWithHeader(ctx, key, last, nil)
		}},
		"DeleteAt": {do: func(ctx context.Context, kv KeyValue, key string, last uint64) error {
			return revised(kv.DeleteAt(ctx, key, last))
		}},
		"DeleteAtRead": {do: func(ctx context.Context, kv KeyValue, key string, _ uint64) error {
			_, err := kv.DeleteAtRead(ctx, key)
			return err
		}},
		"Purge": {do: func(_ context.Context, kv KeyValue, key string, _ uint64) error { return kv.Purge(key) }},
	}
	asksNoGuard := []string{"CreateConfirmedByServer", "DeleteThrough"}
	named, methods := regexp.MustCompile(`^(Put|Create|Update|Delete|Purge)`), reflect.TypeFor[KeyValue]()
	for i := range methods.NumMethod() {
		if name := methods.Method(i).Name; named.MatchString(name) && !slices.Contains(asksNoGuard, name) {
			if _, known := writes[name]; !known {
				t.Errorf("KeyValue.%s has the name of a write and no row here, so nothing shows that it asks the guard", name)
			}
		}
	}

	refusal := errors.New("another program serves this key")
	for name, write := range writes {
		for _, counted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, its sends counted %t", name, counted), func(t *testing.T) {
				t.Parallel()
				ctx, key, kv := testwait.Context(t), fmt.Sprintf("%s.%t", name, counted), base
				if counted {
					kv = kv.CountingSends(&sentCount{})
				}
				var held uint64
				if !write.free {
					var err error
					if held, err = base.Put(key, []byte("held")); err != nil {
						t.Fatal(err)
					}
				}
				if err := write.do(ctx, kv.WithKeyGuard(func(string) error { return refusal }), key, held); !errors.Is(err, refusal) {
					t.Errorf("the refused write answered %v, want the guard's refusal", err)
				}
				if now, err := base.LastRevisionFromLeader(ctx, key); err != nil || now != held {
					t.Fatalf("the refused write moved the key from revision %d to %d (%v)", held, now, err)
				}
				if err := write.do(ctx, kv.WithKeyGuard(func(string) error { return nil }), key, held); err != nil {
					t.Errorf("the write that the guard allows answered %v", err)
				}
				if now, err := base.LastRevisionFromLeader(ctx, key); err != nil || now <= held {
					t.Errorf("the write that the guard allows left the key at revision %d of %d (%v)", now, held, err)
				}
			})
		}
	}
}
