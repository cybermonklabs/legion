package codegraphbases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	retirementRouteProvenPath  = "indexed.go"
	retirementRouteSandboxPath = "linked/outside.go"
	// SHA-256 of "indexed.go\x00linked/outside.go\x00", computed outside Go
	// (python3 hashlib and sha256sum).
	retirementRouteScope = "3ea1704f850d38db2a13c3c87cec2a402f4e0454375d83465e57a5846a67e9f9"
	// The same over indexed.go, linked/outside.go and other.go.
	retirementRouteWiderScope = "678d7c20b0dd7d549fc22f52e68c9528c9c7b648a1865da895940626248c03fe"
	retirementRouteRecord     = `{"path":"indexed.go","mountId":42,"device":2049,"inode":131074,"size":9,"mtimeNs":"1","ctimeNs":"2"}`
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

// retirementRouteFixture answers every retirement-verifier request with one
// reply and records each request line in the evidence directory.
func retirementRouteFixture(t *testing.T, check, extra string) (Consumer, string, string, string) {
	t.Helper()
	c, checkout, index, _ := retireFixture(t)
	evidence := t.TempDir()
	t.Setenv("ROUTE_EVIDENCE", evidence)
	t.Setenv("ROUTE_CHECK", check)
	t.Setenv("ROUTE_EXTRA", extra)
	c.CodeGraph = lifecycleCLI(t, `
if [ "$*" = 'status --json' ] && [ "$PWD" = "$LIFECYCLE_CHECKOUT" ]; then
	printf '{"indexPath":"%s","mode":"shared","state":"ready"}\n' "$LIFECYCLE_INDEX_PATH"
	exit 0
fi
[ "$*" = 'retirement-verifier --native-root-fd 3' ] || exit 12
while IFS= read -r request; do
	printf '%s\n' "$request" >> "$ROUTE_EVIDENCE/requests"
	printf '{"indexPath":"%s","mode":"shared","state":"ready","contentCheck":"%s"%s}\n' "$LIFECYCLE_INDEX_PATH" "$ROUTE_CHECK" "$ROUTE_EXTRA"
done
`)
	log, err := os.Create(filepath.Join(evidence, "owner.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	c.Log = log
	// The gVisor sandbox's 9p view unless a test reads the real file system.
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

// retirementRouteNative is a fake native runc reader. It records its requests
// and, at the start of each final pass, how many requests the in-sandbox reader
// had answered.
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

// retirementRouteWithNative wires a fake native reader whose first pass proves
// indexed.go and leaves linked/outside.go to the in-sandbox reader, and whose
// final pass matches; edit changes those replies.
func retirementRouteWithNative(t *testing.T, sandboxCheck, sandboxExtra string, edit func(first, final *retirementStatus)) (Consumer, string, string, string, *retirementRouteNative) {
	t.Helper()
	c, checkout, index, evidence := retirementRouteFixture(t, sandboxCheck, sandboxExtra)
	native := &retirementRouteNative{
		first: retirementStatus{
			IndexPath: index, Mode: "shared", State: "ready", ContentCheck: "sandbox-required",
			SandboxOnly: []string{retirementRouteSandboxPath}, Records: []json.RawMessage{json.RawMessage(retirementRouteRecord)},
			Publication: retirementRoutePublication(7, retirementRouteScope),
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
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	if err := c.RetireIndex(ctx, checkout); err != nil {
		t.Fatal(err)
	}
}

// retirementRouteKept asserts an UNKNOWN outcome: the index stays, the
// deletion stays pending, and no native final pass ran.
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
	if first.Route != retirementRouteNativeRunc || first.FinalPass || len(first.Paths) != 0 || len(first.Records) != 0 {
		t.Fatalf("native first-pass request = %+v, want a native-runc first pass over the whole scope", first)
	}
	if final.Route != retirementRouteNativeRunc || !final.FinalPass || final.Directory != first.Directory || len(final.Paths) != 0 ||
		len(final.Records) != 1 || string(final.Records[0]) != retirementRouteRecord || final.Publication == nil || *final.Publication != *publication {
		t.Fatalf("native final-pass request = %+v, want the first pass's records and publication", final)
	}
	requests := retirementRouteRequests(t, evidence)
	if len(requests) != 1 {
		t.Fatalf("in-sandbox requests = %+v, want exactly one", requests)
	}
	got := requests[0]
	if got.Route != retirementRouteSandbox || !slices.Equal(got.Paths, []string{retirementRouteSandboxPath}) ||
		got.Checkout != checkout || got.Directory != first.Directory || got.Cursor != "" || got.FinalPass || len(got.Records) != 0 ||
		got.Publication == nil || *got.Publication != *publication {
		t.Fatalf("in-sandbox request = %+v, want route sandbox with paths [%s] and the native publication", got, retirementRouteSandboxPath)
	}
	assertLegacyIndex(t, index, false)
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
		{name: "sandbox-mismatch", final: "match", sandbox: "mismatch", mismatch: true, finalPasses: 0},
		{name: "native-unknown", final: "unknown", sandbox: "match", pending: true, finalPasses: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.sandbox,
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)),
				func(_, final *retirementStatus) { final.ContentCheck = tc.final })
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, !tc.deleted)
			lifecycleExists(t, retirePendingFile(c, checkout), tc.pending)
			if len(native.sandboxAtFinal) != tc.finalPasses || slices.ContainsFunc(native.sandboxAtFinal, func(n int) bool { return n != 1 }) {
				t.Fatalf("native final passes saw %v in-sandbox replies, want %d final passes, each after the one in-sandbox reply\n%s",
					native.sandboxAtFinal, tc.finalPasses, retirementRouteLog(t, evidence))
			}
			if tc.mismatch {
				retirementRouteMismatchLogged(t, evidence)
			}
		})
	}
}

