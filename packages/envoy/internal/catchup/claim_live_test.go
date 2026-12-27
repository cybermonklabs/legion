//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// claimOwner owns the repository keys whose authority subjects of ENVOY_NOTIFICATIONS the claim rows
// store on: fan-out's chained subjects, whose validation records make the claims a reader settles.
const claimOwner = "claims"

// claimOtherSubject is a subject of ENVOY_NOTIFICATIONS that no claim row reads, which advances the
// stream's last sequence.
const claimOtherSubject = "notifications.team.claims"

// claimSubject is the authority subject of claimOwner's repository repo.
func claimSubject(t *testing.T, repo string) string {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject(claimOwner, repo)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// claimRoleSubject is the mailbox of role in ENVOY_MAILBOXES, under the rig's copy project.
func claimRoleSubject(t *testing.T, role string) string {
	t.Helper()
	subject, err := native.RoleMailboxSubject(catchuptest.CopyProject, role)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// claimNote stores a message on subject of ENVOY_NOTIFICATIONS and answers its sequence.
func claimNote(r *rig, subject string) uint64 {
	r.t.Helper()
	return r.writer.Notification(subject, []byte(`{"claim":"row"}`))
}

// passedValidation stores on subject of ENVOY_NOTIFICATIONS a validation record that names q, with
// no expectation of its own: it stands for a write expecting q that the stream's leader let land,
// as it does where it reads q as the subject's last sequence, under its cache fault among them. It
// answers the record's sequence.
func passedValidation(r *rig, subject string, q uint64) uint64 {
	r.t.Helper()
	header := natsgo.Header{}
	header.Set(listenerwire.CatchupAuthorityValidationHeader, native.FormatSequence(q))
	header.Set(jetstream.ExpectedStreamHeader, bus.Stream)
	ack, err := r.js.PublishMsg(testnats.Context(r.t), &natsgo.Msg{Subject: subject, Header: header})
	if err != nil {
		r.t.Fatalf("store a validation record on %s naming %d: %v", subject, q, err)
	}
	return ack.Sequence
}

// claimMailboxRecord stores a message on subject of ENVOY_MAILBOXES with no expectation, standing
// for a record whose predecessor link names 0 and that landed whatever the subject held, and
// answers its sequence.
func claimMailboxRecord(r *rig, subject string) uint64 {
	r.t.Helper()
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, native.MailboxStream)
	ack, err := r.js.PublishMsg(testnats.Context(r.t), &natsgo.Msg{Subject: subject, Header: header, Data: []byte(`{"claim":"row"}`)})
	if err != nil {
		r.t.Fatalf("store on %s: %v", subject, err)
	}
	return ack.Sequence
}

// claimDelete deletes the message at seq of stream, as a sweep or an operator's delete does, and
// returns once no member holds it (membersAlike).
func claimDelete(r *rig, stream string, seq uint64) {
	r.t.Helper()
	handle, err := r.js.Stream(testnats.Context(r.t), stream)
	if err != nil {
		r.t.Fatalf("read %s: %v", stream, err)
	}
	if err := handle.DeleteMsg(testnats.Context(r.t), seq); err != nil {
		r.t.Fatalf("delete the message %d of %s: %v", seq, stream, err)
	}
	r.membersAlike(stream)
}

// claimSeam answers a replica's reads of the claim's subject it is armed with: each stream message
// get of its storage connection (catchup.AnswerStoreReadsForTest) and each reading the claim's
// check takes (catchup.Hooks.ClaimReading). A scan's next read that would answer a sequence of
// passOver answers the message after it instead, as a read that passes over a message under the
// leader's cache fault does, as many times as passOver holds for it; a read by sequence of a
// sequence of gone answers "no message" as many times as gone holds for it; a read of the subject's
// newest message answers last where it is set; seen runs on each message a scan's read answers; and
// the nth reading of the subject is answered by reading(n, read), the leader's own where reading is
// nil. It records every read of the armed stream that names the subject or a sequence alone.
type claimSeam struct {
	operator *bus.Client

	mu              sync.Mutex
	t               *testing.T
	stream, subject string
	passOver, gone  map[uint64]int
	last            *bus.SubjectMessage
	seen            func(msg bus.SubjectMessage)
	reading         func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error)
	readings        int
	reads           []bus.StreamRead
	passedOver      int
	answeredGone    int
}

