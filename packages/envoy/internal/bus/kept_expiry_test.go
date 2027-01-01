package bus

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAKeepCarriesItsReceiptsInItsHeaders(t *testing.T) {
	t.Parallel()
	keep := Keep{For: 90 * time.Minute, Key: "publish.legion-outbox:13", Since: time.UnixMilli(1797606912632), Receipts: true, Keyed: true,
		Receipt: KeptReceipt{ID: "envoy.receipt.architect.m-1", Key: "legion-outbox:13", Role: "architect"}, Origin: "notifications.dispatch.agent.EXAMPLE.ses_a"}
	header := keep.header()
	for name, want := range map[string]string{
		"Envoy-Keep-Receipts": "true", "Envoy-Keep-Keyed": "true", "Envoy-Receipt-Id": "envoy.receipt.architect.m-1", "Envoy-Receipt-Key": "legion-outbox:13",
		"Envoy-Receipt-Role": "architect", "Envoy-Keep-Since": "1797606912632", "Envoy-Origin-Subject": "notifications.dispatch.agent.EXAMPLE.ses_a",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("header %s is %q, want %q", name, got, want)
		}
	}
	if got := KeepOf("notifications.envoy.kept.for.90.role.architect", header); !reflect.DeepEqual(got, keep) {
		t.Fatalf("the keep read back is %+v, want %+v", got, keep)
	}
	for _, subject := range []string{"notifications.agent.ses_a", "notifications.role.architect", "notifications.envoy.kept.cursor.architect"} {
		if KeepOf(subject, header).Keyed {
			t.Errorf("a message on %s is read as kept under its caller's key; only a kept role lane says so", subject)
		}
	}
	partial := nats.Header{}
	partial.Set(KeptReceiptIDHeader, "envoy.receipt.architect.m-1")
	partial.Set(KeptReceiptKeyHeader, "legion-outbox:13")
	if got := KeepOf("notifications.envoy.kept.role.architect", partial).Receipt; got != (KeptReceipt{}) {
		t.Fatalf("a receipt with no role reads as %+v, want none", got)
	}
	if header := (Keep{}).header(); header != nil {
		t.Fatalf("the default keep writes %v, want no header", header)
	}
	projectKeep := Keep{Receipt: KeptReceipt{ID: "take-id", Key: "legion-outbox:27", Role: "legion-example-example-1-implementer", Project: "EXAMPLE"}}
	projectSubject := KeptRoleSubject(projectKeep.Receipt.Role)
	projectHeader := projectKeep.header()
	if projectHeader.Get("Envoy-Receipt-Project") != "EXAMPLE" || KeepOf(projectSubject, projectHeader).Receipt != projectKeep.Receipt {
		t.Fatalf("the proven receipt project did not survive storage: headers %v", projectHeader)
	}
	projectHeader.Del(KeptReceiptRoleHeader)
	if receipt := KeepOf(projectSubject, projectHeader).Receipt; receipt != (KeptReceipt{}) {
		t.Fatalf("a project header without a complete receipt acquired a receipt: %+v", receipt)
	}
}

