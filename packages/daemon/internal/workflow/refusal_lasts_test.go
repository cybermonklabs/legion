package workflow

import "testing"

// The zero value of RefusalLasts names none of its kinds, so a RoundRefusal whose writer gives a
// Reason and no Lasts is no refusal at this head: the reviewer's row keeps nothing of it for the
// stuck notice (review).
func TestTheZeroValueOfRefusalLastsIsNoKind(t *testing.T) {
	t.Parallel()
	var zero RefusalLasts
	for name, kind := range map[string]RefusalLasts{
		"RefusedAtThisHead":  RefusedAtThisHead,
		"RefusedAtEveryHead": RefusedAtEveryHead,
	} {
		if zero == kind {
			t.Errorf("the zero value of RefusalLasts is %s, want it to be none of its kinds", name)
		}
	}
}
