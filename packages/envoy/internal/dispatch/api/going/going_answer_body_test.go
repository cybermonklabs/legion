package going

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type randomAnswer struct {
	random *rand.Rand
	text   strings.Builder
}

var (
	randomAnswerKeys  = []string{"title", "name", "body", "labels", "blocked_by", "needs", "filters", "key", "items", "project", "id", "parent", "total", "kind"}
	randomAnswerTexts = []string{"FERRY", "FERRY-12", "VAULT", "VAULT-3", "Ferry", "ab", "X", "A1", "AB-", "FERRY-12 and VAULT-3", "", "NOPE-1x", "Q9", "see ZED-4"}
)

func (r *randomAnswer) value(depth int) {
	switch pick := r.random.IntN(10); {
	case depth < 4 && pick < 3:
		r.text.WriteByte('{')
		for i := range r.random.IntN(5) {
			if i > 0 {
				r.text.WriteByte(',')
			}
			r.text.WriteString(strconv.Quote(randomAnswerKeys[r.random.IntN(len(randomAnswerKeys))]))
			r.text.WriteByte(':')
			r.value(depth + 1)
		}
		r.text.WriteByte('}')
	case depth < 4 && pick < 5:
		r.text.WriteByte('[')
		for i := range r.random.IntN(5) {
			if i > 0 {
				r.text.WriteByte(',')
			}
			r.value(depth + 1)
		}
		r.text.WriteByte(']')
	case pick < 8:
		r.text.WriteString(strconv.Quote(randomAnswerTexts[r.random.IntN(len(randomAnswerTexts))]))
	case pick < 9:
		r.text.WriteString(strconv.Itoa(r.random.IntN(300)))
	default:
		r.text.WriteString([]string{"true", "false", "null"}[r.random.IntN(3)])
	}
}

func TestOneDecodeOfAnAnswerReadsItAsTheDecodeAndTheTokenPassDid(t *testing.T) {
	bodies := []string{
		``, `null`, `"FERRY-3"`, `["FERRY-3", "VAULT"]`, `{"key":"FERRY-1","key":"VAULT-2"}`, "{\"title\":\"FERRY-1 \xff\"}",
		`{"a":"FERRY-1"} x`, `{"a":"FERRY-1"} {"b":"VAULT-2"}`, `{"total":1e400}`, `{"key":"\ud800"}`, `{"filters":{"project":"FERRY"},"project":"VAULT"}`,
		`{"items":[{"key":"FERRY-1","title":"see VAULT-2","blocked_by":["ZED-4"],"labels":["Q9"]}],"total":1}`,
		`{"filters":["FERRY"],"needs":"VAULT-3","parent":{"needs":[{"key":"ZED-4"}]}}`,
	}
	random := rand.New(rand.NewPCG(1588, 308))
	for range 2000 {
		answer := randomAnswer{random: random}
		answer.value(0)
		bodies = append(bodies, answer.text.String())
	}
	var strict, loose, named int
	for _, body := range bodies {
		decoded := &goingAnswerBody{raw: []byte(body)}
		var want any
		wantErr := json.Unmarshal([]byte(body), &want)
		got, gotErr := decoded.value()
		if (gotErr == nil) != (wantErr == nil) || wantErr == nil && !reflect.DeepEqual(got, want) {
			t.Errorf("%q decodes once to %#v (%v), and json.Unmarshal gave %#v (%v)", body, got, gotErr, want, wantErr)
		}
		if _, ok := decoded.strictTree(); ok {
			strict++
		} else {
			loose++
		}
		for _, identities := range []bool{true, false} {
			words, names := decoded.words(identities)
			wantWords, wantNames := goingAnswerRead([]byte(body), identities)
			if !slices.Equal(goingNamesIn(words), goingNamesIn(wantWords)) || !slices.Equal(names, wantNames) {
				t.Errorf("%q with identities %t: one decode names %v in its words and returns %v, the token pass named %v and returned %v",
					body, identities, goingNamesIn(words), names, goingNamesIn(wantWords), wantNames)
			}
			if identities && len(names) != 0 {
				named++
			}
		}
	}
	if strict < 1000 || loose < 8 || named < 200 {
		t.Fatalf("control: %d answers read from one decode, %d by the token pass, %d returned a name; the cases do not reach each path", strict, loose, named)
	}
}