// newClaimRig is a rig with one replica whose claim reads go through the seam it answers.
func newClaimRig(t *testing.T) (*rig, *replica, *claimSeam) {
	t.Helper()
	r := newRig(t, rigConfig{})
	seam := &claimSeam{t: t, operator: &bus.Client{Conn: r.operator}}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClaimReading: seam.answerReading}})
	t.Cleanup(catchup.AnswerStoreReadsForTest(a.service, seam.answerRead))
	return r, a, seam
}

// arm points the seam at subject of stream, with nothing scripted and nothing recorded, for t.
func (s *claimSeam) arm(t *testing.T, stream, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t, s.stream, s.subject = t, stream, subject
	s.passOver, s.gone = map[uint64]int{}, map[uint64]int{}
	s.last, s.seen, s.reading = nil, nil, nil
	s.readings, s.reads, s.passedOver, s.answeredGone = 0, nil, 0, 0
}

// script changes what the seam answers, under its lock.
func (s *claimSeam) script(change func(s *claimSeam)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

func (s *claimSeam) answerRead(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
	s.mu.Lock()
	if read.Stream != s.stream || (read.Subject != s.subject && read.Subject != "") {
		s.mu.Unlock()
		return leader()
	}
	s.reads = append(s.reads, read)
	switch {
	case read.Subject == "" && s.gone[read.Seq] > 0:
		s.gone[read.Seq]--
		s.answeredGone++
		s.mu.Unlock()
		return bus.SubjectMessage{}, noMessage
	case read.Subject != "" && read.Seq == 0 && s.last != nil:
		last := *s.last
		s.mu.Unlock()
		return last, nil
	}
	s.mu.Unlock()
	msg, err := leader()
	if err != nil || read.Subject == "" || read.Seq == 0 {
		return msg, err
	}
	s.mu.Lock()
	over := s.passOver[msg.Sequence] > 0
	if over {
		s.passOver[msg.Sequence]--
		s.passedOver++
	}
	t, seen := s.t, s.seen
	s.mu.Unlock()
	if over {
		msg, err = s.operator.NextBySubject(testnats.Context(t), read.Stream, read.Subject, msg.Sequence+1)
		if err != nil {
			return msg, err
		}
	}
	if seen != nil {
		seen(msg)
	}
	return msg, nil
}

func (s *claimSeam) answerReading(_ context.Context, stream, subject string, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
	s.mu.Lock()
	if stream != s.stream || subject != s.subject {
		s.mu.Unlock()
		return read()
	}
	s.readings++
	n, answer := s.readings, s.reading
	s.mu.Unlock()
	if answer == nil {
		return read()
	}
	return answer(n, read)
}

// taken is how many readings of the armed subject the replica took, how many reads of it, or by
// sequence alone, it made of the armed stream, how many messages a scan's read passed over, and
// how many reads by sequence answered "no message" from gone.
func (s *claimSeam) taken() (readings, reads, passedOver, answeredGone int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readings, len(s.reads), s.passedOver, s.answeredGone
}

// claimCounted is status with one more message counted on subject than the leader counted.
func claimCounted(status bus.StreamStatus, subject string) bus.StreamStatus {
	status.Subjects = maps.Clone(status.Subjects)
	if status.Subjects == nil {
		status.Subjects = map[string]uint64{}
	}
	status.Subjects[subject]++
	return status
}

// claimSettle settles, on a's storage connection, the claim of the record at x on subject of stream
// that names q.
func claimSettle(t *testing.T, a *replica, stream, subject string, x, q uint64) (catchup.ClaimResult, error) {
	t.Helper()
	return catchup.SettleClaimForTest(testwait.Context(t), a.service, stream, subject, x, q)
}

// claimRaceFrom fails t unless the claim answered a race write whose walk goes on from want.
func claimRaceFrom(t *testing.T, what string, claim catchup.ClaimResult, err error, want uint64) {
	t.Helper()
	if err != nil || claim.Holds || claim.RaceFrom != want {
		t.Fatalf("%s: the claim answered %+v, %v; want a race write going on from %d", what, claim, err, want)
	}
}

// claimHolds fails t unless the claim held with no error.
func claimHolds(t *testing.T, what string, claim catchup.ClaimResult, err error) {
	t.Helper()
	if err != nil || !claim.Holds {
		t.Fatalf("%s: the claim answered %+v, %v; want it to hold", what, claim, err)
	}
}

// claimReadings fails t unless the claim took n readings of its subject.
func claimReadings(t *testing.T, seam *claimSeam, what string, n int) {
	t.Helper()
	if taken, _, _, _ := seam.taken(); taken != n {
		t.Fatalf("%s: the claim took %d readings, want %d", what, taken, n)
	}
}

// claimPassedOver fails t unless a scan's read passed over a message n times.
func claimPassedOver(t *testing.T, seam *claimSeam, n int) {
	t.Helper()
	if _, _, passedOver, _ := seam.taken(); passedOver != n {
		t.Fatalf("a scan's read passed over a message %d times, want %d", passedOver, n)
	}
}

// A record whose subject holds a message M between the sequence Q it names and itself is a race
// write, which a complete scan of the subject shows, and the walk goes on from M. In a second run
// the scan's read passes over M once: the scan falls short of the subject's count, the reader reads
// again, finds M, and takes the record as a race write all the same.
func TestAClaimWhoseCompleteScanFindsAMessageIsARaceWriteAndGoesOnFromIt(t *testing.T) {
	r, a, seam := newClaimRig(t)

	subject := claimSubject(t, "found")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	m := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimRaceFrom(t, "a message between Q and the record", claim, err, m)

	subject = claimSubject(t, "passed-over")
	seam.arm(t, bus.Stream, subject)
	q = claimNote(r, subject)
	m = claimNote(r, subject)
	x = passedValidation(r, subject, q)
	seam.script(func(s *claimSeam) { s.passOver[m] = 1 })
	claim, err = claimSettle(t, a, bus.Stream, subject, x, q)
	claimPassedOver(t, seam, 1)
	claimRaceFrom(t, "a message between Q and the record that the scan passed over once", claim, err, m)
	claimReadings(t, seam, "a message between Q and the record that the scan passed over once", 2)
}

// With two messages W and then Y between Q and the record, and the scan's read passing over Y once,
// the scan falls short of the subject's count, the reader scans again, and the walk goes on from Y,
// the last message before the record in the complete scan, never from W.
func TestAScanThatPassesOverYOnceFallsShortAndGoesOnFromY(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "w-and-y")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	claimNote(r, subject)
	y := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	seam.script(func(s *claimSeam) { s.passOver[y] = 1 })
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimPassedOver(t, seam, 1)
	claimRaceFrom(t, "W and then Y between Q and the record, Y passed over once", claim, err, y)
	claimReadings(t, seam, "W and then Y between Q and the record, Y passed over once", 2)
}

