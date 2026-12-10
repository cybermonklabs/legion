package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// legacyIndexFixture is legacyIndexFixtureOn on role's default lane.
func legacyIndexFixture(t *testing.T, client *bus.Client, holder, role string) (bus.StoredMessage, bus.StoredMessage) {
	t.Helper()
	return legacyIndexFixtureOn(t, client, holder, keptLane{role: role})
}

// legacyIndexFixtureOn stores an original for holder with the keep of lane (indexOriginalKeptFor)
// and its old-form withdrawal mark on lane, under the takeover copy's message id and with the
// original's keep headers, as withdrawLateForward stores a mark: the legacy prompt withdrawal the
// audit lists and the bootstrap materializes. It returns the original and the mark.
func legacyIndexFixtureOn(t *testing.T, client *bus.Client, holder string, lane keptLane) (bus.StoredMessage, bus.StoredMessage) {
	t.Helper()
	item, original := indexOriginalKeptFor(t, client, holder, lane.role, lane.keepFor)
	key := strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), lane.subject(), withdrawnFrame(item, key, original.Sequence), takenFrameMsgID(key, lane.role, original.Sequence), original.Keep)
	if err != nil {
		t.Fatal(err)
	}
	mark, err := readStoredAt(testwait.Context(t), client, lane.subject(), ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return original, mark
}

func runIndexBinary(t *testing.T, url string, args ...string) (withdrawalAudit, string, error) {
	t.Helper()
	binary := cmdtest.Build(t, "envoy-listener")
	cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"withdrawal-index"}, args...)...)
	cmd.Env = []string{"NATS_URLS=" + url, "ENVOY_INSTANCE_ID=index-operator-test", "ENVOY_MACHINE_ID=index-operator-test"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	var audit withdrawalAudit
	if len(data) != 0 {
		if decode := json.Unmarshal(data, &audit); decode != nil {
			t.Fatalf("operator output is not audit JSON: %s (%v), stderr: %s", data, decode, stderr.String())
		}
	}
	return audit, stderr.String(), err
}

