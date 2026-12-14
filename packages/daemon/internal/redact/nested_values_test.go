package redact

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"
)

func TestNestedValuesRedactsStringsWithoutChangingValues(t *testing.T) {
	t.Parallel()
	credentialed := "https://user:" + planted + "@example.invalid/check?token=" + planted
	shown := "https://" + URLWithCredentials + "/check"
	input := struct {
		Contexts []string       `json:"contexts"`
		Nested   map[string]any `json:"nested"`
		Empty    []string       `json:"empty"`
		Absent   string         `json:"absent,omitempty"`
		Count    uint64         `json:"count"`
		At       time.Time      `json:"at"`
	}{
		Contexts: []string{"ci / ordinary", credentialed},
		Nested: map[string]any{
			"message": "quoted \"" + credentialed + "\"\nnext",
			"raw":     json.RawMessage(`{"context":"https\u003a\/\/user:` + planted + `@example.invalid/check"}`),
		},
		Empty: []string{}, Count: 9007199254740993,
		At: time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.FixedZone("offset", -7*60*60)),
	}
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, HandlerOptions(nil))).Info("nested values", NestedValues([]any{
		slog.Any("value", input), slog.String("ordinary", "ci / ordinary"), slog.Bool("flag", false),
	})...)
	decoder := json.NewDecoder(&logged)
	decoder.UseNumber()
	var line map[string]any
	if err := decoder.Decode(&line); err != nil {
		t.Fatal(err)
	}
	value := line["value"].(map[string]any)
	want := map[string]any{
		"contexts": []any{"ci / ordinary", shown},
		"nested": map[string]any{
			"message": "quoted \"" + shown + "\"\nnext",
			"raw":     map[string]any{"context": shown},
		},
		"empty": []any{}, "count": json.Number("9007199254740993"),
		"at": "2026-01-02T03:04:05.123456-07:00",
	}
	if !reflect.DeepEqual(value, want) {
		t.Errorf("nested value = %#v, want %#v", value, want)
	}
	if line["ordinary"] != "ci / ordinary" || line["flag"] != false {
		t.Errorf("ordinary attributes changed: %#v", line)
	}
	after, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("logging changed its input: before %s, after %s", before, after)
	}
}