// The pass-over run on a role's mailbox, whose record names 0, while the role service's sweep
// deletes a copy after the record between the scan and its reading: the scan read the copy and
// passed over the message M before the record, the reading counts M and not the copy, and the
// second read finds the copy gone, so the scan falls short of the count. The reader reads again and
// takes the record as a race write from M.
func TestASecondReadThatFindsASweptCopyGoneStillFallsShort(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimRoleSubject(t, "swept")
	seam.arm(t, native.MailboxStream, subject)
	m := r.writer.RoleCopy(catchuptest.CopyProject, "swept", 0)
	x := claimMailboxRecord(r, subject)
	swept := r.writer.RoleCopy(catchuptest.CopyProject, "swept", x)
	seam.script(func(s *claimSeam) {
		s.passOver[m] = 1
		s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			if n == 1 {
				claimDelete(r, native.MailboxStream, swept)
			}
			return read()
		}
	})
	claim, err := claimSettle(t, a, native.MailboxStream, subject, x, 0)
	claimPassedOver(t, seam, 1)
	claimRaceFrom(t, "a copy after the record swept between the scan and its reading", claim, err, m)
	claimReadings(t, seam, "a copy after the record swept between the scan and its reading", 2)
}

// With no message between Q and the record, a copy landing on the subject during the scan, another
// after the scan's end, and another subject advancing the stream around the reading, so that the
// reading's last sequence L lies above the subject's last message, the scan runs on through L and
// the claim holds on its first reading, with no unavailable.
func TestAClaimCompletesThroughTheReadingsLastSequenceWhileOtherSubjectsAdvance(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "advancing")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	var landed, afterScan, readingLast uint64
	seam.script(func(s *claimSeam) {
		s.seen = func(msg bus.SubjectMessage) {
			if msg.Sequence == x && landed == 0 {
				landed = claimNote(r, subject)
			}
		}
		s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			if n == 1 {
				afterScan = claimNote(r, subject)
				claimNote(r, claimOtherSubject)
			}
			status, err := read()
			readingLast = status.LastSequence
			claimNote(r, claimOtherSubject)
			return status, err
		}
	})
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimHolds(t, "copies landing during the scan while another subject advances the stream", claim, err)
	claimReadings(t, seam, "copies landing during the scan while another subject advances the stream", 1)
	if landed == 0 || afterScan == 0 || readingLast <= afterScan {
		t.Fatalf("a copy landed during the scan at %d and after it at %d, and the reading's last sequence was %d; want both and the reading above the subject's last message", landed, afterScan, readingLast)
	}
}

