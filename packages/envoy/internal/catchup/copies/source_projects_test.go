package copies

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func storedFor(t *testing.T, v Viewer, kind, payload string) Entry {
	t.Helper()
	subject := contracts.DispatchIssueSubject("ACME", "ACME-1", kind)
	text, err := json.Marshal(contracts.Envelope{
		EventID: "evt-1", Source: "dispatch", SourceEventID: "src-1", Topic: subject, DedupeKey: "dedupe-1", IssuedAt: loggedAt, PayloadSummary: "a summary", TraceID: "trace-1",
		Payload: `{"type":"` + kind + `","project":"ACME","issue_key":"ACME-1","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`,
	})
	require.NoError(t, err)
	frame, refusal := copyrules.ReadStoredFrame(subject, text)
	require.Empty(t, refusal)
	copied := visible.CopyOf(frame, subject)
	copied.ProjectsKnown = true
	verdict := visible.Judge(v.Reader, v.Private, copied)
	require.NotNil(t, verdict.Data, "the first look answers %d", verdict.Answer)
	form, err := copyform.Read(copyform.Message{LogID: "lNOTIFICATIONS.0a1b", Seq: 900, StoredAt: loggedAt * 1_000_000, Frame: frame}, subject)
	require.NoError(t, err)
	stored, err := form.Cut(verdict.Data, verdict.SourceProjects)
	require.NoError(t, err)
	body, err := native.DecodeCopyBody(stored.Kind, stored.Encoded)
	require.NoError(t, err)
	return entryOf(stored.Kind, body)
}

func TestAStoredCopyKeepsWhatItsReaderStillSeesOfOtherProjects(t *testing.T) {
	t.Parallel()
	const check, comment = "check.state_changed", "comment.created"
	decided := func(sources string) string {
		return `{"state":"yes","roles":["tester","reviewer"],"results":["r-one","r-two"]` + sources + `}`
	}
	changed := func(ask string) string {
		return `{"id":"c1","body":"a reply","references_changed":[{"kind":"ask","id":"ask-of-beta","artifact_id":"doc-1"` + ask + `},{"kind":"issue","id":"ACME-2"}]}`
	}
	var results, sources []string
	for i := range native.CopySourceProjectsMax + 1 {
		results = append(results, fmt.Sprintf(`"r-%d"`, i))
		sources = append(sources, fmt.Sprintf(`{"project":"B%d","role":"tester"}`, i))
	}
	for _, tc := range []struct {
		name, kind, payload string
		later               Viewer
		projects            []string
		shows, hides        []string
	}{
		{"every result of a project that the reader still sees", check, decided(`,"result_sources":[{"project":"ACME","role":"tester"},{"project":"BETA","role":"reviewer"}]`), viewer("ACME", "BETA"), []string{"ACME", "BETA"}, []string{"r-one", "r-two", "reviewer"}, nil},
		{"one result of a project that the reader no longer sees", check, decided(`,"result_sources":[{"project":"ACME","role":"tester"},{"project":"BETA","role":"reviewer"}]`), viewer("ACME"), []string{"ACME", "BETA"}, []string{"yes"}, []string{"r-one", "r-two", "reviewer"}},
		{"one result of a project that nobody knows", check, decided(`,"result_sources":[{"project":"ACME","role":"tester"},{"project":"","role":"reviewer"}]`), viewer("ACME", "BETA"), nil, []string{"yes"}, []string{"r-one", "r-two"}},
		{"two results and the project of one of them", check, decided(`,"result_sources":[{"project":"ACME","role":"tester"}]`), viewer("ACME", "BETA"), nil, []string{"yes"}, []string{"r-one", "r-two"}},
		{"an event that says no projects", check, decided(""), viewer("ACME", "BETA"), nil, []string{"yes"}, []string{"r-one", "r-two"}},
		{"results of more projects than a copy names", check, `{"state":"yes","roles":["tester"],"results":[` + strings.Join(results, ",") + `],"result_sources":[` + strings.Join(sources, ",") + `]}`, viewer("ACME"), nil, []string{"yes"}, []string{"r-0", "r-1"}},
		{"an ask of a project that the reader still sees", comment, changed(`,"project":"BETA"`), viewer("ACME", "BETA"), []string{"BETA"}, []string{"ask-of-beta", "ACME-2"}, nil},
		{"an ask of a project that the reader no longer sees", comment, changed(`,"project":"BETA"`), viewer("ACME"), []string{"BETA"}, []string{"a reply", "ACME-2"}, []string{"ask-of-beta"}},
		{"an ask that says no project", comment, changed(""), viewer("ACME", "BETA"), nil, []string{"a reply", "ACME-2"}, []string{"ask-of-beta"}},
		{"an ask of a project that the reader sees beside one that says none", comment, changed(`,"project":"BETA"},{"kind":"ask","id":"ask-of-nobody","artifact_id":"doc-2"`), viewer("ACME", "BETA"), nil, []string{"a reply", "ACME-2"}, []string{"ask-of-beta", "ask-of-nobody"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entry := storedFor(t, withList(ofFullMember(viewer("ACME")), whole()), tc.kind, tc.payload)
			require.Equal(t, tc.projects, entry.Body.SourceProjects)
			require.NotContains(t, entry.Body.Body, "BETA", "the stored text names a project for the servers alone")
			require.NotContains(t, entry.Body.Body, contracts.CheckResultSourcesField)

			judged := Judge(tc.later, entry)

			require.Equal(t, "copy", judged.Disposition)
			require.Empty(t, judged.Copy.Fault)
			for _, text := range tc.shows {
				require.Contains(t, judged.Copy.Body, text)
			}
			for _, text := range tc.hides {
				require.NotContains(t, judged.Copy.Body, text)
			}
		})
	}
}
