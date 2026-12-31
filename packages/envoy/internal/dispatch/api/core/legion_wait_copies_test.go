package core

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestEachCopyOfAWaitKeepsEveryFieldOfTheWaitItIsMadeFrom(t *testing.T) {
	t.Parallel()
	wait, detail := filledWait[legion.Wait](t), filledWait[legion.WaitDetail](t)
	stored, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("encode the daemon's wait: %v", err)
	}
	board := boardWaitOf(&wait)
	for _, copied := range []struct {
		name       string
		from, into any
	}{
		{"the board's card", wait, *board},
		{"the card's wait, read back for its waiting reason", *board, *board.wait()},
		{"the issue read", detail, *legionIssueWaitOf("WAIT-1", stored)},
	} {
		from, into := reflect.ValueOf(copied.from), reflect.ValueOf(copied.into)
		for i := range from.NumField() {
			field := from.Type().Field(i).Name
			got := into.FieldByName(field)
			if !got.IsValid() || !reflect.DeepEqual(got.Interface(), from.Field(i).Interface()) {
				t.Errorf("%s loses %s of %s", copied.name, field, from.Type())
			}
		}
	}
}

func filledWait[T any](t *testing.T) T {
	t.Helper()
	var filled T
	value := reflect.ValueOf(&filled).Elem()
	for i := range value.NumField() {
		field := value.Type().Field(i).Name
		switch value.Field(i).Interface().(type) {
		case string:
			value.Field(i).SetString("the " + field)
		case *int:
			value.Field(i).Set(reflect.ValueOf(new(i + 1)))
		case *time.Time:
			value.Field(i).Set(reflect.ValueOf(new(time.Date(2026, 12, 26, i, 0, 0, 0, time.UTC))))
		default:
			t.Fatalf("%s of %s has a type this test cannot fill: %s", field, value.Type(), value.Field(i).Type())
		}
	}
	return filled
}
