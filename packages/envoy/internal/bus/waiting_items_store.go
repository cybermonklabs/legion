package bus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

// NotificationsMaxAge is how long Stream keeps a message.
const NotificationsMaxAge = streamDuplicateWindow

const (
	waitingItemsStream   = "KV_" + WaitingItemsBucket
	waitingItemsSubjects = "$KV." + WaitingItemsBucket + "."
)

// WaitingItem is one item as WaitingItemsBucket holds it.
type WaitingItem struct {
	Key      string
	Revision uint64
	Header   nats.Header
	Data     []byte
}

// Nonce is 32 hexadecimal digits that are the same for everyone who hands this item out, so that two listeners that do so
// at once store one message.
func (item WaitingItem) Nonce() string {
	sum := sha256.Sum256([]byte(item.Key + "." + strconv.FormatUint(item.Revision, 10)))
	return hex.EncodeToString(sum[:16])
}

// WaitingItems reaches WaitingItemsBucket over one client's connection. It creates no storage.
type WaitingItems struct{ client *Client }

// NewWaitingItems reaches the bucket over client.
func NewWaitingItems(client *Client) *WaitingItems { return &WaitingItems{client: client} }

// Hold stores an item under key. Its caller gives up its own copy on nil alone, so nil means that the server acknowledged
// the item or that a read finds this item under key. A write whose answer was lost, and one that another listener made
// first, end in that read. It compares the text and the item's own headers: the server's belong to one store of the item,
// and KeptUnconfirmedHeader to one try, since a try that stored the item and could not move its lane's cursor leaves a claim
// that the next try reads as a forward. Another item under key is an error, and stays as it is.
func (s *WaitingItems) Hold(ctx context.Context, key string, header nats.Header, data []byte) error {
	put := &nats.Msg{Subject: waitingItemsSubjects + key, Header: maps.Clone(header), Data: data}
	if put.Header == nil {
		put.Header = nats.Header{}
	}
	put.Header.Set(nats.ExpectedLastSubjSeqHdr, "0")
	if err := s.client.checkSend(put); err != nil {
		return fmt.Errorf("store a waiting item: %w", err)
	}
	err := s.create(ctx, put)
	if err == nil {
		return nil
	}
	held, readErr := s.read(ctx, map[string]any{"last_by_subj": put.Subject})
	if readErr != nil {
		return fmt.Errorf("store a waiting item: %w", err)
	}
	if !bytes.Equal(held.Data, data) || !maps.EqualFunc(itemHeader(held.Header), itemHeader(put.Header), slices.Equal[[]string]) {
		return fmt.Errorf("store a waiting item: the bucket holds another item under its key: %w", err)
	}
	return nil
}

func itemHeader(header nats.Header) nats.Header {
	item := maps.Clone(header)
	maps.DeleteFunc(item, func(name string, _ []string) bool {
		return strings.HasPrefix(strings.ToLower(name), "nats-") || name == KeptUnconfirmedHeader
	})
	return item
}

func (s *WaitingItems) create(ctx context.Context, put *nats.Msg) error {
	message, err := s.ask(ctx, put)
	if err != nil {
		return err
	}
	var stored struct {
		Error    *nats.APIError `json:"error"`
		Stream   string         `json:"stream"`
		Sequence uint64         `json:"seq"`
	}
	if err := json.Unmarshal(message.Data, &stored); err != nil {
		return err
	}
	switch {
	case stored.Error != nil:
		return stored.Error
	case stored.Stream != waitingItemsStream || stored.Sequence == 0:
		return errors.New("the server's answer names no stored message")
	}
	return nil
}

// Next is the item with the lowest revision that is from or higher, and nats.ErrMsgNotFound where the store's leader lists
// none. An item that the server cannot read hides from a search every item behind it, so where the search finds none, Next
// reads each listed item by its key. It answers ErrUnreadableSubject where only such an item is left.
func (s *WaitingItems) Next(ctx context.Context, from uint64) (WaitingItem, error) {
	from = max(from, 1)
	item, err := s.read(ctx, map[string]any{"seq": from, "next_by_subj": waitingItemsSubjects + ">"})
	if errors.Is(err, nats.ErrMsgNotFound) {
		item, err = s.nextListed(ctx, from)
	}
	if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
		return WaitingItem{}, fmt.Errorf("read the waiting items: %w", err)
	}
	return item, err
}

