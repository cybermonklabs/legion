package modelbytes

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/leanwire"
)

type Copy struct {
	*leanwire.Copy
	requireLinked bool
}

func NewCopy(env string) Copy {
	return Copy{Copy: leanwire.NewCopy(env), requireLinked: os.Getenv("MODELS_DEPTH") != ""}
}

var byteStrings = jsonv2.WithMarshalers(jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(writeBytes),
	// An optional string, such as proxyrules.ExactQuery, whose own MarshalJSON would replace
	// invalid UTF-8.
	jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, q interface{ Value() (string, bool) }) error {
		s, ok := q.Value()
		if !ok {
			return enc.WriteToken(jsontext.Null)
		}
		return writeBytes(enc, s)
	}),
))

func writeBytes(enc *jsontext.Encoder, s string) error {
	for i := range len(s) {
		if s[i] < 128 {
			continue
		}
		var out strings.Builder
		out.Grow(len(s))
		out.WriteString(s[:i])
		for j := i; j < len(s); j++ {
			out.WriteRune(rune(s[j]))
		}
		return enc.WriteToken(jsontext.String(out.String()))
	}
	return enc.WriteToken(jsontext.String(s))
}

func marshal(v any) ([]byte, error) {
	return jsonv2.Marshal(v, json.DefaultOptionsV1(), byteStrings)
}

func Line(probes []leanwire.Probe) ([]byte, error) {
	calls := make([]map[string]any, len(probes))
	for i, p := range probes {
		calls[i] = p.Call
	}
	return marshal(map[string]any{"calls": calls})
}

func (c Copy) Compare(t testing.TB, probes []leanwire.Probe) {
	t.Helper()
	if c.requireLinked && !c.Linked() {
		t.Fatal("the formal model run must link the Lean copy with the leanlink tag and cgo")
	}
	line, err := Line(probes)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Answers []json.RawMessage `json:"answers"`
		Error   string            `json:"error"`
	}
	response := c.Serve(t, line)
	if err := json.Unmarshal(response, &reply); err != nil {
		t.Fatalf("decode model response %q: %v", response, err)
	}
	if reply.Error != "" || len(reply.Answers) != len(probes) {
		t.Fatalf("model answered %d of %d calls: %q", len(reply.Answers), len(probes), reply.Error)
	}
	for i, p := range probes {
		want, err := marshal(p.Answer)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decode(t, want), decode(t, reply.Answers[i])) {
			call, _ := marshal(p.Call)
			t.Fatalf("Go and the Lean copy disagree on %v\ncall: %s\nlean: %s\ngo:   %s", p.Call["fn"], call, reply.Answers[i], want)
		}
	}
}

func decode(t testing.TB, b []byte) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decode answer %q: %v", b, err)
	}
	return v
}
