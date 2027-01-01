package codegraphbases

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRetirementVerdict(t *testing.T) {
	const (
		pub        = `"publication":{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":7,"overlayDigest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scopeDigest":"3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"}`
		pub8       = `"publication":{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":8,"overlayDigest":"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd","scopeDigest":"3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"}`
		overlapPub = `"publication":{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":7,"overlayDigest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scopeDigest":"57a2831bc43ab70471ca0292d1d082e889a5edfab88c76d4e640d13c0d168041"}`
		widerPub   = `"publication":{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":7,"overlayDigest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scopeDigest":"678d7c20b0dd7d549fc22f52e68c9528c9c7b648a1865da895940626248c03fe"}`
		ready      = `{"mode":"shared","state":"ready",`
		census     = `"census":{"digest":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","startNs":"1767225600000000000"},`
		paths      = `"sandboxOnly":["linked/outside.go"],"records":[{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}],` + census
		first      = ready + `"contentCheck":"sandbox-required",` + paths + pub + `}`
		first8     = ready + `"contentCheck":"sandbox-required",` + paths + pub8 + `}`
		match      = ready + `"contentCheck":"match",` + pub + `}`
		match8     = ready + `"contentCheck":"match",` + pub8 + `}`
		mismatch   = ready + `"contentCheck":"mismatch",` + pub + `}`
		unknown    = ready + `"contentCheck":"unknown",` + pub + `}`
		firstCap   = ready + `"contentCheck":"unknown","verificationCheckpoint":{"cursor":"first-4","checkedFiles":4,"reason":"time-cap"}}`
		sandboxCap = ready + `"contentCheck":"unknown","verificationCheckpoint":{"cursor":"sandbox-2","checkedFiles":2,"reason":"time-cap"},` + pub + `}`
		finalCap   = ready + `"contentCheck":"pending","verificationCheckpoint":{"cursor":"final-3","checkedFiles":3,"reason":"time-cap"},` + pub + `}`
	)
	for _, tc := range []struct {
		name, route             string
		first, sandbox, final   string
		seedSandbox, seedFinal  string
		want                    string
		wantPhase, wantCursor   string
		wantLog                 []string
		wantNative, wantSandbox []string
	}{
		{name: "R143-v20g-684-single-reader-time-cap", route: "microvm", sandbox: firstCap, want: "yield", wantCursor: "first-4", wantSandbox: []string{"microvm:"}},
		{name: "R143-v20g-684-native-first-time-cap", route: "combined", first: firstCap, want: "yield", wantPhase: "native-first", wantCursor: "first-4", wantNative: []string{"native-runc:"}},
		{name: "R164-v20g-680-late-edit-mismatch", route: "combined", first: first, sandbox: match, final: mismatch, want: "cancel", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R164-v20g-691-racy-final-pass-unknown", route: "combined", first: first, sandbox: match, final: unknown, want: "pending", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189-4-both-terminal-matches", route: "combined", first: first, sandbox: match, final: match, want: "retire", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189-4-native-first-cannot-return-a-final-match", route: "combined", first: ready + `"contentCheck":"match",` + paths + pub + `}`, sandbox: match, final: match, want: "pending", wantNative: []string{"native-runc:"}},
		{name: "R189-5-microvm-cannot-delegate", route: "microvm", sandbox: first, want: "contract-fault", wantSandbox: []string{"microvm:"}},
		{name: "R189-1-sandbox-cannot-delegate", route: "sandbox", sandbox: first, want: "contract-fault", wantSandbox: []string{"sandbox:"}},
		{name: "R189a-1-native-final-cannot-delegate", route: "combined", first: first, sandbox: match, final: first, want: "pending", wantLog: []string{"contract fault", retirementLogDigest("linked/outside.go")}, wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189a-3-uncovered-scope", route: "combined", first: ready + `"contentCheck":"sandbox-required",` + paths + widerPub + `}`, sandbox: match, final: match, want: "pending", wantNative: []string{"native-runc:"}},
		{name: "R189a-3-changed-sandbox-publication", route: "combined", first: first, sandbox: match8, final: match, want: "pending", wantNative: []string{"native-runc:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189b-2-microvm-match", route: "microvm", sandbox: match, want: "retire", wantSandbox: []string{"microvm:"}},
		{name: "R189b-2-sandbox-match", route: "sandbox", sandbox: match, want: "retire", wantSandbox: []string{"sandbox:"}},
		{name: "R189c-2-sandbox-mismatch-and-native-match", route: "combined", first: first, sandbox: mismatch, final: match, want: "cancel", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189c-2-sandbox-mismatch-and-native-unknown", route: "combined", first: first, sandbox: mismatch, final: unknown, want: "cancel", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189c-2-sandbox-unknown-and-native-mismatch", route: "combined", first: first, sandbox: unknown, final: mismatch, want: "cancel", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189d-3-mixed-publications-despite-sandbox-mismatch", route: "combined", first: first, sandbox: mismatch, final: match8, want: "pending", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "R189d-3-overlapping-scope-despite-mismatch", route: "combined", first: ready + `"contentCheck":"sandbox-required","sandboxOnly":["indexed.go"],"records":[{"path":"indexed.go"}],` + census + overlapPub + `}`, sandbox: ready + `"contentCheck":"mismatch",` + overlapPub + `}`, final: ready + `"contentCheck":"match",` + overlapPub + `}`, want: "pending", wantNative: []string{"native-runc:"}},
		{name: "v20g-668-unreadable-mismatch-is-unverified", route: "microvm", sandbox: ready + `"contentCheck":"mismatch","unreadable":["indexed.go"]}`, want: "pending", wantSandbox: []string{"microvm:"}},
		{name: "v20g-357-668-677-missing-required-digest", route: "sandbox", sandbox: ready + `"contentCheck":"unknown","unreadable":["."],"publication":null}`, want: "pending", wantLog: []string{"retirement coverage failure"}, wantSandbox: []string{"sandbox:"}},
		{name: "v20g-668-684-match-with-checkpoint-is-unverified", route: "microvm", sandbox: ready + `"contentCheck":"match","verificationCheckpoint":{"cursor":"unfinished","checkedFiles":1,"reason":"time-cap"}}`, want: "pending", wantSandbox: []string{"microvm:"}},
		{name: "B2-v20g-357-668-ready-shared-mismatch", route: "sandbox", sandbox: mismatch, want: "cancel", wantSandbox: []string{"sandbox:"}},
		{name: "B2-v20g-357-668-unready-shared-mismatch", route: "sandbox", sandbox: `{"mode":"shared","state":"base-missing","contentCheck":"mismatch"}`, want: "pending", wantSandbox: []string{"sandbox:"}},
		{name: "B2-v20g-357-668-ready-local-mismatch", route: "microvm", sandbox: `{"mode":"local","state":"ready","contentCheck":"mismatch"}`, want: "pending", wantSandbox: []string{"microvm:"}},
		{name: "B1-v20g-684-save-sandbox-cap", route: "combined", first: first, sandbox: sandboxCap, final: match, want: "yield", wantPhase: "sandbox", wantCursor: "sandbox-2", wantNative: []string{"native-runc:"}, wantSandbox: []string{"sandbox:"}},
		{name: "B1-v20g-684-save-native-final-cap", route: "combined", first: first, sandbox: match, final: finalCap, want: "yield", wantPhase: "native-final", wantCursor: "final-3", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
		{name: "B1-v20g-684-resume-sandbox-only", route: "combined", first: first, seedSandbox: sandboxCap, seedFinal: match, sandbox: match, final: match, want: "retire", wantNative: []string{"native-runc:final:"}, wantSandbox: []string{"sandbox:sandbox-2"}},
		{name: "B1-v20g-684-resume-native-final-only", route: "combined", first: first, seedSandbox: match, seedFinal: finalCap, sandbox: match, final: match, want: "retire", wantNative: []string{"native-runc:final:final-3"}},
		{name: "R189c-2-v20g-684-resume-native-final-after-sandbox-mismatch", route: "combined", first: first, seedSandbox: mismatch, seedFinal: finalCap, sandbox: match, final: match, want: "cancel", wantNative: []string{"native-runc:final:final-3"}},
		{name: "R189c-2-v20g-684-resume-native-final-after-sandbox-unknown", route: "combined", first: first, seedSandbox: unknown, seedFinal: finalCap, sandbox: match, final: match, want: "pending", wantNative: []string{"native-runc:final:final-3"}},
		{name: "B1-v20g-669-stale-sandbox-checkpoint-restarts-first", route: "combined", first: first8, seedSandbox: sandboxCap, seedFinal: match, sandbox: match8, final: match8, want: "retire", wantNative: []string{"native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:sandbox-2", "sandbox:"}},
		{name: "B1-v20g-669-stale-native-final-checkpoint-restarts-first", route: "combined", first: first8, seedSandbox: match, seedFinal: finalCap, sandbox: match8, final: match8, want: "retire", wantNative: []string{"native-runc:final:final-3", "native-runc:", "native-runc:final:"}, wantSandbox: []string{"sandbox:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, "", "")
			c.CodeGraph = lifecycleCLI(t, `
if [ "$*" = 'status --json' ] && [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]; then
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
	exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
while IFS= read -r request; do
	printf '%s\n' "$request" >> "$ROUTE_EVIDENCE/requests"
	printf '{"indexPath":"%s",%s\n' "$LIFECYCLE_INDEX_PATH" "${ROUTE_REPLY#\{}"
done
`)
			if tc.route == "microvm" {
				c.retirementFilesystem = func(*os.File) (int64, error) { return unix.EXT4_SUPER_MAGIC, nil }
			}
			native := &retirementRouteNative{sandboxRequests: func() int { return 0 }}
			if tc.route == "combined" {
				c.retirementNative = native.read
			}
			setReplies := func(first, sandbox, final string) {
				for _, reply := range []struct {
					body string
					out  *retirementStatus
				}{{first, &native.first}, {final, &native.final}} {
					*reply.out = retirementStatus{}
					if reply.body != "" {
						if err := json.Unmarshal([]byte(reply.body), reply.out); err != nil {
							t.Fatal(err)
						}
					}
					reply.out.IndexPath = index
				}
				t.Setenv("ROUTE_REPLY", sandbox)
			}
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			if tc.seedSandbox != "" {
				setReplies(first, tc.seedSandbox, tc.seedFinal)
				retirementRouteRetire(t, c, checkout)
				if saved := retirementRouteSavedCheckpoint(t, c, checkout); saved == nil {
					t.Fatal("seed invocation saved no checkpoint")
				}
				native.requests = nil
				if err := os.Remove(filepath.Join(evidence, "requests")); err != nil {
					t.Fatal(err)
				}
			}
			setReplies(tc.first, tc.sandbox, tc.final)
			retirementRouteRetire(t, c, checkout)
			record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			_, dbErr := os.Stat(filepath.Join(index, "codegraph.db"))
			if dbErr != nil && !errors.Is(dbErr, os.ErrNotExist) {
				t.Fatal(dbErr)
			}
			got := "pending"
			switch {
			case dbErr != nil && err != nil:
				got = "retire"
			case err != nil && strings.Contains(retirementRouteLog(t, evidence), "contract fault"):
				got = "contract-fault"
			case err != nil:
				got = "cancel"
			case record.VerificationCheckpoint != nil:
				got = "yield"
			}
			if got != tc.want {
				t.Errorf("verdict = %q, want %q\n%s", got, tc.want, retirementRouteLog(t, evidence))
			}
			for _, want := range tc.wantLog {
				if log := retirementRouteLog(t, evidence); !strings.Contains(log, want) {
					t.Errorf("owner log lacks %q: %s", want, log)
				}
			}
			if cp := record.VerificationCheckpoint; tc.want == "yield" && (cp == nil || cp.Phase != tc.wantPhase || cp.Cursor != tc.wantCursor) {
				t.Errorf("checkpoint = %+v, want phase %q at cursor %q", cp, tc.wantPhase, tc.wantCursor)
			}
			if got := verdictRequestSequence(native.requests); !slices.Equal(got, tc.wantNative) {
				t.Errorf("native requests = %q, want %q", got, tc.wantNative)
			}
			if got := verdictRequestSequence(retirementRouteRequests(t, evidence)); !slices.Equal(got, tc.wantSandbox) {
				t.Errorf("in-sandbox requests = %q, want %q", got, tc.wantSandbox)
			}
			assertLegacyIndex(t, index, tc.want != "retire")
			for _, removal := range record.Removals {
				if removal.Canceled {
					t.Error("the pending receipt records cancellation")
				}
			}
		})
	}
}

func verdictRequestSequence(requests []retirementRequest) []string {
	var names []string
	for _, request := range requests {
		name := request.Route + ":"
		if request.FinalPass {
			name += "final:"
		}
		names = append(names, name+request.Cursor)
	}
	return names
}

func TestRetirementVerdictDecisions(t *testing.T) {
	const (
		publication  = `{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":7,"overlayDigest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scopeDigest":"3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"}`
		record       = `{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}`
		source       = `"indexPath":"/fixture/.codegraph","mode":"shared","state":"ready",`
		firstReading = source + `"sandboxOnly":["linked/outside.go"],"records":[` + record + `],"census":{"digest":"eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee","startNs":"1767225600000000000"},"publication":` + publication
		first        = `{"contentCheck":"sandbox-required",` + firstReading + `}`
		match        = `{` + source + `"contentCheck":"match","publication":` + publication + `}`
		legacyFinal  = `{"cursor":"old-final","checkedFiles":1,"reason":"time-cap","phase":"native-final","first":{` + firstReading + `}}`
	)
	for _, tc := range []struct {
		name, route, checkpoint, first, local, final string
		action, reason, next                         string
		paths                                        []string
		records                                      []string
	}{
		{name: "R143-v20g-684-read-legacy-single-reader-checkpoint", route: "microvm", checkpoint: `{"cursor":"old-first","checkedFiles":1,"reason":"time-cap"}`, next: "microvm:old-first"},
		{name: "R189-3-send-only-delegated-paths", route: "native-runc", first: first, next: "sandbox:", paths: []string{"linked/outside.go"}},
		{name: "R189a-1-send-native-records-after-sandbox-reply", route: "native-runc", first: first, local: match, next: "native-runc:final:", records: []string{`{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}`}},
		{name: "B1-v20g-684-read-legacy-native-final-checkpoint", route: "native-runc", checkpoint: legacyFinal, next: "native-runc:final:old-final", records: []string{`{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}`}},
		{name: "B1-v20g-684-legacy-final-checkpoint-follows-sandbox-match", route: "native-runc", checkpoint: legacyFinal, final: match, action: "retire"},
		{name: "B1-v20g-684-discard-impossible-saved-sandbox-verdict", route: "native-runc", checkpoint: `{"cursor":"old-final","checkedFiles":1,"reason":"time-cap","phase":"native-final","sandboxVerdict":"sandbox-required","first":{` + firstReading + `}}`, next: "native-runc:"},
		{name: "B1-v20g-684-reader-cannot-supply-saved-sandbox-verdict", route: "sandbox", local: `{` + source + `"contentCheck":"unknown","verificationCheckpoint":{"cursor":"forged","checkedFiles":1,"reason":"time-cap","sandboxVerdict":"match"}}`, action: "pending", reason: "contract fault: the reader's checkpoint contains owner fields"},
		{name: "B2-v20g-357-668-shared-mismatch-without-readiness", route: "sandbox", local: `{"indexPath":"/fixture/.codegraph","mode":"shared","state":"base-missing","contentCheck":"mismatch"}`, action: "pending", reason: "index has no verified ready shared match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parseReply := func(body string) *retirementStatus {
				t.Helper()
				if body == "" {
					return nil
				}
				var reply retirementStatus
				if err := json.Unmarshal([]byte(body), &reply); err != nil {
					t.Fatal(err)
				}
				return &reply
			}
			var saved *retirementCheckpoint
			if tc.checkpoint != "" {
				if err := json.Unmarshal([]byte(tc.checkpoint), &saved); err != nil {
					t.Fatal(err)
				}
			}
			got := decideRetirementVerdict(retirementRequest{Route: tc.route, Checkout: "/fixture"}, saved,
				parseReply(tc.first), parseReply(tc.local), parseReply(tc.final))
			if string(got.action) != tc.action || got.reason != tc.reason {
				t.Errorf("action and reason = (%q, %q), want (%q, %q)", got.action, got.reason, tc.action, tc.reason)
			}
			next := ""
			if got.next.Route != "" {
				next = verdictRequestSequence([]retirementRequest{got.next})[0]
			}
			if next != tc.next || !slices.Equal(got.next.Paths, tc.paths) {
				t.Errorf("next request = %q paths %q, want %q paths %q", next, got.next.Paths, tc.next, tc.paths)
			}
			var records []string
			for _, record := range got.next.Records {
				records = append(records, string(record))
			}
			if !slices.Equal(records, tc.records) {
				t.Errorf("next request records = %q, want %q", records, tc.records)
			}
		})
	}
}
