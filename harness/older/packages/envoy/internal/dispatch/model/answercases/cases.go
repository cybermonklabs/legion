package answercases

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

type Case struct {
	Name     string
	Selected json.RawMessage
	Text     json.RawMessage
	Labels   []string
	Written  *string
	Line     string
}

func Read(t testing.TB, path string) []Case {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the answer cases: %v", err)
	}
	var rows []struct {
		Name     string          `json:"name"`
		Selected json.RawMessage `json:"selected"`
		Text     json.RawMessage `json:"text"`
		Line     *string         `json:"line"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil || len(rows) == 0 {
		t.Fatalf("read %d answer cases from %s: %v", len(rows), path, err)
	}
	cases := make([]Case, 0, len(rows))
	for _, row := range rows {
		if row.Selected == nil || row.Text == nil || row.Line == nil {
			t.Fatalf("%s: the row leaves out selected, text or line; each row names all three, null where the answer holds no labels or no text", row.Name)
		}
		c := Case{Name: row.Name, Selected: row.Selected, Text: row.Text, Line: *row.Line}
		if err := json.Unmarshal(row.Selected, &c.Labels); err != nil {
			t.Fatalf("%s: the selected %s is no list of labels: %v", row.Name, row.Selected, err)
		}
		if err := json.Unmarshal(row.Text, &c.Written); err != nil {
			t.Fatalf("%s: the text %s is no string: %v", row.Name, row.Text, err)
		}
		cases = append(cases, c)
	}
	return cases
}