func TestAKeptCopysAttemptIsReadBackFromItsMessageID(t *testing.T) {
	t.Parallel()
	const key, role = "agent.ses_a.c1:role:reviewer:steer", "reviewer"
	if first := KeptAttemptMsgID(key, role, 1); first != KeptMsgID(key, role) {
		t.Fatalf("the first keep's id is %q, want the listener's own %q", first, KeptMsgID(key, role))
	}
	if none := KeptAttemptMsgID(key, role, 0); none != KeptMsgID(key, role) {
		t.Fatalf("an unset attempt's id is %q, want the first keep's %q", none, KeptMsgID(key, role))
	}
	for attempt := 1; attempt <= 4; attempt++ {
		if got := KeptCopyAttempt(KeptAttemptMsgID(key, role, attempt), key, role); got != attempt {
			t.Errorf("attempt %d's id %q reads as attempt %d", attempt, KeptAttemptMsgID(key, role, attempt), got)
		}
		if got := KeptCopyAttempt(KeptAttemptMsgID(key, role, attempt)+":after:77", key, role); got != attempt {
			t.Errorf("attempt %d's id after an ended copy reads as attempt %d", attempt, got)
		}
	}
	for _, id := range []string{
		"",
		"takeover-copy",
		KeptAttemptMsgID("dispatch-7", role, 3),
		KeptAttemptMsgID(key, "other", 3),
		KeptMsgID(key, role) + ":attempt:",
		KeptMsgID(key, role) + ":attempt:x",
		KeptMsgID(key, role) + ":attempt:-2",
		KeptMsgID(key, role) + ":frame:42",
	} {
		if got := KeptCopyAttempt(id, key, role); got != 1 {
			t.Errorf("id %q reads as attempt %d, want 1", id, got)
		}
	}
	if got, want := KeptExpiryMsgID(role, 42), "envoy.kept-expired.reviewer.42"; got != want {
		t.Errorf("KeptExpiryMsgID = %q, want %q", got, want)
	}
	if got, want := KeptExpiredSubject(role), "notifications.envoy.kept.expired.reviewer"; got != want {
		t.Errorf("KeptExpiredSubject = %q, want %q", got, want)
	}
	if got, want := KeptForwardedMsgID(role, 42), "envoy.kept-forwarded.reviewer.42"; got != want {
		t.Errorf("KeptForwardedMsgID = %q, want %q", got, want)
	}
	if got, want := KeptForwardedSubject(role), "notifications.envoy.kept.forwarded.reviewer"; got != want {
		t.Errorf("KeptForwardedSubject = %q, want %q", got, want)
	}
}