// A message M between Q and the record that answers "no message" once to the second read is counted
// as gone, so the scan falls short of the subject's count. The reader reads again, completes on
// the next reading, and takes the record as a race write from M.
func TestAScannedMessageThatAnswersNoMessageOnceToTheSecondReadFallsShortAndReadsAgain(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "second-read")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	m := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	seam.script(func(s *claimSeam) { s.gone[m] = 1 })
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	if _, _, _, answeredGone := seam.taken(); answeredGone != 1 {
		t.Fatalf("the second read of %d answered no message %d times, want once", m, answeredGone)
	}
	claimRaceFrom(t, "a message between Q and the record whose second read answered no message once", claim, err, m)
	claimReadings(t, seam, "a message between Q and the record whose second read answered no message once", 2)
}

// A reading answered by a server that holds the stream only through the sequence before Y, a
// message between Q and the record, lies below the record: the reader takes no count from it,
// though its count of the subject matches the scan that passed over Y, and reads again. The next
// scan finds Y and the record is a race write from Y.
func TestAReadingFromAServerBelowTheRecordIsNotTaken(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "older-part")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	y := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	seam.script(func(s *claimSeam) {
		s.passOver[y] = 1
		s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			status, err := read()
			if n == 1 && err == nil {
				status.LastSequence = y - 1
				status.Subjects = map[string]uint64{subject: 1}
			}
			return status, err
		}
	})
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimPassedOver(t, seam, 1)
	claimRaceFrom(t, "a first reading from a server holding the stream through Y-1", claim, err, y)
	claimReadings(t, seam, "a first reading from a server holding the stream through Y-1", 2)
}

// A copy that lands on the subject between the reading's sample of the stream's last sequence L
// and its count of the subject is counted, though it lies above L: the scan falls short, the reader
// reads again, and the claim holds on the next reading, with no unavailable.
func TestACopyBetweenTheReadingsTwoSamplesFallsShortThenCompletes(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "two-samples")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	var landed uint64
	seam.script(func(s *claimSeam) {
		s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			status, err := read()
			if n == 1 && err == nil {
				landed = claimNote(r, subject)
				status = claimCounted(status, subject)
			}
			return status, err
		}
	})
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	if landed == 0 {
		t.Fatal("no copy landed at the first reading")
	}
	claimHolds(t, "a copy landing between the reading's two samples", claim, err)
	claimReadings(t, seam, "a copy landing between the reading's two samples", 2)
}

