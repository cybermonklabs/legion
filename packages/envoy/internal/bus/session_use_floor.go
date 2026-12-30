package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
)

const sessionUseFloorSubject = "$KV." + PrivacyAnswerBucket + "." + SessionUseFloorKey

// ReadSessionUseFloor reads the floor without creating storage. Absence means the server that
// calls itself the leader lists no floor; a former leader can return an old empty list or value.
// A listed floor that remains unreadable is an error. A missing operator-made bucket is an error.
func ReadSessionUseFloor(ctx context.Context, client *Client) (LeaderEntry, error) {
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	requests := ownReplyRequests{client: client, replies: repliesUnder(SessionUseFloorReplyPrefix)}
	entry, err := readSessionUseFloorOnce(ctx, requests)
	if errors.Is(err, nats.ErrMsgNotFound) {
		listed, listErr := sessionUseFloorListed(ctx, requests)
		switch {
		case listErr != nil:
			err = listErr
		case !listed:
			return LeaderEntry{Kind: LeaderAbsent}, nil
		default:
			entry, err = readSessionUseFloorOnce(ctx, requests)
			if errors.Is(err, nats.ErrMsgNotFound) {
				err = &UnreadableSubjectError{Stream: privacyAnswerStream, Subject: sessionUseFloorSubject}
			}
		}
	}
	if errors.Is(err, nats.ErrStreamNotFound) {
		if client != nil && !client.StreamsOperatorMade() {
			return LeaderEntry{Kind: LeaderAbsent}, nil
		}
		err = MissingStore(privacyAnswerStream, true, false, err)
	}
	if err != nil {
		return LeaderEntry{}, fmt.Errorf("read the session-use floor: %w", err)
	}
	return entry, nil
}

func readSessionUseFloorOnce(ctx context.Context, requests ownReplyRequests) (LeaderEntry, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: sessionUseFloorSubject})
	if err != nil {
		return LeaderEntry{}, err
	}
	answer, err := requests.RequestWithContext(ctx, jsAPI("STREAM.MSG.GET", privacyAnswerStream), request)
	if err != nil {
		return LeaderEntry{}, err
	}
	return decodeSessionUseFloorEntry(answer.Data)
}

func decodeSessionUseFloorEntry(data []byte) (LeaderEntry, error) {
	stored, err := readStoredMessage[fullStoredMessage](privacyAnswerStream, data)
	if err != nil {
		return LeaderEntry{}, err
	}
	if stored.Subject != sessionUseFloorSubject || stored.Sequence == 0 || stored.Time.IsZero() {
		return LeaderEntry{}, errors.New("the session-use floor answer has no matching subject, sequence or timestamp")
	}
	var header nats.Header
	if len(stored.Header) != 0 {
		header, err = nats.DecodeHeadersMsg(stored.Header)
		if err != nil {
			return LeaderEntry{}, fmt.Errorf("the session-use floor's headers: %w", err)
		}
	}
	return leaderEntryOf(kvOperation(header), header, stored.Sequence, stored.Data), nil
}

func sessionUseFloorListed(ctx context.Context, requests ownReplyRequests) (bool, error) {
	subject, request, err := subjectsRequest(PrivacyAnswerBucket, SessionUseFloorKey, 0)
	if err != nil {
		return false, err
	}
	answer, err := requests.RequestWithContext(ctx, subject, request)
	if err != nil {
		return false, err
	}
	return decodeSessionUseFloorListed(answer.Data)
}

func decodeSessionUseFloorListed(data []byte) (bool, error) {
	page, err := decodeSubjectsPage(data)
	if err != nil {
		return false, err
	}
	var metadata struct {
		Total *int `json:"total"`
		State *struct {
			LastSeq     *uint64 `json:"last_seq"`
			NumSubjects *uint64 `json:"num_subjects"`
		} `json:"state"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return false, fmt.Errorf("decode the session-use floor's index metadata: %w", err)
	}
	if metadata.Total == nil || metadata.State == nil || metadata.State.LastSeq == nil {
		return false, fmt.Errorf("%w: the session-use floor's index omits its total or last sequence", ErrIncompleteKeyList)
	}
	if page.Total < 0 || page.Total > 1 || len(page.State.Subjects) != page.Total {
		return false, fmt.Errorf("%w: the session-use floor's index lists %d of %d subjects", ErrIncompleteKeyList, len(page.State.Subjects), page.Total)
	}
	for subject, count := range page.State.Subjects {
		if subject != sessionUseFloorSubject || count == 0 || count > page.State.LastSeq {
			return false, fmt.Errorf("%w: the session-use floor's index has an invalid subject count at sequence %d", ErrIncompleteKeyList, page.State.LastSeq)
		}
	}
	if count := metadata.State.NumSubjects; count != nil && (*count < uint64(page.Total) || *count > page.State.LastSeq) {
		return false, fmt.Errorf("%w: the session-use floor's index has an inconsistent subject total", ErrIncompleteKeyList)
	}
	keys, err := storedKeys(subjectsPrefix(PrivacyAnswerBucket), 0, func(int) (subjectsPage, error) {
		return page, nil
	})
	return len(keys) != 0, err
}

// WriteSessionUseFloor stores opaque bytes only at the floor's previous revision. Zero creates
// an absent key and cannot replace a stored value or deletion marker.
func WriteSessionUseFloor(ctx context.Context, client *Client, value []byte, previous uint64) (uint64, error) {
	ctx, cancel := client.withinBucketRead(ctx)
	defer cancel()
	put := &nats.Msg{
		Subject: sessionUseFloorSubject,
		Data:    value,
		Header:  nats.Header{nats.ExpectedLastSubjSeqHdr: {strconv.FormatUint(previous, 10)}},
	}
	answer, err := askOnOwnReply(ctx, client, repliesUnder(SessionUseFloorReplyPrefix), put)
	if err != nil {
		return 0, fmt.Errorf("write the session-use floor: %w", err)
	}
	revision, err := decodeSessionUseFloorAcknowledgement(answer.Data)
	if err != nil {
		return 0, fmt.Errorf("write the session-use floor: %w", err)
	}
	return revision, nil
}

func decodeSessionUseFloorAcknowledgement(data []byte) (uint64, error) {
	stored, read := readPublishAcknowledgement(data)
	switch {
	case stored.Error != nil:
		return 0, stored.Error
	case !read || stored.Stream != privacyAnswerStream:
		return 0, errors.New("the session-use floor's acknowledgement has no matching stream or positive sequence")
	default:
		return stored.Seq, nil
	}
}