func TestADeliverysSourceEventIDNamesItsPostInOneSpellingAlone(t *testing.T) {
	t.Parallel()
	for _, post := range []listenerwire.DispatchPost{
		{Kind: listenerwire.DispatchPostComment, ID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"},
		{Kind: listenerwire.DispatchPostMessage, ID: "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"},
	} {
		if !ValidDispatchPost(post) {
			t.Fatalf("ValidDispatchPost(%+v) is false, want true", post)
		}
		encoded := DispatchPostEventID(post)
		if got, ok := ParseDispatchPostEventID(encoded); !ok || got != post {
			t.Fatalf("ParseDispatchPostEventID(%q) = %+v, %v; want %+v", encoded, got, ok, post)
		}
	}
	const comment = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"
	for _, sourceEventID := range []string{
		"",
		"42",
		id.New(),
		"dispatch-post:",
		"dispatch-post:comment",
		"dispatch-post:comment:",
		"dispatch-post::" + comment,
		"dispatch-post:ask:" + comment,
		"dispatch-post:comment:6F1C2B9A-4D3E-4F5A-8B7C-9D0E1F2A3B4C",
		"dispatch-post:comment:{" + comment + "}",
		"dispatch-post:comment:urn:uuid:" + comment,
		"dispatch-post:comment:" + comment + ":again",
	} {
		if post, ok := ParseDispatchPostEventID(sourceEventID); ok {
			t.Errorf("ParseDispatchPostEventID(%q) = %+v, want no post", sourceEventID, post)
		}
	}
}

func TestAKeptCopyIsOfOneKindByOneRule(t *testing.T) {
	t.Parallel()
	postID := DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c"})
	for _, tc := range []struct {
		name string
		item contracts.Envelope
		want KeptCopyKind
	}{
		{"an outbox copy", contracts.Envelope{Source: "dispatch", SourceEventID: "42", DedupeKey: "dispatch-42"}, KeptCopyOutbox},
		{"an outbox copy that names a session", contracts.Envelope{Source: "dispatch", SourceSession: "ses_author", SourceEventID: "42", DedupeKey: "dispatch-42"}, KeptCopyOutbox},
		{"an outbox copy of an earlier release, with no source event id", contracts.Envelope{Source: "dispatch", DedupeKey: "dispatch-42"}, KeptCopyOutbox},
		{"a delivery the route kept", contracts.Envelope{Source: "dispatch", SourceEventID: postID, DedupeKey: PublishDedupePrefix + "k1"}, KeptCopyDispatchDelivery},
		{"a delivery's copy that names a session", contracts.Envelope{Source: "dispatch", SourceSession: "ses_a", SourceEventID: postID, DedupeKey: PublishDedupePrefix + "k1"}, KeptCopyDispatchDelivery},
		{"a dispatch copy under the outbox's key that names a post", contracts.Envelope{Source: "dispatch", SourceEventID: postID, DedupeKey: "dispatch-42"}, KeptCopyUnanswered},
		{"the same, naming a session", contracts.Envelope{Source: "dispatch", SourceSession: "ses_a", SourceEventID: postID, DedupeKey: "dispatch-42"}, KeptCopySession},
		{"a dispatch copy under the route's key that names no post", contracts.Envelope{Source: "dispatch", SourceEventID: "42", DedupeKey: PublishDedupePrefix + "k2"}, KeptCopyUnanswered},
		{"the same, naming a session", contracts.Envelope{Source: "dispatch", SourceSession: "ses_a", SourceEventID: "42", DedupeKey: PublishDedupePrefix + "k2"}, KeptCopySession},
		{"an event's copy that a takeover moved from under a mention's key", contracts.Envelope{Source: "dispatch", SourceEventID: "42", DedupeKey: "publish.takeover.0123456789abcdef0123456789abcdef"}, KeptCopyOutbox},
		{"the same, of an event that a session wrote", contracts.Envelope{Source: "dispatch", SourceSession: "ses_author", SourceEventID: "42", DedupeKey: "publish.takeover.0123456789abcdef0123456789abcdef"}, KeptCopyOutbox},
		{"a takeover's copy whose source event id is no number", contracts.Envelope{Source: "dispatch", SourceEventID: "not-a-number", DedupeKey: "publish.takeover.0123456789abcdef0123456789abcdef"}, KeptCopyUnanswered},
		{"a takeover's copy with no source event id", contracts.Envelope{Source: "dispatch", DedupeKey: "publish.takeover.0123456789abcdef0123456789abcdef"}, KeptCopyUnanswered},
		{"a takeover's copy of a delivery", contracts.Envelope{Source: "dispatch", SourceEventID: postID, DedupeKey: "publish.takeover.0123456789abcdef0123456789abcdef"}, KeptCopyDispatchDelivery},
		{"a send Dispatch marked with a role, under the outbox's key", contracts.Envelope{Source: "dispatch", Role: "reviewer", SourceEventID: "42", DedupeKey: "dispatch-42"}, KeptCopyUnanswered},
		{"a marked delivery's copy that names a session", contracts.Envelope{Source: "dispatch", Role: "reviewer", SourceSession: "ses_a", SourceEventID: postID, DedupeKey: PublishDedupePrefix + "k3"}, KeptCopySession},
		{"an agent's message that names a session", contracts.Envelope{Source: "agent", SourceSession: "ses_a", SourceEventID: postID, DedupeKey: PublishDedupePrefix + "k4"}, KeptCopySession},
		{"an agent's message that names none", contracts.Envelope{Source: "agent", SourceEventID: "42", DedupeKey: "dispatch-42"}, KeptCopyUnanswered},
	} {
		if got := ClassifyKeptCopy(tc.item); got != tc.want {
			t.Errorf("%s: ClassifyKeptCopy(%+v) = %d, want %d", tc.name, tc.item, got, tc.want)
		}
	}
}

func TestACopyAndItsNoticeNeverReadAsTwoKindsOfDispatchCopy(t *testing.T) {
	t.Parallel()
	postID := DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"})
	keys := []string{"", "dispatch-42", "42", PublishDedupePrefix, PublishDedupePrefix + "k1", "publish.takeover.0123456789abcdef0123456789abcdef", "forward.publish.k1", id.New()}
	sourceEventIDs := []string{"", "42", "not-a-number", postID, postID + ":again", id.New()}
	for _, key := range keys {
		for _, sourceEventID := range sourceEventIDs {
			for _, session := range []string{"", "ses_a"} {
				item := contracts.Envelope{Source: "dispatch", SourceSession: session, SourceEventID: sourceEventID, DedupeKey: key}
				copyKind := ClassifyKeptCopy(item)
				noticeKind := NoticedCopy{SourceEventID: sourceEventID, DedupeKey: key}.CopyKind()
				answeredFor := copyKind == KeptCopyOutbox || copyKind == KeptCopyDispatchDelivery
				if answeredFor && noticeKind != copyKind {
					t.Errorf("a copy under key %q with source event id %q is kind %d, and its notice names kind %d", key, sourceEventID, copyKind, noticeKind)
				}
				if !answeredFor && (noticeKind == KeptCopyOutbox || noticeKind == KeptCopyDispatchDelivery) {
					t.Errorf("a copy under key %q with source event id %q is kind %d, and its notice names kind %d, one Dispatch answers for", key, sourceEventID, copyKind, noticeKind)
				}
				if _, delivers := ParseDispatchPostEventID(sourceEventID); delivers && copyKind == KeptCopyOutbox {
					t.Errorf("a copy under key %q naming the post %q is an outbox copy", key, sourceEventID)
				}
			}
		}
	}
	crafted := NoticedCopy{SourceEventID: postID, DedupeKey: "dispatch-42"}
	if kind := crafted.CopyKind(); kind == KeptCopyOutbox || kind == KeptCopyDispatchDelivery {
		t.Errorf("a notice under the outbox's key that names a post is kind %d, want neither of Dispatch's", kind)
	}
}

// The listener writes both notices of a kept copy and Dispatch's outbox reads them, each from a
// release of its own, so the keys of each body are pinned here: a key under another name, or one
// nested under the name of the copy the notice embeds (NoticedCopy), would decode as zero. Each
// notice encodes to exactly the keys and values of its body written out below, and the body
// decodes to the notice, though its keys stand in the order a listener of an earlier release
// writes them, with the attempt and the session among the copy's keys: an expiry notice with every
// key, one whose optional keys are empty and so absent, and a forward notice.
func TestEachKeptCopyNoticeEncodesToTheKeysItsReaderDecodes(t *testing.T) {
	t.Parallel()
	const post = "dispatch-post:message:0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	full := KeptCopyExpiry{
		NoticedCopy: NoticedCopy{EventID: "evt_expired", SourceEventID: post, Role: "reviewer", DedupeKey: PublishDedupePrefix + "k1", Sequence: 42, KeptAt: 1700000000000},
		Attempt:     2, DroppedAt: 1700003600000, ForwardUnconfirmed: true, Cause: listenerwire.KeptExpiryCauseDeliveryMode, Mode: "btw", KeepFor: "3h0m0s",
	}
	checkNoticeWire(t, "an expiry notice with every key", full,
		`{"event_id":"evt_expired","source_event_id":"`+post+`","role":"reviewer","attempt":2,"dedupe_key":"publish.k1","sequence":42,"kept_at":1700000000000,"dropped_at":1700003600000,"forward_unconfirmed":true,"cause":"delivery_mode","mode":"btw","keep_for":"3h0m0s"}`)
	bare := KeptCopyExpiry{
		NoticedCopy: NoticedCopy{EventID: "dispatch-7", SourceEventID: "7", Role: "reviewer", DedupeKey: "dispatch-7", Sequence: 3, KeptAt: 1},
		Attempt:     1, DroppedAt: 2,
	}
	checkNoticeWire(t, "an expiry notice with no optional key", bare,
		`{"event_id":"dispatch-7","source_event_id":"7","role":"reviewer","attempt":1,"dedupe_key":"dispatch-7","sequence":3,"kept_at":1,"dropped_at":2}`)
	forwarded := KeptCopyForwarded{
		NoticedCopy: NoticedCopy{EventID: "evt_forwarded", SourceEventID: post, Role: "reviewer", DedupeKey: PublishDedupePrefix + "k1", Sequence: 43, KeptAt: 1700000000000},
		Session:     "ses_holder", ForwardedAt: 1700000060000,
	}
	checkNoticeWire(t, "a forward notice", forwarded,
		`{"event_id":"evt_forwarded","source_event_id":"`+post+`","role":"reviewer","session":"ses_holder","dedupe_key":"publish.k1","sequence":43,"kept_at":1700000000000,"forwarded_at":1700000060000}`)
}

