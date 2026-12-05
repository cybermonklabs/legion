package window

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A hand-written window file reads as encoding/json reads it, however its JSON is spelled:
// white space and members in any order, escaped strings, times in another zone or with a
// fraction of a second, a member named in another case or given twice, nulls and empty lists,
// path sets spaced out, and invalid UTF-8; and it is refused for a number with an exponent where
// a whole number stands, for a member no field names, and for anything after the window.
func TestAHandWrittenWindowFileReadsAsEncodingJSONReadsIt(t *testing.T) {
	t.Parallel()
	from, to := at(t, "2001-03-05T10:00:00Z"), at(t, "2001-03-05T12:00:00Z")
	plain := func(project string) Window {
		return Window{Format: Format, Project: project, From: from, To: to, TickInterval: Duration(5 * time.Minute)}
	}
	for _, row := range []struct {
		name    string
		text    string
		want    func() Window
		refusal string
	}{
		{
			name: "spaced, out of order, with nulls, empty lists and spaced path sets",
			text: `{
  "tickInterval": "5m0s",
  "issues": {"ACME-1": {"project": "ACME", "key": "ACME-1",
    "status": [ {"status": "backlog", "at": "2001-03-05T10:00:00Z"} ], "labels": null}},
  "project": "ACME", "format": 2,
  "from": "2001-03-05T10:00:00Z", "to": "2001-03-05T12:00:00Z",
  "parts": [ ], "caps": null,
  "pathSets": [ [ 3, 2 ], null, [ ] ]
}`,
			want: func() Window {
				w := plain("ACME")
				w.Parts = []Part{}
				w.Issues = map[string]*Issue{"ACME-1": {Key: "ACME-1", Project: "ACME",
					Status: []StatusAt{{At: from, Status: "backlog"}}}}
				w.PathSets = [][]int{{3, 5}, nil, {}}
				return w
			},
		},
		{
			name: "escaped strings",
			text: `{"format":2,"project":"AC\u004dE","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s","defaultAssignee":"person-1 \"the first\"\n"}`,
			want: func() Window {
				w := plain("ACME")
				w.DefaultAssignee = "person-1 \"the first\"\n"
				return w
			},
		},
		{
			name: "a member named in another case and a member given twice",
			text: `{"format":2,"Project":"OTHERA","project":"ACME","from":"2001-03-05T10:00:00Z",` +
				`"to":"2001-03-05T12:00:00Z","tickInterval":"5m0s"}`,
			want: func() Window { return plain("ACME") },
		},
		{
			name: "invalid UTF-8 in a string",
			text: "{\"format\":2,\"project\":\"AC\xffE\",\"from\":\"2001-03-05T10:00:00Z\"," +
				"\"to\":\"2001-03-05T12:00:00Z\",\"tickInterval\":\"5m0s\"}",
			want: func() Window { return plain("AC\uFFFDE") },
		},
		{
			name: "a fraction of a second",
			text: `{"format":2,"project":"ACME","from":"2001-03-05T10:00:00.25Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"}`,
			want: func() Window {
				w := plain("ACME")
				w.From = from.Add(250 * time.Millisecond)
				return w
			},
		},
		{
			name: "a number with an exponent where a whole number stands",
			text: `{"format":2e0,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"}`,
			refusal: "window: decode",
		},
		{
			name: "a member no field names",
			text: `{"format":2,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s","nope":1}`,
			refusal: "nope",
		},
		{
			name: "a value after the window",
			text: `{"format":2,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"} {}`,
			refusal: "trailing data after window object",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "window.json")
			if err := os.WriteFile(path, []byte(row.text), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
			got, _, err := Read(path, "")
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("Read gave %v; want a refusal naming %q", err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if want := row.want(); !reflect.DeepEqual(got, want) {
				t.Fatalf("Read gave\n%+v\nwant\n%+v", got, want)
			}
		})
	}

	// A moment written in another zone is that moment, in a zone of that offset.
	path := filepath.Join(t.TempDir(), "zone.json")
	text := `{"format":2,"project":"ACME","from":"2001-03-05T12:00:00+02:00","to":"2001-03-05T12:00:00Z","tickInterval":"5m0s"}`
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, _, err := Read(path, "")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if _, offset := got.From.Zone(); !got.From.Equal(from) || offset != 2*60*60 {
		t.Fatalf("Read gave from %v; want %v at an offset of two hours", got.From, from)
	}
}
