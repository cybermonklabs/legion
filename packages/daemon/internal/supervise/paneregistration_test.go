package supervise

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The directories a pane of these rows keeps its own data in, as the tmux runtime names them
// under a pane user (tmux.Runtime.PaneDataDirs): the pane user's home, the XDG_DATA_HOME its
// panes are given, and, for a Claude Code claim, that claim's own Claude Code directory.
const (
	paneHome      = "/home/legion-pane"
	paneData      = "/home/legion-pane-data/.local/share"
	claimsClaude  = "/legion/state/claude/legion-legion-legion-209-implementer"
	anothersClaud = "/legion/state/claude/legion-legion-legion-209-tester"
)

// Under a deployment that runs its panes as a Unix user of their own, a registration names only
// that pane's own data (D16 of the plan of dispatch://INFRA-3930, the architect's decision at
// ff888c50 and its correction at 9341ebdf): a session file standing under none of the
// directories the runtime names for the claim, and a registration naming no session file at
// all, are refused 400, recording and enrolling nothing. "Under" is a prefix by path element, so
// a home of another name that begins with the pane's is outside it.
//
// The claim's own Claude Code directory is among those directories for a Claude Code claim and
// no other claim's is, since the runtime gives each claim its own CLAUDE_CONFIG_DIR. Where the
// daemon names no such directories — its panes run as its own user, or its agents in pods of
// their own — nothing here is refused, as nothing was before.
//
// The rule rests on this: the file a claim records is the path its own agent registered, and
// under a pane user that agent is the pane user, so a file anywhere else is one the pane named
// and did not write. It is also what lets the launch read a recorded file outside those
// directories as one recorded before the deployment named that user, which is the file D16
// carries (tmux's launch).
func TestARegistrationUnderAPaneUserNamesOnlyThePanesOwnData(t *testing.T) {
	ompDirs := []string{paneHome, paneData}
	claudeDirs := []string{paneHome, paneData, claimsClaude}
	for _, tc := range []struct {
		name string
		// dirs is what the runtime names for the claim, and nil a deployment that names none.
		dirs []string
		file string
		// want is the refusal the registration is answered, and the zero Refusal a
		// registration the rule admits.
		want claim.Refusal
	}{
		{name: "a file under the pane's own home", dirs: ompDirs, file: paneHome + "/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "a file under the XDG data home the pane is given", dirs: ompDirs, file: paneData + "/omp/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "a Claude Code claim's file under its own Claude Code directory", dirs: claudeDirs, file: claimsClaude + "/projects/-w/5f0c2a.jsonl"},
		{name: "a file under none of them", dirs: ompDirs, file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData("/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "a Claude Code claim's file under another claim's Claude Code directory", dirs: claudeDirs, file: anothersClaud + "/projects/-w/5f0c2a.jsonl",
			want: claim.SessionFileOutsideThePanesData(anothersClaud+"/projects/-w/5f0c2a.jsonl", claudeDirs)},
		{name: "a home whose name begins with the pane's", dirs: ompDirs, file: paneHome + "-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData(paneHome+"-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "no session file at all", dirs: ompDirs, file: "", want: claim.SessionFileUnnamed(ompDirs)},
		{name: "a file under none of them, with no pane user", file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "no session file at all, with no pane user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			h.m.deps.PaneDataDirs = func(Claim) []string { return tc.dirs }
			h.launch()
			h.helloWithIdentity()

			err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: tc.file,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})

			if tc.want == (claim.Refusal{}) {
				if err != nil {
					t.Fatalf("registering %s = %v, want it recorded", tc.file, err)
				}
				if c := h.claim(); c.Session != session || c.SessionFile != tc.file {
					t.Fatalf("the claim records %q and %q, want %q and %q", c.Session, c.SessionFile, session, tc.file)
				}
				return
			}
			var refusal claim.Refusal
			if !errors.As(err, &refusal) || refusal != tc.want || refusal.Status != http.StatusBadRequest {
				t.Fatalf("registering %q = %v, want %v", tc.file, err, tc.want)
			}
			if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
				t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
			}
			if enrolled := broker.enrolled(); len(enrolled) != 0 {
				t.Fatalf("the refused registration enrolled %+v", enrolled)
			}
		})
	}

	// The same rule on the re-registration of a session already recorded (reregister), which is
	// the one other way a claim records a session file: the claim keeps the file it recorded.
	t.Run("a re-registration naming a file under none of them", func(t *testing.T) {
		recorded := paneHome + "/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"
		outside := "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"
		h := newHarness(t)
		h.m.deps.PaneDataDirs = func(Claim) []string { return ompDirs }
		h.launch()
		h.connect()
		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: recorded,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})

		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: outside,
			CapabilityHash: []byte("again"), PluginContract: h.deps.PluginContract})

		var refusal claim.Refusal
		if want := claim.SessionFileOutsideThePanesData(outside, ompDirs); !errors.As(err, &refusal) || refusal != want {
			t.Fatalf("re-registering %q = %v, want %v", outside, err, want)
		}
		if c := h.claim(); c.SessionFile != recorded {
			t.Fatalf("the refused re-registration left the claim recording %q, want the file it recorded, %q", c.SessionFile, recorded)
		}
	})
}
