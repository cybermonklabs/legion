package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"golang.org/x/sys/unix"
)

const (
	retirementRouteProvenPath  = "indexed.go"
	retirementRouteSandboxPath = "linked/outside.go"
	retirementRouteScope       = "3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"
	retirementRouteWiderScope  = "678d7c20b0dd7d549fc22f52e68c9528c9c7b648a1865da895940626248c03fe"
	retirementRouteRecord      = `{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}`
)

func retirementRoutePublication(revision int64, scope string) *retirementPublication {
	return &retirementPublication{
		BaseGeneration:  "0f8fad5b-d9cb-469f-a165-70867728950e",
		OverlayRevision: revision,
		OverlayDigest:   strings.Repeat("c", 64),
		ScopeDigest:     scope,
	}
}

func retirementRoutePublicationJSON(t *testing.T, publication *retirementPublication) string {
	t.Helper()
	body, err := json.Marshal(publication)
	if err != nil {
		t.Fatal(err)
	}
	return `,"publication":` + string(body)
}

func retirementRouteFixture(t *testing.T, check, extra string) (Consumer, string, string, string) {
	t.Helper()
	c, checkout, index, _ := retireFixture(t)
	evidence := t.TempDir()
	t.Setenv("ROUTE_EVIDENCE", evidence)
	t.Setenv("ROUTE_CHECK", check)
	t.Setenv("ROUTE_EXTRA", extra)
	c.CodeGraph = lifecycleCLI(t, `
if [ "$*" = 'status --json' ] && [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]; then
	if [ -n "${ROUTE_STATUS_STDERR:-}" ]; then printf '%s\n' "$ROUTE_STATUS_STDERR" >&2; fi
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "${ROUTE_PREFLIGHT_INDEX:-$LIFECYCLE_INDEX_PATH}"
	exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
while IFS= read -r request; do
	printf '%s\n' "$request" >> "$ROUTE_EVIDENCE/requests"
	if [ -n "${ROUTE_VERIFIER_STDERR:-}" ]; then printf '%s\n' "$ROUTE_VERIFIER_STDERR" >&2; fi
	printf '{"indexPath":"%s","mode":"%s","state":"%s","contentCheck":"%s"%s}\n' "${ROUTE_VERIFIED_INDEX:-$LIFECYCLE_INDEX_PATH}" "${ROUTE_MODE:-shared}" "${ROUTE_STATE:-ready}" "$ROUTE_CHECK" "$ROUTE_EXTRA"
done
`)
	log, err := os.Create(filepath.Join(evidence, "owner.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	c.Log = log
	c.retirementFilesystem = func(*os.File) (int64, error) { return unix.V9FS_MAGIC, nil }
	return c, checkout, index, evidence
}

func retirementRouteRequestLines(t *testing.T, evidence string) []string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(evidence, "requests"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return slices.Collect(strings.Lines(string(body)))
}

func retirementRouteRequests(t *testing.T, evidence string) []retirementRequest {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(evidence, "requests"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var requests []retirementRequest
	for line := range strings.Lines(string(body)) {
		var request retirementRequest
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatalf("verifier request %q: %v", line, err)
		}
		requests = append(requests, request)
	}
	return requests
}

func retirementRouteLog(t *testing.T, evidence string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(evidence, "owner.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

type retirementRouteNative struct {
	mu              sync.Mutex
	first, final    retirementStatus
	requests        []retirementRequest
	sandboxAtFinal  []int
	sandboxRequests func() int
}

func (n *retirementRouteNative) read(_ context.Context, request retirementRequest, binding *retirementCheckoutBinding) (retirementStatus, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if binding == nil || binding.root == nil {
		return retirementStatus{}, errors.New("native reader got no bound checkout")
	}
	n.requests = append(n.requests, request)
	if request.FinalPass {
		n.sandboxAtFinal = append(n.sandboxAtFinal, n.sandboxRequests())
		return n.final, nil
	}
	return n.first, nil
}

func retirementRouteWithNative(t *testing.T, sandboxCheck, sandboxExtra string, edit func(first, final *retirementStatus)) (Consumer, string, string, string, *retirementRouteNative) {
	t.Helper()
	c, checkout, index, evidence := retirementRouteFixture(t, sandboxCheck, sandboxExtra)
	native := &retirementRouteNative{
		first: retirementStatus{
			IndexPath: index, Mode: "shared", State: "ready", ContentCheck: "sandbox-required",
			SandboxOnly: []string{retirementRouteSandboxPath}, Records: []json.RawMessage{json.RawMessage(retirementRouteRecord)},
			Publication: retirementRoutePublication(7, retirementRouteScope),
			Census:      &retirementCensus{Digest: strings.Repeat("e", 64), StartNs: "1767225600000000000"},
		},
		final: retirementStatus{
			IndexPath: index, Mode: "shared", State: "ready", ContentCheck: "match",
			Publication: retirementRoutePublication(7, retirementRouteScope),
		},
	}
	if edit != nil {
		edit(&native.first, &native.final)
	}
	native.sandboxRequests = func() int { return len(retirementRouteRequests(t, evidence)) }
	c.retirementNative = native.read
	return c, checkout, index, evidence, native
}

func retirementRouteRetire(t *testing.T, c Consumer, checkout string) {
	t.Helper()
	if err := c.RetireIndex(t.Context(), checkout); err != nil {
		t.Fatal(err)
	}
}

func TestRetirementRouteSingleReaderMismatchRequiresAReadyOverlay(t *testing.T) {
	for _, tc := range []struct {
		name, mode, state string
		pending           bool
	}{
		{name: "ready", mode: "shared", state: "ready"},
		{name: "missing", mode: "shared", state: "missing", pending: true},
		{name: "local", mode: "local", state: "ready", pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, "mismatch", "")
			t.Setenv("ROUTE_MODE", tc.mode)
			t.Setenv("ROUTE_STATE", tc.state)
			pending := retirePendingFile(c, checkout)
			if err := c.QueueRetirement(t.Context(), checkout); err != nil {
				t.Fatal(err)
			}
			lifecycleExists(t, pending, true)
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			if got := len(retirementRouteRequests(t, evidence)); got != 1 {
				t.Fatalf("locked verifier requests = %d, want 1", got)
			}
			lifecycleExists(t, pending, tc.pending)
			if tc.pending {
				t.Setenv("ROUTE_CHECK", "match")
				t.Setenv("ROUTE_MODE", "shared")
				t.Setenv("ROUTE_STATE", "ready")
				retirementRouteRetire(t, c, checkout)
				assertLegacyIndex(t, index, false)
				lifecycleExists(t, pending, false)
			}
		})
	}
}

func TestRetirementRoutePublishesLiteralWireFields(t *testing.T) {
	const publication = `{"baseGeneration":"0f8fad5b-d9cb-469f-a165-70867728950e","overlayRevision":7,"overlayDigest":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scopeDigest":"3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"}`
	c, checkout, index, evidence, _ := retirementRouteWithNative(t, "match", `,"publication":`+publication, nil)
	retirementRouteRetire(t, c, checkout)
	lines := retirementRouteRequestLines(t, evidence)
	if len(lines) != 1 {
		t.Fatalf("sandbox requests = %d, want one", len(lines))
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal([]byte(lines[0]), &request); err != nil {
		t.Fatal(err)
	}
	var got, want map[string]any
	if err := json.Unmarshal(request["publication"], &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(publication), &want); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("sandbox request publication = %s, want %s", request["publication"], publication)
	}
	assertLegacyIndex(t, index, false)
}

func TestRetirementRouteKeepsPrivateReaderDataOutOfOwnerLog(t *testing.T) {
	const source = "private-retirement-source-5714.go"
	for _, name := range []string{
		"malformed-record", "invalid-manifest-path", "early-native-final", "native-unreadable",
		"sandbox-unreadable", "sandbox-contract-fault", "native-final-contract-fault", "subprocess-stderr",
		"bad-reply-path", "malformed-reply", "incomplete-publication", "unknown-verdict", "source-as-index",
		"source-as-scoped-index",
	} {
		t.Run(name, func(t *testing.T) {
			check := "match"
			extra := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
			switch name {
			case "sandbox-unreadable":
				extra += `,"unreadable":["` + source + `"]`
			case "sandbox-contract-fault":
				check = "sandbox-required"
				extra += `,"sandboxOnly":["` + source + `"]`
			case "malformed-reply":
				extra += `,"` + source + `":true,"` + source + `":false`
			case "unknown-verdict":
				check = source
			case "subprocess-stderr":
				check = "unknown"
				t.Setenv("ROUTE_STATUS_STDERR", source+" in status stderr")
				t.Setenv("ROUTE_VERIFIER_STDERR", source+" in verifier stderr")
			}
			c, checkout, index, evidence, _ := retirementRouteWithNative(t, check, extra, func(first, final *retirementStatus) {
				switch name {
				case "malformed-record":
					first.Records = []json.RawMessage{json.RawMessage(`{"path":["` + source + `"]}`)}
				case "invalid-manifest-path":
					first.Records = []json.RawMessage{json.RawMessage(`{"path":"../` + source + `"}`)}
				case "early-native-final":
					first.ContentCheck = "match"
					first.SandboxOnly = []string{source}
				case "incomplete-publication":
					first.Publication.OverlayDigest = source
				case "native-unreadable":
					first.Unreadable = []string{source}
				case "native-final-contract-fault":
					final.ContentCheck = "sandbox-required"
					final.SandboxOnly = []string{source}
				}
			})
			lifecycleWrite(t, filepath.Join(checkout, source), "private content")
			switch name {
			case "bad-reply-path":
				t.Setenv("ROUTE_VERIFIED_INDEX", filepath.Join(checkout, "unexpected", source))
			case "source-as-index":
				t.Setenv("ROUTE_PREFLIGHT_INDEX", filepath.Join(checkout, source))
			case "source-as-scoped-index":
				canonical := filepath.Join(checkout, ".codegraph")
				if err := os.Rename(index, canonical); err != nil {
					t.Fatal(err)
				}
				index = canonical
				t.Setenv("LIFECYCLE_INDEX_PATH", index)
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				t.Setenv("ROUTE_PREFLIGHT_INDEX", filepath.Join(checkout, source))
				pool := verifierPool{ctx: t.Context(), consumer: c}
				defer pool.close()
				c.retirementNative = nil
				c.retirementVerifier = pool.verify
				c.retirementMode = retirementOwner
			}
			var err error
			if name == "source-as-scoped-index" {
				err = c.collectPendingRetirements(t.Context(), 1)
			} else {
				err = c.RetireIndex(t.Context(), checkout)
			}
			if name == "malformed-reply" {
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Fatalf("malformed reply error = %v, want an integrity error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, true)
			if name == "source-as-scoped-index" {
				requests := retirementRouteRequests(t, evidence)
				if len(requests) != 1 || requests[0].Directory != source {
					t.Fatalf("expected one locked verification request scoped by the preflight reply, got %+v", requests)
				}
			}
			log := retirementRouteLog(t, evidence)
			if err != nil {
				log += err.Error()
			}
			if strings.Contains(log, source) {
				t.Errorf("owner log exposed a source path: %s", log)
			}

			if name == "subprocess-stderr" {
				if lines := strings.Count(log, "stderr bytes="); lines != 2 {
					t.Errorf("expected diagnostics from both child processes: %s", log)
				}
			} else if !strings.Contains(log, "count=") && !strings.Contains(log, "bytes=") {
				t.Errorf("owner log lacks the count of the offending input: %s", log)
			}
			if !strings.Contains(log, "sha256=") {
				t.Errorf("owner log lacks a digest: %s", log)
			}
			if (name == "native-final-contract-fault" || name == "sandbox-contract-fault") && !strings.Contains(log, retirementLogDigest(source)) {
				t.Errorf("owner log lacks the digest of the planted sandbox-only list %s: %s", retirementLogDigest(source), log)
			}
		})
	}
}

func TestRetirementRouteCollectionDoesNotExposeChildOutput(t *testing.T) {
	const source = "private-base-gc-source-5714.go"
	engine := strings.Repeat("a", 64)
	c := Consumer{Root: t.TempDir(), CodeGraph: lifecycleCLI(t, `
[ "$*" = 'base gc --repo forge.example/team/project' ] || exit 12
printf '%s\n' "$GC_PRIVATE_SOURCE"
exit 27
`)}
	t.Setenv("GC_PRIVATE_SOURCE", source)
	lifecycleWrite(t, filepath.Join(c.Root, engine, "forge.example/team/project", "bases", lifecycleGeneration, "lease"), "")
	err := c.GC(t.Context(), engine)
	if err == nil || !strings.Contains(err.Error(), "exit status 27") {
		t.Fatalf("GC error = %v, want the base collector's exit status", err)
	}
	if message := err.Error(); strings.Contains(message, source) || !strings.Contains(message, "bytes=") || !strings.Contains(message, "sha256=") {
		t.Fatalf("GC error should summarize child output: %s", message)
	}
}

func TestRetirementRouteDoesNotExposeAnUnownedAliasTarget(t *testing.T) {
	c, checkout, index, evidence := retirementRouteFixture(t, "match", "")
	const source = "private-alias-target-5714"
	dir := filepath.Join(checkout, "subdirectory")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, source)
	if err := os.Rename(index, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, index); err != nil {
		t.Fatal(err)
	}
	retirementRouteRetire(t, c, checkout)
	assertLegacyIndex(t, target, true)
	log := retirementRouteLog(t, evidence)
	if strings.Contains(log, source) || !strings.Contains(log, "index alias") || !strings.Contains(log, "sha256=") {
		t.Fatalf("owner log should summarize the unowned alias target: %s", log)
	}
}

func TestRetirementRouteDoesNotExposeSavedReaderData(t *testing.T) {
	const source = "private-saved-record-source-5714.go"
	for _, name := range []string{"token-missing", "token-present", "malformed-attempt"} {
		t.Run(name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, "unknown", "")
			pending := retirePendingFile(c, checkout)
			var err error
			switch name {
			case "token-missing", "token-present":
				if name == "token-present" {
					lifecycleWrite(t, filepath.Join(checkout, ".codegraph-directory-id"), "0123456789abcdef0123456789abcdef")
				}
				lifecycleWrite(t, pending, `{"verificationCheckpoint":{"first":{"records":[{"`+source+`":1,"`+source+`":2}]}}}`)
				err = c.RetireIndex(t.Context(), checkout)
			case "malformed-attempt":
				if err := c.QueueRetirement(t.Context(), checkout); err != nil {
					t.Fatal(err)
				}
				lifecycleWrite(t, pending+".attempt", `"`+source+`"`)
				err = c.retryPendingRetirements(t.Context())
			}
			assertLegacyIndex(t, index, true)
			lifecycleExists(t, pending, true)
			if !errors.Is(err, errRetirementUnknown) {
				t.Fatalf("saved input error = %v, want UNKNOWN", err)
			}
			diagnostic := retirementRouteLog(t, evidence) + err.Error()
			if strings.Contains(diagnostic, source) || !strings.Contains(diagnostic, "bytes=") || !strings.Contains(diagnostic, "sha256=") {
				t.Fatalf("owner log should summarize the saved input: %s", diagnostic)
			}
		})
	}
}

func retirementRouteKept(t *testing.T, c Consumer, checkout, index, evidence string, native *retirementRouteNative, want string) {
	t.Helper()
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	if len(native.sandboxAtFinal) != 0 {
		t.Fatalf("a native final pass ran on an UNKNOWN outcome")
	}
	if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, want) {
		t.Fatalf("missing UNKNOWN diagnostic %q: %s", want, log)
	}
}