// Three readings in a row that the scan falls short of, while the stream's last sequence advances
// at each, answer unavailable and add 1 to envoy_unreadable_subject_total of that stream, writer
// catchup, whose series reads 0 before; a fourth reading would have completed the scan. On
// ENVOY_NOTIFICATIONS the record names Q, and on ENVOY_MAILBOXES it names 0, since there one that
// names Q makes no scan.
func TestThreeShortfallsInARowAnswerUnavailableAndCount(t *testing.T) {
	r, a, seam := newClaimRig(t)
	for _, row := range []struct {
		name, stream string
		record       func(t *testing.T, r *rig) (subject string, x, q uint64)
		advance      func(r *rig)
	}{
		{
			name: "ENVOY_NOTIFICATIONS", stream: bus.Stream,
			record: func(t *testing.T, r *rig) (string, uint64, uint64) {
				subject := claimSubject(t, "unreadable")
				q := claimNote(r, subject)
				return subject, passedValidation(r, subject, q), q
			},
			advance: func(r *rig) { claimNote(r, claimOtherSubject) },
		},
		{
			name: "ENVOY_MAILBOXES", stream: native.MailboxStream,
			record: func(t *testing.T, r *rig) (string, uint64, uint64) {
				return claimRoleSubject(t, "unreadable"), r.writer.RoleCopy(catchuptest.CopyProject, "unreadable", 0), 0
			},
			advance: func(r *rig) { claimMailboxRecord(r, claimRoleSubject(r.t, "advancing")) },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := r.on(t)
			if before, served := unreadableSeries(t, a.service, row.stream); !served || before != 0 {
				t.Fatalf("before the claim envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d (served %v), want the series at 0", row.stream, before, served)
			}
			subject, x, q := row.record(t, r)
			seam.arm(t, row.stream, subject)
			var lasts []uint64
			seam.script(func(s *claimSeam) {
				s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
					if n > 3 {
						return read()
					}
					row.advance(r)
					status, err := read()
					lasts = append(lasts, status.LastSequence)
					return claimCounted(status, subject), err
				}
			})
			claim, err := claimSettle(t, a, row.stream, subject, x, q)
			if !errors.Is(err, catchup.ErrClaimUnavailable) {
				t.Fatalf("three readings in a row short of the scan answered %+v, %v; want unavailable", claim, err)
			}
			if readings, _, _, _ := seam.taken(); readings != 3 || len(lasts) != 3 || lasts[0] >= lasts[1] || lasts[1] >= lasts[2] {
				t.Fatalf("the claim took %d readings at the stream's last sequences %v, want 3 with each above the one before", readings, lasts)
			}
			if after, _ := unreadableSeries(t, a.service, row.stream); after != 1 {
				t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d after the unavailable claim, want 1", row.stream, after)
			}
		})
	}
}

// On a stream other than ENVOY_MAILBOXES whose reading allows deletes, the subject's last message
// D leaves while the copy C after Q stays, and the leader then answers the subject's last sequence
// as Q, as nats-server's recomputed last sequence can under its cache fault: a record that expects
// Q lands. Catch-up checks a record naming Q on such a stream, and its scan finds C: a race write
// from C.
func TestADeletedLastMessageOnADeletingStreamIsCheckedAndFoundARaceWrite(t *testing.T) {
	r, a, seam := newClaimRig(t)
	if status, err := seam.operator.StreamStatus(testnats.Context(t), bus.Stream, ""); err != nil || status.DeniesDeletes {
		t.Fatalf("the reading of %s = %+v, %v; want one that allows deletes", bus.Stream, status, err)
	}
	subject := claimSubject(t, "deleted-last")
	seam.arm(t, bus.Stream, subject)
	q := claimNote(r, subject)
	c := claimNote(r, subject)
	claimDelete(r, bus.Stream, claimNote(r, subject))
	atQ, err := seam.operator.MessageAt(testnats.Context(t), bus.Stream, q)
	if err != nil {
		t.Fatal(err)
	}
	seam.script(func(s *claimSeam) { s.last = &atQ })
	x := passedValidation(r, subject, q)
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimRaceFrom(t, "a record naming Q over the copy that stayed after its subject's last message left", claim, err, c)
}

