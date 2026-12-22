//go:build !outbox_fence_integration

package outboxread_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_outboxread_test", m.Run))
}

func addRow(t *testing.T, tx pgx.Tx, kind string, payload string) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'LEGION-208', $2::jsonb, 0, now(), '') returning id`, kind, payload).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestLockReadableRefusesToRunWithNoDecoder(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_NO_OUTBOX_DECODER") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLockReadableRefusesToRunWithNoDecoder$")
		cmd.Env = append(os.Environ(), "LEGION_TEST_NO_OUTBOX_DECODER=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("isolated no-decoder test: %v\n%s", err, output)
		}
		return
	}
	pool := testpg.ClonePool(t, "outboxread_no_decoder")
	setup, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id := addRow(t, setup, "notice", `{}`)
	if err := setup.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := outboxread.LockReadable(t.Context(), tx, "outbox.id = $1", id); !errors.Is(err, outboxread.ErrNoDecoder) {
		t.Fatalf("unregistered decoder: %v, want ErrNoDecoder", err)
	}
	other, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	var got int64
	if err := other.QueryRow(t.Context(), `select id from outbox where id = $1 for update nowait`, id).Scan(&got); err != nil || got != id {
		t.Fatalf("another transaction could not lock row %d: got %d, %v", id, got, err)
	}
}

func TestLockReadableAnswersTheRowsItsDecoderReadsInIDOrder(t *testing.T) {
	t.Parallel()
	outboxread.Register(func(id int64, kind, issue string, payload []byte) error {
		if kind != "notice" || issue != "LEGION-208" {
			return fmt.Errorf("unexpected row %d: %s %s", id, kind, issue)
		}
		var value struct {
			Bad bool `json:"bad"`
		}
		if err := json.Unmarshal(payload, &value); err != nil {
			return err
		}
		if value.Bad {
			return errors.New("not understood")
		}
		return nil
	}, `outbox.kind <> 'excluded'`)
	pool := testpg.ClonePool(t, "outboxread_rows")
	setup, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	first := addRow(t, setup, "notice", `{"n":1}`)
	refused := addRow(t, setup, "notice", `{"bad":true}`)
	excluded := addRow(t, setup, "excluded", `{}`)
	last := addRow(t, setup, "notice", `{"n":2}`)
	if err := setup.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	got, err := outboxread.LockReadable(t.Context(), tx, "outbox.issue = $1", "LEGION-208")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.IDs, []int64{first, last}) || !reflect.DeepEqual(got.Refused, []int64{refused}) {
		t.Fatalf("locked = %#v, want ids [%d %d] and refused [%d]", got, first, last, refused)
	}
	for _, tc := range []struct {
		id     int64
		locked bool
	}{{first, true}, {refused, true}, {last, true}, {excluded, false}} {
		other, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		err = other.QueryRow(t.Context(), `select id from outbox where id = $1 for update nowait`, tc.id).Scan(&id)
		var pgerr *pgconn.PgError
		if tc.locked {
			if !errors.As(err, &pgerr) || pgerr.Code != "55P03" {
				t.Errorf("row %d: expected lock_not_available, got %v", tc.id, err)
			}
		} else if err != nil || id != tc.id {
			t.Errorf("predicate-excluded row %d must remain unlocked: got %d, %v", tc.id, id, err)
		}
		_ = other.Rollback(context.Background())
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("second Register did not panic")
			}
		}()
		outboxread.Register(func(int64, string, string, []byte) error { return nil }, `true`)
	}()
}
