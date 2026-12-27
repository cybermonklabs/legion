package record

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchbody"
)

func TestANoticeKeepsEachPromiseFromItsRowToItsStoredText(t *testing.T) {
	t.Parallel()
	const session = "legion-daemon:LEGION"
	const suffix = "\n\n<!-- legion-outbox:9223372036854775807 -->"
	const quotedRefusal = "Dispatch refused the full list that this comment links, with status 599 and code Z."
	lfParagraph := strings.Repeat("x", 8000) + "\n" + strings.Repeat("y", 8000) + "\n\n"
	crlfParagraph := strings.Repeat("x", 8000) + "\r\n" + strings.Repeat("y", 8000) + "\r\n\r\n"
	lfBase := strings.Repeat(lfParagraph, 64) + strings.Repeat("z", 24068) + "\n"
	crlfBase := strings.Repeat(crlfParagraph, 64) + strings.Repeat("z", 24068) + "\r\n"
	htmlBase := strings.Repeat(strings.Repeat("&<>", 5000)+"\n\n", 11) + strings.Repeat("x", 30000) + "\n\n" + strings.Repeat("y", 28406)
	refusal := dispatchbody.ArtifactRefusal{Status: 599, Code: strings.Repeat("Z", 128)}
	wantRefusal := "\n\nDispatch refused the full list that this comment links, with status 599 and code " + strings.Repeat("Z", 128) + "."
	for _, row := range []struct {
		name, raw, lf, escaped            string
		admitted, queued                  bool
		rawBytes, postBytes, requestBytes int
	}{
		{name: "LF at the canonical base", raw: lfBase, lf: lfBase, admitted: true, rawBytes: 1048261, postBytes: 1048305, requestBytes: 1048576},
		{name: "193 CRLF pairs at the canonical base", raw: crlfBase, lf: lfBase, admitted: true, rawBytes: 1048454, postBytes: 1048305, requestBytes: 1048576},
		{name: "CRLF one byte past the canonical base", raw: crlfBase + "q", lf: lfBase + "q", rawBytes: 1048455, postBytes: 1048306, requestBytes: 1048577},
		{name: "lone CR inside the text", raw: "left\rright", lf: "left\nright", admitted: true, rawBytes: 10, postBytes: 54, requestBytes: 133},
		{name: "queued trailing lone CR at the canonical base", raw: strings.Repeat(lfParagraph, 64) + strings.Repeat("z", 24070) + "\r", lf: strings.Repeat(lfParagraph, 64) + strings.Repeat("z", 24070), queued: true, rawBytes: 1048263, postBytes: 1048306, requestBytes: 1048576},
		{name: "leading byte order mark", raw: "\ufeffa", lf: "\ufeffa", admitted: true, rawBytes: 4, postBytes: 48, requestBytes: 126},
		{name: "HTML escapes at the canonical base", raw: htmlBase, lf: htmlBase, admitted: true, rawBytes: 223430, postBytes: 223474, requestBytes: 1048576},
		{name: "LF block at 32000 units", raw: strings.Repeat("x", 32000), lf: strings.Repeat("x", 32000), admitted: true, rawBytes: 32000, postBytes: 32044, requestBytes: 32122},
		{name: "LF block one unit past", raw: strings.Repeat("x", 32001), lf: strings.Repeat("x", 32001), rawBytes: 32001, postBytes: 32045, requestBytes: 32123},
		{name: "CRLF block at 32000 raw units", raw: strings.Repeat("x", 15999) + "\r\n" + strings.Repeat("y", 15999), lf: strings.Repeat("x", 15999) + "\n" + strings.Repeat("y", 15999), admitted: true, rawBytes: 32000, postBytes: 32043, requestBytes: 32122},
		{name: "CRLF block at 32000 normalized units keeps stricter admission", raw: strings.Repeat("x", 15999) + "\r\n" + strings.Repeat("y", 16000), lf: strings.Repeat("x", 15999) + "\n" + strings.Repeat("y", 16000), rawBytes: 32001, postBytes: 32044, requestBytes: 32123},
		{name: "CRLF block one normalized unit past", raw: strings.Repeat("x", 15999) + "\r\n" + strings.Repeat("y", 16001), lf: strings.Repeat("x", 15999) + "\n" + strings.Repeat("y", 16001), rawBytes: 32002, postBytes: 32045, requestBytes: 32124},
		{name: "queued CRLF block at 32000 normalized units", raw: strings.Repeat("x", 15999) + "\r\n" + strings.Repeat("y", 16000), lf: strings.Repeat("x", 15999) + "\n" + strings.Repeat("y", 16000), queued: true, rawBytes: 32001, postBytes: 32044, requestBytes: 32123},
		{name: "32768 blocks with the marker", raw: strings.TrimSuffix(strings.Repeat("x\n\n", 32767), "\n\n"), lf: strings.TrimSuffix(strings.Repeat("x\n\n", 32767), "\n\n"), admitted: true, rawBytes: 98299, postBytes: 98343, requestBytes: 163953},
		{name: "one block past with the marker", raw: strings.TrimSuffix(strings.Repeat("x\n\n", 32768), "\n\n"), lf: strings.TrimSuffix(strings.Repeat("x\n\n", 32768), "\n\n"), rawBytes: 98302, postBytes: 98346, requestBytes: 163958},
		{name: "refusal sentence alone", raw: quotedRefusal, lf: quotedRefusal, admitted: true, rawBytes: 83, postBytes: 127, requestBytes: 205},
		{name: "refusal sentence with more prose", raw: "before\n\n" + quotedRefusal + "\n\nafter", lf: "before\n\n" + quotedRefusal + "\n\nafter", admitted: true, rawBytes: 98, postBytes: 142, requestBytes: 224},
		{name: "open fence with metadata", raw: "```log\nleft\r\nright", lf: "```log\nleft\nright", admitted: true, rawBytes: 18, postBytes: 61, requestBytes: 141},
		{name: "dense admitted party addresses", raw: strings.Repeat("dispatch://role/a ", 1600), lf: strings.Repeat("dispatch://role/a ", 1600), escaped: strings.Repeat(`dispatch\://role/a `, 1600), admitted: true, rawBytes: 28800, postBytes: 28844, requestBytes: 28922},
		{name: "dense parties keep stricter rendered admission", raw: strings.Repeat("dispatch://role/a ", 1760), lf: strings.Repeat("dispatch://role/a ", 1760), rawBytes: 31680, postBytes: 31724, requestBytes: 31802},
		{name: "queued dense party addresses", raw: strings.Repeat("dispatch://role/a ", 1760), lf: strings.Repeat("dispatch://role/a ", 1760), escaped: strings.Repeat(`dispatch\://role/a `, 1760), queued: true, rawBytes: 31680, postBytes: 31724, requestBytes: 31802},
	} {
		t.Run(row.name, func(t *testing.T) {
			if len(row.raw) != row.rawBytes || len(row.lf+suffix) != row.postBytes {
				t.Fatalf("fixture bytes raw=%d post=%d, want %d/%d", len(row.raw), len(row.lf+suffix), row.rawBytes, row.postBytes)
			}
			fixture, err := json.Marshal(map[string]any{
				"body":  row.lf + suffix,
				"actor": map[string]string{"kind": "session", "id": session},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(fixture) != row.requestBytes {
				t.Fatalf("independent fixture JSON = %d bytes, want %d", len(fixture), row.requestBytes)
			}
			if !row.queued {
				err := CheckNewNotice(row.raw, session)
				if (err == nil) != row.admitted {
					t.Fatalf("CheckNewNotice = %v, want admitted=%t", err, row.admitted)
				}
				if !row.admitted {
					return
				}
			}
			post := MessagePost{Body: row.raw}
			sent := post.RawPost(math.MaxInt64)
			want := row.lf + suffix
			if sent != want {
				t.Errorf("RawPost returned %d bytes, want the independent %d-byte LF text", len(sent), row.postBytes)
			}
			normalized, err := dispatchbody.NoticeInput(sent, session)
			if err != nil || normalized != sent {
				t.Errorf("NoticeInput changed or refused RawPost: input=%d output=%d bytes, error=%v", len(sent), len(normalized), err)
			}
			request := struct {
				Body  string `json:"body"`
				Actor struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"actor"`
				ArtifactRefusal *dispatchbody.ArtifactRefusal `json:"artifact_refusal,omitempty"`
			}{Body: sent}
			request.Actor.Kind, request.Actor.ID = "session", session
			base, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if len(base) != row.requestBytes {
				t.Errorf("base JSON = %d bytes, want %d", len(base), row.requestBytes)
			}
			request.ArtifactRefusal = &refusal
			wire, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if len(wire) != row.requestBytes+172 || len(wire) > 1048748 {
				t.Errorf("JSON with maximum metadata = %d bytes, want %d and at most 1048748", len(wire), row.requestBytes+172)
			}
			var received struct {
				Body            string                       `json:"body"`
				ArtifactRefusal dispatchbody.ArtifactRefusal `json:"artifact_refusal"`
			}
			if err := json.Unmarshal(wire, &received); err != nil {
				t.Fatal(err)
			}
			if received.Body != sent || received.Body != want || received.ArtifactRefusal != refusal {
				t.Error("JSON round trip changed the independent LF text or maximum artifact refusal")
			}
			stored, err := dispatchbody.AppendNoticeRefusal(dispatchbody.EscapeNoticeParties(received.Body), received.ArtifactRefusal)
			if err != nil {
				t.Fatal(err)
			}
			escaped := row.escaped
			if escaped == "" {
				escaped = row.lf
			}
			if stored != escaped+wantRefusal+suffix {
				t.Error("stored text differs from the independent escaped LF text, refusal sentence and row marker")
			}
			if post.Body != row.raw || post.RawPost(math.MaxInt64) != sent {
				t.Error("posting changed the raw row or its next attempt's text")
			}
		})
	}
}
