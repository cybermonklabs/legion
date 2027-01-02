package sink

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
)

func TestSourcesComeFromTheSessionStartRecord(t *testing.T) {
	const own = `{"session":"` + thread + `","complete":true,"sources":[]}` + "\n"
	for _, tc := range []struct {
		name string
		kept *string
		want []abi.Source
	}{
		{"no record", nil, []abi.Source{{Kind: "incomplete"}}},
		{"a thread that began here", new(own), []abi.Source{{Kind: "none"}}},
		{"a fork of two sessions", new(`{"session":"` + thread + `","complete":true,"sources":["source-1","source-2"]}` + "\n"), []abi.Source{{Kind: "sessions", Sessions: []string{"source-1", "source-2"}}}},
		{"a record of one cut line", new(`{"session":"` + thread + `","complete":true,"sources":["source-1"]}`), []abi.Source{{Kind: "incomplete"}}},
		{"a record cut in its last line", new(`{"session":"` + thread + `","complete":true,"sources":["source-1"]}` + "\n" + `{"session":"` + thread + `","compl`), []abi.Source{{Kind: "incomplete", Sessions: []string{"source-1"}}}},
		{"a later start that did not finish its search", new(`{"session":"` + thread + `","complete":true,"sources":["source-1"]}` + "\n" + `{"session":"` + thread + `","complete":false,"sources":["source-2"]}` + "\n"), []abi.Source{{Kind: "incomplete", Sessions: []string{"source-2", "source-1"}}}},
		{"an unreadable line", new(own + "not json\n"), []abi.Source{{Kind: "incomplete"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			if tc.kept != nil {
				if err := os.WriteFile(strings.TrimSuffix(r.rollout, ".jsonl")+".envoy-sources.ndjson", []byte(*tc.kept), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.open(r.config()).Sources(t.Context())
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Sources = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}