// A record that names a sequence Q other than 0 makes no scan on ENVOY_MAILBOXES, nor on a stream
// whose reading denies deletes and message TTLs, here envoy_transfers' stream: its claim holds as
// the server checked it, and no read of its subject or by sequence is made. The same record on
// ENVOY_NOTIFICATIONS, which allows deletes, and a record that names 0 on either of the others are
// scanned.
func TestARecordNamingQOnADenyingStreamOrMailboxesMakesNoScan(t *testing.T) {
	r, a, seam := newClaimRig(t)
	transfers := "KV_" + native.TransfersBucket
	if status, err := seam.operator.StreamStatus(testnats.Context(t), transfers, ""); err != nil || !status.DeniesDeletes || status.AllowsMessageTTL {
		t.Fatalf("the reading of %s = %+v, %v; want one that denies deletes and message TTLs", transfers, status, err)
	}
	put := func(t *testing.T, r *rig, key string) (string, uint64) {
		t.Helper()
		kv, err := r.js.KeyValue(testnats.Context(t), native.TransfersBucket)
		if err != nil {
			t.Fatal(err)
		}
		revision, err := kv.Put(testnats.Context(t), key, []byte(id.New()))
		if err != nil {
			t.Fatal(err)
		}
		return "$KV." + native.TransfersBucket + "." + key, revision
	}
	for _, row := range []struct {
		name    string
		stream  string
		record  func(t *testing.T, r *rig) (subject string, x, q uint64)
		scanned bool
	}{
		{"ENVOY_MAILBOXES naming Q", native.MailboxStream, func(t *testing.T, r *rig) (string, uint64, uint64) {
			q := r.writer.RoleCopy(catchuptest.CopyProject, "named", 0)
			return claimRoleSubject(t, "named"), r.writer.RoleCopy(catchuptest.CopyProject, "named", q), q
		}, false},
		{"a stream that denies deletes and message TTLs naming Q", transfers, func(t *testing.T, r *rig) (string, uint64, uint64) {
			_, q := put(t, r, "claim.named")
			subject, x := put(t, r, "claim.named")
			return subject, x, q
		}, false},
		{"ENVOY_NOTIFICATIONS naming Q", bus.Stream, func(t *testing.T, r *rig) (string, uint64, uint64) {
			subject := claimSubject(t, "named")
			q := claimNote(r, subject)
			return subject, passedValidation(r, subject, q), q
		}, true},
		{"ENVOY_MAILBOXES naming 0", native.MailboxStream, func(t *testing.T, r *rig) (string, uint64, uint64) {
			return claimRoleSubject(t, "first"), r.writer.RoleCopy(catchuptest.CopyProject, "first", 0), 0
		}, true},
		{"a stream that denies deletes and message TTLs naming 0", transfers, func(t *testing.T, r *rig) (string, uint64, uint64) {
			subject, x := put(t, r, "claim.first")
			return subject, x, 0
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			subject, x, q := row.record(t, r.on(t))
			seam.arm(t, row.stream, subject)
			claim, err := claimSettle(t, a, row.stream, subject, x, q)
			if err != nil || !claim.Holds {
				t.Fatalf("the claim answered %+v, %v; want it to hold", claim, err)
			}
			if _, reads, _, _ := seam.taken(); (reads > 0) != row.scanned {
				t.Fatalf("the claim made %d reads of %s or by sequence of %s, want a scan %t", reads, subject, row.stream, row.scanned)
			}
		})
	}
}