func (s *WaitingItems) nextListed(ctx context.Context, from uint64) (WaitingItem, error) {
	api := JetStreamAPI{Requests: ownReplyRequests{client: s.client, replies: repliesUnder(WaitingItemsReplyPrefix)}}
	subjects, err := ListSubjects(ctx, api, waitingItemsStream, waitingItemsSubjects+">")
	if err != nil {
		return WaitingItem{}, err
	}
	lowest, none := uint64(0), error(nats.ErrMsgNotFound)
	for _, subject := range subjects {
		held, err := LastValue(ctx, api, waitingItemsStream, subject, "")
		switch {
		case errors.Is(err, ErrUnreadableSubject):
			none = err
		case err != nil:
			return WaitingItem{}, err
		case held.Seq >= from && (lowest == 0 || held.Seq < lowest):
			lowest = held.Seq
		}
	}
	if lowest == 0 {
		return WaitingItem{}, none
	}
	return s.read(ctx, map[string]any{"seq": lowest})
}

func (s *WaitingItems) read(ctx context.Context, query map[string]any) (WaitingItem, error) {
	request, err := json.Marshal(query)
	if err != nil {
		return WaitingItem{}, err
	}
	message, err := s.ask(ctx, &nats.Msg{Subject: jsAPI("STREAM.MSG.GET", waitingItemsStream), Data: request})
	if err != nil {
		return WaitingItem{}, err
	}
	var stored struct {
		Error   *nats.APIError `json:"error"`
		Message *struct {
			Subject  string `json:"subject"`
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(message.Data, &stored); err != nil {
		return WaitingItem{}, err
	}
	switch {
	case stored.Error != nil && stored.Error.ErrorCode == nats.JSErrCodeMessageNotFound:
		return WaitingItem{}, nats.ErrMsgNotFound
	case stored.Error != nil:
		return WaitingItem{}, stored.Error
	case stored.Message == nil:
		return WaitingItem{}, errors.New("the server's answer holds no message")
	}
	key, ok := strings.CutPrefix(stored.Message.Subject, waitingItemsSubjects)
	if !ok {
		return WaitingItem{}, errors.New("the server's answer holds a message of another subject")
	}
	item := WaitingItem{Key: key, Revision: stored.Message.Sequence, Data: stored.Message.Data}
	if len(stored.Message.Header) != 0 {
		if item.Header, err = nats.DecodeHeadersMsg(stored.Message.Header); err != nil {
			return WaitingItem{}, err
		}
	}
	return item, nil
}

// HandOut stores item on Stream's subject under msgID and then takes it out of the bucket. It takes nothing out while the
// stream is not known to hold the item: an error leaves the item where it was, and the next try stores no second message,
// because the stream knows msgID.
func (s *WaitingItems) HandOut(ctx context.Context, item WaitingItem, subject string, header nats.Header, msgID string) error {
	ack, err := s.client.publishStoredRaw(ctx, subject, item.Data, withMsgID(header, msgID))
	if err != nil {
		return fmt.Errorf("store a waiting item on %s: %w", Stream, err)
	}
	if ack.Duplicate {
		stored, err := s.client.NextStoredMessage(ctx, subject, ack.Sequence)
		if err != nil {
			return fmt.Errorf("read back a waiting item on %s: %w", Stream, err)
		}
		if stored.Sequence != ack.Sequence || !bytes.Equal(stored.Data, item.Data) {
			return fmt.Errorf("%s holds another message under a waiting item's id", Stream)
		}
	}
	return s.remove(ctx, item.Revision)
}

func (s *WaitingItems) remove(ctx context.Context, revision uint64) error {
	request, err := json.Marshal(map[string]uint64{"seq": revision})
	if err != nil {
		return err
	}
	message, err := s.ask(ctx, &nats.Msg{Subject: jsAPI("STREAM.MSG.DELETE", waitingItemsStream), Data: request})
	if err == nil {
		var removed struct {
			Error   *nats.APIError `json:"error"`
			Success bool           `json:"success"`
		}
		if err = json.Unmarshal(message.Data, &removed); err == nil && removed.Error != nil {
			err = removed.Error
		}
		if err == nil && removed.Success {
			return nil
		}
	}
	if _, readErr := s.read(ctx, map[string]any{"seq": revision}); errors.Is(readErr, nats.ErrMsgNotFound) {
		return nil
	}
	if err == nil {
		err = errors.New("the server's answer does not say that it did")
	}
	return fmt.Errorf("take a waiting item out: %w", err)
}

func (s *WaitingItems) ask(ctx context.Context, request *nats.Msg) (*nats.Msg, error) {
	ctx, cancel := clock.WithShownTimeout(s.client.ownClock(), ctx, s.client.ownBucketReadTimeout())
	defer cancel()
	return askOnOwnReply(ctx, s.client, repliesUnder(WaitingItemsReplyPrefix), request)
}