// Ruling 189 item 3 and 189a item 1: the in-sandbox reader gets exactly the
// native reader's sandbox-only paths, never the whole scope, and the native
// final pass gets the first pass's records and publication.
func TestRetirementRouteSendsOnlySandboxOnlyPathsToTheSandbox(t *testing.T) {
	publication := retirementRoutePublication(7, retirementRouteScope)
	c, checkout, index, evidence, native := retirementRouteWithNative(t, "match", retirementRoutePublicationJSON(t, publication), nil)
	retirementRouteRetire(t, c, checkout)
	if len(native.requests) != 2 {
		t.Fatalf("native requests = %+v, want a first pass and a final pass", native.requests)
	}
	first, final := native.requests[0], native.requests[1]
	for _, request := range native.requests {
		body, err := json.Marshal(request)
		if err != nil || request.RoleMounts == nil || len(request.RoleMounts) != 0 || !strings.Contains(string(body), `"roleMounts":[]`) {
			t.Fatalf("native request %s (%v) does not carry the empty role mount list", body, err)
		}
	}
	if first.Route != "native-runc" || first.FinalPass || len(first.Paths) != 0 || len(first.Records) != 0 {
		t.Fatalf("native first-pass request = %+v, want a native-runc first pass over the whole scope", first)
	}
	if final.Route != "native-runc" || !final.FinalPass || final.Directory != first.Directory || len(final.Paths) != 0 ||
		len(final.Records) != 1 || string(final.Records[0]) != retirementRouteRecord || final.Publication == nil || *final.Publication != *publication {
		t.Fatalf("native final-pass request = %+v, want the first pass's records and publication", final)
	}
	requests := retirementRouteRequests(t, evidence)
	if len(requests) != 1 {
		t.Fatalf("in-sandbox requests = %+v, want exactly one", requests)
	}
	got := requests[0]
	if got.Route != "sandbox" || !slices.Equal(got.Paths, []string{retirementRouteSandboxPath}) ||
		got.Checkout != checkout || got.Directory != first.Directory || got.Cursor != "" || got.FinalPass || len(got.Records) != 0 ||
		got.Publication == nil || *got.Publication != *publication {
		t.Fatalf("in-sandbox request = %+v, want route sandbox with paths [%s] and the native publication", got, retirementRouteSandboxPath)
	}
	assertLegacyIndex(t, index, false)
}

