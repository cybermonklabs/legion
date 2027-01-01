package codegraphbases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	s7l7CensusDigest = "315447d246a418916d7ebf9a78decb261f6bf1792f8bfd18aeac7e451c49fffa"
	s7l7Census       = `{"digest":"` + s7l7CensusDigest + `","startNs":"1767225600123456789"}`
	s7l7OtherCensus  = `{"digest":"7e8ca71fce11b69416b094d9a6bc6c02423171a0d072528eaf7ce0bc666ed581","startNs":"1767225900000000000"}`
)

type s7l7CensusNative struct {
	mu           sync.Mutex
	first, final string
	requests     []map[string]json.RawMessage
}

func (n *s7l7CensusNative) read(_ context.Context, request retirementRequest, binding *retirementCheckoutBinding) (retirementStatus, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if binding == nil || binding.root == nil {
		return retirementStatus{}, errors.New("native reader got no bound checkout")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return retirementStatus{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return retirementStatus{}, err
	}
	n.requests = append(n.requests, fields)
	reply := n.first
	if request.FinalPass {
		reply = n.final
	}
	return decodeRetirementStatus([]byte(reply), request.Checkout, request.target())
}

func (n *s7l7CensusNative) kinds() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var kinds []string
	for _, request := range n.requests {
		kind := "first"
		if string(request["finalPass"]) == "true" {
			kind = "final:"
		}
		if cursor, ok := request["cursor"]; ok {
			if kind == "first" {
				kind += ":"
			}
			var value string
			if err := json.Unmarshal(cursor, &value); err != nil {
				kind += string(cursor)
			} else {
				kind += value
			}
		}
		kinds = append(kinds, kind)
	}
	return kinds
}

func (n *s7l7CensusNative) last(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.requests) == 0 {
		t.Fatal("the native reader got no request")
	}
	return n.requests[len(n.requests)-1]
}

func s7l7Reply(t *testing.T, index, check, extra string) string {
	t.Helper()
	path, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	return `{"indexPath":` + string(path) + `,"mode":"shared","state":"ready","contentCheck":"` + check +
		`","mismatched":[],"unreadable":[]` + extra + `,"route":"native-runc"` +
		retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)) + `}`
}

func s7l7FirstPass(t *testing.T, index, sandboxOnly, records, census string) string {
	t.Helper()
	extra := `,"sandboxOnly":` + sandboxOnly + `,"records":` + records
	if census != "" {
		extra += `,"census":` + census
	}
	return s7l7Reply(t, index, "sandbox-required", extra)
}

func s7l7CensusRoute(t *testing.T, sandboxCheck, sandboxExtra string) (Consumer, string, string, string, *s7l7CensusNative) {
	t.Helper()
	c, checkout, index, evidence := retirementRouteFixture(t, sandboxCheck, sandboxExtra)
	native := &s7l7CensusNative{
		first: s7l7FirstPass(t, index, `["`+retirementRouteSandboxPath+`"]`, `[`+retirementRouteRecord+`]`, s7l7Census),
		final: s7l7Reply(t, index, "match", `,"verificationStats":{"finalPathStats":1}`),
	}
	c.retirementNative = native.read
	return c, checkout, index, evidence, native
}

func s7l7SavedCheckpoint(t *testing.T, c Consumer, checkout string) (json.RawMessage, map[string]json.RawMessage) {
	t.Helper()
	body, err := os.ReadFile(retirePendingFile(c, checkout))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(body, &record); err != nil {
		t.Fatal(err)
	}
	raw, ok := record["verificationCheckpoint"]
	if !ok || string(raw) == "null" {
		return nil, nil
	}
	var checkpoint map[string]json.RawMessage
	if err := json.Unmarshal(raw, &checkpoint); err != nil {
		t.Fatal(err)
	}
	return raw, checkpoint
}