func indexWriteSetFile(t *testing.T, frames ...withdrawalSelection) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "approved-set.json")
	data, err := json.Marshal(withdrawalWriteSet{Frames: frames, Count: len(frames)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestWithdrawalIndexBootstrapPreservesLegacyOutcomes(t *testing.T) {
	t.Parallel()
	runWithdrawalAuditRepairs(t)
	runProductionWithdrawalWrites(t)
	t.Run("empty audit writes nothing", func(t *testing.T) {
		client := setupPublishTestClient(t)
		before, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		audit, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "audit")
		if err != nil {
			t.Fatalf("empty audit: %v %s", err, output)
		}
		after, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if !audit.Complete || len(audit.Missing.Frames) != 0 || after.State.LastSeq != before.State.LastSeq || after.State.Consumers != before.State.Consumers {
			t.Fatalf("empty audit wrote state or was incomplete: before=%+v after=%+v audit=%+v", before.State, after.State, audit)
		}
		if !reflect.DeepEqual(audit.Config, before.Config) {
			t.Fatalf("the operator did not expose the actual stream configuration: got=%+v actual=%+v", audit.Config, before.Config)
		}
	})
	for _, name := range []string{"bootstrap writes only the supplied set", "new missing fact is outside the supplied set", "lost acknowledgement or restart stays within the supplied set"} {
		t.Run(name, func(t *testing.T) {
			client := setupPublishTestClient(t)
			original, mark := legacyIndexFixture(t, client, "ses_bootstrap_a", "bootstrap-a")
			_, _ = legacyIndexFixture(t, client, "ses_bootstrap_b", "bootstrap-b")
			audit, err := auditWithdrawalIndex(testwait.Context(t), client)
			if err != nil || !audit.Complete || audit.Missing.Count != 2 {
				t.Fatalf("legacy audit: %+v %v", audit, err)
			}
			selected := withdrawalSelection{Role: "bootstrap-a", FrameSequence: original.Sequence}
			set := withdrawalWriteSet{Frames: []withdrawalSelection{selected}, Count: 1}
			if name == "new missing fact is outside the supplied set" {
				_, _ = legacyIndexFixture(t, client, "ses_bootstrap_c", "bootstrap-c")
			}
			if name == "lost acknowledgement or restart stays within the supplied set" {
				publisher := func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
					ack, err := client.PublishRetained(ctx, subject, data, msgID)
					if err == nil {
						return ack, errors.New("the stored metadata's acknowledgement was lost")
					}
					return ack, err
				}
				if _, err := bootstrapWithdrawalIndex(testwait.Context(t), client, set, publisher); err == nil {
					t.Fatal("lost acknowledgement was reported as a confirmed write")
				}
			}
			beforeBootstrap, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			alreadyIndexed := countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored)
			result, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, selected))
			if err != nil {
				t.Fatalf("bootstrap: %v %s", err, output)
			}
			if !result.Complete {
				t.Fatal("bootstrap returned an incomplete audit")
			}
			afterBootstrap, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if afterBootstrap.State.Msgs != beforeBootstrap.State.Msgs+uint64(1-alreadyIndexed) {
				t.Fatal("bootstrap stored something outside the exact supplied metadata set")
			}
			subject, _ := withdrawalIndexSubject(selected.Role, selected.FrameSequence)
			stored, found, err := client.ExactStoredMessage(testwait.Context(t), subject)
			if err != nil || !found {
				t.Fatalf("selected fact: %t %v", found, err)
			}
			var fact withdrawalFact
			if err := json.Unmarshal(stored.Data, &fact); err != nil || fact.LegacyMark != mark.Sequence {
				t.Fatalf("materialized provenance: %+v %v", fact, err)
			}
			before, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if _, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, selected)); err != nil {
				t.Fatalf("restart: %v %s", err, output)
			}
			after, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if after.State.LastSeq != before.State.LastSeq {
				t.Fatal("restart wrote duplicate metadata or a user-message copy")
			}
			count := countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored)
			if count != 1 {
				t.Fatalf("bootstrap wrote %d facts, want exactly the supplied set of 1", count)
			}
			for _, want := range []bus.StoredMessage{original, mark} {
				got, err := readStoredAt(testwait.Context(t), client, want.Subject, want.Sequence)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("bootstrap changed an original record: %+v %v", got, err)
				}
			}
		})
	}
	t.Run("changed original or conflicting fact refuses the selected write", func(t *testing.T) {
		t.Run("changed original", func(t *testing.T) {
			client := setupPublishTestClient(t)
			first, _ := legacyIndexFixture(t, client, "ses_bootstrap_first", "bootstrap-first")
			second, _ := legacyIndexFixture(t, client, "ses_bootstrap_second", "bootstrap-second")
			one := withdrawalSelection{Role: "bootstrap-first", FrameSequence: first.Sequence}
			two := withdrawalSelection{Role: "bootstrap-second", FrameSequence: second.Sequence}
			firstSubject, _ := withdrawalIndexSubject(one.Role, one.FrameSequence)
			secondSubject, _ := withdrawalIndexSubject(two.Role, two.FrameSequence)
			publish := func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
				ack, err := client.PublishRetainedIfAbsent(ctx, subject, data, msgID)
				if err == nil && subject == firstSubject {
					// Both candidates have been audited. The first selected write removes the
					// second original before the bootstrap revalidates its next candidate.
					err = client.JS().DeleteMsg(bus.Stream, second.Sequence)
				}
				return ack, err
			}
			result, err := bootstrapWithdrawalIndex(testwait.Context(t), client, withdrawalWriteSet{Frames: []withdrawalSelection{one, two}, Count: 2}, publish)
			if got := countStoredMatching(t, client, secondSubject, anyStored); got != 0 {
				t.Fatalf("bootstrap wrote %d facts for an original that changed after the audit", got)
			}
			if err == nil || !reflect.DeepEqual(result.Written, []withdrawalSelection{one}) {
				t.Fatalf("changed original did not stop after the first selected write: written=%+v err=%v", result.Written, err)
			}
			if got := countStoredMatching(t, client, firstSubject, anyStored); got != 1 {
				t.Fatalf("the first selected write stored %d facts, want one", got)
			}
		})
		client := setupPublishTestClient(t)
		original, mark := legacyIndexFixture(t, client, "ses_bootstrap_conflict", "bootstrap-conflict")
		// A retained conflicting fact is one already materialized from this legacy mark, under
		// the bootstrap's own idempotent metadata id, whose content contradicts the original.
		// A plant under the steady-state arbitration id would meet the legacy mark instead and
		// store nothing, which is the arbitration working, not a conflicting retained fact.
		conflicting := indexFixture(t, client, nil, original, func(f *withdrawalFact) {
			f.LegacyMark, f.EventID = mark.Sequence, "another-event"
		})
		if conflicting.Duplicate {
			t.Fatal("the conflicting fact fixture stored nothing")
		}
		before, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, withdrawalSelection{Role: "bootstrap-conflict", FrameSequence: original.Sequence}))
		if err == nil {
			t.Fatal("bootstrap accepted a conflicting fact")
		}
		after, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if before.State.LastSeq != after.State.LastSeq {
			t.Fatal("bootstrap overwrote the conflicting fact")
		}
	})
	t.Run("absent past original is obsolete but unreadable state is unknown", func(t *testing.T) {
		client := setupPublishTestClient(t)
		original, _ := legacyIndexFixture(t, client, "ses_bootstrap_absent", "bootstrap-absent")
		if err := client.JS().DeleteMsg(bus.Stream, original.Sequence); err != nil {
			t.Fatal(err)
		}
		audit, err := auditWithdrawalIndex(testwait.Context(t), client)
		if err != nil || !audit.Complete || len(audit.Evidence) != 1 || audit.Evidence[0].State != "obsolete" || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 0 {
			t.Fatalf("absent past original: %+v %v", audit, err)
		}
		if _, err := client.PublishRetained(testwait.Context(t), bus.KeptRoleSubject("unreadable"), []byte("{"), "bad-legacy-fixture"); err != nil {
			t.Fatal(err)
		}
		audit, err = auditWithdrawalIndex(testwait.Context(t), client)
		if err == nil || audit.Complete {
			t.Fatalf("unreadable legacy data became a complete audit: %+v %v", audit, err)
		}
	})
	t.Run("invalid or missing supplied set authorizes no writes", func(t *testing.T) {
		client := setupPublishTestClient(t)
		_, _ = legacyIndexFixture(t, client, "ses_bootstrap_invalid", "bootstrap-invalid")
		if _, _, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap"); err == nil {
			t.Fatal("missing supplied set authorized a bootstrap")
		}
		if got := countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored); got != 0 {
			t.Fatalf("missing supplied set wrote %d facts", got)
		}
		for _, name := range []string{"duplicate", "wrong count", "invalid role", "invalid sequence", "trailing input"} {
			t.Run(name, func(t *testing.T) {
				client := setupPublishTestClient(t)
				original, _ := legacyIndexFixture(t, client, "ses_bootstrap_invalid", "bootstrap-invalid")
				selected := withdrawalSelection{Role: "bootstrap-invalid", FrameSequence: original.Sequence}
				set := withdrawalWriteSet{Frames: []withdrawalSelection{selected}, Count: 1}
				switch name {
				case "duplicate":
					set.Frames, set.Count = append(set.Frames, selected), 2
				case "wrong count":
					set.Count = 2
				case "invalid role":
					set.Frames = append(set.Frames, withdrawalSelection{Role: "not a role", FrameSequence: original.Sequence})
					set.Count = 2
				case "invalid sequence":
					set.Frames = append(set.Frames, withdrawalSelection{Role: selected.Role})
					set.Count = 2
				}
				data, err := json.Marshal(set)
				if err != nil {
					t.Fatal(err)
				}
				if name == "trailing input" {
					data = append(data, []byte("\n{}")...)
				}
				path := filepath.Join(t.TempDir(), "invalid-set.json")
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				_, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", path)
				if got := countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored); got != 0 {
					t.Fatalf("%s supplied set wrote %d facts", name, got)
				}
				if err == nil {
					t.Fatalf("%s supplied set authorized a bootstrap: %s", name, output)
				}
			})
		}
	})
	t.Run("an unanswered original read is unknown, never obsolete", func(t *testing.T) {
		client := setupPublishTestClient(t)
		original, mark := legacyIndexFixture(t, client, "ses_bootstrap_timeout", "bootstrap-timeout")
		relay := testnats.StartUnansweredRelayOn(t, client.Connection().ConnectedUrl(), "$JS.API.STREAM.MSG.GET."+bus.Stream)
		reader, err := bus.Connect([]string{relay.URL()}, heldClient(t)...)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		relay.Arm(1)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		type answer struct {
			evidence withdrawalEvidence
			err      error
		}
		done := make(chan answer, 1)
		go func() {
			evidence, err := legacyWithdrawalEvidence(ctx, reader, mark, "bootstrap-timeout", mark.Sequence)
			done <- answer{evidence, err}
		}()
		testwait.Eventually(t, "the operator's original-frame GET to be dropped", func() bool { return relay.Sent() == 1 })
		cancel()
		got := testwait.Receive(t, "the unanswered original-frame read to end", done)
		if got.err == nil || got.evidence.State == "obsolete" || got.evidence.FrameSequence != original.Sequence || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 0 {
			t.Fatalf("unanswered original became obsolete or invented metadata: %+v %v", got.evidence, got.err)
		}
	})
	t.Run("a prompt withdrawal on a timed lane is in the write set and its fact is materialized", func(t *testing.T) {
		client := setupPublishTestClient(t)
		lane := keptLane{role: "bootstrap-timed", keepFor: 2 * time.Hour}
		original, mark := legacyIndexFixtureOn(t, client, "ses_bootstrap_timed", lane)
		selected := withdrawalSelection{Role: lane.role, FrameSequence: original.Sequence}
		audit, err := auditWithdrawalIndex(testwait.Context(t), client)
		if err != nil || !audit.Complete || !reflect.DeepEqual(audit.Missing, withdrawalWriteSet{Frames: []withdrawalSelection{selected}, Count: 1}) {
			t.Fatalf("the audit's write set does not list the withdrawal on %s alone: %+v %v", lane.subject(), audit, err)
		}
		result, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, selected))
		subject, _ := withdrawalIndexSubject(selected.Role, selected.FrameSequence)
		stored, found, readErr := client.ExactStoredMessage(testwait.Context(t), subject)
		var fact withdrawalFact
		if err != nil || readErr != nil || !found || json.Unmarshal(stored.Data, &fact) != nil || fact.LegacyMark != mark.Sequence || !reflect.DeepEqual(result.Written, []withdrawalSelection{selected}) {
			t.Fatalf("the bootstrap did not materialize the fact of the withdrawal on %s: found=%t fact=%+v written=%+v read=%v bootstrap=%v %s",
				lane.subject(), found, fact, result.Written, readErr, err, output)
		}
		if !result.Complete {
			t.Fatalf("the bootstrap's final audit is incomplete: %+v", result)
		}
	})
	t.Run("an audit that meets a timed lane's stored fact is complete", func(t *testing.T) {
		client := setupPublishTestClient(t)
		lane := keptLane{role: "bootstrap-timed-stored", keepFor: 2 * time.Hour}
		original, mark := legacyIndexFixtureOn(t, client, "ses_bootstrap_timed_stored", lane)
		// The fact a bootstrap of the mark stores, under the bootstrap's own metadata id, already
		// stored: a resumed bootstrap's audit and its final audit meet it beside the mark.
		if stored := indexFixture(t, client, nil, original, func(f *withdrawalFact) { f.LegacyMark = mark.Sequence }); stored.Duplicate {
			t.Fatal("the stored fact fixture stored nothing")
		}
		selected := withdrawalSelection{Role: lane.role, FrameSequence: original.Sequence}
		resumed, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, selected))
		if err != nil || !resumed.Complete {
			t.Fatalf("a resumed bootstrap over the stored fact of the withdrawal on %s did not complete its audits: %+v %v %s", lane.subject(), resumed, err, output)
		}
	})
	// A record that a copy-lane filter (bus.KeptRoleSubject(">"), bus.KeptRoleForSubjects(">"))
	// selects and whose subject bus.ParseKeptRoleSubject refuses names no lane, so the audit cannot
	// tell whether it is a legacy mark: the audit is incomplete and holds the record as unknown with
	// its error, and the bootstrap writes nothing, not even the valid withdrawal of the supplied set
	// beside it. Each record is an ordinary kept copy, which decodes, so only its subject leaves it
	// unread.
	for _, malformed := range []struct {
		lane    string
		keepFor time.Duration
		subject string
	}{
		// A role of three tokens, which ParseKeptRoleSubject refuses on either lane.
		{"default", 0, bus.KeptRoleSubject("bootstrap.malformed.default")},
		// A keep time past bus.KeptRoleWindowMax, which ParseKeptRoleSubject refuses.
		{"timed", 2 * time.Hour, bus.KeptRoleForSubject(bus.KeptRoleWindowMax+time.Minute, "bootstrap-malformed-timed")},
	} {
		t.Run("a copy on a malformed "+malformed.lane+" lane leaves the audit incomplete and the bootstrap writes nothing", func(t *testing.T) {
			client := setupPublishTestClient(t)
			lane := keptLane{role: "bootstrap-malformed-" + malformed.lane, keepFor: malformed.keepFor}
			original, _ := legacyIndexFixtureOn(t, client, "ses_bootstrap_malformed_"+malformed.lane, lane)
			item := newEnvelope("agent", contracts.RoleTopicPrefix+lane.role, "a kept copy on a malformed lane")
			copied, err := client.PublishStoredAck(testwait.Context(t), malformed.subject, item, bus.ForwardMsgID(item.DedupeKey, malformed.subject))
			if err != nil {
				t.Fatal(err)
			}
			audit, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "audit")
			var unread []withdrawalEvidence
			for _, entry := range audit.Evidence {
				if entry.LegacySequence == copied.Sequence {
					unread = append(unread, entry)
				}
			}
			if err == nil || audit.Complete || len(unread) != 1 || unread[0].State != withdrawalUnknown || unread[0].Reason == "" || !strings.Contains(output, unread[0].Reason) {
				t.Errorf("the audit over the copy on %s at %d: exit %v, complete %t, its entries %+v; want a non-zero exit, complete false and one unknown entry whose reason the operator's error names; stderr: %s",
					malformed.subject, copied.Sequence, err, audit.Complete, unread, output)
			}
			selected := withdrawalSelection{Role: lane.role, FrameSequence: original.Sequence}
			before, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			result, output, err := runIndexBinary(t, client.Connection().ConnectedUrl(), "bootstrap", "--write-set", indexWriteSetFile(t, selected))
			after, infoErr := client.JS().StreamInfo(bus.Stream)
			if infoErr != nil {
				t.Fatal(infoErr)
			}
			if err == nil || result.Complete || len(result.Written) != 0 || after.State.LastSeq != before.State.LastSeq {
				t.Fatalf("the bootstrap beside the copy on %s at %d: exit %v, complete %t, written %+v, last sequence %d then %d; want a non-zero exit, complete false and nothing written; stderr: %s",
					malformed.subject, copied.Sequence, err, result.Complete, result.Written, before.State.LastSeq, after.State.LastSeq, output)
			}
		})
	}
}
