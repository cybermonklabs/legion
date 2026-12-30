package stores

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const refusalMessageID = "refusal.catchup."

const duplicateInProcess jetstream.ErrorCode = 10158

// WriteRefusal stores the record of a refusal in the log. word is that of its reservation. A repeat under the same word is
// stored only once, so a caller whose outcome is not Stored sends the same again. The server refuses a repeat while it
// still stores the first one, which another replica may have sent, and then the outcome of the operation is Unknown.
func (s *Store) WriteRefusal(ctx context.Context, timeout time.Duration, session, contextID, word string, record []byte, prior bool) (WriteOutcome, error) {
	if !listentry.ValidWrite(word) {
		return WriteOutcome{}, fmt.Errorf("stores: %q is not the word of a refusal", word)
	}
	subject, err := native.DeadLetterSubject(session, contextID)
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.writeOnce(ctx, timeout, subject, refusalMessageID+word, record, prior)
}

// WriteNotice tells the sender of the refused message. project is empty for a message of none. word and a repeat are as
// for WriteRefusal.
func (s *Store) WriteNotice(ctx context.Context, timeout time.Duration, project, sender, word string, envelope []byte, prior bool) (WriteOutcome, error) {
	id, err := native.NoticeCatchupMessageID(word)
	if err != nil {
		return WriteOutcome{}, err
	}
	if project == "" {
		project = contracts.NoProject
	}
	subject, err := native.NoticeSubject(project, sender)
	if err != nil {
		return WriteOutcome{}, err
	}
	return s.writeOnce(ctx, timeout, subject, id, envelope, prior)
}

func (s *Store) writeOnce(ctx context.Context, timeout time.Duration, subject, id string, value []byte, prior bool) (WriteOutcome, error) {
	publishing, cancel, err := publishContext(ctx, timeout)
	if err != nil {
		return WriteOutcome{}, err
	}
	defer cancel()
	_, err = s.publish(publishing, func() (uint64, error) { return kvpublish.Once(publishing, s.conn, subject, id, value) })
	var refused *jetstream.APIError
	underWay := errors.As(err, &refused) && refused.ErrorCode == duplicateInProcess
	return writeOutcome(err, false, prior || underWay), err
}
