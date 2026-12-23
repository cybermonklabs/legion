package workflow

import (
	"reflect"
	"testing"
)

func mergingWith(inputs []Input) State {
	s := mergingTask()
	s.Tasks[0].JoinedInputs, s.Tasks[0].ReadComparedKnown = inputs, false
	return s
}

func TestMain9982Table(t *testing.T) {
	t.Parallel()
	withDigest := []Input{{Key: "head:m", Head: "m1"}, {Key: "read:m", Head: "digest-m"}}
	withoutDigest := []Input{{Key: "head:m", Head: "m1"}}
	for _, c := range []struct {
		name  string
		start State
		same  State
		kinds []EffectKind
		wait  string
	}{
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
