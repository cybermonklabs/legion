package cistore

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// heldStatus is the commit status a `status` delivery of the listener's App carries onto the
// records of its commit (contracts.GithubStatusEventObservation): it names no pull request.
func heldStatus(owner, repo, sha, state, createdAt string) contracts.StatusObservation {
	return contracts.StatusObservation{
		Owner: owner, Repo: repo, SHA: sha, ID: "4021", Context: "ci/preview", State: state, CreatedAt: createdAt,
		URL: "https://ci.example.com/preview/4021", Description: "the preview " + state,
		CreatorLogin: "preview-bot[bot]", CreatorID: "41", Webhook: true,
	}
}

// A commit status of a `status` delivery goes onto every record the store holds of its commit,
// under either spelling of the repository, and onto no record of another commit or another
// repository. Each record it changed holds the status and is re-armed, so the summary loop settles
// it again, and keeps its webhook mark as it found it. The record keeps a terminal status alone, as
// it keeps a read's: a newer pending status writes no record. The same status delivered again
// changes nothing, and a commit the store holds no record of takes the status nowhere: the store
// makes no record.
func TestAStatusDeliveryFoldsOntoEveryRecordOfItsCommit(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	var (
		seven = head{"acme", "widgets", "7", heldCommit}
		eight = head{"Acme", "Widgets", "8", heldCommit}
		nine  = head{"acme", "widgets", "9", heldCommit2}
		other = head{"other", "repo", "7", heldCommit}
	)
	before := map[string]State{}
	for _, h := range []head{seven, eight, nine, other} {
		before[h.key()] = settledRecord(t, s, h, fake)
	}
	fake.Advance(time.Second)
	const at = "2026-12-17T03:10:00Z"
	records, err := s.RecordStatusHeld(t.Context(), heldStatus("acme", "widgets", heldCommit, "success", at))
	if err != nil || records != 2 {
		t.Fatalf("RecordStatusHeld answered %d records, %v; want the 2 records of the commit and no error", records, err)
	}
	want := Status{ID: "4021", Context: "ci/preview", State: "success", CreatedAt: at,
		URL: "https://ci.example.com/preview/4021", Description: "the preview success"}
	written := map[string]State{}
	for _, h := range []head{seven, eight} {
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		got := st.Statuses["ci/preview"]
		got.ObservedAt = 0
		if len(st.Statuses) != 1 || got != want {
			t.Fatalf("the record of %s keeps the statuses %+v, want %+v alone", h.key(), st.Statuses, want)
		}
		if st.SettledEmitted || st.Generation <= before[h.key()].Generation {
			t.Fatalf("the record of %s is settled=%t at generation %d, want it re-armed past generation %d",
				h.key(), st.SettledEmitted, st.Generation, before[h.key()].Generation)
		}
		if !st.Webhook || st.WebhookAt != before[h.key()].WebhookAt {
			t.Fatalf("the record of %s has the webhook mark %t at %d, want the mark it held, at %d", h.key(), st.Webhook, st.WebhookAt, before[h.key()].WebhookAt)
		}
		written[h.key()] = st
	}
	for _, h := range []head{nine, other} {
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if len(st.Statuses) != 0 || st.Generation != before[h.key()].Generation {
			t.Fatalf("the record of %s changed to generation %d holding %v, want the record of another commit or repository untouched at generation %d",
				h.key(), st.Generation, st.Statuses, before[h.key()].Generation)
		}
	}

	for _, step := range []struct {
		what   string
		status contracts.StatusObservation
	}{
		{"a newer pending status", heldStatus("acme", "widgets", heldCommit, "pending", "2026-12-17T03:11:00Z")},
		{"the status delivered again", heldStatus("acme", "widgets", heldCommit, "success", at)},
	} {
		if records, err := s.RecordStatusHeld(t.Context(), step.status); err != nil || records != 0 {
			t.Fatalf("%s answered %d records, %v; want none and no error", step.what, records, err)
		}
		for _, h := range []head{seven, eight} {
			if st := getState(t, s, h.owner, h.repo, h.number, h.sha); st.Generation != written[h.key()].Generation || st.Statuses["ci/preview"].State != "success" {
				t.Fatalf("after %s the record of %s is at generation %d holding %+v, want it unchanged at %d holding the success",
					step.what, h.key(), st.Generation, st.Statuses, written[h.key()].Generation)
			}
		}
	}

	keys := bucketKeys(t, s)
	const noRecord = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff"
	if records, err := s.RecordStatusHeld(t.Context(), heldStatus("acme", "widgets", noRecord, "failure", at)); err != nil || records != 0 {
		t.Fatalf("a status of a commit with no record answered %d records, %v; want none and no error", records, err)
	}
	if got := bucketKeys(t, s); len(got) != len(keys) {
		t.Fatalf("the bucket holds %v, want the %v it held before a status of a commit with no record", got, keys)
	}
}
