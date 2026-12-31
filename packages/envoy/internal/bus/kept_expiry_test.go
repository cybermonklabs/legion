package bus

import (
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
	keep := Keep{For: 90 * time.Minute, Key: "publish.legion-outbox:13", Since: time.UnixMilli(1797606912632), Receipts: true, Keyed: true, Attempt: 2,
		Receipt: KeptReceipt{ID: "envoy.receipt.architect.m-1", Key: "legion-outbox:13", Role: "architect"}, Origin: "notifications.dispatch.agent.EXAMPLE.ses_a"}
	header := keep.header()
	for name, want := range map[string]string{
		"Envoy-Keep-Receipts": "true", "Envoy-Keep-Keyed": "true", "Envoy-Receipt-Id": "envoy.receipt.architect.m-1", "Envoy-Receipt-Key": "legion-outbox:13",
		"Envoy-Receipt-Role": "architect", "Envoy-Keep-Since": "1797606912632", "Envoy-Origin-Subject": "notifications.dispatch.agent.EXAMPLE.ses_a", "Envoy-Keep-Attempt": "2",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("header %s is %q, want %q", name, got, want)
		}
	}
	if got := KeepOf("notifications.envoy.kept.for.90.role.architect", header); !reflect.DeepEqual(got, keep) {
		t.Fatalf("the keep read back is %+v, want %+v", got, keep)
	}
	for _, subject := range []string{"notifications.agent.ses_a", "notifications.role.architect", "notifications.envoy.kept.cursor.architect"} {
		if read := KeepOf(subject, header); read.Keyed || read.Attempt != 0 {
			t.Errorf("a message on %s is read as keyed %v and attempt %d; only a kept role lane says so", subject, read.Keyed, read.Attempt)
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

func TestAKeptCopysAttemptIsReadFromItsHeader(t *testing.T) {
	t.Parallel()
	const key, role = "dispatch-7", "reviewer"
	read := func(msgID, attempt string) int {
		header := nats.Header{}
		if attempt != "" {
			header.Set("Envoy-Keep-Attempt", attempt)
		}
		return KeptCopyAttempt(StoredMessage{MsgID: msgID, Keep: KeepOf(KeptRoleSubject(role), header)}, key, role)
	}
	for _, msgID := range []string{"an-id-that-names-no-attempt", KeptMsgID(key, role), KeptAttemptMsgID(key, role, 2)} {
		if got := read(msgID, "3"); got != 3 {
			t.Errorf("a copy under %q whose header says attempt 3 reads as attempt %d", msgID, got)
		}
	}
	for _, header := range []string{"", "0", "1", "-3", "x", "3:after:7"} {
		if got := read(KeptAttemptMsgID(key, role, 2), header); got != 2 {
			t.Errorf("a copy whose header says %q reads as attempt %d, want its id's attempt 2", header, got)
		}
		if got := read("an-id-that-names-no-attempt", header); got != 1 {
			t.Errorf("a copy whose header says %q and whose id names no attempt reads as attempt %d, want 1", header, got)
		}
	}
	for _, attempt := range []int{0, 1} {
		if header := (Keep{Attempt: attempt}).header(); header != nil {
			t.Errorf("attempt %d writes %v, want no header", attempt, header)
		}
	}
}

func TestARolePublicationIDIsClearText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		attempt int
		want    string
	}{
		{0, "publish.post-1"},
		{1, "publish.post-1"},
		{2, "publish.post-1:notifications.envoy.kept.role.INFRA.reviewer:attempt:2"},
		{12, "publish.post-1:notifications.envoy.kept.role.INFRA.reviewer:attempt:12"},
	} {
		if got := RolePublicationID("publish.post-1", "INFRA.reviewer", row.attempt); got != row.want {
			t.Errorf("attempt %d's publication id is %q, want %q", row.attempt, got, row.want)
		}
	}
}

