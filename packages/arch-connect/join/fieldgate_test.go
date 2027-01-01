package join

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func strp(s string) *string { return &s }

func progLine(id string) FactLine {
	l := FactLine{ID: id, Kind: "websocket", Gates: []string{"websocket", "placement"}, From: "prog:a|pkg:a|fn:dial", To: "prog:b|pkg:b|fn:serve",
		Name: "GET /stream", Coupling: strp("waits"), Words: strp("opens a stream to")}
	l.Ends.From = []FactCite{{File: "a.go", Line: 1, Role: "call", Via: &Via{Medium: "websocket", Name: "GET /stream", Role: "call"}}}
	l.Ends.To = []FactCite{{File: "b.go", Line: 2, Role: "serve"}}
	return l
}

func thingLine(id string) FactLine {
	l := FactLine{ID: id, Kind: "recorded:nats-stop", Gates: []string{"recorded:nats-stop"}, From: "thing:nats", To: "prog:b", Name: "NATS stopped", Words: strp("lost its connections")}
	l.Ends.To = []FactCite{{File: "b.go", Line: 2}}
	return l
}

func v1(verdict string, failed ...string) Verdict {
	return Verdict{ID: "x", Verdict: verdict, Failed: failed}
}

// One subtest per rule of the per-field gate; each fails with its rule off.
func TestFieldGateRules(t *testing.T) {
	type want struct {
		passes     bool
		from, to   string
		fieldWrong string
	}
	for _, c := range []struct {
		rule string
		line FactLine
		v    Verdict
		want want
	}{
		{"a right verdict is right everywhere", progLine("x"), v1("right"), want{true, "RIGHT", "RIGHT", ""}},
		{"a from.* claim is the from end", progLine("x"), v1("wrong", "from.program"), want{false, "WRONG", "RIGHT", ""}},
		{"a to.* claim is the to end", progLine("x"), v1("wrong", "to.node"), want{false, "RIGHT", "WRONG", ""}},
		{"a bare end claim is the code end", thingLine("x"), v1("wrong", "program", "code end"), want{false, "RIGHT", "WRONG", ""}},
		{"thing is the end when the end is a thing", thingLine("x"), v1("wrong", "thing"), want{false, "WRONG", "RIGHT", ""}},
		{"thing between two programs is the name", progLine("x"), v1("wrong", "thing"), want{true, "RIGHT", "RIGHT", "name"}},
		{"waits is the waits field", progLine("x"), v1("wrong", "waits"), want{true, "RIGHT", "RIGHT", "waits"}},
		{"roles.* is the role field", progLine("x"), v1("wrong", "roles.from"), want{true, "RIGHT", "RIGHT", "role"}},
		{"via.how is the words field", progLine("x"), v1("wrong", "via.how"), want{true, "RIGHT", "RIGHT", "words"}},
		{"words is the words field", thingLine("x"), v1("wrong", "words"), want{true, "RIGHT", "RIGHT", "words"}},
		{"a claim that names no end or field holds the line", progLine("x"), v1("wrong", "via.name"), want{false, "RIGHT", "RIGHT", ""}},
		{"a wrong verdict with no failed claim holds the line", progLine("x"), v1("wrong"), want{false, "RIGHT", "RIGHT", ""}},
		{"per-field form: right at one end, rightly open at the other", progLine("x"), Verdict{ID: "x", Real: "REAL", EndsFrom: "RIGHT", EndsTo: "OPEN_RIGHT",
			Fields: map[string]*string{"waits": strp("RIGHT"), "role": strp("RIGHT"), "name": strp("RIGHT"), "words": strp("RIGHT")}}, want{true, "RIGHT", "OPEN_RIGHT", ""}},
		{"per-field form: an incomplete end holds the line", progLine("x"), Verdict{ID: "x", Real: "REAL", EndsFrom: "INCOMPLETE", EndsTo: "RIGHT"}, want{false, "INCOMPLETE", "RIGHT", ""}},
		{"per-field form: a false line is held", progLine("x"), Verdict{ID: "x", Real: "FALSE", EndsFrom: "RIGHT", EndsTo: "RIGHT"}, want{false, "RIGHT", "RIGHT", ""}},
	} {
		t.Run(c.rule, func(t *testing.T) {
			j := Judge(c.v, c.line)
			if j.Passes() != c.want.passes || j.EndsFrom != c.want.from || j.EndsTo != c.want.to {
				t.Errorf("passes %v from %s to %s, want %+v (%+v)", j.Passes(), j.EndsFrom, j.EndsTo, c.want, j)
			}
			for f, s := range j.Fields {
				if c.v.Real != "" && c.v.Fields == nil {
					break
				}
				if (s == "RIGHT") == (f == c.want.fieldWrong) {
					t.Errorf("field %s: %s, want the wrong field to be %q", f, s, c.want.fieldWrong)
				}
			}
			if c.want.fieldWrong != "" && j.Fields[c.want.fieldWrong] != "WRONG" {
				t.Errorf("field %s not judged wrong: %+v", c.want.fieldWrong, j.Fields)
			}
		})
	}
	j := Judge(Verdict{ID: "x", Real: "REAL", EndsFrom: "RIGHT", EndsTo: "RIGHT", Fields: map[string]*string{"role": strp("RIGHT")}}, progLine("x"))
	all := Judge(v1("right"), progLine("y"))
	if fg := fieldGates([]Judged{j, all}); fg[0].Field != "waits" || fg[0].Passed || fg[0].Claimed != 2 || !fg[1].Passed {
		t.Errorf("an unread field passed: %+v", fg)
	}
	if fg := fieldGates([]Judged{Judge(v1("right"), thingLine("x"))}); fg[0].Passed || fg[0].Claimed != 0 || !fg[3].Passed {
		t.Errorf("a field no line claims: %+v", fg)
	}
}