// TestTheRoleServicesExpiryNoticeDecodesWithItsFinalReason holds that the notice Envoy's role
// service writes of a kept copy's end for Dispatch (dispatchNotice in internal/roleservice) decodes
// with every key it holds, and encodes to those keys again: its final_reason among them, which says
// whether the copy expired or the role's holder refused it (recipient_refused). With final_reason
// unread, the notice encodes without it, and both rows fail.
func TestTheRoleServicesExpiryNoticeDecodesWithItsFinalReason(t *testing.T) {
	t.Parallel()
	const post = "dispatch-post:comment:0a1b2c3d-4e5f-4a6b-8c7d-8e9f0a1b2c3d"
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		body := `{"event_id":"evt_ended","source_event_id":"` + post + `","role":"ACME.reviewer","attempt":1,"dedupe_key":"publish.m-1",` +
			`"sequence":7,"kept_at":1700000000000,"dropped_at":1700259200000,"final_reason":"` + reason + `"}`
		var notice KeptCopyExpiry
		if err := json.Unmarshal([]byte(body), &notice); err != nil {
			t.Fatalf("decode the role service's notice %s: %v", body, err)
		}
		checkNoticeWire(t, "the role service's notice of a copy that ended "+reason, notice, body)
	}
}

// A listener of another release can write an expiry notice's keep_for empty, null or as no string,
// though this release's encoding omits an empty one and writes a string. KeepFor reads each as "",
// as it reads a notice that holds no keep_for, so the notice tells them apart (NamesKeepFor): only
// a notice that holds no keep_for was kept for the listener's default window. A keep_for that is no
// string names no keep time, and its notice still decodes, so its copy's end is recorded with the
// keep time unknown; an error of another key is still answered. A notice this release encodes with
// no keep time holds none. With KeepFor alone deciding, the empty and the null keep_for read as
// none, and with a keep_for that is no string refused, its notice decodes to an error.
func TestAnExpiryNoticeTellsAnEmptyOrNullKeepForFromNone(t *testing.T) {
	t.Parallel()
	const head = `{"event_id":"evt_expired","source_event_id":"7","role":"reviewer","attempt":1,"dedupe_key":"dispatch-7","sequence":3,"kept_at":1,"dropped_at":2`
	for _, tc := range []struct {
		name    string
		tail    string
		keepFor string
		named   bool
	}{
		{"no keep_for", `}`, "", false},
		{"an empty keep_for", `,"keep_for":""}`, "", true},
		{"a null keep_for", `,"keep_for":null}`, "", true},
		{"a keep_for of 7200, a number", `,"keep_for":7200}`, "", true},
		{"a keep_for that is a list", `,"keep_for":["2h0m0s"]}`, "", true},
		{"a keep_for of two hours", `,"keep_for":"2h0m0s"}`, "2h0m0s", true},
	} {
		var notice KeptCopyExpiry
		if err := json.Unmarshal([]byte(head+tc.tail), &notice); err != nil {
			t.Fatalf("%s: decode the notice: %v", tc.name, err)
		}
		if notice.KeepFor != tc.keepFor || notice.NamesKeepFor() != tc.named || notice.Role != "reviewer" || notice.Sequence != 3 || notice.DroppedAt != 2 {
			t.Errorf("%s decodes as %+v, which names a keep_for: %t; want the keep_for %q, named: %t, and the notice's other keys",
				tc.name, notice, notice.NamesKeepFor(), tc.keepFor, tc.named)
		}
	}
	// A key repeated in a JSON object is decoded in its last place, so each tail's key of the wrong
	// type is the one decoded.
	for _, tail := range []string{`,"attempt":"two"}`, `,"attempt":"two","keep_for":7200}`, `,"keep_for":"2h0m0s","sequence":"three"}`} {
		var refused KeptCopyExpiry
		if err := json.Unmarshal([]byte(head+tail), &refused); err == nil {
			t.Errorf("a notice whose other key has the wrong type, %s, decodes as %+v with no error, want an error", head+tail, refused)
		}
	}
	encoded, err := json.Marshal(KeptCopyExpiry{NoticedCopy: NoticedCopy{Role: "reviewer", Sequence: 3}, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	var decoded KeptCopyExpiry
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded.NamesKeepFor() {
		t.Errorf("a notice encoded with no keep time, %s, decodes as %+v (%v), which names a keep_for: %t; want none", encoded, decoded, err, decoded.NamesKeepFor())
	}
}

func checkNoticeWire[T comparable](t *testing.T, name string, notice T, body string) {
	t.Helper()
	encoded, err := json.Marshal(notice)
	if err != nil {
		t.Fatalf("%s: encode %+v: %v", name, notice, err)
	}
	var got, want map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("%s: decode its own encoding %s: %v", name, encoded, err)
	}
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatalf("%s: decode the expected body %s: %v", name, body, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s encodes as %s, want the keys and values of %s", name, encoded, body)
	}
	var decoded T
	if err := json.Unmarshal([]byte(body), &decoded); err != nil || decoded != notice {
		t.Errorf("%s: %s decodes as %+v (%v), want %+v", name, body, decoded, err, notice)
	}
}
