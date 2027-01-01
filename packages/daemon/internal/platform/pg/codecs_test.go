package pg

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheArgumentRuleGivesAStringWithANULAsAPointerAndLeavesEveryOtherArgument(t *testing.T) {
	t.Parallel()
	clean := []any{pgx.QueryExecModeSimpleProtocol, "kept", 7, []byte{0x00}, nil, (*string)(nil)}
	if got := storableArgs(clean); &got[0] != &clean[0] || len(got) != len(clean) {
		t.Fatalf("storableArgs(%#v) = %#v, want the same list back", clean, got)
	}

	unstorable := []any{pgx.QueryExecModeSimpleProtocol, "kept", "a\x00b", "c\xffd", `{"a":"\u0000"}`, 7}
	before := append([]any(nil), unstorable...)
	got := storableArgs(unstorable)
	if !reflect.DeepEqual(unstorable, before) {
		t.Fatalf("storableArgs wrote the caller's list: %#v, was %#v", unstorable, before)
	}
	for i, arg := range unstorable {
		s, isString := arg.(string)
		if !isString || s == "kept" {
			if got[i] != arg {
				t.Errorf("argument %d = %#v, want %#v as it was", i, got[i], arg)
			}
			continue
		}
		if p, ok := got[i].(*string); !ok || *p != s {
			t.Errorf("argument %d = %#v, want a *string to %q", i, got[i], s)
		}
	}
}
