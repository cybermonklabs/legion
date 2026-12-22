package lockobserve

import (
	"reflect"
	"testing"
	"time"
)

type observer struct {
	takes []string
	holds []string
}

func (o *observer) LockWaited(label string, _ time.Duration, took bool) {
	if took {
		o.takes = append(o.takes, label)
	}
}

func (o *observer) LockHeld(label string, _ time.Duration) { o.holds = append(o.holds, label) }

func TestRewindingALockScopeOnlyEndsNewHolds(t *testing.T) {
	o := &observer{}
	scope := NewScope(o)
	scope.Wait("outer").Finish("outer-id", Taken)
	mark := scope.Mark()
	scope.Wait("outer").Finish("outer-id", Taken)
	scope.Wait("inner").Finish("inner-id", Taken)
	scope.EndFrom(mark)
	if want := []string{"inner"}; !reflect.DeepEqual(o.holds, want) {
		t.Fatalf("holds ending at savepoint rollback = %v, want %v", o.holds, want)
	}
	scope.Wait("inner").Finish("inner-id", Taken)
	scope.EndFrom(0)
	scope.EndFrom(0)
	if want := []string{"outer", "inner", "inner"}; !reflect.DeepEqual(o.takes, want) {
		t.Fatalf("takes = %v, want %v", o.takes, want)
	}
	if want := []string{"inner", "outer", "inner"}; !reflect.DeepEqual(o.holds, want) {
		t.Fatalf("holds ending at transaction end = %v, want %v", o.holds, want)
	}
}