// A replica settles a claim once for its stream's identity and the record: a second read of the
// same claim makes no second scan. An unavailable answer is not kept, so once the readings no
// longer fall short the next read of that claim scans again and holds. After ENVOY_NOTIFICATIONS
// takes a new identity, the first claim is scanned again.
func TestAClaimIsScannedOncePerIdentityAndAnUnavailableIsNotKept(t *testing.T) {
	r, a, seam := newClaimRig(t)
	kept := claimSubject(t, "kept")
	keptQ := claimNote(r, kept)
	keptX := passedValidation(r, kept, keptQ)
	seam.arm(t, bus.Stream, kept)
	claim, err := claimSettle(t, a, bus.Stream, kept, keptX, keptQ)
	claimHolds(t, "the first read of the claim", claim, err)
	claimReadings(t, seam, "the first read of the claim", 1)
	_, scanned, _, _ := seam.taken()
	claim, err = claimSettle(t, a, bus.Stream, kept, keptX, keptQ)
	if readings, reads, _, _ := seam.taken(); err != nil || !claim.Holds || readings != 1 || reads != scanned {
		t.Fatalf("a second read of the claim answered %+v, %v after %d readings and %d reads of the subject, want it to hold with the first read's 1 and %d", claim, err, readings, reads, scanned)
	}

	if before, served := unreadableSeries(t, a.service, bus.Stream); !served || before != 0 {
		t.Fatalf("before the claim envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d (served %v), want the series at 0", bus.Stream, before, served)
	}
	short := claimSubject(t, "short")
	shortQ := claimNote(r, short)
	shortX := passedValidation(r, short, shortQ)
	seam.arm(t, bus.Stream, short)
	seam.script(func(s *claimSeam) {
		s.reading = func(_ int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			status, err := read()
			return claimCounted(status, short), err
		}
	})
	if claim, err := claimSettle(t, a, bus.Stream, short, shortX, shortQ); !errors.Is(err, catchup.ErrClaimUnavailable) {
		t.Fatalf("readings that keep falling short answered %+v, %v; want unavailable", claim, err)
	}
	if after, _ := unreadableSeries(t, a.service, bus.Stream); after != 1 {
		t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d after the unavailable claim, want 1", bus.Stream, after)
	}
	seam.arm(t, bus.Stream, short)
	claim, err = claimSettle(t, a, bus.Stream, short, shortX, shortQ)
	claimHolds(t, "the read after an unavailable answer, with readings that no longer fall short", claim, err)
	claimReadings(t, seam, "the read after an unavailable answer, with readings that no longer fall short", 1)

	r.writer.SetNotificationsIdentity(id.New())
	seam.arm(t, bus.Stream, kept)
	claim, err = claimSettle(t, a, bus.Stream, kept, keptX, keptQ)
	claimHolds(t, "the first claim's read after the stream took a new identity", claim, err)
	claimReadings(t, seam, "the first claim's read after the stream took a new identity", 1)
}

// Two reads of one claim on a replica at once make one scan: the first read's scan is held at its
// reading until the second read waits for that scan, and both take its answer.
func TestTwoReadsOfOneClaimAtOnceMakeOneScan(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "at-once")
	q := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	seam.arm(t, bus.Stream, subject)
	held, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	seam.script(func(s *claimSeam) {
		s.reading = func(n int, read func() (bus.StreamStatus, error)) (bus.StreamStatus, error) {
			if n == 1 {
				close(held)
				<-release
			}
			return read()
		}
	})
	type settled struct {
		claim catchup.ClaimResult
		err   error
	}
	settle := func() <-chan settled {
		answer := make(chan settled, 1)
		go func() {
			claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
			answer <- settled{claim, err}
		}()
		return answer
	}
	first := settle()
	testwait.Receive(t, "the first read's scan to take its reading", held)
	second := settle()
	testwait.Eventually(t, "the second read to wait for the first read's scan, or to take a reading of its own", func() bool {
		readings, _, _, _ := seam.taken()
		return catchup.ClaimWaitersForTest(a.service) == 1 || readings > 1
	})
	unblock()
	for _, answer := range []<-chan settled{first, second} {
		got := testwait.Receive(t, "a read's answer", answer)
		claimHolds(t, "a read of the claim made at once with another", got.claim, got.err)
	}
	claimReadings(t, seam, "two reads of one claim at once", 1)
}