// A shown line loses each field that failed under its kind's key, and only a shown line.
func TestShownLineDropsFailedFields(t *testing.T) {
	lines := []FactLine{progLine("shown"), progLine("held")}
	gates := []GateEntry{
		{Key: "websocket", Passed: true, Fields: []FieldGate{{Field: "waits"}, {Field: "role", Passed: true}, {Field: "name"}, {Field: "words"}}},
		{Key: "placement", Passed: true},
	}
	applyFields(lines, gates, map[string]bool{"shown": true})
	s := lines[0]
	if s.Coupling != nil || s.Name != "" || s.Words != nil {
		t.Errorf("failed fields kept: coupling %v name %q words %v", s.Coupling, s.Name, s.Words)
	}
	if s.Ends.From[0].Role != "call" || s.Ends.From[0].Via.Role != "call" {
		t.Errorf("a passed field was dropped (placement has no field results): %+v", s.Ends.From[0])
	}
	if h := lines[1]; h.Coupling == nil || h.Name == "" {
		t.Errorf("a line that is not shown lost its fields: %+v", h)
	}
	gates[0].Fields[1].Passed = false
	lines = []FactLine{progLine("shown")}
	applyFields(lines, gates, map[string]bool{"shown": true})
	if lines[0].Ends.From[0].Role != "" || lines[0].Ends.From[0].Via.Role != "" || lines[0].Ends.To[0].Role != "" {
		t.Errorf("a failed role was kept: %+v", lines[0].Ends)
	}
}

// A websocket review record in the first form (the verdicts under "items"), read again:
// all three lines are real and right at both ends; waits failed on one and the name on two.
func TestWebsocketRoundOneReadsAgain(t *testing.T) {
	var lines []FactLine
	for _, id := range []string{
		"sha256:12104a08468262a4e6d306aee0cc1d433df24f76915b48dda619f9f6f83309e4",
		"sha256:5f6c47d2e7e5089ffd6c0381f2561dd3a38ec831c11fbfcdb2ede6fedcab8a5e",
		"sha256:362d6bc61bdf9449bcf7d85fa00e3ab8d22988d6012ca9a47d63e7c0db958349",
	} {
		lines = append(lines, progLine(id))
	}
	g, err := GateFor("websocket", lines, "testdata")
	if err != nil {
		t.Fatal(err)
	}
	if g.PopulationDigest != "sha256:6cbd07e1a9c24558aa16d85526d8d71b5218d2a9d6a4c8e0c0216004f9d9f545" {
		t.Fatalf("population digest %s is not the round-1 bundle's", g.PopulationDigest)
	}
	if !g.Passed || g.Review == nil || g.Review.Reviewed != 3 || g.Review.Right != 3 || !strings.Contains(g.Why, "not shown, as not passed: waits, name") {
		t.Fatalf("gate %+v (review %+v)", g, g.Review)
	}
	got := map[string]FieldGate{}
	for _, fg := range g.Fields {
		got[fg.Field] = fg
	}
	if got["waits"] != (FieldGate{"waits", false, 3, 2}) || got["name"] != (FieldGate{"name", false, 3, 1}) || !got["role"].Passed || !got["words"].Passed {
		t.Errorf("fields %+v", g.Fields)
	}
}

// A line is gated by its kind key only: placement gates where a node sits, and its missing review
// holds no line.
func TestPlacementHoldsNoLine(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	e.mustRun()
	e.review("http", "66a79e824470cc3c743e281651d9d030", 1, "right", "")
	f := e.mustRun()
	if g := gateOf(f, "placement"); g.Passed || count(f, "in a drawable line") != 2 {
		t.Errorf("placement passed %v; drawable rows %d, want 2: %+v", g.Passed, count(f, "in a drawable line"), f.Counts)
	}
	passed := map[string]bool{}
	for _, g := range f.Gate {
		passed[g.Key] = g.Passed
	}
	shown := 0
	for _, l := range f.Lines {
		if slices.Contains(l.Gates, "placement") {
			t.Errorf("line %s lists placement in its gates: %v", l.ID, l.Gates)
		}
		ok := len(l.Gates) > 0
		for _, k := range l.Gates {
			ok = ok && passed[k]
		}
		if ok {
			shown++
		}
	}
	if shown == 0 {
		t.Error("the explorer's rule shows no line although the http key passed")
	}
}

// The bundle records what the reviewer saw of each sampled line's gated fields (name, coupling,
// words, roles), so that each field verdict can be checked against today's line later.
func TestSampleRecordsWhatTheReviewerSaw(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	f := e.mustRun()
	e.review("http", "66a79e824470cc3c743e281651d9d030", 1, "right", "")
	var b struct {
		Items []SampleItem `json:"items"`
	}
	if err := readJSON(filepath.Join(e.work, "bundle-http", "sample-http.json"), &b); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(f.Lines, func(l FactLine) bool { return slices.Contains(l.Gates, "http") })
	if len(b.Items) != 1 || i < 0 {
		t.Fatalf("items %d, http line %d", len(b.Items), i)
	}
	l, s := f.Lines[i], b.Items[0].Seen
	same := func(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	if s == nil || s.Name != l.Name || !same(s.Coupling, l.Coupling) || !same(s.Words, l.Words) || len(s.Roles.From)+len(s.Roles.To) == 0 {
		t.Errorf("seen %+v, line name %q coupling %v words %v", s, l.Name, l.Coupling, l.Words)
	}
}