// Ruling 189a item 1: when the native reader leaves every path to the
// in-sandbox reader, its final pass is over zero first-read records and the
// request still carries "records":[]; a request that is not a final pass
// carries no records key.
func TestRetirementRouteSendsEmptyRecordsOnAnAllSandboxFinalPass(t *testing.T) {
	for _, name := range []string{"nil-records", "empty-records"} {
		t.Run(name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
				func(first, _ *retirementStatus) {
					first.SandboxOnly = []string{"indexed.go", "linked/outside.go"}
					first.Records = nil
					if name == "empty-records" {
						first.Records = []json.RawMessage{}
					}
				})
			retirementRouteRetire(t, c, checkout)
			fields := func(body []byte) map[string]json.RawMessage {
				t.Helper()
				var got map[string]json.RawMessage
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("request %s: %v", body, err)
				}
				return got
			}
			if len(native.requests) != 2 || native.requests[0].FinalPass || !native.requests[1].FinalPass {
				t.Fatalf("native requests = %+v, want a first pass and a final pass", native.requests)
			}
			first, err := json.Marshal(native.requests[0])
			if err != nil {
				t.Fatal(err)
			}
			if records, ok := fields(first)["records"]; ok {
				t.Errorf("native first-pass request %s has records %s, want no records key", first, records)
			}
			final, err := json.Marshal(native.requests[1])
			if err != nil {
				t.Fatal(err)
			}
			if records, ok := fields(final)["records"]; !ok {
				t.Errorf("native final-pass request %s has no records key, want \"records\":[]", final)
			} else if string(records) != `[]` {
				t.Errorf("native final-pass request %s has records %s, want []", final, records)
			}
			lines := retirementRouteRequestLines(t, evidence)
			if len(lines) != 1 {
				t.Fatalf("in-sandbox requests = %q, want exactly one", lines)
			}
			sandbox := fields([]byte(lines[0]))
			if records, ok := sandbox["records"]; ok {
				t.Errorf("in-sandbox request %s has records %s, want no records key", lines[0], records)
			}
			if paths := string(sandbox["paths"]); paths != `["indexed.go","linked/outside.go"]` {
				t.Errorf("in-sandbox request paths = %s, want every manifest path", paths)
			}
			assertLegacyIndex(t, index, false)
		})
	}
}