func s7l7SavedCensus(t *testing.T, checkpoint map[string]json.RawMessage) string {
	t.Helper()
	var first map[string]json.RawMessage
	if err := json.Unmarshal(checkpoint["first"], &first); err != nil {
		t.Fatalf("saved checkpoint first pass %s: %v", checkpoint["first"], err)
	}
	return string(first["census"])
}

func TestRetirementRouteEchoesTheFirstPassCensus(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, sandboxCheck, sandboxExtra, finalCap string
		wantPhase, wantCursor                      string
		wantSandbox                                []string
		wantNative                                 []string
	}{
		{name: "one-attempt", sandboxCheck: "match", sandboxExtra: publication,
			wantSandbox: []string{""}, wantNative: []string{"first", "final:"}},
		{name: "restart-after-sandbox-checkpoint", sandboxCheck: "unknown",
			sandboxExtra: publication + `,"verificationCheckpoint":{"cursor":"4","checkedFiles":1,"reason":"time-cap"}`,
			wantPhase:    "sandbox", wantCursor: "4", wantSandbox: []string{"", "4"}, wantNative: []string{"final:"}},
		{name: "restart-after-final-checkpoint", sandboxCheck: "match", sandboxExtra: publication,
			finalCap:  `,"verificationCheckpoint":{"cursor":"2","checkedFiles":1,"reason":"time-cap"}`,
			wantPhase: "native-final", wantCursor: "2", wantSandbox: []string{""}, wantNative: []string{"final:2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := s7l7CensusRoute(t, tc.sandboxCheck, tc.sandboxExtra)
			if tc.finalCap != "" {
				native.final = s7l7Reply(t, index, "unknown", tc.finalCap)
			}
			retirementRouteRetire(t, c, checkout)
			if tc.wantPhase != "" {
				assertLegacyIndex(t, index, true)
				raw, saved := s7l7SavedCheckpoint(t, c, checkout)
				if saved == nil || string(saved["phase"]) != `"`+tc.wantPhase+`"` || string(saved["cursor"]) != `"`+tc.wantCursor+`"` {
					t.Fatalf("saved checkpoint = %s, want phase %q at cursor %q", raw, tc.wantPhase, tc.wantCursor)
				}
				if got := s7l7SavedCensus(t, saved); got != s7l7Census {
					t.Fatalf("saved first-pass census = %q, want %q", got, s7l7Census)
				}
				restarted := &s7l7CensusNative{
					first: s7l7FirstPass(t, index, `["`+retirementRouteSandboxPath+`"]`, `[`+retirementRouteRecord+`]`, s7l7OtherCensus),
					final: s7l7Reply(t, index, "match", ""),
				}
				c.retirementNative = restarted.read
				t.Setenv("ROUTE_CHECK", "match")
				t.Setenv("ROUTE_EXTRA", publication)
				retirementRouteRetire(t, c, checkout)
				native = restarted
			}
			if got := native.kinds(); !slices.Equal(got, tc.wantNative) {
				t.Fatalf("native requests = %q, want %q", got, tc.wantNative)
			}
			final := native.last(t)
			census, ok := final["census"]
			if !ok {
				t.Fatalf("final-pass request has no census, want %s", s7l7Census)
			}
			if string(census) != s7l7Census {
				t.Fatalf("final-pass request census = %s, want the first pass's %s", census, s7l7Census)
			}
			if string(final["records"]) != `[`+retirementRouteRecord+`]` {
				t.Fatalf("final-pass request records = %s, want the first pass's records", final["records"])
			}
			var cursors []string
			for _, request := range retirementRouteRequests(t, evidence) {
				if request.FinalPass || request.Route != retirementRouteSandbox {
					t.Fatalf("in-sandbox request %+v, want a sandbox read", request)
				}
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

func TestRetirementRouteRefusesAFirstPassWithoutAValidCensus(t *testing.T) {
	for _, tc := range []struct{ name, census string }{
		{name: "missing"},
		{name: "uppercase-digest", census: `{"digest":"` + strings.ToUpper(s7l7CensusDigest) + `","startNs":"1767225600123456789"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := s7l7CensusRoute(t, "match",
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)))
			native.first = s7l7FirstPass(t, index, `["`+retirementRouteSandboxPath+`"]`, `[`+retirementRouteRecord+`]`, tc.census)
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			lifecycleExists(t, retirePendingFile(c, checkout), true)
			if got := native.kinds(); !slices.Equal(got, []string{"first"}) {
				t.Fatalf("native requests = %q, want only the first pass", got)
			}
			if requests := retirementRouteRequests(t, evidence); len(requests) != 0 {
				t.Fatalf("in-sandbox requests = %+v, want none after a first pass without a valid census", requests)
			}
			if raw, _ := s7l7SavedCheckpoint(t, c, checkout); raw != nil {
				t.Fatalf("saved checkpoint = %s, want none", raw)
			}
			if log := retirementRouteLog(t, evidence); !strings.Contains(log, "UNKNOWN") || !strings.Contains(log, "census") {
				t.Fatalf("owner log lacks an UNKNOWN census diagnostic: %s", log)
			}
		})
	}
}

func TestRetirementRouteAcceptsACensusWithNoRecords(t *testing.T) {
	c, checkout, index, evidence, native := s7l7CensusRoute(t, "match",
		retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)))
	native.first = s7l7FirstPass(t, index, `["indexed.go","linked/outside.go"]`, `[]`, s7l7Census)
	retirementRouteRetire(t, c, checkout)
	if got := native.kinds(); !slices.Equal(got, []string{"first", "final:"}) {
		t.Fatalf("native requests = %q, want a first pass and a final pass\n%s", got, retirementRouteLog(t, evidence))
	}
	final := native.last(t)
	if string(final["records"]) != `[]` || string(final["census"]) != s7l7Census {
		t.Fatalf("final-pass request records %s census %s, want [] and %s", final["records"], final["census"], s7l7Census)
	}
	lines := retirementRouteRequestLines(t, evidence)
	if len(lines) != 1 || !strings.Contains(lines[0], `"paths":["indexed.go","linked/outside.go"]`) {
		t.Fatalf("in-sandbox requests = %q, want one over both paths", lines)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func TestRetirementVerdictRequiresAValidFirstPassCensus(t *testing.T) {
	for _, tc := range []struct {
		name, census string
		valid        bool
	}{
		{name: "valid", census: s7l7Census, valid: true},
		{name: "missing"},
		{name: "null", census: `null`},
		{name: "short-digest", census: `{"digest":"315447d246a4","startNs":"1767225600123456789"}`},
		{name: "uppercase-digest", census: `{"digest":"` + strings.ToUpper(s7l7CensusDigest) + `","startNs":"1767225600123456789"}`},
		{name: "no-digest", census: `{"startNs":"1767225600123456789"}`},
		{name: "empty-start", census: `{"digest":"` + s7l7CensusDigest + `","startNs":""}`},
		{name: "signed-start", census: `{"digest":"` + s7l7CensusDigest + `","startNs":"-1"}`},
		{name: "long-start", census: `{"digest":"` + s7l7CensusDigest + `","startNs":"123456789012345678901"}`},
		{name: "no-start", census: `{"digest":"` + s7l7CensusDigest + `"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first retirementStatus
			body := s7l7FirstPass(t, "/fixture/.codegraph", `["`+retirementRouteSandboxPath+`"]`, `[`+retirementRouteRecord+`]`, tc.census)
			if err := decodeStoreRecord([]byte(body), &first); err != nil {
				t.Fatal(err)
			}
			got := decideRetirementVerdict(retirementRequest{Route: retirementRouteNativeRunc, Checkout: "/fixture"}, nil, &first, nil, nil)
			if tc.valid {
				if got.action != "" || got.next.Route != retirementRouteSandbox {
					t.Fatalf("verdict = %+v, want the in-sandbox read next", got)
				}
				return
			}
			if got.action != retirementKeepPending || !strings.Contains(got.reason, "census") || got.next.Route != "" {
				t.Fatalf("verdict = %+v, want UNKNOWN for the census and no next read", got)
			}
		})
	}
}

func TestRetirementVerdictRestartsASavedFirstPassWithoutACensus(t *testing.T) {
	for _, tc := range []struct {
		name, census string
		restart      bool
	}{
		{name: "saved-census", census: `,"census":` + s7l7Census},
		{name: "no-saved-census", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"cursor":"2","checkedFiles":1,"reason":"time-cap","phase":"native-final","first":{"indexPath":"/fixture/.codegraph","mode":"shared","state":"ready",` +
				`"sandboxOnly":["` + retirementRouteSandboxPath + `"],"records":[` + retirementRouteRecord + `]` + tc.census +
				retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)) + `}}`
			var saved retirementCheckpoint
			if err := decodeStoreRecord([]byte(body), &saved); err != nil {
				t.Fatal(err)
			}
			got := decideRetirementVerdict(retirementRequest{Route: retirementRouteNativeRunc, Checkout: "/fixture"}, &saved, nil, nil, nil)
			if tc.restart {
				if !got.restart || got.next.Route != retirementRouteNativeRunc || got.next.FinalPass || got.next.Cursor != "" {
					t.Fatalf("verdict = %+v, want a fresh native first pass", got)
				}
				return
			}
			request, err := json.Marshal(got.next)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(request, &fields); err != nil {
				t.Fatal(err)
			}
			if got.restart || !got.next.FinalPass || got.next.Cursor != "2" || string(fields["census"]) != s7l7Census {
				t.Fatalf("next request = %s (restart %t), want the resumed final pass with census %s", request, got.restart, s7l7Census)
			}
		})
	}
}

func TestRetirementRouteKeepsTheCheckpointWhenAResumedFinalPassIsTimeCapped(t *testing.T) {
	c, checkout, index, evidence, native := s7l7CensusRoute(t, "match",
		retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope)))
	native.final = s7l7Reply(t, index, "unknown", `,"verificationCheckpoint":{"cursor":"2","checkedFiles":1,"reason":"time-cap"}`)
	retirementRouteRetire(t, c, checkout)
	before, saved := s7l7SavedCheckpoint(t, c, checkout)
	if saved == nil || string(saved["phase"]) != `"native-final"` || string(saved["cursor"]) != `"2"` {
		t.Fatalf("saved checkpoint = %s, want phase native-final at cursor 2", before)
	}

	native.mu.Lock()
	native.final = s7l7Reply(t, index, "unknown", `,"verificationCheckpoint":{"cursor":"2","checkedFiles":0,"reason":"time-cap"}`)
	native.mu.Unlock()
	retirementRouteRetire(t, c, checkout)
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	after, _ := s7l7SavedCheckpoint(t, c, checkout)
	if after == nil {
		t.Fatalf("the time-capped resumed final pass cleared the saved checkpoint %s\n%s", before, retirementRouteLog(t, evidence))
	}
	if string(after) != string(before) {
		t.Fatalf("saved checkpoint after the time-capped resumed final pass = %s, want it unchanged: %s", after, before)
	}

	native.mu.Lock()
	native.final = s7l7Reply(t, index, "match", `,"verificationStats":{"finalPathStats":1}`)
	native.mu.Unlock()
	retirementRouteRetire(t, c, checkout)
	if got, want := native.kinds(), []string{"first", "final:", "final:2", "final:2"}; !slices.Equal(got, want) {
		t.Fatalf("native requests = %q, want %q", got, want)
	}
	final := native.last(t)
	if string(final["census"]) != s7l7Census || string(final["records"]) != `[`+retirementRouteRecord+`]` {
		t.Fatalf("resumed final-pass request census %s records %s, want the saved first pass's", final["census"], final["records"])
	}
	if requests := retirementRouteRequests(t, evidence); len(requests) != 1 {
		t.Fatalf("in-sandbox requests = %+v, want the one before the checkpoint", requests)
	}
	assertLegacyIndex(t, index, false)
	lifecycleExists(t, retirePendingFile(c, checkout), false)
}

func s7l7SandboxCursors(t *testing.T, evidence string) []string {
	t.Helper()
	var cursors []string
	for _, request := range retirementRouteRequests(t, evidence) {
		if request.FinalPass || request.Route != retirementRouteSandbox {
			t.Fatalf("in-sandbox request %+v, want a sandbox read", request)
		}
		cursors = append(cursors, request.Cursor)
	}
	return cursors
}

func s7l7CheckpointKept(t *testing.T, c Consumer, checkout, index, evidence string, before json.RawMessage) {
	t.Helper()
	assertLegacyIndex(t, index, true)
	lifecycleExists(t, retirePendingFile(c, checkout), true)
	after, _ := s7l7SavedCheckpoint(t, c, checkout)
	if after == nil {
		t.Fatalf("a time cap before any file cleared the saved checkpoint %s\n%s", before, retirementRouteLog(t, evidence))
	}
	if string(after) != string(before) {
		t.Fatalf("saved checkpoint after a time cap before any file = %s, want it unchanged: %s", after, before)
	}
}

func s7l7TimeCap(cursor string, checkedFiles int) string {
	return fmt.Sprintf(`,"verificationCheckpoint":{"cursor":%q,"checkedFiles":%d,"reason":"time-cap"}`, cursor, checkedFiles)
}

func TestRetirementRouteKeepsTheCheckpointWhenAResumedReadIsTimeCapped(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, phase, cursor     string
		wantNative, wantSandbox []string
	}{
		{name: "in-sandbox", phase: "sandbox", cursor: "4", wantNative: []string{"first", "final:"}, wantSandbox: []string{"", "4", "4"}},
		{name: "single-reader", cursor: "7", wantSandbox: []string{"", "7", "7"}},
		{name: "native-first", phase: "native-first", cursor: "3", wantNative: []string{"first", "first:3", "first:3", "final:"}, wantSandbox: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c Consumer
			var checkout, index, evidence string
			native := &s7l7CensusNative{}
			if tc.name == "single-reader" {
				c, checkout, index, evidence = retirementRouteFixture(t, "match", publication)
			} else {
				c, checkout, index, evidence, native = s7l7CensusRoute(t, "match", publication)
			}
			native.mu.Lock()
			firstPass := native.first
			native.mu.Unlock()
			stage := func(timeCap string) {
				if tc.name == "native-first" {
					native.mu.Lock()
					defer native.mu.Unlock()
					native.first = firstPass
					if timeCap != "" {
						native.first = s7l7Reply(t, index, "unknown", timeCap)
					}
					return
				}
				t.Setenv("ROUTE_CHECK", "match")
				t.Setenv("ROUTE_EXTRA", publication)
				if timeCap != "" {
					t.Setenv("ROUTE_CHECK", "unknown")
					t.Setenv("ROUTE_EXTRA", publication+timeCap)
				}
			}

			stage(s7l7TimeCap(tc.cursor, 1))
			retirementRouteRetire(t, c, checkout)
			before, saved := s7l7SavedCheckpoint(t, c, checkout)
			wantPhase := ""
			if tc.phase != "" {
				wantPhase = `"` + tc.phase + `"`
			}
			if saved == nil || string(saved["phase"]) != wantPhase || string(saved["cursor"]) != `"`+tc.cursor+`"` {
				t.Fatalf("saved checkpoint = %s, want phase %q at cursor %q", before, tc.phase, tc.cursor)
			}

			stage(s7l7TimeCap(tc.cursor, 0))
			retirementRouteRetire(t, c, checkout)
			s7l7CheckpointKept(t, c, checkout, index, evidence, before)

			stage("")
			retirementRouteRetire(t, c, checkout)
			if got := native.kinds(); !slices.Equal(got, tc.wantNative) {
				t.Fatalf("native requests = %q, want %q", got, tc.wantNative)
			}
			if got := s7l7SandboxCursors(t, evidence); !slices.Equal(got, tc.wantSandbox) {
				t.Fatalf("in-sandbox cursors = %q, want %q", got, tc.wantSandbox)
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, retirePendingFile(c, checkout), false)
		})
	}
}

func TestRetirementRouteSavesTheEarlierPassesWhenAReadIsTimeCappedBeforeAnyFile(t *testing.T) {
	publication := retirementRoutePublicationJSON(t, retirementRoutePublication(7, retirementRouteScope))
	for _, tc := range []struct {
		name, phase, sandboxVerdict string
		wantNative, wantSandbox     []string
	}{
		{name: "native-final", phase: "native-final", sandboxVerdict: `"match"`,
			wantNative: []string{"first", "final:", "final:0", "final:0"}, wantSandbox: []string{""}},
		{name: "in-sandbox", phase: "sandbox",
			wantNative: []string{"first", "final:"}, wantSandbox: []string{"", "0", "0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, checkout, index, evidence, native := s7l7CensusRoute(t, "match", publication)
			stall := func(on bool) {
				if tc.name == "native-final" {
					native.mu.Lock()
					defer native.mu.Unlock()
					native.final = s7l7Reply(t, index, "match", `,"verificationStats":{"finalPathStats":1}`)
					if on {
						native.final = s7l7Reply(t, index, "unknown", s7l7TimeCap("0", 0))
					}
					return
				}
				t.Setenv("ROUTE_CHECK", "match")
				t.Setenv("ROUTE_EXTRA", publication)
				if on {
					t.Setenv("ROUTE_CHECK", "unknown")
					t.Setenv("ROUTE_EXTRA", publication+s7l7TimeCap("0", 0))
				}
			}

			stall(true)
			retirementRouteRetire(t, c, checkout)
			assertLegacyIndex(t, index, true)
			before, saved := s7l7SavedCheckpoint(t, c, checkout)
			if saved == nil {
				t.Fatalf("no checkpoint was saved after a %s time cap before any file\n%s", tc.name, retirementRouteLog(t, evidence))
			}
			if string(saved["phase"]) != `"`+tc.phase+`"` || string(saved["cursor"]) != `"0"` || string(saved["checkedFiles"]) != "0" ||
				string(saved["sandboxVerdict"]) != tc.sandboxVerdict {
				t.Fatalf("saved checkpoint = %s, want phase %q at cursor 0 with sandbox verdict %s", before, tc.phase, tc.sandboxVerdict)
			}
			if got := s7l7SavedCensus(t, saved); got != s7l7Census {
				t.Fatalf("saved first-pass census = %q, want %q", got, s7l7Census)
			}

			retirementRouteRetire(t, c, checkout)
			s7l7CheckpointKept(t, c, checkout, index, evidence, before)

			stall(false)
			retirementRouteRetire(t, c, checkout)
			if got := native.kinds(); !slices.Equal(got, tc.wantNative) {
				t.Fatalf("native requests = %q, want %q", got, tc.wantNative)
			}
			if got := s7l7SandboxCursors(t, evidence); !slices.Equal(got, tc.wantSandbox) {
				t.Fatalf("in-sandbox cursors = %q, want %q", got, tc.wantSandbox)
			}
			if final := native.last(t); string(final["census"]) != s7l7Census || string(final["records"]) != `[`+retirementRouteRecord+`]` {
				t.Fatalf("final-pass request census %s records %s, want the saved first pass's", final["census"], final["records"])
			}
			assertLegacyIndex(t, index, false)
			lifecycleExists(t, retirePendingFile(c, checkout), false)
		})
	}
}
