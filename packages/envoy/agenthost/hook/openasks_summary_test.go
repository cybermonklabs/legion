package hook

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const summaryBaseAsk = `{"ref":"/issues/LEGION-9#ask-9","question":"Ship the bundle?","age_seconds":90,"priority":1,` +
	`"owner":{"issue":{"key":"LEGION-9","title":"Bundle"}},"waiting_on":"human"}`

func summaryDecode(t *testing.T, raw string) any {
	t.Helper()
	value, err := hookkit.DecodeJS([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeJS(%s): %v", raw, err)
	}
	return value
}

func summaryAskWith(t *testing.T, override string, drop []string) hookkit.Object {
	t.Helper()
	ask := summaryDecode(t, summaryBaseAsk).(hookkit.Object)
	for _, field := range summaryDecode(t, override).(hookkit.Object) {
		replaced := false
		for i := range ask {
			if ask[i].Key == field.Key {
				ask[i].Value, replaced = field.Value, true
			}
		}
		if !replaced {
			ask = append(ask, field)
		}
	}
	kept := hookkit.Object{}
	for _, field := range ask {
		dropped := false
		for _, key := range drop {
			dropped = dropped || field.Key == key
		}
		if !dropped {
			kept = append(kept, field)
		}
	}
	return kept
}

func summaryOutcome(text string, err error) (string, string) {
	if err == nil {
		return text, ""
	}
	var named *JSError
	if !errors.As(err, &named) {
		return "", "not a JSError: " + err.Error()
	}
	return "", named.Class + ": " + named.Message
}

func TestFormatOpenAsksSummaryWritesWhatBunWrites(t *testing.T) {
	const filter = "TypeError: (response.asks ?? []).filter is not a function. (In '(response.asks ?? []).filter((ask) => ask.waiting_on === \"human\")', '(response.asks ?? []).filter' is "
	const none = "\n\nWaiting on human (0):\n\nWaiting on agent (0):"
	const noAsks = "There are no unanswered asks for this session.\nScope: active open asks you authored on open issues and project documents."
	ask := func(extra string) string { return strings.TrimSuffix(summaryBaseAsk, "}") + extra + "}" }
	for _, test := range []struct {
		name, snapshot, base string
		asOf                 *string
		want, err            string
	}{
		{"one ask under a plain base", `{"count":1,"asks":[` + summaryBaseAsk + `]}`, "http://127.0.0.1:4321", nil,
			"1 unanswered ask you authored on active issues and project documents.\n\nWaiting on human (1):\n- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · http://127.0.0.1:4321/issues/LEGION-9#ask-9\n\nWaiting on agent (0):", ""},
		{"one ask with no base", `{"count":1,"asks":[` + summaryBaseAsk + `]}`, "", nil,
			"1 unanswered ask you authored on active issues and project documents.\n\nWaiting on human (1):\n- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9\n\nWaiting on agent (0):", ""},
		{"one ask at a cut", `{"count":1,"asks":[` + summaryBaseAsk + `]}`, "", new("2026-09-13T00:00:00.000000Z"),
			"1 unanswered ask you authored on active issues and project documents.\n\nWaiting on human (1):\n- 1m 30s · P1 · LEGION-9: Bundle · asked of (left out at 2026-09-13T00:00:00.000000Z) · Ship the bundle? · dispatch://LEGION-9\n\nWaiting on agent (0):", ""},
		{"zero", `{"count":0,"asks":[]}`, "", nil, noAsks, ""},
		{"negative zero", `{"count":-0,"asks":[` + summaryBaseAsk + `]}`, "", nil, noAsks, ""},
		{"zero as text", `{"count":"0","asks":[]}`, "", nil, "0 unanswered asks you authored on active issues and project documents." + none, ""},
		{"no count", `{"asks":[]}`, "", nil, "undefined unanswered asks you authored on active issues and project documents." + none, ""},
		{"asks null", `{"asks":null}`, "", nil, "undefined unanswered asks you authored on active issues and project documents." + none, ""},
		{"an array", `[1]`, "", nil, "undefined unanswered asks you authored on active issues and project documents." + none, ""},
		{"a string", `"abc"`, "", nil, "undefined unanswered asks you authored on active issues and project documents." + none, ""},
		{"one as text", `{"count":"1","asks":[]}`, "", nil, "1 unanswered asks you authored on active issues and project documents." + none, ""},
		{"count an object", `{"count":{},"asks":[]}`, "", nil, "[object Object] unanswered asks you authored on active issues and project documents." + none, ""},
		{"count an array", `{"count":[1,[2,null]],"asks":[]}`, "", nil, "1,2, unanswered asks you authored on active issues and project documents." + none, ""},
		{"count a fraction", `{"count":1.5,"asks":[]}`, "", nil, "1.5 unanswered asks you authored on active issues and project documents." + none, ""},
		{"human, agent and other asks", `{"count":3,"asks":[` + strings.Join([]string{
			ask(`,"question":"H?"`), ask(`,"question":"A?","waiting_on":"agent"`), ask(`,"question":"O?","waiting_on":"other"`),
			`{"question":"N?"}`, `1`, `"x"`, `[]`, `{"waiting_on":["human"]}`, ask(`,"question":"H2?","ref":"dispatch://LEGION-9/ask/ask-11"`),
		}, ",") + `]}`, "", nil,
			"3 unanswered asks you authored on active issues and project documents.\n\nWaiting on human (2):\n- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · H? · dispatch://LEGION-9\n- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · H2? · dispatch://LEGION-9/ask/ask-11\n\nWaiting on agent (1):\n- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · A? · dispatch://LEGION-9", ""},
		{"a snapshot that is null", `null`, "", nil, "", "TypeError: null is not an object (evaluating 'response.count')"},
		{"asks a string", `{"count":1,"asks":"abc"}`, "", nil, "", filter + "undefined)"},
		{"asks a number", `{"count":1,"asks":5}`, "", nil, "", filter + "undefined)"},
		{"asks an object", `{"count":1,"asks":{}}`, "", nil, "", filter + "undefined)"},
		{"asks with a text filter", `{"count":1,"asks":{"filter":"a\"b"}}`, "", nil, "", filter + "\"a\"b\")"},
		{"asks with a null filter", `{"count":1,"asks":{"filter":null}}`, "", nil, "", filter + "null)"},
		{"asks with an array filter", `{"count":1,"asks":{"filter":[1]}}`, "", nil, "", filter + "an instance of Array)"},
		{"asks with a number filter", `{"count":1,"asks":{"filter":1e21}}`, "", nil, "", filter + "1e+21)"},
		{"asks with a false filter", `{"count":1,"asks":{"filter":false}}`, "", nil, "", filter + "false)"},
		{"asks with an object filter", `{"count":1,"asks":{"filter":{"a":1}}}`, "", nil, "", filter + "an instance of Object)"},
		{"an ask that is null after a good one", `{"count":2,"asks":[` + summaryBaseAsk + `,null]}`, "", nil, "", "TypeError: null is not an object (evaluating 'ask.waiting_on')"},
		{"a count that has no string", `{"count":{"toString":"x"},"asks":[]}`, "", nil, "", "TypeError: No default value"},
		{"the human group first", `{"count":2,"asks":[` + ask(`,"waiting_on":"agent","owner":null`) + "," + ask(`,"question":{"toString":1}`) + `]}`, "", nil, "", "TypeError: No default value"},
		{"an ask with no owner", `{"count":1,"asks":[{"waiting_on":"human"}]}`, "", nil, "", "TypeError: Cannot destructure property 'issue' from null or undefined value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := summaryOutcome(FormatOpenAsksSummary(summaryDecode(t, test.snapshot), test.base, test.asOf))
			if got != test.want || err != test.err {
				t.Errorf("FormatOpenAsksSummary(%s) =\n%q, %q\nwant\n%q, %q", test.snapshot, got, err, test.want, test.err)
			}
		})
	}
}