// Ruling 189 item 4 and amendment 189c item 2: on valid evidence MATCH needs
// the native final pass and the in-sandbox reader to match; a terminal
// MISMATCH from either reader is MISMATCH (ruling 164), which cancels the
// pending record and keeps the index. The native final pass runs only after
// the in-sandbox reply.
func TestRetirementRouteCombinesNativeAndSandboxVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name, final, sandbox       string
		deleted, pending, mismatch bool
		finalPasses                int
	}{
		{name: "both-match", final: "match", sandbox: "match", deleted: true, finalPasses: 1},
		{name: "native-mismatch", final: "mismatch", sandbox: "match", mismatch: true, finalPasses: 1},
		{name: "sandbox-mismatch", final: "match", sandbox: "mismatch", mismatch: true, finalPasses: 1},
		{name: "native-unknown", final: "unknown", sandbox: "match", pending: true, finalPasses: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.sandbox,
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
				func(_, final *retirementStatus) { final.ContentCheck = tc.final })
			if tc.name == "both-match" {
				synctest.Test(t, func(t *testing.T) {
					sandboxStarted := make(chan struct{})
					releaseSandbox := make(chan struct{})
					sandboxReplied := make(chan struct{})
					native.sandboxRequests = func() int {
						select {
						case <-sandboxReplied:
							return 1
						default:
							return 0
						}
					}
					c.retirementVerifier = func(_ context.Context, _ retirementRequest, _ *retirementCheckoutBinding) (retirementStatus, error) {
						close(sandboxStarted)
						<-releaseSandbox
						close(sandboxReplied)
						return retirementStatus{IndexPath: index, Mode: "shared", State: "ready", ContentCheck: "match",
							Publication: retirementRoutePublication(7, retirementRouteScope)}, nil
					}
					done := make(chan error, 1)
					go func() { done <- c.RetireIndex(t.Context(), checkout) }()
					select {
					case <-sandboxStarted:
					case err := <-done:
						t.Fatalf("owner did not request the in-sandbox reply: %v", err)
					}
					synctest.Wait()
					started := len(native.sandboxAtFinal) != 0
					close(releaseSandbox)
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					if started {
						t.Fatal("native final pass started while the in-sandbox reply was still held")
					}
					if !slices.Equal(native.sandboxAtFinal, []int{1}) {
						t.Fatalf("native final pass saw %v in-sandbox replies, want [1]", native.sandboxAtFinal)
					}
				})
			} else {
				retirementRouteRetire(t, c, checkout)
			}
			assertLegacyIndex(t, index, !tc.deleted)
			lifecycleExists(t, retirePendingFile(c, checkout), tc.pending)
			if len(native.sandboxAtFinal) != tc.finalPasses || slices.ContainsFunc(native.sandboxAtFinal, func(n int) bool { return n != 1 }) {
				t.Fatalf("native final passes observed in-sandbox activity %v, want %d final passes, each after one in-sandbox request\n%s",
					native.sandboxAtFinal, tc.finalPasses, retirementRouteLog(t, evidence))
			}
			if tc.mismatch {
				retirementRouteMismatchLogged(t, evidence)
			}
		})
	}
}

func retirementRouteMismatchLogged(t *testing.T, evidence string) {
	t.Helper()
	log := retirementRouteLog(t, evidence)
	if !strings.Contains(log, `content check "mismatch"`) || strings.Contains(log, "UNKNOWN") || strings.Contains(log, "contract fault") {
		t.Fatalf("want one verified MISMATCH diagnostic and no UNKNOWN: %s", log)
	}
}

func TestRetirementRouteMismatchCancelsAPartialRetirement(t *testing.T) {
	for _, tc := range []struct{ name, final, sandbox string }{
		{name: "native-mismatch", final: "mismatch", sandbox: "match"},
		{name: "sandbox-mismatch", final: "match", sandbox: "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)), nil)
			db := filepath.Join(index, legacyDatabase)
			originals := make(map[string]os.FileInfo)
			for _, suffix := range []string{"", "-wal", "-shm"} {
				info, err := os.Stat(db + suffix)
				if err != nil {
					t.Fatal(err)
				}
				originals[suffix] = info
			}
			pending := retirePendingFile(c, checkout)
			first, stop := context.WithCancel(t.Context())
			defer stop()
			cut := cancelAfterLegacyDatabaseUnlink{Context: first, cancel: stop, database: db, wal: true}
			if err := c.RetireIndex(cut, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interruption after unlinking the database and WAL: %v", err)
			}
			lifecycleExists(t, db, false)
			lifecycleExists(t, db+"-wal", false)
			lifecycleExists(t, pending, true)
			lifecycleExists(t, filepath.Join(index, "codegraph.db.retirement"), true)
			walLink, err := os.Stat(filepath.Join(index, ".codegraph.db.retiring-wal"))
			if err != nil || !os.SameFile(originals["-wal"], walLink) {
				t.Fatalf("recovery link did not retain the original WAL: %v", err)
			}
			before := len(retirementRouteRequests(t, evidence))
			t.Setenv("ROUTE_CHECK", tc.sandbox)
			native.mu.Lock()
			native.final.ContentCheck = tc.final
			native.mu.Unlock()
			c.retirementClock = clocktest.New(time.Now())
			if err := c.retryPendingRetirements(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertLegacyIndex(t, index, true)
			for suffix, original := range originals {
				info, err := os.Stat(db + suffix)
				if err != nil || !os.SameFile(original, info) {
					t.Fatalf("%s was not restored as the original file: %v", db+suffix, err)
				}
			}
			lifecycleExists(t, filepath.Join(index, retirementMarker), false)
			lifecycleExists(t, pending, false)
			if after := len(retirementRouteRequests(t, evidence)); after != before+1 {
				t.Fatalf("sandbox requests after rollback = %d, want one new verification after %d requests", after, before)
			}
			retirementRouteMismatchLogged(t, evidence)
		})
	}
}

