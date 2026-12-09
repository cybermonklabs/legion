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
// path sets spaced out or holding a number of more digits than the fast reading reads, and
// invalid UTF-8; and it is refused for a number with an exponent where a whole number stands,
// for a member no field names, and for anything after the window. Each text the fast reading
// leaves to json/v2 is read by json/v2, and each it reads it reads as json/v2 does.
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
		// fast says whether the fast reading reads the text itself (decodeWindow).
		fast bool
	}{
		{
			name: "spaced, out of order, with nulls, empty lists and spaced path sets",
			text: `{
  "tickInterval": "5m0s",
  "issues": {"ACME-1": {"project": "ACME", "key": "ACME-1",
    "status": [ {"status": "backlog", "at": "2001-03-05T10:00:00Z"} ], "labels": null}},
  "project": "ACME", "format": 3,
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
			fast: true,
		},
		{
			name: "recorded facts and unread intervals",
			text: `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z","tickInterval":"5m0s",` +
				`"repositories":{"acme/repo-1":{"recordedFacts":[{"kind":"draft","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z"}],` +
				`"unreadSpans":[{"kind":"stack","subject":"#10","why":"trunk unread"}],` +
				`"requiredChecks":[{"branch":"main","from":"2001-03-05T10:00:00Z","contexts":["ci"],"read":true}],` +
				`"permissions":[{"login":"alice","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z","level":"write"}],` +
				`"pullRequests":[{"number":10,"headRef":"legion/ACME-1","linkedIssue":"ACME-1",` +
				`"drafts":[{"at":"2001-03-05T10:00:00Z","draft":false}],"bases":[{"at":"2001-03-05T10:00:00Z","name":"main"}],` +
				`"stacks":[{"at":"2001-03-05T10:00:00Z","number":7,"trunk":"main"}],` +
				`"heads":[{"sha":"after","at":"2001-03-05T10:00:00Z","before":"before","pathSet":-1}],` +
				`"checkRuns":[{"head":"after","id":1,"name":"ci","appId":7,"appSlug":"legion-reviewer","status":"completed","conclusion":"skipped","started":"2001-03-05T12:00:00Z","completed":"2001-03-05T10:00:00Z"}],` +
				`"statuses":[{"head":"after","context":"ci/status","state":"success","at":"2001-03-05T10:00:00Z"}]}]}}}`,
			want: func() Window {
				w := plain("ACME")
				w.Repositories = map[string]*Repository{"acme/repo-1": {
					RecordedFacts:  []RecordedFact{{Kind: "draft", From: from, To: to}},
					UnreadSpans:    []UnreadSpan{{Kind: "stack", Subject: "#10", Why: "trunk unread"}},
					RequiredChecks: []RequiredChecksAt{{Branch: "main", From: from, Contexts: []string{"ci"}, Read: true}},
					Permissions:    []PermissionSpan{{Login: "alice", From: from, To: to, Level: "write"}},
					PullRequests: []PullRequest{{Number: 10, HeadRef: "legion/ACME-1", LinkedIssue: "ACME-1",
						Drafts: []DraftAt{{At: from}}, Bases: []BaseAt{{At: from, Name: "main"}}, Stacks: []StackAt{{At: from, Number: 7, Trunk: "main"}},
						Heads:     []PRHead{{SHA: "after", At: from, Before: "before", PathSet: -1}},
						CheckRuns: []HeadCheckRun{{Head: "after", ID: 1, Name: "ci", AppID: 7, AppSlug: "legion-reviewer", Status: "completed", Conclusion: "skipped", Started: to, Completed: from}},
						Statuses:  []HeadStatus{{Head: "after", Context: "ci/status", State: "success", At: from}},
					}},
				}}
				return w
			},
			fast: true,
		},
		{
			name: "escaped strings",
			text: `{"format":3,"project":"AC\u004dE","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s","defaultAssignee":"person-1 \"the first\"\n"}`,
			want: func() Window {
				w := plain("ACME")
				w.DefaultAssignee = "person-1 \"the first\"\n"
				return w
			},
			fast: true,
		},
		{
			name: "a member named in another case and a member given twice",
			text: `{"format":3,"Project":"OTHERA","project":"ACME","from":"2001-03-05T10:00:00Z",` +
				`"to":"2001-03-05T12:00:00Z","tickInterval":"5m0s"}`,
			want: func() Window { return plain("ACME") },
		},
		{
			name: "invalid UTF-8 in a string",
			text: "{\"format\":3,\"project\":\"AC\xffE\",\"from\":\"2001-03-05T10:00:00Z\"," +
				"\"to\":\"2001-03-05T12:00:00Z\",\"tickInterval\":\"5m0s\"}",
			want: func() Window { return plain("AC\uFFFDE") },
		},
		{
			name: "a fraction of a second",
			text: `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00.25Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"}`,
			want: func() Window {
				w := plain("ACME")
				w.From = from.Add(250 * time.Millisecond)
				return w
			},
			fast: true,
		},
		{
			name: "a path set holding a number of more digits than the fast reading reads",
			text: `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s","pathSets":[[1000000000000000000,1]]}`,
			want: func() Window {
				w := plain("ACME")
				w.PathSets = [][]int{{1000000000000000000, 1000000000000000001}}
				return w
			},
		},
		{
			name: "a number with an exponent where a whole number stands",
			text: `{"format":3e0,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"}`,
			refusal: "window: decode",
		},
		{
			name: "a member no field names",
			text: `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s","nope":1}`,
			refusal: "nope",
		},
		{
			name: "a value after the window",
			text: `{"format":3,"project":"ACME","from":"2001-03-05T10:00:00Z","to":"2001-03-05T12:00:00Z",` +
				`"tickInterval":"5m0s"} {}`,
			refusal: "trailing data after window object",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if _, fast := decodeWindow([]byte(row.text)); fast != row.fast {
				t.Errorf("the fast reading read the text itself: %v, want %v", fast, row.fast)
			}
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
			want := row.want()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("Read gave\n%+v\nwant\n%+v", got, want)
			}
			// The fast reading reads a text the way json/v2 reads it: Read gave the fast reading's
			// window where it read the text, and json/v2 gives the same.
			slow, err := decodeJSONv2([]byte(row.text))
			if err != nil {
				t.Fatalf("json/v2: %v", err)
			}
			if !reflect.DeepEqual(slow, want) {
				t.Fatalf("json/v2 gave\n%+v\nwant\n%+v", slow, want)
			}
		})
	}

	// A moment written in another zone is that moment, in a zone of that offset.
	path := filepath.Join(t.TempDir(), "zone.json")
	text := `{"format":3,"project":"ACME","from":"2001-03-05T12:00:00+02:00","to":"2001-03-05T12:00:00Z","tickInterval":"5m0s"}`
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
