package logmove

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	apiPrefix = "$JS.API."
	askWait   = 5 * time.Second
	firstWait = 500 * time.Millisecond
	askPause  = 200 * time.Millisecond

	codeConsumerRefused  = 10012
	codeConsumerNotFound = 10014
	codeMessageNotFound  = 10037
	codeStreamNotFound   = 10059
	codeInvalidReset     = 10204
)

// Asker sends a request to one set of servers and returns the answer. Fetch sends body to subject and returns
// the n messages that answer it, or fewer where there are no more or the room that body gives is used up.
type Asker interface {
	Ask(ctx context.Context, subject string, body []byte) ([]byte, error)
	Fetch(ctx context.Context, subject string, body []byte, n int) ([]*nats.Msg, error)
}

// Conn is the Asker of a connection.
type Conn struct{ *nats.Conn }

// Ask sends body to subject, and waits 5 seconds at most.
func (c Conn) Ask(ctx context.Context, subject string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, askWait)
	defer cancel()
	answer, err := c.RequestWithContext(ctx, subject, body)
	if err != nil {
		return nil, refusal(c.Conn, subject, err)
	}
	return answer.Data, nil
}

func refusal(conn *nats.Conn, subject string, err error) error {
	said := conn.LastError()
	if !errors.Is(said, nats.ErrPermissionViolation) {
		return err
	}
	text, inbox := said.Error(), conn.Opts.InboxPrefix
	if !strings.Contains(text, strconv.Quote(subject)) && (inbox == "" || !strings.Contains(text, `"`+inbox)) {
		return err
	}
	user := conn.Opts.User
	if signsIn := conn.Opts.UserInfo; signsIn != nil {
		user, _ = signsIn()
	}
	return fmt.Errorf("the servers refuse the login %s: %w", user, said)
}

const roomUsed = "Message Size Exceeds MaxBytes"

// Fetch asks for n messages, and waits 5 seconds at most for each. Where the last message fills the room that body
// gives to the byte, no server says so, and the wait ends the answer. It listens outside the inbox in which the
// connection gets the answers to its requests: a stored message arrives under its own subject, and there the
// client gives one to the only request that waits.
func (c Conn) Fetch(ctx context.Context, subject string, body []byte, n int) ([]*nats.Msg, error) {
	inbox := c.NewInbox()
	arriving, err := c.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer func() { _ = arriving.Unsubscribe() }()
	if err := arriving.SetPendingLimits(-1, -1); err != nil {
		return nil, err
	}
	if err := c.PublishRequest(subject, inbox, body); err != nil {
		return nil, err
	}
	var messages []*nats.Msg
	for len(messages) < n {
		waiting, cancel := context.WithTimeout(ctx, askWait)
		message, err := arriving.NextMsgWithContext(waiting)
		cancel()
		if err != nil && ctx.Err() == nil && len(messages) > 0 {
			return messages, nil
		}
		if err != nil {
			return nil, refusal(c.Conn, subject, err)
		}
		switch status := message.Header.Get("Status"); {
		case status == "":
			messages = append(messages, message)
		case status == strconv.Itoa(http.StatusNotFound), message.Header.Get("Description") == roomUsed:
			return messages, nil
		default:
			return nil, fmt.Errorf("the servers answer %s %s", status, message.Header.Get("Description"))
		}
	}
	return messages, nil
}

type apiError struct {
	Code        int    `json:"code"`
	ErrCode     int    `json:"err_code"`
	Description string `json:"description"`
}

func (e *apiError) Error() string { return fmt.Sprintf("%s (error code %d)", e.Description, e.ErrCode) }

func refusedWith(err error, code int) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.ErrCode == code
}

func passes(err error) bool {
	var refused *apiError
	if errors.As(err, &refused) {
		return refused.Code == http.StatusServiceUnavailable
	}
	for _, lost := range []error{nats.ErrTimeout, nats.ErrNoResponders, context.DeadlineExceeded, nats.ErrDisconnected, nats.ErrConnectionReconnecting, nats.ErrReconnectBufExceeded} {
		if errors.Is(err, lost) {
			return true
		}
	}
	return false
}

func call(ctx context.Context, to Asker, subject string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for wait := firstWait; ; wait = min(2*wait, askWait) {
		asked, cancel := context.WithTimeout(ctx, wait)
		err := callOnce(asked, to, subject, raw, into)
		cancel()
		if err == nil {
			return nil
		}
		err = fmt.Errorf("%s: %w", subject, err)
		if !passes(err) {
			return err
		}
		if pause(ctx, askPause) != nil {
			return err
		}
	}
}

