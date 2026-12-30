package goingplan

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func TestNestedArgumentEncodingKeepsLegacyBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ input, want string }{
		{`{"z":{"x":1,"x":2,"a":[],"o":{}},"s":"<>&\u2028\u2029\b\f\n\r\t\ud800","n":[1E+03,-0,1.00,1e999]}`, `{"n":[1E+03,-0,1.00,1e999],"s":"\u003c\u003e\u0026\u2028\u2029\b\f\n\r\t�","z":{"a":[],"o":{},"x":2}}`},
		{`{"same":{"x":1},"same":{"y":2},"nested":{"same":{"x":1},"same":{"y":2}}}`, `{"nested":{"same":{"y":2}},"same":{"y":2}}`},
		{`{"names":{"𐀀":1,"` + "\ue000" + `":2,"<":3},"utf8":"` + string([]byte{0xff}) + `"}`, `{"names":{"\u003c":3,"` + "\ue000" + `":2,"𐀀":1},"utf8":"�"}`},
	} {
		args, err := decodeArguments(json.RawMessage(tc.input))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("arguments = %s; want %s", got, tc.want)
		}
	}
}

func TestPlanArgumentReferencesKeepRenumberedAndResolvedBytes(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{steps: []StatusStep{{Issue: "DSP-1", Status: "in_progress"}, {Issue: "DSP-3", ParentBefore: "DSP-1", Status: "in_progress"}}}
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change(issueUpdate, `{"issue":"DSP-1","status":"in_progress","include_children":true}`),
		change(issueCreate, `{"project":"DSP","title":"Parent"}`),
		change(issueCreate, `{"project":"DSP","title":"Child","parent":"$01","blocked_by":["DSP-17","$01"]}`, 1),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	if err != nil {
		t.Fatal(err)
	}
	row := plan.Rows[3]
	want := `{"blocked_by":["DSP-17","$2"],"parent":"$2","project":"DSP","title":"Child"}`
	if string(row.Arguments) != want {
		t.Fatalf("renumbered = %s; want %s", row.Arguments, want)
	}
	resolved, err := ResolveCreates(row, map[int]string{2: "DSP-8"})
	if err != nil {
		t.Fatal(err)
	}
	want = `{"blocked_by":["DSP-17","DSP-8"],"parent":"DSP-8","project":"DSP","title":"Child"}`
	if string(resolved.Arguments) != want {
		t.Fatalf("resolved = %s; want %s", resolved.Arguments, want)
	}
	if _, err := editRow(e3Row(issueUpdate, `{"issue":"DSP-17","labels":["kept"]}`), map[string]json.RawMessage{"labels": json.RawMessage(`[["$0"]]`)}, nil); err == nil || err.Error() != `"labels" cannot set a new symbolic dependency in a review` {
		t.Fatalf("nested symbolic edit: %v", err)
	}
}

func TestProposedArgumentValuesKeepDeltaBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, input, body, after string }{
		{issueUpdate, `{"issue":"DSP-17","labels_add":["kept","urgent","urgent"],"advances":["delivery"],"external_links":["https://example.test/new"],"before":"DSP-8"}`, `{"advances":["delivery"],"advances_revision":81,"expected_sequence":73,"external_links":[{"url":"https://example.test/held","kind":"pull_request"},{"url":"https://example.test/new"}],"labels_add":["kept","urgent","urgent"],"rank":{"before":"DSP-8"}}`, `{"advances":{"ids":["delivery"]},"external_links":[{"url":"https://example.test/held","kind":"pull_request"},{"url":"https://example.test/new"}],"labels":["kept","urgent"],"rank":{"before":"DSP-8"}}`},
		{"dispatch_issue_blocker_add", `{"issue":"DSP-17","blocked_by":["DSP-8","DSP-7"]}`, `{"needs_add":["DSP-8","DSP-7"]}`, `{"blocked_by":["DSP-5","DSP-8","DSP-7"]}`},
		{"dispatch_issue_blocker_remove", `{"issue":"DSP-17","blocked_by":["DSP-7"]}`, `{"needs_remove":["DSP-7"]}`, `{"blocked_by":["DSP-5"]}`},
		{"dispatch_claim", `{"issue":"DSP-17","release":false}`, `{}`, `{"kind":"user","id":"owner@example.test"}`},
	} {
		row := e3Row(tc.tool, tc.input)
		calls, err := Translate(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row)
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || string(calls[0].Body) != tc.body {
			t.Fatalf("%s: calls = %+v; want %s", tc.input, calls, tc.body)
		}
		shown, err := Observe(e3Context(t), newE3Lookups(t, e3ReadFixtures()), row, nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(shown.After) != tc.after {
			t.Fatalf("%s: after = %s; want %s", tc.input, shown.After, tc.after)
		}
	}
}

func TestArgumentDecoderKeepsSyntaxAndDepthRefusals(t *testing.T) {
	t.Parallel()
	for _, input := range []string{`null`, `[]`, `{`, `{"a":[1,]}`, `{"a":}`, `{} true`, `{"a":` + strings.Repeat("[", 11000) + "0" + strings.Repeat("]", 11000) + "}"} {
		if _, err := decodeArguments(json.RawMessage(input)); err == nil || err.Error() != "arguments must be one JSON object" {
			t.Errorf("input length %d: %v", len(input), err)
		}
	}
	input := `{"a":` + strings.Repeat("[", 9000) + "0" + strings.Repeat("]", 9000) + "}"
	args, err := decodeArguments(json.RawMessage(input))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(args)
	if err != nil || string(got) != input {
		t.Fatalf("deep argument changed: length %d, %v", len(got), err)
	}
}