func TestFormatOpenAsksSummaryWritesEachAskLineAsBunDoes(t *testing.T) {
	const cut = "2026-09-13T00:00:00.000000Z"
	for _, test := range []struct {
		override  string
		drop      []string
		asOf      *string
		want, err string
	}{
		{"{}", nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":0}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":59}`, nil, nil, "- 59s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":60}`, nil, nil, "- 1m · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":3600}`, nil, nil, "- 1h · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":3660}`, nil, nil, "- 1h 1m · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":86400}`, nil, nil, "- 1d · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":90061}`, nil, nil, "- 1d 1h · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":59.9}`, nil, nil, "- 59s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":-0.5}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":1e25}`, nil, nil, "- 115740740740740760000d 8h · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{"{}", []string{"age_seconds"}, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":null}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":true}`, nil, nil, "- 1s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"90"}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":" 0x10 "}`, nil, nil, "- 16s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"0b101"}`, nil, nil, "- 5s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"0o17"}`, nil, nil, "- 15s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"0x"}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"1e3"}`, nil, nil, "- 16m 40s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":".5e2"}`, nil, nil, "- 50s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"abc"}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":""}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":[125]}`, nil, nil, "- 2m 5s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":[[]]}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":{}}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":{"valueOf":1}}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"-0x10"}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"-Infinity"}`, nil, nil, "- 0s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"12_0"}`, nil, nil, "- NaNd NaNh · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"0x1fffffffffffff1"}`, nil, nil, "- 1667999861989d 1h · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":"\u00a0\ufeff7\n"}`, nil, nil, "- 7s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"age_seconds":[{"toString":1}]}`, nil, nil, "", "TypeError: No default value"},
		{`{"priority":null}`, nil, nil, "- 1m 30s · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{"{}", []string{"priority"}, nil, "- 1m 30s · Pundefined · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"priority":0}`, nil, nil, "- 1m 30s · P0 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"priority":"x"}`, nil, nil, "- 1m 30s · Px · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":2,"priority_from":"LEGION-1"}`, nil, nil, "- 1m 30s · P2 (from LEGION-1) · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":null}`, nil, nil, "- 1m 30s · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":3,"priority_from":null}`, nil, nil, "- 1m 30s · P3 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":3}`, nil, nil, "- 1m 30s · P3 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":4,"priority_from":5}`, nil, nil, "- 1m 30s · P4 (from 5) · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"resolved_priority":[1],"priority_from":{}}`, nil, nil, "- 1m 30s · P1 (from [object Object]) · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"priority":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"resolved_priority":1,"priority_from":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"owner":{"document":{"project":"LEGION","name":"Plan"}}}`, nil, nil, "- 1m 30s · P1 · LEGION / Plan · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{}}`, nil, nil, "- 1m 30s · P1 ·  · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":"s"}`, nil, nil, "- 1m 30s · P1 ·  · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":5}`, nil, nil, "- 1m 30s · P1 ·  · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":[]}`, nil, nil, "- 1m 30s · P1 ·  · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{"issue":"s"}}`, nil, nil, "- 1m 30s · P1 · undefined: undefined · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{"issue":{}}}`, nil, nil, "- 1m 30s · P1 · undefined: undefined · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{"issue":{"key":1,"title":null}}}`, nil, nil, "- 1m 30s · P1 · 1: null · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{"document":{"project":"P"}}}`, nil, nil, "- 1m 30s · P1 · P / undefined · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"owner":{"issue":{"key":"K-1","title":"T"},"document":{"project":"P","name":"N"}}}`, nil, nil, "- 1m 30s · P1 · K-1: T · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{"{}", []string{"owner"}, nil, "", "TypeError: Cannot destructure property 'issue' from null or undefined value"},
		{`{"owner":null}`, nil, nil, "", "TypeError: Cannot destructure property 'issue' from null or undefined value"},
		{`{"owner":{"issue":null}}`, nil, nil, "", "TypeError: null is not an object (evaluating 'issue.key')"},
		{`{"owner":{"document":null}}`, nil, nil, "", "TypeError: null is not an object (evaluating 'document.project')"},
		{`{"owner":{"issue":{"key":{"toString":1}}}}`, nil, nil, "", "TypeError: No default value"},
		{`{"waiting_on_person":"sami"}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of sami · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":""}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":null}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":0}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of 0 · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":false}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of false · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":{}}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of [object Object] · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":"sami"}`, nil, new(cut), "- 1m 30s · P1 · LEGION-9: Bundle · asked of sami · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":""}`, nil, new(cut), "- 1m 30s · P1 · LEGION-9: Bundle · asked of (left out at 2026-09-13T00:00:00.000000Z) · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"waiting_on_person":null}`, nil, new(cut), "- 1m 30s · P1 · LEGION-9: Bundle · asked of (left out at 2026-09-13T00:00:00.000000Z) · Ship the bundle? · dispatch://LEGION-9", ""},
		{"{}", nil, new(cut), "- 1m 30s · P1 · LEGION-9: Bundle · asked of (left out at 2026-09-13T00:00:00.000000Z) · Ship the bundle? · dispatch://LEGION-9", ""},
		{`{"question":"two\nlines"}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · two\nlines · dispatch://LEGION-9", ""},
		{"{}", []string{"question"}, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · undefined · dispatch://LEGION-9", ""},
		{`{"question":null}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · null · dispatch://LEGION-9", ""},
		{`{"question":3}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · 3 · dispatch://LEGION-9", ""},
		{`{"question":[1,null,[2,[3]],{"a":1},true]}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · 1,,2,3,[object Object],true · dispatch://LEGION-9", ""},
		{`{"question":{"valueOf":1}}`, nil, nil, "- 1m 30s · P1 · LEGION-9: Bundle · asked of nobody · [object Object] · dispatch://LEGION-9", ""},
		{`{"question":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"question":{"toString":1,"valueOf":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"owner":null,"priority":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"owner":null,"age_seconds":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
		{`{"owner":null,"ref":"/issues/LEGION-9/artifacts/%E0"}`, nil, nil, "", "TypeError: Cannot destructure property 'issue' from null or undefined value"},
		{`{"question":{"toString":1},"ref":"/issues/LEGION-9/artifacts/%E0"}`, nil, nil, "", "TypeError: No default value"},
		{`{"ref":"/issues/LEGION-9/artifacts/%E0"}`, nil, nil, "", "URIError: URI error"},
		{`{"ref":"/projects/CORE/documents/%E0%A4"}`, nil, nil, "", "URIError: URI error"},
		{`{"ref":{"toString":1}}`, nil, nil, "", "TypeError: No default value"},
	} {
		ask := summaryAskWith(t, test.override, test.drop)
		got, err := summaryOutcome(FormatOpenAsksSummary(hookkit.Object{{Key: "count", Value: 1.0}, {Key: "asks", Value: []any{ask}}}, "", test.asOf))
		if err == "" {
			lines := strings.Split(got, "\n")
			got = strings.Join(lines[3:len(lines)-2], "\n")
		}
		if got != test.want || err != test.err {
			t.Errorf("the line of %s less %q =\n%q, %q\nwant\n%q, %q", test.override, test.drop, got, err, test.want, test.err)
		}
	}
}

func TestOpenAskAgeReadsNumbersAsJavaScriptDoes(t *testing.T) {
	for _, test := range []struct {
		seconds any
		want    string
	}{
		{25 * 3600.0, "1d 1h"}, {nil, "0s"}, {math.NaN(), "NaNd NaNh"}, {math.Inf(1), "Infinityd NaNh"},
		{hookkit.Undefined, "NaNd NaNh"}, {math.Copysign(0, -1), "0s"}, {"1e400", "Infinityd NaNh"},
		{hookkit.Object{{Key: "toString", Value: 1.0}}, ""},
		{"90000", "1d 1h"}, {" 90000\n", "1d 1h"}, {"", "0s"}, {"   ", "0s"}, {"0x10", "16s"}, {"0X1F", "31s"},
		{"0b11", "3s"}, {"-5", "0s"}, {"+90", "1m 30s"}, {"1_000", "NaNd NaNh"}, {"1,5", "NaNd NaNh"},
		{true, "1s"}, {false, "0s"}, {[]any{}, "0s"}, {[]any{"90000"}, "1d 1h"}, {[]any{1.0, 2.0}, "NaNd NaNh"},
		{hookkit.Object{}, "NaNd NaNh"}, {hookkit.Object{{Key: "valueOf", Value: 1.0}}, "NaNd NaNh"},
		{"Infinity", "Infinityd NaNh"}, {"infinity", "NaNd NaNh"}, {"  12.9e1 ", "2m 9s"}, {"\u2028 7 \u3000", "7s"},
		{"0x", "NaNd NaNh"}, {"00", "0s"}, {"1e", "NaNd NaNh"}, {"0x1G", "NaNd NaNh"}, {".", "NaNd NaNh"},
		{"+", "NaNd NaNh"}, {"-0", "0s"},
	} {
		if got := OpenAskAge(test.seconds); got != test.want {
			t.Errorf("OpenAskAge(%#v) = %q, want %q", test.seconds, got, test.want)
		}
	}
	if _, err := OpenAskAgeJS(hookkit.Object{{Key: "toString", Value: 1.0}}); err == nil || err.Error() != "No default value" {
		t.Errorf("OpenAskAgeJS of an object with its own toString gives %v, want the TypeError No default value", err)
	}
}

func TestOwnerTitleReadsOwnersThatAreNotObjectsAsEmpty(t *testing.T) {
	for _, test := range []struct{ owner, want string }{
		{"5", ""}, {"true", ""}, {"[]", ""}, {`"s"`, ""}, {"{}", ""}, {`{"issue":{"key":"K-1","title":"T"}}`, "K-1: T"},
	} {
		got, err := OwnerTitle(summaryDecode(t, test.owner))
		if got != test.want || err != nil {
			t.Errorf("OwnerTitle(%s) = %q, %v, want %q", test.owner, got, err, test.want)
		}
	}
	for _, owner := range []any{nil, hookkit.Undefined} {
		if _, err := OwnerTitle(owner); err == nil || err.Error() != "Cannot destructure property 'issue' from null or undefined value" {
			t.Errorf("OwnerTitle(%#v) gives %v, want the destructuring TypeError", owner, err)
		}
	}
}

func TestLinkBaseOfKeepsOnlyAPlainURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://host.example":           "https://host.example",
		"http://127.0.0.1:4321/x/":       "http://127.0.0.1:4321/x/",
		"http://user@host.example":       "",
		"http://user:secret@127.0.0.1:9": "",
		"http://host.example/?q":         "",
		"":                               "",
	} {
		if got := LinkBaseOf(url); got != want {
			t.Errorf("LinkBaseOf(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestLinkForResolvesAsBunDoes(t *testing.T) {
	const base = "https://host.example/base/path"
	for _, test := range []struct{ href, base, want, err string }{
		{`"dispatch://LEGION-9/ask/ask-11"`, "", "dispatch://LEGION-9/ask/ask-11", ""},
		{`"/issues/LEGION-9#ask-9"`, "", "dispatch://LEGION-9", ""},
		{`"/issues/LEGION-9/asks/ask-1"`, "", "dispatch://LEGION-9/ask/ask-1", ""},
		{`"/projects/CORE/documents/handbook-md?ask=a1"`, "", "dispatch://CORE/artifact/handbook-md/ask/a1", ""},
		{`"/projects/CORE"`, "", "/projects/CORE", ""},
		{"undefined", "", "undefined", ""},
		{"null", "", "null", ""},
		{"{}", "", "[object Object]", ""},
		{"7", "", "7", ""},
		{"[1,2]", "", "1,2", ""},
		{`"http://[::1"`, "", "http://[::1", ""},
		{`"https://elsewhere.test/issues/LEGION-9"`, "", "https://elsewhere.test/issues/LEGION-9", ""},
		{`"//dispatch.invalid/issues/LEGION-9/spec"`, "", "dispatch://LEGION-9/spec", ""},
		{`"HTTP://DISPATCH.INVALID:80/issues/LEGION-9"`, "", "dispatch://LEGION-9", ""},
		{`"https://dispatch.invalid/issues/LEGION-9"`, "", "https://dispatch.invalid/issues/LEGION-9", ""},
		{`"/issues/LEGION-9/"`, "", "dispatch://LEGION-9", ""},
		{`"/issues/LEGION-9//"`, "", "/issues/LEGION-9//", ""},
		{`"/issues/LEGION-9/spec/"`, "", "dispatch://LEGION-9/spec", ""},
		{`"/issues/LEGION-9/spec//"`, "", "/issues/LEGION-9/spec//", ""},
		{`"/issues/LEGION-9//spec"`, "", "/issues/LEGION-9//spec", ""},
		{`"/issues/LEGION-9/asks/"`, "", "/issues/LEGION-9/asks/", ""},
		{`"/issues/LEGION-9/asks/x/"`, "", "dispatch://LEGION-9/ask/x", ""},
		{`"/issues/LEGION-9/asks/x/y"`, "", "/issues/LEGION-9/asks/x/y", ""},
		{`"/issues/LEGION-9/conversation"`, "", "dispatch://LEGION-9/log", ""},
		{`"/issues/LEGION-9/log"`, "", "dispatch://LEGION-9/log", ""},
		{`"/issues/LEGION-9/decisions#b-x"`, "", "dispatch://LEGION-9/decisions", ""},
		{`"/issues/LEGION-9/artifact/n%41?v=2#b-x"`, "", "dispatch://LEGION-9/artifact/nA@v2", ""},
		{`"/issues/LEGION-9/artifacts/notes?v=#b-x"`, "", "dispatch://LEGION-9/artifact/notes#b-x", ""},
		{`"/issues/LEGION-9/artifacts/notes?v=x#b-x"`, "", "dispatch://LEGION-9/artifact/notes", ""},
		{`"/issues/LEGION-9/spec?v=0#b-x"`, "", "dispatch://LEGION-9/spec", ""},
		{`"/issues/LEGION-9/spec?v=#b-x"`, "", "dispatch://LEGION-9/spec#b-x", ""},
		{`"/issues/LEGION-9/spec?ask=%25"`, "", "/issues/LEGION-9/spec?ask=%25", ""},
		{`"/issues/LEGION-9/spec?ask=a%2Fb"`, "", "/issues/LEGION-9/spec?ask=a%2Fb", ""},
		{`"/issues/LEGION-9/spec?comment="`, "", "/issues/LEGION-9/spec?comment=", ""},
		{`"/issues/LEGION-9/spec?comment=c&comment=d"`, "", "dispatch://LEGION-9/comment/c", ""},
		{`"/issues/LEGION-9/spec?comment=%01"`, "", "/issues/LEGION-9/spec?comment=%01", ""},
		{`"/issues/LEGION-9/spec?comment=%2501"`, "", "/issues/LEGION-9/spec?comment=%2501", ""},
		{`"/issues/LEGION-9/spec#b-%01"`, "", "dispatch://LEGION-9/spec", ""},
		{`"/issues/LEGION-9/spec#b-a b"`, "", "dispatch://LEGION-9/spec#b-a%20b", ""},
		{`"/issues/LEGION-9/spec#b-é"`, "", "dispatch://LEGION-9/spec#b-%C3%A9", ""},
		{`"/issues/LEGION-9/spec#b-a%40b"`, "", "dispatch://LEGION-9/spec#b-a%40b", ""},
		{`"/issues/LEGION-9/asks/ask 1#b-b%2Fc"`, "", "dispatch://LEGION-9/ask/ask%201#b-b%2Fc", ""},
		{`"/issues/LEGION-9/comments/c#b-x?y"`, "", "dispatch://LEGION-9/comment/c#b-x%3Fy", ""},
		{`"/agents/s%20x/artifacts/a%41?v=3"`, "", "dispatch://agent/s x/artifact/aA@v3", ""},
		{`"/agents/s%20x/artifacts/a%E0?v=3"`, "", "/agents/s%20x/artifacts/a%E0?v=3", ""},
		{`"/agents/s/artifacts/a/"`, "", "dispatch://agent/s/artifact/a", ""},
		{`"/agents/s/artifacts/a//"`, "", "/agents/s/artifacts/a//", ""},
		{`"/agents//artifacts/a"`, "", "/agents//artifacts/a", ""},
		{`"/projects/CORE/documents/h?version=3#b-x"`, "", "dispatch://CORE/artifact/h@v3", ""},
		{`"/projects/CORE/documents/h?version=#b-x"`, "", "dispatch://CORE/artifact/h#b-x", ""},
		{`"/projects/CORE/documents/h?comment=c&ask=a"`, "", "/projects/CORE/documents/h?comment=c&ask=a", ""},
		{`"/projects/CORE/documents/h%20x/"`, "", "dispatch://CORE/artifact/h x", ""},
		{`"/projects/core/documents/h"`, "", "/projects/core/documents/h", ""},
		{`"/issues/LEGION-09"`, "", "/issues/LEGION-09", ""},
		{`"/issues/LEGION-9x"`, "", "/issues/LEGION-9x", ""},
		{`"/issues/L-9"`, "", "/issues/L-9", ""},
		{`"/issues/LEGION-9/spec?ask=a+b%20c"`, "", "dispatch://LEGION-9/ask/a b c", ""},
		{`"  /issues/LEGION-9/spec\t"`, "", "dispatch://LEGION-9/spec", ""},
		{`"/issues/LEGION-9/spec?ask=%C3%A9"`, "", "dispatch://LEGION-9/ask/é", ""},
		{`"/issues/LEGION-9/artifacts/%C3%A9"`, "", "dispatch://LEGION-9/artifact/é", ""},
		{`"/issues/LEGION-9/artifacts/%C3"`, "", "", "URIError: URI error"},
		{`"/issues/LEGION-9/artifacts/%"`, "", "", "URIError: URI error"},
		{`"/issues/LEGION-9/artifacts/%ED%A0%80"`, "", "", "URIError: URI error"},
		{`"/issues/LEGION-9/artifacts/%F0%9F%93%8A#b-%F0%9F%93%8A"`, "", "dispatch://LEGION-9/artifact/📊#b-%F0%9F%93%8A", ""},
		{`"/issues/LEGION-9/asks/%E0"`, "", "dispatch://LEGION-9/ask/%E0", ""},
		{`"/issues/LEGION-9/spec?ask=a#b-x"`, "", "dispatch://LEGION-9/ask/a", ""},
		{`"/issues/LEGION-9/spec?comment=%E0"`, "", "dispatch://LEGION-9/comment/\ufffd", ""},
		{`"\\issues\\LEGION-9"`, "", "dispatch://LEGION-9", ""},
		{`"/issues/LEGION-9/spec?ask=%2"`, "", "/issues/LEGION-9/spec?ask=%2", ""},
		{`"/issues/LEGION-9/decisions/"`, "", "dispatch://LEGION-9/decisions", ""},
		{`"/x/../issues/LEGION-9"`, "", "dispatch://LEGION-9", ""},
		{`"/issues/LEGION-9/%73pec"`, "", "/issues/LEGION-9/%73pec", ""},
		{`"/issues/LEGION-9/spec#b-%2561"`, "", "dispatch://LEGION-9/spec#b-%2561", ""},
		{`"/issues/LEGION-9/spec#b-%c3%a9"`, "", "dispatch://LEGION-9/spec#b-%C3%A9", ""},
		{`"/issues/LEGION-9/spec#b-x#y"`, "", "dispatch://LEGION-9/spec#b-x%23y", ""},
		{`"dispatch://LEGION-9/ask/ask-11"`, base, "dispatch://LEGION-9/ask/ask-11", ""},
		{`"/issues/LEGION-9/asks/ask-1"`, base, "https://host.example/issues/LEGION-9/asks/ask-1", ""},
		{`"issues/x"`, base, "https://host.example/base/issues/x", ""},
		{"undefined", base, "https://host.example/base/undefined", ""},
		{"null", base, "https://host.example/base/null", ""},
		{`"http://[::1"`, base, "http://[::1", ""},
		{`""`, base, "https://host.example/base/path", ""},
		{`"?q"`, base, "https://host.example/base/path?q", ""},
		{`"#h"`, base, "https://host.example/base/path#h", ""},
		{`"../../a b"`, base, "https://host.example/a%20b", ""},
		{"{}", base, "https://host.example/base/[object%20Object]", ""},
		{`{"toString":1}`, base, "", "TypeError: No default value"},
		{`{"toString":1}`, "", "", "TypeError: No default value"},
		{`"/issues/LEGION-9"`, "nope", "/issues/LEGION-9", ""},
		{`"/issues/LEGION-9#ask-9"`, "http://user:secretpassword1@127.0.0.1:9", "http://user:secretpassword1@127.0.0.1:9/issues/LEGION-9#ask-9", ""},
		{`"/issues/LEGION-9/asks/ask-1"`, "https://host.example", "https://host.example/issues/LEGION-9/asks/ask-1", ""},
		{`"x"`, "HTTP://Host.Example:443/a/", "http://host.example:443/a/x", ""},
	} {
		href := any(hookkit.Undefined)
		if test.href != "undefined" {
			href = summaryDecode(t, test.href)
		}
		got, err := summaryOutcome(LinkForJS(href, test.base))
		if got != test.want || err != test.err {
			t.Errorf("LinkForJS(%s, %q) = %q, %q, want %q, %q", test.href, test.base, got, err, test.want, test.err)
		}
		if plain := LinkFor(href, test.base); plain != test.want {
			t.Errorf("LinkFor(%s, %q) = %q, want %q", test.href, test.base, plain, test.want)
		}
	}
}

func TestDispatchRefFromURLReadsTheDashboardsPages(t *testing.T) {
	const server = "http://dispatch.test"
	long := strings.Repeat("a", 2683)
	for _, test := range []struct{ href, want string }{
		{"/issues/CORE-1/verification", "dispatch://CORE-1/verification"},
		{"/issues/CORE-1/plan", "dispatch://CORE-1/plan"},
		{"/issues/CORE-1/steps", "dispatch://CORE-1/steps"},
		{"/issues/CORE-1/conversation", "dispatch://CORE-1/log"},
		{"/issues/CORE-1/children", "dispatch://CORE-1/children"},
		{"/issues/CORE-1/artifacts", "dispatch://CORE-1/artifacts"},
		{"/issues/CORE-1/activity", "dispatch://CORE-1/activity"},
		{"/issues/CORE-1/decisions", "dispatch://CORE-1/decisions"},
		{"/issues/CORE-1/collaborators", "dispatch://CORE-1/collaborators"},
		{"/issues/CORE-1/artifacts/notes-md", "dispatch://CORE-1/artifact/notes-md"},
		{"/issues/CORE-1/artifacts/notes-md?v=2", "dispatch://CORE-1/artifact/notes-md@v2"},
		{"/issues/CORE-1/artifact/notes-md", "dispatch://CORE-1/artifact/notes-md"},
		{"/issues/CORE-1/artifact/notes-md?v=2", "dispatch://CORE-1/artifact/notes-md@v2"},
		{"/issues/CORE-1", "dispatch://CORE-1"},
		{"/issues/CORE-1/spec", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/decisions#b-ship-it", "dispatch://CORE-1/decisions"},
		{"/issues/CORE-1/comments/11111111-1111-4111-8111-111111111111", "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111"},
		{"/issues/CORE-1/asks/22222222-2222-4222-8222-222222222222", "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222"},
		{"/issues/CORE-1/messages/33333333-3333-4333-8333-333333333333", "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333"},
		{"/issues/CORE-1/spec?comment=44444444-4444-4444-8444-444444444444", "dispatch://CORE-1/comment/44444444-4444-4444-8444-444444444444"},
		{"/issues/CORE-1/artifacts/notes-md?comment=55555555-5555-4555-8555-555555555555", "dispatch://CORE-1/comment/55555555-5555-4555-8555-555555555555"},
		{"/issues/CORE-1/spec?ask=66666666-6666-4666-8666-666666666666", "dispatch://CORE-1/ask/66666666-6666-4666-8666-666666666666"},
		{"/issues/CORE-1/artifacts/notes-md?ask=77777777-7777-4777-8777-777777777777", "dispatch://CORE-1/ask/77777777-7777-4777-8777-777777777777"},
		{"/projects/CORE/documents/handbook-md", "dispatch://CORE/artifact/handbook-md"},
		{"/projects/CORE/documents/handbook-md?comment=88888888-8888-4888-8888-888888888888", "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888"},
		{"/projects/CORE/documents/handbook-md?ask=99999999-9999-4999-8999-999999999999", "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999"},
		{"/issues/CORE-1/spec#b-ship-it", "dispatch://CORE-1/spec#b-ship-it"},
		{"/issues/CORE-1/artifacts/notes-md#b-ship-it", "dispatch://CORE-1/artifact/notes-md#b-ship-it"},
		{"/projects/CORE/documents/handbook-md#b-ship-it", "dispatch://CORE/artifact/handbook-md#b-ship-it"},
		{"/issues/CORE-1/comments/11111111-1111-4111-8111-111111111111#b-b2", "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2"},
		{"/issues/CORE-1/messages/33333333-3333-4333-8333-333333333333#b-b2", "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333#b-b2"},
		{"/issues/CORE-1/asks/22222222-2222-4222-8222-222222222222#b-b3", "dispatch://CORE-1/ask/22222222-2222-4222-8222-222222222222#b-b3"},
		{"/projects/CORE/documents/handbook-md?comment=88888888-8888-4888-8888-888888888888#b-b2", "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888"},
		{"/projects/CORE/documents/handbook-md?ask=99999999-9999-4999-8999-999999999999#b-b2", "dispatch://CORE/artifact/handbook-md/ask/99999999-9999-4999-8999-999999999999"},
		{"/issues/CORE-1/spec#b-d%C3%A9cision%3A1", "dispatch://CORE-1/spec#b-d%C3%A9cision%3A1"},
		{"/issues/CORE-1/spec#top", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/spec?v=2#b-ship-it", "dispatch://CORE-1/artifact/spec@v2"},
		{"/issues/CORE-1/artifacts/notes-md?v=2#b-ship-it", "dispatch://CORE-1/artifact/notes-md@v2"},
		{"/projects/CORE/documents/handbook-md?version=3#b-ship-it", "dispatch://CORE/artifact/handbook-md@v3"},
		{"/issues/CORE-1/log", "dispatch://CORE-1/log"},
		{"/issues/CORE-1/settings", ""},
		{"/issues/CORE-1/artifactz/notes-md", ""},
		{"/issues/CORE-1/spec?comment=c1&ask=a1", ""},
		{"/issues/CORE-1/spec#b-ship_it", "dispatch://CORE-1/spec#b-ship%5Fit"},
		{"/issues/CORE-1/spec?comment=44444444-4444-4444-8444-444444444444#b-ship-it", "dispatch://CORE-1/comment/44444444-4444-4444-8444-444444444444"},
		{"/issues/CORE-1/artifacts/notes-md?v=2&comment=44444444-4444-4444-8444-444444444444#b-b2", "dispatch://CORE-1/comment/44444444-4444-4444-8444-444444444444"},
		{"/projects/CORE/documents/handbook-md?version=3&comment=88888888-8888-4888-8888-888888888888#b-b2", "dispatch://CORE/artifact/handbook-md/comment/88888888-8888-4888-8888-888888888888"},
		{"/issues/CORE-1/asks/66666666-6666-4666-8666-666666666666#b-b3@v2", "dispatch://CORE-1/ask/66666666-6666-4666-8666-666666666666"},
		{"/issues/CORE-1/spec#b-ship-it@v2", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/spec#b-%ZZ", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/spec#b-", "dispatch://CORE-1/spec"},
		{"/issues/CORE-1/documents/notes-md", ""},
		{"/issues/CORE-1/artifacts/" + long + "#b-%C3%A9", "dispatch://CORE-1/artifact/" + long + "#b-%C3%A9"},
		{"/projects/CORE/documents/handbook-md?version=3&version=x", "dispatch://CORE/artifact/handbook-md@v3"},
	} {
		got, ok, err := summaryDispatchRef(server+test.href, server)
		if err != nil || ok != (test.want != "") || got != test.want {
			t.Errorf("dispatchRefFromUrl(%s) = %q, %v, %v, want %q", test.href, got, ok, err, test.want)
		}
	}
	if got, ok, err := summaryDispatchRef("http://elsewhere.test/issues/CORE-1", server); ok || err != nil {
		t.Errorf("dispatchRefFromUrl of another server's page = %q, %v, %v, want no reference", got, ok, err)
	}
}
