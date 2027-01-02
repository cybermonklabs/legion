package eventkit

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func eventsWithOneTree(rows int, tree string) []model.Event {
	shared := json.RawMessage(tree)
	events := make([]model.Event, rows)
	for i := range events {
		events[i] = model.Event{
			ID:        int64(i + 1),
			CreatedAt: time.Date(2026, 12, 29, 1, 2, 3, 0, time.UTC),
			Payload:   json.RawMessage(`{"z":null,"a":[],"body":"<>&` + "\u2028\u2029" + `"}`),
			Trees:     map[string]json.RawMessage{"payload.body": shared, "payload.a": shared},
		}
	}
	return events
}

func eventsWithTextsOfTheirOwn(rows int) []model.Event {
	events := eventsWithOneTree(rows, `{"type":"doc"}`)
	for i := range events {
		var text strings.Builder
		for part := range 16 {
			_, _ = fmt.Fprintf(&text, "%x", sha256.Sum256([]byte(fmt.Sprint(i, part))))
		}
		events[i].Payload = json.RawMessage(`{"body":"` + text.String() + `"}`)
	}
	return events
}

func jsonEncoderLine(t *testing.T, body any) []byte {
	t.Helper()
	var line bytes.Buffer
	if err := json.NewEncoder(&line).Encode(body); err != nil {
		t.Fatal(err)
	}
	return line.Bytes()
}

func roomy(answer []byte) bool { return cap(answer) > len(answer)+len(answer)/4+512 }

func readForTrees(t *testing.T) *http.Request {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.Header.Set("Dispatch-Trees", "1")
	return request
}

func TestAnAnswerWithTreesHasTheBytesOfJSONsEncoder(t *testing.T) {
	t.Parallel()
	events := eventsWithOneTree(20, `{"type":"doc","content":[{"type":"text","text":"<>&`+"\u2028\u2029"+`"}]}`)
	for name, body := range map[string]any{
		"no event":                           []model.Event{},
		"the events":                         events,
		"scoped events":                      ScopedEvents(events),
		"a log's page":                       wirekit.LogPage[model.Event]{Items: events, Limit: 20},
		"100 events with texts of their own": eventsWithTextsOfTheirOwn(100),
		"145 events with texts of their own": eventsWithTextsOfTheirOwn(145),
	} {
		want := jsonEncoderLine(t, body)

		sent := httptest.NewRecorder()
		answerkit.WriteTreesJSON(sent, readForTrees(t), body)
		if sent.Code != http.StatusOK || sent.Header().Get("Content-Type") != "application/json" || !bytes.Equal(sent.Body.Bytes(), want) {
			t.Errorf("%s: the answer is %d with %d bytes, want 200 with the encoder's %d", name, sent.Code, sent.Body.Len(), len(want))
		}

		plain, gzipped, err := wirekit.EncodeListAnswer(body, false)
		if err != nil || gzipped || !bytes.Equal(plain, want) {
			t.Errorf("%s: the plain list has %d bytes, compressed %t, error %v, want the encoder's %d", name, len(plain), gzipped, err, len(want))
		}

		if roomy(plain) {
			t.Errorf("%s: the plain list holds room for %d bytes, want little more than its %d", name, cap(plain), len(plain))
		}

		packed, gzipped, err := wirekit.EncodeListAnswer(body, true)
		if err != nil || gzipped != (len(want) >= wirekit.CompressibleMinimum) {
			t.Fatalf("%s: a list of %d bytes is compressed %t, error %v", name, len(want), gzipped, err)
		}
		if roomy(packed) {
			t.Errorf("%s: the list asked for compressed holds room for %d bytes, want little more than its %d", name, cap(packed), len(packed))
		}
		if gzipped {
			unpacked, err := gzip.NewReader(bytes.NewReader(packed))
			if err != nil {
				t.Fatal(err)
			}
			if packed, err = io.ReadAll(unpacked); err != nil {
				t.Fatal(err)
			}
		}
		if !bytes.Equal(packed, want) {
			t.Errorf("%s: the list asked for compressed holds %d bytes, want the encoder's %d", name, len(packed), len(want))
		}
	}
}

// Not parallel: it reads the bytes the whole process allocates.
func TestAnAnswerDoesNotHoldATreeForEachRowThatRepeatsIt(t *testing.T) {
	tree := `{"type":"doc","text":"` + strings.Repeat("x", 1<<20) + `"}`
	for name, encode := range map[string]func(body any){
		"written as it is encoded": func(body any) {
			answerkit.WriteTreesJSON(&unheldAnswer{header: http.Header{}}, readForTrees(t), body)
		},
		"kept compressed": func(body any) {
			if _, _, err := wirekit.EncodeListAnswer(body, true); err != nil {
				t.Fatal(err)
			}
		},
	} {
		allocated := func(rows int) uint64 {
			body := eventsWithOneTree(rows, tree)
			encode(body)
			runtime.GC()
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			encode(body)
			runtime.ReadMemStats(&after)
			return after.TotalAlloc - before.TotalAlloc
		}
		few, many := allocated(2), allocated(16)
		t.Logf("%s: %d bytes for 2 rows, %d for 16", name, few, many)
		if many > few+8<<20 {
			t.Errorf("%s: 16 rows of one tree of 1 MiB allocate %d bytes and 2 rows %d, want no tree held for each row", name, many, few)
		}
	}
}

type unheldAnswer struct {
	header http.Header
	writes int
	fails  error
}

func (w *unheldAnswer) Header() http.Header { return w.header }
func (w *unheldAnswer) WriteHeader(int)     {}
func (w *unheldAnswer) Write(body []byte) (int, error) {
	w.writes++
	if w.fails != nil {
		return 0, w.fails
	}
	return len(body), nil
}

func TestAnAnswerWithTreesThatCannotEndCutsTheConnection(t *testing.T) {
	t.Parallel()
	broken := errors.New("the client's connection is broken")
	for name, row := range map[string]struct {
		body   any
		fails  error
		writes int
	}{
		"a write that fails":           {eventsWithOneTree(64, `{"type":"doc","text":"`+strings.Repeat("x", 8192)+`"}`), broken, 1},
		"a value that JSON cannot say": {[]any{math.Inf(1)}, nil, 0},
	} {
		answer := &unheldAnswer{header: http.Header{}, fails: row.fails}
		func() {
			defer func() {
				if stopped := recover(); stopped != http.ErrAbortHandler {
					t.Errorf("%s: the handler stopped with %v, want %v", name, stopped, http.ErrAbortHandler)
				}
			}()
			answerkit.WriteTreesJSON(answer, readForTrees(t), row.body)
		}()
		if answer.writes != row.writes {
			t.Errorf("%s: %d writes reached the client, want %d", name, answer.writes, row.writes)
		}
	}
	if _, _, err := wirekit.EncodeListAnswer([]any{math.Inf(1)}, true); err == nil {
		t.Error("a list that JSON cannot say is an answer, want an error before the first byte")
	}
}
