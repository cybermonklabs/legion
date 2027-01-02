package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAKeyFillRechecksItsPlaceAfterTryingFirstUses(t *testing.T) {
	t.Parallel()
	for _, advance := range []struct {
		name string
		sql  string
		next int64
	}{
		{"next block", `update key_fills set next_block=64 where table_name='first_use_progress'`, 64},
		{"same block", `update key_fills set stale=1, filled=1 where table_name='first_use_progress'`, 0},
		{"new pass in same block", `update key_fills set filled=1 where table_name='first_use_progress'`, 0},
	} {
		t.Run(advance.name, func(t *testing.T) {
			database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["deadlock_timeout"] = "4s"
			})
			ctx := t.Context()
			changeRow(t, database, `create table first_use_progress(id int); insert into first_use_progress values(1);
				insert into key_fills(table_name) values('first_use_progress')`)
			ran := false
			_, err := database.walkBatch(ctx, blockWalk{
				over: "first_use_progress",
				peek: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
					err = tx.QueryRow(ctx, `select next_block, stale, filled from key_fills where table_name='first_use_progress'`).Scan(&place.next, &place.stale, &place.filled)
					return
				},
				prepare: func(context.Context, pgx.Tx, string, string) error {
					_, err := database.Pool.Exec(ctx, advance.sql)
					return err
				},
				load: func(ctx context.Context, tx pgx.Tx) (place blockPlace, err error) {
					err = tx.QueryRow(ctx, `select next_block, stale, filled from key_fills where table_name='first_use_progress' for update`).Scan(&place.next, &place.stale, &place.filled)
					return
				},
				run: func(context.Context, pgx.Tx, string, string) (int64, error) {
					ran = true
					return 0, nil
				},
			}, &blockStep{blocks: 64})
			if !errors.Is(err, errKeyFillFirstUseHeld) || ran {
				t.Fatalf("moved progress batch: ran=%t err=%v; want rollback before an unprepared range is written", ran, err)
			}
			if record := readKeyFill(t, database, "first_use_progress"); record.next != advance.next || record.done {
				t.Fatalf("moved progress after rollback=%+v, want the other batch's block %d", record, advance.next)
			}
		})
	}
}

func TestAKeyFillPreparesTheExactLastPart(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table prepared_parts(id int);
		insert into prepared_parts select generate_series(1, 5)`)
	var place blockPlace
	var preparedFirst, preparedPast string
	var spans [][2]string
	var read int64
	walk := blockWalk{
		over: "prepared_parts",
		peek: func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		prepare: func(_ context.Context, _ pgx.Tx, first, past string) error {
			preparedFirst, preparedPast = first, past
			return nil
		},
		load: func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (int64, error) {
			spans = append(spans, [2]string{first, past})
			if first != preparedFirst || past != preparedPast {
				t.Fatalf("run bounds=(%s,%s), prepared=(%s,%s); want the same range", first, past, preparedFirst, preparedPast)
			}
			var rows int64
			err := tx.QueryRow(ctx, `select count(*) from prepared_parts where ctid >= $1::tid and ctid < $2::tid`, first, past).Scan(&rows)
			read += rows
			return 0, err
		},
		committed: func(reached blockPlace) { place = reached },
	}
	step := blockStep{blocks: 1, rows: 4}
	for range 2 {
		if _, err := database.walkBatch(t.Context(), walk, &step); err != nil {
			t.Fatal(err)
		}
	}
	if len(spans) != 2 || spans[0] != [2]string{"(0,1)", "(0,5)"} || spans[1] != [2]string{"(0,5)", "(1,0)"} {
		t.Fatalf("prepared part ranges=%v, want [(0,1),(0,5)) then [(0,5),(1,0))", spans)
	}
	if read != 5 {
		t.Fatalf("prepared fill read %d rows, want all 5 once", read)
	}
}

func TestAKeyFillStartsABlockAgainAfterAnotherProcessRestartsIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table restarted_block(id int);
		insert into restarted_block select generate_series(1, 5)`)
	var place blockPlace
	var starts []string
	walk := blockWalk{
		over: "restarted_block",
		load: func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		run: func(_ context.Context, _ pgx.Tx, first, _ string) (int64, error) {
			starts = append(starts, first)
			return 0, nil
		},
	}
	step := blockStep{blocks: 1, rows: 4}
	for _, reached := range []blockPlace{{}, {filled: 1}} {
		place = reached
		if _, err := database.walkBatch(t.Context(), walk, &step); err != nil {
			t.Fatal(err)
		}
	}
	if len(starts) != 2 || starts[1] != "(0,1)" {
		t.Fatalf("batch starts=%v; want the second at (0,1), since another process filled a row and began block 0 again", starts)
	}
}
