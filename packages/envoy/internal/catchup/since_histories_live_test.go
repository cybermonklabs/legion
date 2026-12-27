//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type sinceSeam struct {
	ended  atomic.Int64
	missed [2]atomic.Uint64
	hit    [2]atomic.Bool
	old    atomic.Uint64
}

func (s *sinceSeam) passed(_ context.Context, _ string, _ uint64, pass int, _ bool) {
	s.ended.Store(int64(pass))
}

func (s *sinceSeam) install(t *testing.T, rc *readCase) {
	t.Helper()
	operator := &bus.Client{Conn: rc.r.operator}
	t.Cleanup(catchup.AnswerStoreReadsForTest(rc.a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		msg, err := leader()
		if ended := s.ended.Load(); err == nil && read.Stream == bus.Stream && ended < 2 && msg.Sequence == s.missed[ended].Load() {
			s.hit[ended].Store(true)
			msg, err = operator.NextBySubject(testnats.Context(t), bus.Stream, msg.Subject, msg.Sequence+1)
		}
		if err == nil && read.Stream == bus.Stream && msg.Sequence == s.old.Load() {
			msg.Time = msg.Time.Add(-9 * time.Minute)
		}
		return msg, err
	}))
}

func (s *sinceSeam) heal(t *testing.T, want ...int) {
	t.Helper()
	for _, pass := range want {
		if !s.hit[pass].Load() {
			t.Fatalf("pass %d passed over no row", pass+1)
		}
	}
	s.missed[0].Store(0)
	s.missed[1].Store(0)
}

func requirePage(t *testing.T, what string, page native.StoredReadPage, want []uint64, cursor uint64) {
	t.Helper()
	if got := seqsOf(page); !slices.Equal(got, want) || page.NextSeq != cursor || page.Gap != nil {
		t.Errorf("%s read %v with cursor %d and gap %+v, want %v with cursor %d and no gap", what, got, page.NextSeq, page.Gap, want, cursor)
	}
}

func TestASinceReadWhosePassesMissDifferentRowsReturnsThemAll(t *testing.T) {
	seam := &sinceSeam{}
	rc := newReadCase(t, catchup.Hooks{PagePassed: seam.passed})
	c := rc.reader(catchuptest.CopyProject)
	seam.install(t, rc)
	var rows []uint64
	for i := range 5 {
		rows = append(rows, rc.r.writer.Notification(alphaTopic, fmt.Appendf(nil, `{"n":%d}`, i)))
	}
	seam.missed[0].Store(rows[1])
	seam.missed[1].Store(rows[2])
	seam.old.Store(rows[4])
	page := pageOf(t, "the since read", c.storedRead(readSince(alphaTopic, rc.storedAt(rows[0]), 100)))
	seam.heal(t, 0, 1)
	requirePage(t, "the since read whose passes missed different rows", page, rows[:4], rows[4])
	next := pageOf(t, "the read after it", c.storedRead(readAfter(alphaTopic, page.StreamID, page.NextSeq, 100)))
	requirePage(t, "the read after it", next, []uint64{}, rows[4])
}

func TestASinceCursorPassesHeldBackRowsAndTheOldRowAfterThem(t *testing.T) {
	for _, kept := range []bool{true, false} {
		t.Run(fmt.Sprintf("kept_%t", kept), func(t *testing.T) {
			seam := &sinceSeam{}
			rc := newReadCase(t, catchup.Hooks{PagePassed: seam.passed})
			n := rc.r.client(1, rc.r.publicContext(rigSession, closingListed))
			seam.install(t, rc)
			const subject = "notifications.github.acme.a_b.push.branch.main"
			rc.r.writer.AuthorityRecord("acme", "a.b", listenerwire.CatchupRepositoryAuthorityRecord{Repositories: []listenerwire.CatchupAuthorityRepository{{Owner: "acme", Repo: "a.b", Projects: []string{closingListed}}, {Owner: "acme", Repo: "a_b", Projects: []string{closingP}}}})
			var rows, want []uint64
			if kept {
				rows = append(rows, rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b")))
				want = append(want, rows[0])
			}
			for range 2 {
				rows = append(rows, rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a_b")))
			}
			old := rc.r.writer.Notification(subject, repositoryEvent(t, subject, "acme/a.b"))
			seam.old.Store(old)
			rc.r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingListed, native.ProjectVisibilityPublic, 1), line(closingP, native.ProjectVisibilityPrivate, 10)}})
			requireApplied(t, rc.a, rc.r.writer.ControlIdentity(), rc.r.writer.LastCopy())
			page := pageOf(t, "the since read", n.storedRead(readSince(subject, rc.storedAt(rows[0]), 100)))
			requirePage(t, "the since read over held-back rows before an old one", page, want, old)
			next := pageOf(t, "the read after it", n.storedRead(readAfter(subject, page.StreamID, page.NextSeq, 100)))
			requirePage(t, "the read after it", next, []uint64{}, old)
		})
	}
}
