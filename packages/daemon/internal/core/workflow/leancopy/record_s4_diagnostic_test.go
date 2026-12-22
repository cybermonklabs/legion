package leancopy_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

func TestRecordS4Diagnostic(t *testing.T) {
	for _, seed := range []uint64{1797853764, 1797854307} {
		raw, err := os.ReadFile(fmt.Sprintf("testdata/s4_seed_%d.json", seed))
		if err != nil { t.Fatal(err) }
		var in struct { Before workflow.State; Event workflow.Event }
		if err := json.Unmarshal(raw, &in); err != nil { t.Fatal(err) }
		if len(in.Before.Tasks) == 0 || in.Event.Kind == "" { t.Fatal("empty S4 fixture") }
		after, effects := workflow.Step(in.Before, in.Event)
		for _, part := range []struct { name string; value any }{{"after", after}, {"effects", effects}} {
			b, err := json.Marshal(part.value)
			if err != nil { t.Fatal(err) }
			s := base64.StdEncoding.EncodeToString(b)
			for i := 0; i < len(s); i += 1024 { t.Logf("S4REC %d %s %d %s", seed, part.name, i, s[i:min(i+1024,len(s))]) }
		}
	}
}
