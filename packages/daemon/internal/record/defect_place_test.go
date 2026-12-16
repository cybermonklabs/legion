package record_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A defect the workflow core's record_defect found keeps the task and the place of the failed step
// (store migration 20261216023658_defect_place): a step at its position and the retro at none read
// back as they were put, and a defect a role reported names neither. A defect of a task that names no
// place of it is refused, by the store and by the table. The fault it catches is a read that drops
// the place (scanDefect without it), under which the step and the retro read back at no place.
func TestADefectKeepsTheTaskAndPlaceOfItsStep(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	head := strings.Repeat("a", 40)
	step := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "step 2 of task f failed", Role: claim.RoleTester,
		Head: head, ReportedAt: at, Task: "f", Place: TaskPlace{Kind: PlaceStep, Position: 2}}
	retro := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "the retro of task f failed", Role: claim.RoleImplementer,
		Head: head, ReportedAt: at, Task: "f", Place: TaskPlace{Kind: PlaceRetro}}
	reported := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "a role reported this", Role: claim.RoleTester,
		Head: head, ReportedAt: at}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		for _, d := range []*Defect{&step, &retro, &reported} {
			id, err := records.PutDefect(ctx, tx, *d)
			must(t, err)
			d.ID = id
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.OpenDefects(ctx, tx, issue.Key)
		must(t, err)
		if want := []Defect{step, retro, reported}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the open defects = %+v, want them as they were put: %+v", got, want)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.PutDefect(ctx, tx, Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "no place", Role: claim.RoleTester,
			Head: head, ReportedAt: at, Task: "f"}); err == nil {
			t.Fatal("a defect of task f with no place was recorded, want it refused")
		}
	})
	refusedEach(t, st, []refusedWrite{
		{name: "a task with no place", check: "defects_place_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into defects (issue, generation, kind, text, role, head, reported_at, task)
				values ($1, 3, 'defect', 'no place', 'tester', $2, $3, 'f')`, issue.Key, head, at)
			return err
		}},
		{name: "a step at no position", check: "defects_place_check", write: func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into defects (issue, generation, kind, text, role, head, reported_at, task, place_kind)
				values ($1, 3, 'defect', 'no position', 'tester', $2, $3, 'f', 'step')`, issue.Key, head, at)
			return err
		}},
	})
}
