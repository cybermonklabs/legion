package workflow

import (
	"reflect"
	"testing"
)

// The record writes beside a read's answer the key read:<task>, the digest of the inputs that read
// compared. A step's completion inputs omit it as they omit head: and attestation: keys
// (record.StoredPlan.CompletionInputs).

// mergingWith is mergingTask with m's record holding inputs but no compared inputs from the loader.
func mergingWith(inputs []Input) State {
	s := mergingTask()
	s.Tasks[0].JoinedInputs, s.Tasks[0].ReadComparedKnown = inputs, false
	return s
}

func TestMain9982Table(t *testing.T) {
	t.Parallel()
	// m's record: the answer of the read of m1 (head:m), and beside it the digest of the inputs it compared.
	withDigest := []Input{{Key: "head:m", Head: "m1"}, {Key: "read:m", Head: "digest-m"}}
	withoutDigest := []Input{{Key: "head:m", Head: "m1"}}
	for _, c := range []struct {
		name  string
		start State
		same  State // the state whose step emits the same effects
		kinds []EffectKind
		wait  string
	}{
		// Row 15 (the check's probe P3): m's tester's report, whose read proves m@m1, the inputs the
		// completion route builds without read:m, is taken as it is without the key: the read of m's
		// head is asked and the step ends.
		{name: "read_digest_is_no_input", start: mergingWith(withDigest), same: mergingWith(withoutDigest),
			kinds: []EffectKind{EffectReadInputs, EffectEndStep}, wait: WaitAttestation},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewReport(200, mReport(true)))
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the report emitted %v, want %v", kinds, c.kinds)
			}
			if _, same := Step(c.same, NewReport(200, mReport(true))); !reflect.DeepEqual(effects, same) {
				t.Errorf("the report emitted %+v, want what it emits without the digest, %+v", effects, same)
			}
			if m := got.Tasks[0]; m.Wait != c.wait {
				t.Errorf("m waits for %q, want %q", m.Wait, c.wait)
			}
		})
	}
}