func TestRetirementRouteSandboxUnknownIsUnknown(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, check, extra string
		checkpoint         bool
		finalPasses        int
	}{
		{name: "unknown", check: "unknown", extra: publication, finalPasses: 1},
		{name: "unreadable", check: "match", extra: publication + `,"unreadable":["` + retirementRouteSandboxPath + `"]`},
		{name: "time-cap", check: "pending", extra: publication + `,"verificationCheckpoint":{"cursor":"1","checkedFiles":1,"reason":"time-cap"}`, checkpoint: true},
		{name: "time-cap-unknown", check: "unknown", extra: publication + `,"verificationCheckpoint":{"cursor":"1","checkedFiles":1,"reason":"time-cap"}`, checkpoint: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.check, tc.extra, nil)
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			if len(native.sandboxAtFinal) != tc.finalPasses {
				t.Fatalf("native final passes = %d, want %d", len(native.sandboxAtFinal), tc.finalPasses)
			}
			if log := retirementRouteLog(t, evidence); !tc.checkpoint && !strings.Contains(log, "UNKNOWN") {
				t.Fatalf("missing UNKNOWN diagnostic: %s", log)
			}
			record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
			if err != nil {
				t.Fatal(err)
			}
			checkpoint := record.VerificationCheckpoint
			if tc.checkpoint {
				if checkpoint == nil || checkpoint.Cursor != "1" || checkpoint.Phase != "sandbox" || checkpoint.First == nil {
					t.Fatalf("in-sandbox time cap lost its checkpoint: %+v", checkpoint)
				}
			} else if checkpoint != nil {
				t.Fatalf("in-sandbox %s left checkpoint %+v, want none", tc.name, checkpoint)
			}
		})
	}
}

func retirementRouteSavedCheckpoint(t *testing.T, c Consumer, checkout string) *retirementCheckpoint {
	t.Helper()
	record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
	if err != nil {
		t.Fatal(err)
	}
	return record.VerificationCheckpoint
}

func retirementRouteSavedFirstPass(t *testing.T, saved *retirementCheckpoint, phase, cursor string) {
	t.Helper()
	if saved == nil || saved.Phase != phase || saved.Cursor != cursor || saved.First == nil ||
		len(saved.First.Records) != 1 || string(saved.First.Records[0]) != retirementRouteRecord ||
		!slices.Equal(saved.First.SandboxOnly, []string{"linked/outside.go"}) ||
		saved.First.Publication == nil || saved.First.Publication.OverlayRevision != 7 {
		t.Fatalf("saved checkpoint = %+v, want phase %q at cursor %q with the native first pass", saved, phase, cursor)
	}
}