// A record read under one identity of its stream, which takes another identity before the claim's
// own reading of the stream, settles nothing: its claim answers unavailable and scans nothing, and
// keeps no answer under either identity, so the record's claim read under the new identity scans.
func TestARestoreBetweenARecordsReadAndItsClaimKeepsNothing(t *testing.T) {
	r, a, seam := newClaimRig(t)
	subject := claimSubject(t, "restored-between")
	q := claimNote(r, subject)
	x := passedValidation(r, subject, q)
	seam.arm(t, bus.Stream, subject)
	before := r.writer.NotificationsIdentity()
	r.writer.SetNotificationsIdentity(id.New())
	if claim, err := catchup.SettleClaimUnderForTest(testwait.Context(t), a.service, bus.Stream, before, subject, x, q); !errors.Is(err, catchup.ErrClaimUnavailable) {
		t.Fatalf("the claim of a record read under %s, settled once %s took another identity, answered %+v, %v; want unavailable", before, bus.Stream, claim, err)
	}
	claimReadings(t, seam, "the claim of a record read under the earlier identity", 0)
	claim, err := claimSettle(t, a, bus.Stream, subject, x, q)
	claimHolds(t, "the record's claim read under the new identity", claim, err)
	claimReadings(t, seam, "the record's claim read under the new identity", 1)
}

// A replica keeps the first answer that settles each claim while its record can still be read:
// past 5,000 claims kept, the first claim's answer, a race write, is still kept and no later answer
// replaces it; once the stream's first sequence passes that record, and once the stream takes
// another identity, the claims of the records that can no longer be read are forgotten, and a read
// of one scans again.
func TestAReplicaKeepsTheFirstAnswerOfEachClaimWhileItsRecordIsStored(t *testing.T) {
	var kept catchup.KeptClaims
	holds, race := catchup.ClaimResult{Holds: true}, catchup.ClaimResult{RaceFrom: 1}
	if _, scanned := kept.Settle(bus.Stream, "a", 2, 1, race); !scanned {
		t.Fatal("the first read of a claim made no scan")
	}
	for x := uint64(3); x < 5003; x++ {
		kept.Settle(bus.Stream, "a", x, 1, holds)
	}
	if got, scanned := kept.Settle(bus.Stream, "a", 2, 1, holds); scanned || got != race {
		t.Fatalf("past 5,000 claims kept, the first claim answered %+v (scanned %t), want its first answer %+v kept", got, scanned, race)
	}
	kept.Settle(bus.Stream, "a", 5003, 3, holds)
	if _, scanned := kept.Settle(bus.Stream, "a", 2, 3, holds); !scanned {
		t.Fatal("the claim of a record below the stream's first sequence stayed kept")
	}
	if _, scanned := kept.Settle(bus.Stream, "a", 4, 3, holds); scanned {
		t.Fatal("the claim of a record the stream still holds was scanned again")
	}
	kept.Settle(bus.Stream, "b", 6000, 3, holds)
	if _, scanned := kept.Settle(bus.Stream, "a", 4, 3, holds); !scanned {
		t.Fatal("a claim of the stream's earlier identity stayed kept once it took another")
	}
}

// A scan of a stream's earlier identity that ends late, after a scan of its next identity settled,
// keeps nothing and retires nothing: the next identity's answer stays kept, so a second read of its
// claim makes no second scan, and the late answer is not kept either, so a read of its claim scans
// again.
func TestALateScanOfAnEarlierIdentityKeepsTheNextIdentitysClaims(t *testing.T) {
	var kept catchup.KeptClaims
	holds, race := catchup.ClaimResult{Holds: true}, catchup.ClaimResult{RaceFrom: 1}
	late := kept.Begin(bus.Stream, "a", 2)
	if _, scanned := kept.Settle(bus.Stream, "b", 2, 1, holds); !scanned {
		t.Fatal("the first read of the next identity's claim made no scan")
	}
	late(1, race)
	if got, scanned := kept.Settle(bus.Stream, "b", 2, 1, race); scanned || got != holds {
		t.Fatalf("after a late scan of the earlier identity, the next identity's claim answered %+v (scanned %t), want its kept answer %+v", got, scanned, holds)
	}
	if _, scanned := kept.Settle(bus.Stream, "a", 2, 1, holds); !scanned {
		t.Fatal("the late scan of the earlier identity kept its answer")
	}
}