func callOnce(ctx context.Context, to Asker, subject string, body []byte, into any) error {
	answer, err := to.Ask(ctx, apiPrefix+subject, body)
	if err != nil {
		return err
	}
	var refused struct {
		Error *apiError `json:"error"`
	}
	if err := json.Unmarshal(answer, &refused); err != nil {
		return err
	}
	if refused.Error != nil {
		return refused.Error
	}
	if into == nil {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	return decoder.Decode(into)
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}

type streamInfo struct {
	Config settings `json:"config"`
	State  struct {
		Messages uint64 `json:"messages"`
		LastSeq  uint64 `json:"last_seq"`
	} `json:"state"`
	Cluster *clusterInfo `json:"cluster"`
	Mirror  *struct {
		Lag   uint64    `json:"lag"`
		Error *apiError `json:"error"`
	} `json:"mirror"`
}

type clusterInfo struct {
	Leader   string `json:"leader"`
	Replicas []struct {
		Name    string `json:"name"`
		Current bool   `json:"current"`
		Offline bool   `json:"offline"`
	} `json:"replicas"`
}

func (c *clusterInfo) whole(copies int) bool {
	if c == nil {
		return copies <= 1
	}
	if c.Leader == "" || len(c.Replicas) != copies-1 {
		return false
	}
	for _, follower := range c.Replicas {
		if !follower.Current || follower.Offline {
			return false
		}
	}
	return true
}

func readStream(ctx context.Context, at Asker, stream string) (*streamInfo, error) {
	for {
		var info streamInfo
		err := call(ctx, at, "STREAM.INFO."+stream, settings{}, &info)
		if refusedWith(err, codeStreamNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.Cluster == nil || info.Cluster.Leader != "" {
			return &info, nil
		}
		if err := pause(ctx, askPause); err != nil {
			return nil, fmt.Errorf("no server leads it: %w", err)
		}
	}
}

func createStream(ctx context.Context, at Asker, config settings) error {
	return call(ctx, at, "STREAM.CREATE."+config.text("name"), config, nil)
}

func updateStream(ctx context.Context, at Asker, config settings) error {
	return call(ctx, at, "STREAM.UPDATE."+config.text("name"), config, nil)
}

func deleteStream(ctx context.Context, at Asker, stream string) error {
	err := call(ctx, at, "STREAM.DELETE."+stream, settings{}, nil)
	if refusedWith(err, codeStreamNotFound) {
		return nil
	}
	return err
}

type storedMessage struct {
	Subject string    `json:"subject"`
	Seq     uint64    `json:"seq"`
	Data    []byte    `json:"data"`
	Time    time.Time `json:"time"`
}

func readMessage(ctx context.Context, at Asker, stream string, which settings) (*storedMessage, error) {
	var got struct {
		Message *storedMessage `json:"message"`
	}
	err := call(ctx, at, "STREAM.MSG.GET."+stream, which, &got)
	if refusedWith(err, codeMessageNotFound) {
		return nil, nil
	}
	return got.Message, err
}

func holdsPast(ctx context.Context, at Asker, stream string, seq uint64) (bool, error) {
	next, err := readMessage(ctx, at, stream, settings{"seq": seq + 1, "next_by_subj": ">"})
	return next != nil, err
}

func messagesPast(ctx context.Context, at Asker, stream string, seq uint64) (past []*storedMessage, more bool, err error) {
	for {
		next, err := readMessage(ctx, at, stream, settings{"seq": seq + 1, "next_by_subj": ">"})
		if next == nil || err != nil {
			return past, false, err
		}
		if len(past) == fewMessages {
			return past, true, nil
		}
		past, seq = append(past, next), next.Seq
	}
}

type named struct {
	mu       sync.Mutex
	messages []string
}

func (n *named) say(what string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.messages = append(n.messages, what)
}

func (n *named) add(stream string, messages []*storedMessage, more bool) {
	for _, message := range messages {
		n.say(fmt.Sprintf("%s: number %d of %s", stream, message.Seq, message.Subject))
	}
	if more {
		n.say(stream + ": numbers after these too, which are not named here")
	}
}

func (n *named) String() string { return strings.Join(slices.Sorted(slices.Values(n.messages)), "; ") }

type reader struct {
	Name     string   `json:"name"`
	Config   settings `json:"config"`
	AckFloor struct {
		Stream uint64 `json:"stream_seq"`
	} `json:"ack_floor"`
	Delivered struct {
		Stream uint64 `json:"stream_seq"`
	} `json:"delivered"`
	AckPending int    `json:"num_ack_pending"`
	Pending    uint64 `json:"num_pending"`
}

func readers(ctx context.Context, at Asker, stream string) ([]reader, error) {
	var durable []reader
	for offset := 0; ; {
		var page struct {
			Total     int      `json:"total"`
			Consumers []reader `json:"consumers"`
			Missing   []string `json:"missing"`
		}
		if err := call(ctx, at, "CONSUMER.LIST."+stream, settings{"offset": offset}, &page); err != nil {
			return nil, err
		}
		if len(page.Missing) > 0 {
			if err := pause(ctx, askPause); err != nil {
				return nil, fmt.Errorf("CONSUMER.LIST.%s: no server answers for %v: %w", stream, page.Missing, err)
			}
			offset, durable = 0, nil
			continue
		}
		for _, r := range page.Consumers {
			if r.Config.text("durable_name") != "" {
				durable = append(durable, r)
			}
		}
		if offset += len(page.Consumers); offset >= page.Total || len(page.Consumers) == 0 {
			return durable, nil
		}
	}
}