func TestRetirementRouteResumesTheInSandboxReaderAtItsCheckpoint(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	c, checkout, index, evidence, native := retirementRouteWithNative(t, "pending",
		publication+`,"verificationCheckpoint":{"cursor":"sandbox-c1","checkedFiles":1,"reason":"time-cap"}`, nil)
	retirementRouteRetire(t, c, checkout)
	assertLegacyIndex(t, index, true)
	retirementRouteSavedFirstPass(t, retirementRouteSavedCheckpoint(t, c, checkout), "sandbox", "sandbox-c1")
	if len(native.requests) != 1 || native.requests[0].FinalPass {
		t.Fatalf("native requests before the resume = %+v, want one first pass", native.requests)
	}

	t.Setenv("ROUTE_CHECK", "match")
	t.Setenv("ROUTE_EXTRA", publication)
	retirementRouteRetire(t, c, checkout)
	if len(native.requests) != 2 {
		t.Fatalf("native requests = %+v, want the first pass and one final pass, no second first pass", native.requests)
	}
	final := native.requests[1]
	if final.Route != "native-runc" || !final.FinalPass || final.Cursor != "" || len(final.Records) != 1 ||
		string(final.Records[0]) != retirementRouteRecord || final.Publication == nil || final.Publication.OverlayRevision != 7 {
		t.Fatalf("native final pass after the resume = %+v, want the saved records and publication", final)
	}
	requests := retirementRouteRequests(t, evidence)
	if len(requests) != 2 || requests[0].Cursor != "" || requests[1].Cursor != "sandbox-c1" || requests[1].Route != "sandbox" ||
		!slices.Equal(requests[1].Paths, []string{"linked/outside.go"}) || requests[1].FinalPass {
		t.Fatalf("in-sandbox requests = %+v, want the second to resume at cursor sandbox-c1 over linked/outside.go", requests)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func TestRetirementRouteResumesTheNativeFinalPassAtItsCheckpoint(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	c, checkout, index, evidence, native := retirementRouteWithNative(t, "match", publication, func(_, final *retirementStatus) {
		final.ContentCheck = "pending"
		final.VerificationCheckpoint = &retirementCheckpoint{Cursor: "final-c1", CheckedFiles: 1, Reason: "time-cap"}
	})
	retirementRouteRetire(t, c, checkout)
	assertLegacyIndex(t, index, true)
	retirementRouteSavedFirstPass(t, retirementRouteSavedCheckpoint(t, c, checkout), "native-final", "final-c1")

	native.mu.Lock()
	native.final.ContentCheck = "match"
	native.final.VerificationCheckpoint = nil
	native.mu.Unlock()
	retirementRouteRetire(t, c, checkout)
	if len(native.requests) != 3 || native.requests[0].FinalPass || !native.requests[1].FinalPass {
		t.Fatalf("native requests = %+v, want a first pass, a capped final pass and one resumed final pass", native.requests)
	}
	resumed := native.requests[2]
	if resumed.Route != "native-runc" || !resumed.FinalPass || resumed.Cursor != "final-c1" || len(resumed.Records) != 1 ||
		string(resumed.Records[0]) != retirementRouteRecord || resumed.Publication == nil || resumed.Publication.OverlayRevision != 7 {
		t.Fatalf("resumed native final pass = %+v, want cursor final-c1 with the saved records and publication", resumed)
	}
	if requests := retirementRouteRequests(t, evidence); len(requests) != 1 {
		t.Fatalf("in-sandbox requests = %+v, want none after the native final pass resumed", requests)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func TestRetirementRouteStartsAgainWhenTheSavedFirstPassIsStale(t *testing.T) {
	first := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	next := retirementRoutePublicationJSON(t, retirementRoutePublication(8, retirementRouteScope))
	for _, tc := range []struct {
		name, check, extra, phase, cursor string
		capFinal                          bool
		wantSandbox                       []string
	}{
		{name: "in-sandbox", check: "pending", extra: first + `,"verificationCheckpoint":{"cursor":"sandbox-c1","checkedFiles":1,"reason":"time-cap"}`,
			phase: "sandbox", cursor: "sandbox-c1", wantSandbox: []string{"", "sandbox-c1", ""}},
		{name: "native-final", check: "match", extra: first, phase: "native-final", cursor: "final-c1", capFinal: true,
			wantSandbox: []string{"", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.check, tc.extra, func(_, final *retirementStatus) {
				if tc.capFinal {
					final.ContentCheck = "pending"
					final.VerificationCheckpoint = &retirementCheckpoint{Cursor: "final-c1", CheckedFiles: 1, Reason: "time-cap"}
				}
			})
			retirementRouteRetire(t, c, checkout)
			retirementRouteSavedFirstPass(t, retirementRouteSavedCheckpoint(t, c, checkout), tc.phase, tc.cursor)

			native.mu.Lock()
			native.first.Publication = retirementRoutePublication(8, retirementRouteScope)
			native.final = retirementStatus{IndexPath: index, Mode: "shared", State: "ready", ContentCheck: "match",
				Publication: retirementRoutePublication(8, retirementRouteScope)}
			native.mu.Unlock()
			t.Setenv("ROUTE_CHECK", "match")
			t.Setenv("ROUTE_EXTRA", next)
			retirementRouteRetire(t, c, checkout)

			var kinds []string
			for _, request := range native.requests {
				kind := "first"
				if request.FinalPass {
					kind = "final:" + request.Cursor
				}
				kinds = append(kinds, kind)
			}
			wantNative := []string{"first", "first", "final:"}
			if tc.capFinal {
				wantNative = []string{"first", "final:", "final:final-c1", "first", "final:"}
			}
			if !slices.Equal(kinds, wantNative) {
				t.Fatalf("native requests = %q, want %q", kinds, wantNative)
			}
			last := native.requests[len(native.requests)-1]
			if last.Publication == nil || last.Publication.OverlayRevision != 8 {
				t.Fatalf("final pass after the fresh first pass = %+v, want publication revision 8", last)
			}
			var cursors []string
			for _, request := range retirementRouteRequests(t, evidence) {
				cursors = append(cursors, request.Cursor)
			}
			if !slices.Equal(cursors, tc.wantSandbox) {
				t.Fatalf("in-sandbox cursors = %q, want %q", cursors, tc.wantSandbox)
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, retirePendingFile(c, checkout), false)
		})
	}
}

func TestRetirementRouteRefusesAReaderCheckpointThatNamesAPhase(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, checkpoint string
		combined         bool
	}{
		{name: "in-sandbox-phase", checkpoint: `{"cursor":"c1","checkedFiles":1,"reason":"time-cap","phase":"native-final"}`, combined: true},
		{name: "in-sandbox-first-pass", checkpoint: `{"cursor":"c1","checkedFiles":1,"reason":"time-cap","first":{"indexPath":"x"}}`, combined: true},
		{name: "single-reader-phase", checkpoint: `{"cursor":"c1","checkedFiles":1,"reason":"time-cap","phase":"sandbox"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := publication + `,"verificationCheckpoint":` + tc.checkpoint
			var c Consumer
			var checkout, index, evidence string
			native := &retirementRouteNative{}
			if tc.combined {
				c, checkout, index, evidence, native = retirementRouteWithNative(t, "pending", extra, nil)
			} else {
				c, checkout, index, evidence = retirementRouteFixture(t, "pending", extra)
			}
			retirementRouteRetire(t, c, checkout)
			retirementRouteKept(t, c, checkout, index, evidence, native, "contract fault")
			if saved := retirementRouteSavedCheckpoint(t, c, checkout); saved != nil {
				t.Fatalf("a reader checkpoint that names a phase was saved: %+v", saved)
			}
		})
	}
}

func TestRetirementRouteReaderCheckpointFaultOutranksOtherFaults(t *testing.T) {
	const phase = "native-final"
	checkpoint := `,"verificationCheckpoint":{"cursor":"c1","checkedFiles":1,"reason":"time-cap","phase":"` + phase + `"}`
	delegated := `,"sandboxOnly":["` + retirementRouteSandboxPath + `"]`
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, check, extra, mode string
		combined, final          bool
	}{
		{name: "in-sandbox-over-delegation", check: "sandbox-required", extra: publication + delegated + checkpoint, combined: true},
		{name: "in-sandbox-over-publication-change", check: "pending", extra: retirementRoutePublicationJSON(t, retirementRoutePublication(8, retirementRouteScope)) + checkpoint, combined: true},
		{name: "single-reader-over-delegation", check: "sandbox-required", extra: publication + delegated + checkpoint},
		{name: "single-reader-over-local-mode", check: "pending", extra: publication + checkpoint, mode: "local"},
		{name: "native-final-over-delegation", check: "match", extra: publication, combined: true, final: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode != "" {
				t.Setenv("ROUTE_MODE", tc.mode)
			}
			var c Consumer
			var checkout, index, evidence string
			native := &retirementRouteNative{}
			if tc.combined {
				c, checkout, index, evidence, native = retirementRouteWithNative(t, tc.check, tc.extra, func(_, final *retirementStatus) {
					if tc.final {
						final.ContentCheck = "sandbox-required"
						final.SandboxOnly = []string{retirementRouteSandboxPath}
						final.VerificationCheckpoint = &retirementCheckpoint{Cursor: "c1", CheckedFiles: 1, Reason: "time-cap", Phase: phase}
					}
				})
			} else {
				c, checkout, index, evidence = retirementRouteFixture(t, tc.check, tc.extra)
			}
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
			if err != nil {
				t.Fatalf("the pending receipt did not survive a reader checkpoint fault: %v\n%s", err, retirementRouteLog(t, evidence))
			}
			for _, removal := range record.Removals {
				if removal.Canceled {
					t.Fatalf("a reader checkpoint fault cancelled the pending receipt\n%s", retirementRouteLog(t, evidence))
				}
			}
			if record.VerificationCheckpoint != nil {
				t.Fatalf("a reader checkpoint that names a phase was saved: %+v", record.VerificationCheckpoint)
			}
			if finals := len(native.sandboxAtFinal); finals != map[bool]int{false: 0, true: 1}[tc.final] {
				t.Fatalf("native final passes = %d", finals)
			}
			want := fmt.Sprintf("bytes=%d sha256=%x", len(phase), sha256.Sum256([]byte(phase)))
			if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, "contract fault") || !strings.Contains(log, want) {
				t.Fatalf("the outcome was not the reader checkpoint fault with phase digest %s: %s", want, log)
			}
		})
	}
}

// Ruling 189 item 4: each final pass comes after the last group of both readers.
// A native first-pass reply that names sandbox-only paths with a terminal
// verdict ran its final pass before the in-sandbox reader read anything.
func TestRetirementRouteRefusesANativeFinalPassBeforeTheSandbox(t *testing.T) {
	for _, check := range []string{"match", "mismatch", "pending", "unknown"} {
		t.Run(check, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
				func(first, _ *retirementStatus) {
					first.ContentCheck = check
					if check == "pending" {
						first.VerificationCheckpoint = &retirementCheckpoint{Cursor: "1", CheckedFiles: 1, Reason: "time-cap"}
					}
				})
			retirementRouteRetire(t, c, checkout)
			retirementRouteKept(t, c, checkout, index, evidence, native, "final pass")
			if requests := retirementRouteRequests(t, evidence); len(requests) != 0 {
				t.Fatalf("refused native reply still reached the in-sandbox reader: %+v", requests)
			}
		})
	}
}

// Ruling 189a item 2: the native proven paths and the sandbox-only paths are
// distinct manifest paths. Each case's scope digest is the digest of exactly
// the paths named (python3 hashlib), so only the path check can refuse it.
func TestRetirementRouteRefusesMalformedSandboxOnlyPaths(t *testing.T) {
	for _, tc := range []struct {
		name, scope string
		paths       []string
	}{
		{"overlap", "57a2831bc43ab70471ca0292d1d082e889a5edfab88c76d4e640d13c0d168041", []string{retirementRouteProvenPath}},
		{"duplicate", "860f49e3e4a0d4f6ef5ce56dbde8533b0b451a4064e46bf6d5f07bdd56d30aad", []string{retirementRouteSandboxPath, retirementRouteSandboxPath}},
		{"parent", "8f73590466dba964ecb905d2737145a6412ede7239fc3bcf1dc1e340f003cfbe", []string{"../outside.go"}},
		{"absolute", "1684d89ea377ec9381faca0cb4e3b1db8ddbd83596f6e25d472ded0828146377", []string{"/etc/passwd"}},
		{"dot", "f0824f2d2182e848ade3490bece13cff6c93568a26d44ff4408d880e602f204f", []string{"linked/./outside.go"}},
		{"nul", "d0a799c8a157ee9aa887f3869bb03ea39efedd96c152df423fbe6552f7abebb9", []string{"linked/out\x00side.go"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, tc.scope)),
				func(first, final *retirementStatus) {
					first.SandboxOnly = tc.paths
					first.Publication = retirementRoutePublication(7, tc.scope)
					final.Publication = retirementRoutePublication(7, tc.scope)
				})
			retirementRouteRetire(t, c, checkout)
			retirementRouteKept(t, c, checkout, index, evidence, native, "")
			if requests := retirementRouteRequests(t, evidence); len(requests) != 0 {
				t.Fatalf("malformed sandbox-only paths %q reached the sandbox: %+v", tc.paths, requests)
			}
		})
	}
}

// Ruling 189a item 3: a sandbox-only list that leaves a scope path out of both
// readers gives UNKNOWN, as does a first pass that names no complete publication.
func TestRetirementRouteRefusesAnUncoveredScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		publication *retirementPublication
	}{
		{"path-left-out", retirementRoutePublication(7, retirementRouteWiderScope)},
		{"no-overlay-digest", &retirementPublication{BaseGeneration: "0f8fad5b-d9cb-469f-a165-70867728950e", OverlayRevision: 7, ScopeDigest: retirementRouteScope}},
		{"no-publication", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			echo := ""
			if tc.publication != nil {
				echo = retirementRoutePublicationJSON(t, tc.publication)
			}
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match", echo,
				func(first, final *retirementStatus) {
					first.Publication, final.Publication = tc.publication, tc.publication
				})
			retirementRouteRetire(t, c, checkout)
			retirementRouteKept(t, c, checkout, index, evidence, native, "")
			if requests := retirementRouteRequests(t, evidence); len(requests) != 0 {
				t.Fatalf("an uncovered scope reached the in-sandbox reader: %+v", requests)
			}
		})
	}
}

// Ruling 189a item 3: a change of the overlay publication between the native
// first pass and the in-sandbox read gives UNKNOWN and no unlink; so does a
// native final pass over another publication.
func TestRetirementRouteRefusesAPublicationChange(t *testing.T) {
	for _, tc := range []struct {
		name, sandbox string
		final         *retirementPublication
		finalPasses   int
	}{
		{name: "sandbox-overlay-revision", sandbox: retirementRoutePublicationJSON(t, retirementRoutePublication(8, retirementRouteScope))},
		{name: "sandbox-names-none", sandbox: ""},
		{name: "final-overlay-revision", sandbox: retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
			final: retirementRoutePublication(8, retirementRouteScope), finalPasses: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, "match", tc.sandbox,
				func(_, final *retirementStatus) {
					if tc.final != nil {
						final.Publication = tc.final
					}
				})
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			lifecycleExists(t, retirePendingFile(c, checkout), true)
			if len(native.sandboxAtFinal) != tc.finalPasses {
				t.Fatalf("native final passes = %d, want %d", len(native.sandboxAtFinal), tc.finalPasses)
			}
			if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, "publication") {
				t.Fatalf("missing UNKNOWN publication diagnostic: %s", log)
			}
		})
	}
}

// Amendments 189c item 1 and 189d item 3: invalid evidence is UNKNOWN before
// any verdict counts. The mixed-publication and overlapping-coverage controls
// run again with one terminal MISMATCH in place of a MATCH; each keeps the
// index and keeps the pending record, not cancelled.
func TestRetirementRouteInvalidEvidenceOutranksAMismatch(t *testing.T) {
	const overlapScope = "57a2831bc43ab70471ca0292d1d082e889a5edfab88c76d4e640d13c0d168041"
	for _, tc := range []struct {
		name, sandbox, sandboxEcho, final, want string
		overlap                                 bool
		finalPublication                        *retirementPublication
		finalPasses                             int
	}{
		{name: "mixed-publication-sandbox-mismatch", sandbox: "mismatch", final: "match", want: "publication",
			sandboxEcho: retirementRoutePublicationJSON(t, retirementRoutePublication(8, retirementRouteScope))},
		{name: "mixed-publication-native-mismatch", sandbox: "match", final: "mismatch", want: "publication",
			sandboxEcho:      retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
			finalPublication: retirementRoutePublication(8, retirementRouteScope), finalPasses: 1},
		{name: "overlapping-coverage-sandbox-mismatch", sandbox: "mismatch", final: "match", want: "twice", overlap: true,
			sandboxEcho: retirementRoutePublicationJSON(t, retirementRoutePublication(7, overlapScope))},
		{name: "overlapping-coverage-native-mismatch", sandbox: "match", final: "mismatch", want: "twice", overlap: true,
			sandboxEcho: retirementRoutePublicationJSON(t, retirementRoutePublication(7, overlapScope))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.sandbox, tc.sandboxEcho,
				func(first, final *retirementStatus) {
					final.ContentCheck = tc.final
					if tc.overlap {
						first.SandboxOnly = []string{retirementRouteProvenPath}
						first.Publication = retirementRoutePublication(7, overlapScope)
						final.Publication = retirementRoutePublication(7, overlapScope)
					}
					if tc.finalPublication != nil {
						final.Publication = tc.finalPublication
					}
				})
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			body, err := os.ReadFile(retirePendingFile(c, checkout))
			if err != nil || strings.Contains(string(body), `"canceled":true`) {
				t.Fatalf("pending record %q (%v), want it kept and not cancelled", body, err)
			}
			if len(native.sandboxAtFinal) != tc.finalPasses {
				t.Fatalf("native final passes = %d, want %d", len(native.sandboxAtFinal), tc.finalPasses)
			}
			if tc.overlap {
				if requests := retirementRouteRequests(t, evidence); len(requests) != 0 {
					t.Fatalf("overlapping coverage reached the in-sandbox reader: %+v", requests)
				}
			}
			log := retirementRouteLog(t, evidence)
			if !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, tc.want) || strings.Contains(log, `content check "mismatch"`) {
				t.Fatalf("want an UNKNOWN %s diagnostic and no MISMATCH: %s", tc.want, log)
			}
		})
	}
}

// Ruling 189a items 1 and 3: a final-pass reply of sandbox-required is a
// contract fault and gives UNKNOWN.
func TestRetirementRouteRefusesSandboxRequiredFromTheFinalPass(t *testing.T) {
	c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
		retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
		func(_, final *retirementStatus) {
			final.ContentCheck = "sandbox-required"
			final.SandboxOnly = []string{retirementRouteSandboxPath}
		})
	retirementRouteRetire(t, c, checkout)
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	if len(native.sandboxAtFinal) != 1 {
		t.Fatalf("native final passes = %d, want 1", len(native.sandboxAtFinal))
	}
	if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, "contract fault") ||
		!strings.Contains(log, retirementLogDigest(retirementRouteSandboxPath)) {
		t.Fatalf("missing UNKNOWN contract-fault diagnostic with the sandbox-only digest: %s", log)
	}
}

func TestRetirementRouteSandboxRequiredOutsideTheNativeRouteIsAContractFault(t *testing.T) {
	for _, tc := range []struct{ name, route string }{
		{"microvm-owner", "microvm"},
		{"ordinary-owner", "sandbox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, "sandbox-required", `,"sandboxOnly":["`+retirementRouteSandboxPath+`"]`)
			fake := clocktest.New(time.Now())
			c.retirementClock = fake
			start := fake.Now()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if err := c.QueueRetirement(ctx, checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			lifecycleExists(t, pending, true)
			var native *NativeRetirementCheckout
			if tc.route == "microvm" {
				root, err := os.Open(checkout)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				native = &NativeRetirementCheckout{Path: checkout, Root: root}
			}
			done := make(chan error, 1)
			go func() { done <- c.RunRetirementOwner(ctx, "route-"+tc.name, native) }()
			stopOwner := sync.OnceValue(func() error {
				stop()
				return awaitRetirementPass(t, "the owner to stop", done)
			})
			defer stopOwner()
			awaitRetirementState(t, "the contract fault cancels the pending retirement", func() (string, bool) {
				_, err := os.Stat(pending)
				return fmt.Sprint(err), errors.Is(err, os.ErrNotExist)
			})
			fake.Advance(time.Millisecond)
			for sweep := 1; sweep <= 4; sweep++ {
				fake.Advance(retirementPoll)
				fake.AwaitArmedAt(t, fmt.Sprintf("the owner's poll after sweep %d", sweep), start.Add(time.Duration(sweep+1)*retirementPoll))
			}
			if err := stopOwner(); err != nil {
				t.Fatal(err)
			}
			requests := retirementRouteRequests(t, evidence)
			if len(requests) != 1 || requests[0].Route != tc.route || len(requests[0].Paths) != 0 {
				t.Fatalf("verifier requests = %+v, want one %s request and no retry", requests, tc.route)
			}
			assertLegacyIndex(t, index, true)
			log := retirementRouteLog(t, evidence)
			for _, want := range []string{"contract fault", "retirement coverage failure", fmt.Sprintf("route %q", tc.route), index} {
				if !strings.Contains(log, want) {
					t.Fatalf("contract fault log lacks %q: %s", want, log)
				}
			}
			if n := strings.Count(log, "retirement coverage failure"); n != 1 {
				t.Fatalf("coverage failures counted %d times, want 1: %s", n, log)
			}
		})
	}
}

// S1's contract: a sandbox-required reply may name no sandbox-only path; the
// in-sandbox request then carries an explicit empty filter, never the whole scope.
func TestRetirementRouteSendsAnExplicitEmptyPathFilter(t *testing.T) {
	const scope = "c06cd4699db8e9281df62fda01a36e41988c5efafcad21a451b516973b691540"
	c, checkout, index, evidence, native := retirementRouteWithNative(t, "match",
		retirementRoutePublicationJSON(t, retirementRoutePublication(7, scope)),
		func(first, final *retirementStatus) {
			first.SandboxOnly = []string{}
			first.Publication = retirementRoutePublication(7, scope)
			final.Publication = retirementRoutePublication(7, scope)
		})
	retirementRouteRetire(t, c, checkout)
	lines := retirementRouteRequestLines(t, evidence)
	if len(lines) != 1 || !strings.Contains(lines[0], `"paths":[]`) || !strings.Contains(lines[0], `"route":"sandbox"`) {
		t.Fatalf("in-sandbox requests = %q, want one sandbox request with paths: []", lines)
	}
	if len(native.sandboxAtFinal) != 1 {
		t.Fatalf("native final passes = %d, want 1", len(native.sandboxAtFinal))
	}
	assertLegacyIndex(t, index, false)
}

// Ruling 189b: the caller picks the route from its own view of the checkout's
// mount. A direct retire-index on a native view sends microvm and can MATCH; on
// gVisor's 9p view it sends sandbox. A time-cap unknown with a checkpoint saves
// the checkpoint (S1's contract).
func TestRetirementRouteFollowsTheCallersView(t *testing.T) {
	for _, tc := range []struct {
		name, route, check, extra string
		native                    bool
	}{
		{name: "native-view", route: "microvm", check: "match", native: true},
		{name: "gvisor-view", route: "sandbox", check: "match"},
		{name: "native-time-cap", route: "microvm", check: "unknown", native: true,
			extra: `,"verificationCheckpoint":{"cursor":"1","checkedFiles":1,"reason":"time-cap"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, tc.check, tc.extra)
			if tc.native {
				c.retirementFilesystem = nil
				var view unix.Statfs_t
				if err := unix.Statfs(checkout, &view); err != nil || view.Type == unix.V9FS_MAGIC {
					t.Fatalf("this control needs a native view of %q: type %#x, %v", checkout, view.Type, err)
				}
			}
			retirementRouteRetire(t, c, checkout)
			requests := retirementRouteRequests(t, evidence)
			if len(requests) != 1 || requests[0].Route != tc.route || requests[0].Paths != nil {
				t.Fatalf("verifier requests = %+v, want one %s request over the whole scope", requests, tc.route)
			}
			if tc.check == "match" {
				assertLegacyIndex(t, index, false)
				return
			}
			assertLegacyIndex(t, index, true)
			record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout))
			if err != nil || record.VerificationCheckpoint == nil || record.VerificationCheckpoint.Cursor != "1" {
				t.Fatalf("time-cap unknown saved checkpoint %+v (%v), want cursor 1", record.VerificationCheckpoint, err)
			}
		})
	}
}
