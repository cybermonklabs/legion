package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

// The 200 of POST /v1/roles/set keeps holder_generation beside holder_epoch as it came, as every
// answer that names a holder does (listenerwire.RoleHolder): present with its value, 0 included,
// and left out where absent, so a reader that passes the answer on writes no generation of its own.
func TestTheRoleSetAnswerKeepsTheHolderGenerationAsItCame(t *testing.T) {
	t.Parallel()
	const epoch = `"holder_epoch":1794992400000000`
	shown := func(generation *uint64) string {
		if generation == nil {
			return "absent"
		}
		return fmt.Sprint(*generation)
	}
	for _, form := range []struct {
		name, fields string
		want         *uint64
	}{
		{"the pair", epoch + `,"holder_generation":3`, new(uint64(3))},
		{"the pair at generation 0", epoch + `,"holder_generation":0`, new(uint64(0))},
		{"the epoch alone", epoch, nil},
	} {
		var answer roleSetResponse
		if err := json.Unmarshal([]byte("{"+form.fields+"}"), &answer); err != nil {
			t.Fatalf("%s: decode: %v", form.name, err)
		}
		if !reflect.DeepEqual(answer.HolderGeneration, form.want) {
			t.Errorf("%s: decodes holder generation %s, want %s", form.name, shown(answer.HolderGeneration), shown(form.want))
		}
		encoded, err := json.Marshal(answer)
		if err != nil {
			t.Fatalf("%s: encode: %v", form.name, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatalf("%s: decode %s: %v", form.name, encoded, err)
		}
		raw, present := fields["holder_generation"]
		if present != (form.want != nil) || present && string(raw) != shown(form.want) {
			t.Errorf("%s: encodes back as %s, want holder_generation %s", form.name, encoded, shown(form.want))
		}
	}
}
