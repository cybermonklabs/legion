package api

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The one read carries each entry's approval gate in its one statement (c-approval-one-statement):
// over 3 issues with an ask and a thread each and over 12, alice's Inbox is one statement. The rig
// (newMeInboxRig) records every statement in the window windowedRead opens, counts each statement
// of a batch on its own (eachOfABatch) and leaves out only the horizon's own (ownStatements) and the
// four that frame the read's statement in its read-only transaction and read nothing: its begin,
// its two set local settings and its commit (meInboxReadStatements). So no statement beside it,
// in its batch or not, reads a gate document's versions, its review or its request; the text of
// every statement the read sent reads artifact_versions only through the probe of each gate
// document's latest version
// (gateVersionProbe), so it reads no document's version rows to pick the latest among them; each
// Ask and Reply row of an issue carries the gate its issue was seeded to (requireSeededGate); and
// the issue read answers the same gate, field for field, so one computation answers both reads.
func TestTheOneReadCarriesTheGateInItsOneStatement(t *testing.T) {
	t.Parallel()
	rig := newMeInboxRig(t)
	handler := rig.handler
	createGateProjects(t, handler)

	seeded := map[string]gateSeeded{}
	add := func(seed gateSeed, title, kind string) model.Issue {
		t.Helper()
		item := seedGateIssue(t, handler, seed, title)
		seeded[item.issue.Key] = item
		seedGateReply(t, handler, item.issue.Key, kind)
		return item.issue
	}
	add(gateSeed{project: "FREE", spec: "approved"}, "An approved spec", "comment")
	root := add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "awaiting"}, "A root under request", "ask")
	add(gateSeed{project: "GATE", parent: root.Key, spec: "changes_requested"}, "A child sent back", "message")

	// read reads alice's Inbox on a request whose statements the rig records, and holds each row's
	// gate to what its issue was seeded to and to what the issue read answers. It answers the
	// statements the rig counts and every statement the read sent, each of its batch on its own.
	read := func() ([]string, []string) {
		t.Helper()
		response, sent := rig.windowedRead(t, "alice", url.Values{"state": {myRepliesStateInbox}})
		answer := decodeMeInbox(t, response)
		asks, threads := 0, 0
		seen := map[string]bool{}
		issueGates := map[string]json.RawMessage{}
		for _, entry := range answer.Entries {
			var key string
			var gate []model.ApprovalGateLine
			switch {
			case entry.Ask != nil && entry.Ask.Issue != nil:
				key, gate = entry.Ask.Issue.Key, entry.Ask.ApprovalGate
				asks++
			case entry.Thread != nil && entry.Thread.Issue != nil:
				key, gate = entry.Thread.Issue.Key, entry.Thread.ApprovalGate
				threads++
			default:
				continue
			}
			want, held := seeded[key]
			if !held {
				t.Fatalf("entry %s %s belongs to %s, which this test did not seed", entry.Node.Kind, entry.Node.ID, key)
			}
			seen[key] = true
			raw, err := json.Marshal(gate)
			if err != nil {
				t.Fatalf("encode the gate of %s: %v", key, err)
			}
			requireSeededGate(t, "GET /api/v1/me/inbox", want, raw)
			issueGateRaw, cached := issueGates[key]
			if !cached {
				issueGateRaw = readIssueApprovalGate(t, handler, key)
				issueGates[key] = issueGateRaw
			}
			var issueGate []model.ApprovalGateLine
			if err := json.Unmarshal(issueGateRaw, &issueGate); err != nil {
				t.Fatalf("decode the issue read's gate of %s: %v", key, err)
			}
			if !reflect.DeepEqual(issueGate, gate) {
				t.Errorf("%s's issue read answers the gate %s, and its Inbox row carries %s", key, issueGateRaw, raw)
			}
		}
		if len(seen) != len(seeded) {
			t.Fatalf("alice's Inbox lists %d seeded issues, want all %d: %v", len(seen), len(seeded), meInboxNodes(answer))
		}
		if asks == 0 || threads == 0 {
			t.Fatalf("alice's Inbox holds %d ask rows and %d thread rows of the seeded issues, want both kinds: %v",
				asks, threads, meInboxNodes(answer))
		}
		return meInboxReadStatements(sent), sent
	}

	three, threeSent := read()
	// Nine more, which make twelve: every state the seed writes, under both projects, as roots
	// and children, with and without a Verification document.
	add(gateSeed{project: "FREE", spec: "draft"}, "A spec nobody asked about", "comment")
	add(gateSeed{project: "FREE", spec: "awaiting", verification: "draft"}, "An ungated spec under request", "ask")
	add(gateSeed{project: "FREE", spec: "changes_requested", verification: "approved"}, "An ungated spec sent back", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "draft"}, "A root nobody asked about", "comment")
	add(gateSeed{project: "GATE", gated: true, spec: "approved", verification: "approved"}, "A root approved on all steps", "ask")
	add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "approved"}, "A root whose spec waits", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "stale", verification: "changes_requested"}, "A root changed after approval", "comment")
	add(gateSeed{project: "GATE", parent: root.Key, spec: "approved"}, "An approved child", "ask")
	add(gateSeed{project: "GATE", parent: root.Key, spec: "draft", verification: "draft"}, "A child nobody asked about", "message")
	twelve, twelveSent := read()

	if len(three) != 1 || len(twelve) != 1 {
		t.Fatalf("the 3-issue read ran %d statements and the 12-issue read %d, want 1 each, counting each statement of a batch "+
			"but the horizon's own and the begin, the set local settings and the commit that frame the read's; every statement the 3-issue read sent:\n%s\n"+
			"=== every statement the 12-issue read sent:\n%s",
			len(three), len(twelve), strings.Join(threeSent, "\n---\n"), strings.Join(twelveSent, "\n---\n"))
	}
	// One statement can pull every version row of each gate document and leave the latest to Go as
	// well as it can probe for it, so the text of what each read sent is held to the probe too.
	for _, counted := range []struct {
		issues int
		sent   []string
	}{{3, threeSent}, {12, twelveSent}} {
		probes, beside := versionReads(counted.sent)
		if probes == 0 {
			t.Errorf("the %d-issue read sent no max(number) probe of artifact_versions", counted.issues)
		}
		if len(beside) > 0 {
			t.Errorf("the %d-issue read names artifact_versions %d times beside the per-document max(number) probe, so it reads version rows:\n%s",
				counted.issues, len(beside), strings.Join(beside, "\n---\n"))
		}
	}
}
