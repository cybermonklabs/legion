package modelreplay

import (
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"testing"
)

func TestReadITF(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	want := Trace{
		Name: "trace.itf.json",
		Vars: []string{"payload"},
		States: []State{
			{Index: 0, Action: "init", NondetPicks: Record{"c": Variant{Tag: "None", Value: Tuple{}}}, Vars: Record{
				"payload": Record{
					"list": List{true, "text"},
					"set":  Set{new(big.Int).Lsh(big.NewInt(-1), 80)},
					"map":  Map{{Key: Tuple{"a", "b"}, Value: Variant{Tag: "Some", Value: Record{"name": "a"}}}},
				},
			}},
			{Index: 1, Action: "acquire", NondetPicks: Record{"c": Variant{Tag: "Some", Value: "a"}}, Vars: Record{"payload": Set{"a"}}},
			{Index: 2, Action: "release", NondetPicks: Record{"c": Variant{Tag: "Some", Value: "a"}}, Vars: Record{"payload": Set{}}},
		},
	}
	if !reflect.DeepEqual(trace, want) {
		t.Fatalf("trace:\n got %#v\nwant %#v", trace, want)
	}
}

func TestReadITFRefusesUnreadableTraces(t *testing.T) {
	t.Parallel()
	const state = `{"#meta":{"index":0},"mbt::actionTaken":"init","mbt::nondetPicks":{}}`
	const valid = `{"vars":[],"states":[` + state + `]}`
	for _, tc := range []struct{ name, input, want string }{
		{"empty", "", "empty ITF input"},
		{"whitespace only", " \n", "empty ITF input"},
		{"no states", `{"vars":[],"states":[]}`, "ITF trace has no states"},
		{"truncated", `{"vars":[],"states":[`, "unexpected EOF"},
		{"non JSON", `trace`, "read ITF trace"},
		{"second JSON value", valid + "{}", "extra JSON value"},
		{"trailing junk", valid + "!", "after first value"},
		{"missing index", `{"vars":[],"states":[{}]}`, "#meta.index"},
		{"missing variable", `{"vars":["x"],"states":[` + state + `]}`, `missing variable "x"`},
		{"malformed map", `{"vars":["x"],"states":[` + strings.TrimSuffix(state, "}") + `,"x":{"#map":[["key"]]}}]}`, "#map entry 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace, err := ReadITF(strings.NewReader(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(trace.States) != 0 {
				t.Fatalf("ReadITF gave %v, %v; want no trace and error containing %q", trace, err, tc.want)
			}
		})
	}
}

// Embed TB for its unexported method. Only Helper and Fatalf are used in this test.
type recordingTB struct {
	testing.TB
	message string
}

type replayFatal struct{}

func (*recordingTB) Helper() {}
func (t *recordingTB) Fatalf(format string, args ...any) {
	t.message = fmt.Sprintf(format, args...)
	panic(replayFatal{}) // Stop the adapter as testing.TB.Fatalf would.
}

func TestReplayStopsAtFirstDifference(t *testing.T) {
	t.Parallel()
	trace, err := readTraceFile("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	fake := &recordingTB{}
	var seen []int
	func() {
		defer func() {
			if result := recover(); result != (replayFatal{}) {
				t.Fatalf("Replay did not stop with Fatalf: %v", result)
			}
		}()
		Replay(fake, trace, func(state State) error {
			seen = append(seen, state.Index)
			if state.Index == 0 {
				return nil
			}
			return errors.New("different holders")
		})
	}()
	if !reflect.DeepEqual(seen, []int{0, 1}) {
		t.Fatalf("visited states %v, want [0 1]", seen)
	}
	if want := "state 1 (acquire): different holders"; fake.message != want {
		t.Fatalf("Fatalf reported %q, want %q", fake.message, want)
	}
}