// retirementRouteMismatchLogged asserts that the owner logged a verified
// MISMATCH, not an UNKNOWN or a contract fault.
func retirementRouteMismatchLogged(t *testing.T, evidence string) {
	t.Helper()
	log := retirementRouteLog(t, evidence)
	if !strings.Contains(log, `content check "mismatch"`) || strings.Contains(log, "UNKNOWN") || strings.Contains(log, "contract fault") {
		t.Fatalf("want one verified MISMATCH diagnostic and no UNKNOWN: %s", log)
	}
}

// Amendment 189c item 2 and spec v20g line 668: a combined MISMATCH that
// cancels a partial retirement (the original files already linked aside)
// first restores and verifies the original file set, -wal included, and only
// then clears the pending record.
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
			aliased := func() bool {
				body, err := os.ReadFile(pending)
				return err == nil && strings.Contains(string(body), `"aliased":true`)
			}
			first, stop := context.WithCancel(t.Context())
			defer stop()
			if err := c.RetireIndex(cancelOnRetirementState{first, stop, aliased}, checkout); !errors.Is(err, context.Canceled) {
				t.Fatalf("interruption after the original files were linked aside: %v", err)
			}
			if !aliased() {
				t.Fatalf("the first attempt left no partial retirement to cancel")
			}
			t.Setenv("ROUTE_CHECK", tc.sandbox)
			native.mu.Lock()
			native.final.ContentCheck = tc.final
			native.mu.Unlock()
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			for suffix, original := range originals {
				info, err := os.Stat(db + suffix)
				if err != nil || !os.SameFile(original, info) {
					t.Fatalf("%s was not restored as the original file: %v", db+suffix, err)
				}
			}
			lifecycleExists(t, filepath.Join(index, retirementMarker), false)
			lifecycleExists(t, pending, false)
			retirementRouteMismatchLogged(t, evidence)
		})
	}
}