func TestARolePublicationIDNamesItsAttemptWithOrWithoutTheAttemptStated(t *testing.T) {
	t.Parallel()
	const key, role = "publish.post-1", "INFRA.reviewer"
	const later = "publish.post-1:notifications.envoy.kept.role.INFRA.reviewer:attempt:"
	for _, row := range []struct {
		publicationID string
		stated        int
		attempt       int
		named         bool
	}{
		{key, 0, 1, true},
		{key, 1, 0, false},
		{later + "2", 0, 2, true},
		{later + "2", 2, 2, true},
		{later + "12", 0, 12, true},
		{later + "2", 3, 0, false},
		{key, 2, 0, false},
		{key, -2, 0, false},
		{later, 0, 0, false},
		{later + "1", 0, 0, false},
		{later + "02", 0, 0, false},
		{later + "+2", 0, 0, false},
		{later + "2:after:77", 0, 0, false},
		{later + "99999999999999999999", 0, 0, false},
		{"publish.post-1:notifications.envoy.kept.role.INFRA.implementer:attempt:2", 0, 0, false},
		{"publish.post-2:notifications.envoy.kept.role.INFRA.reviewer:attempt:2", 0, 0, false},
		{"publish.post-1:notifications.envoy.kept.role.INFRA.reviewer", 0, 0, false},
		{"publish.post-2", 0, 0, false},
		{"", 0, 0, false},
	} {
		if attempt, named := RolePublicationAttempt(row.publicationID, key, role, row.stated); attempt != row.attempt || named != row.named {
			t.Errorf("id %q with attempt %d stated names attempt %d, %v; want %d, %v", row.publicationID, row.stated, attempt, named, row.attempt, row.named)
		}
	}
	if attempt, named := RolePublicationAttempt("42", "42", role, 0); attempt != 1 || !named {
		t.Errorf("the first attempt under the key 42 names attempt %d, %v; want 1, true", attempt, named)
	}
}

func TestACopyOfAnOlderReleaseKeepsTheAttemptOfItsClearMessageID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		key, msgID string
		want       int
	}{
		{"dispatch-7", "dispatch-7:notifications.envoy.kept.role.reviewer", 1},
		{"dispatch-7", "dispatch-7:notifications.envoy.kept.role.reviewer:attempt:2", 2},
		{"dispatch-7", "dispatch-7:notifications.envoy.kept.role.reviewer:attempt:3:after:77", 3},
		{" \tdispatch-7", "dispatch-7:notifications.envoy.kept.role.reviewer:attempt:3:after:77", 3},
		{"dispatch-7", "\u00a0dispatch-7:notifications.envoy.kept.role.reviewer:attempt:2", 1},
	} {
		if got := KeptCopyAttempt(StoredMessage{MsgID: row.msgID}, row.key, "reviewer"); got != row.want {
			t.Errorf("the copy of key %q stored under %q reads as attempt %d, want %d", row.key, row.msgID, got, row.want)
		}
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
		if got := KeptCopyAttempt(StoredMessage{MsgID: KeptAttemptMsgID(key, role, attempt)}, key, role); got != attempt {
			t.Errorf("attempt %d's id %q reads as attempt %d", attempt, KeptAttemptMsgID(key, role, attempt), got)
		}
		if got := KeptCopyAttempt(StoredMessage{MsgID: KeptAttemptMsgID(key, role, attempt) + ":after:77"}, key, role); got != attempt {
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
		if got := KeptCopyAttempt(StoredMessage{MsgID: id}, key, role); got != 1 {
			t.Errorf("id %q reads as attempt %d, want 1", id, got)
		}
	}
	if got, want := KeptExpiryMsgID(role, 42), "envoy.kept-expired.reviewer.42"; got != want {
		t.Errorf("KeptExpiryMsgID = %q, want %q", got, want)
	}
	if got, want := KeptExpiredSubject(role), "notifications.envoy.kept.expired.reviewer"; got != want {
		t.Errorf("KeptExpiredSubject = %q, want %q", got, want)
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
	keys := []string{"", "dispatch-42", "42", PublishDedupePrefix, PublishDedupePrefix + "k1", "forward.publish.k1", id.New()}
	sourceEventIDs := []string{"", "42", "not-a-number", postID, postID + ":again", id.New()}
	for _, key := range keys {
		for _, sourceEventID := range sourceEventIDs {
			for _, session := range []string{"", "ses_a"} {
				item := contracts.Envelope{Source: "dispatch", SourceSession: session, SourceEventID: sourceEventID, DedupeKey: key}
				copyKind := ClassifyKeptCopy(item)
				noticeKind := KeptCopyExpiry{SourceEventID: sourceEventID, DedupeKey: key}.CopyKind()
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
	crafted := KeptCopyExpiry{SourceEventID: postID, DedupeKey: "dispatch-42"}
	if kind := crafted.CopyKind(); kind == KeptCopyOutbox || kind == KeptCopyDispatchDelivery {
		t.Errorf("a notice under the outbox's key that names a post is kind %d, want neither of Dispatch's", kind)
	}
}