// Ruling 189 item 4 and ruling 164: an UNKNOWN from the in-sandbox reader is
// UNKNOWN, whatever the native reader says, and no native final pass runs.
func TestRetirementRouteSandboxUnknownIsUnknown(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct{ name, check, extra string }{
		{name: "unknown", check: "unknown", extra: publication},
		{name: "unreadable", check: "match", extra: publication + `,"unreadable":["` + retirementRouteSandboxPath + `"]`},
		{name: "time-cap", check: "pending", extra: publication + `,"verificationCheckpoint":{"cursor":"1","checkedFiles":1,"reason":"time-cap"}`},
		{name: "time-cap-unknown", check: "unknown", extra: publication + `,"verificationCheckpoint":{"cursor":"1","checkedFiles":1,"reason":"time-cap"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := retirementRouteWithNative(t, tc.check, tc.extra, nil)
			retirementRouteRetire(t, c, checkout)
			retirementRouteKept(t, c, checkout, index, evidence, native, "")
			if record, err := readJSONFile[pendingIndexDeletion](retirePendingFile(c, checkout)); err != nil || record.VerificationCheckpoint != nil {
				t.Fatalf("in-sandbox %s left checkpoint %+v (%v), want none", tc.name, record.VerificationCheckpoint, err)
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
			// Both later readers echo the native publication, so only the
			// coverage check can refuse it.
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
	// SHA-256 of "indexed.go\x00indexed.go\x00" (python3 hashlib), so only the
	// overlap check can refuse the overlapping cases.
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
	if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, "contract fault") {
		t.Fatalf("missing UNKNOWN contract-fault diagnostic: %s", log)
	}
}

// Ruling 189 items 1 and 5: the microVM owner names its route, and a
// sandbox-required reply there is a contract fault that keeps the index, is
// logged with its paths, counts a coverage failure and is not retried. The
// ordinary owner names the sandbox route, which may not reply sandbox-required
// either.
func TestRetirementRouteSandboxRequiredOutsideTheNativeRouteIsAContractFault(t *testing.T) {
	for _, tc := range []struct{ name, route string }{
		{"microvm-owner", retirementRouteMicroVM},
		{"ordinary-owner", retirementRouteSandbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence := retirementRouteFixture(t, "sandbox-required", `,"sandboxOnly":["`+retirementRouteSandboxPath+`"]`)
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			if err := c.QueueRetirement(ctx, checkout); err != nil {
				t.Fatal(err)
			}
			pending := retirePendingFile(c, checkout)
			lifecycleExists(t, pending, true)
			var native *NativeRetirementCheckout
			if tc.route == retirementRouteMicroVM {
				root, err := os.Open(checkout)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Close()
				native = &NativeRetirementCheckout{Path: checkout, Root: root}
			}
			done := make(chan error, 1)
			go func() { done <- c.RunRetirementOwner(ctx, "route-"+tc.name, native) }()
			defer func() {
				stop()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			waitForRetirementDescriptor(t, ctx, evidence, func() bool {
				_, err := os.Stat(pending)
				return errors.Is(err, os.ErrNotExist)
			})
			time.Sleep(4 * retirementPoll)
			requests := retirementRouteRequests(t, evidence)
			if len(requests) != 1 || requests[0].Route != tc.route || len(requests[0].Paths) != 0 {
				t.Fatalf("verifier requests = %+v, want one %s request and no retry", requests, tc.route)
			}
			assertLegacyIndex(t, index, true)
			log := retirementRouteLog(t, evidence)
			for _, want := range []string{"contract fault", "retirement coverage failure", fmt.Sprintf("route %q", tc.route), retirementRouteSandboxPath} {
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
	// SHA-256 of "indexed.go\x00" (python3 hashlib).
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
		{name: "native-view", route: retirementRouteMicroVM, check: "match", native: true},
		{name: "gvisor-view", route: retirementRouteSandbox, check: "match"},
		{name: "native-time-cap", route: retirementRouteMicroVM, check: "unknown", native: true,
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
