// The observers of a client's JetStream API counter bank (jsapi.go; docs/architecture.md,
// "JetStream API requests"): the trace every JetStream context built on the client's connection
// carries, which counts each SDK request; the boundary of each raw sender of this package, which
// counts its own request (Client.requestConfirmedOn, KeyValue.subjectsPageAt, consumerNamesOn,
// requestStreamCreate, ServedStreamConfig and kvrecords); and
// the outcome of each operation of the inventory, at its one boundary.

package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// WithJetStreamAPIBank has the client count its JetStream API requests and operations in bank, a
// bank its program built before any connection (NewJetStreamAPIBank): the trace of every JetStream
// context built on the client's connection, the client's own (JS) and the stream's ensure and
// subject reads among them, every context built on it through JetStreamOn and NewJetStreamOn, and
// every bucket handle opened on it (wrapKeyValue) with the contexts the SDK derives from that
// handle; the send of each raw request the client makes (requestConfirmed, a bucket's key list,
// the migration's consumer names, a copied bucket's raw create, ServedStreamConfig, kvrecords); and the outcome of each operation those contexts and senders make. Each connection
// the client dials in place of a closed one counts in it too. A program passes one bank to each
// client it connects, so the process counts in one bank. A client without the option counts
// nothing and sends what it sent before.
func WithJetStreamAPIBank(bank *JetStreamAPIBank) ConnectOption {
	return clientOption(func(o *connectOpts) { o.jetStreamAPIBank = bank })
}

// apiBank is the bank the client counts in (WithJetStreamAPIBank): nil for a client that set none,
// a zero-value Client, and a nil one, which is what clientOwning finds for a connection no client
// owns.
func (c *Client) apiBank() *JetStreamAPIBank {
	if c == nil {
		return nil
	}
	return c.jetStreamAPIBank
}

// JetStreamAPIBankOn is the bank of the client that owns conn (WithJetStreamAPIBank, clientOwning),
// and nil for a connection no client owns or whose client counts nothing: where a raw sender given
// a connection and no client, such as kvrecords, counts its requests.
func JetStreamAPIBankOn(conn *nats.Conn) *JetStreamAPIBank {
	return clientOwning(conn).apiBank()
}

// observedBy is opts with bank's trace as the legacy context's ClientTrace: each RequestSent an SDK
// attempt and each ResponseReceived an SDK answer by its code. nats.go keeps one trace per context,
// the last among its options, so the trace is put last and calls the last trace opts carry first,
// which hears each request as it would alone: stampedRead's keeps the answer it reads its time
// from. opts itself is left as it is, and returned as it is when bank is nil.
func observedBy(bank *JetStreamAPIBank, opts []nats.JSOpt) []nats.JSOpt {
	if bank == nil {
		return opts
	}
	var own nats.ClientTrace
	for _, opt := range opts {
		switch trace := opt.(type) {
		case nats.ClientTrace:
			own = trace
		case *nats.ClientTrace:
			if trace != nil {
				own = *trace
			}
		}
	}
	return append(slices.Clip(opts), nats.ClientTrace{
		RequestSent: func(subject string, payload []byte) {
			if own.RequestSent != nil {
				own.RequestSent(subject, payload)
			}
			token := observeSDKRequestBeforeAccounting(bank, subject, payload)
			bank.SDKAttempt(subject)
			observeSDKRequestHookReturned(bank, subject, payload, token)
		},
		ResponseReceived: func(subject string, payload []byte, header nats.Header) {
			if own.ResponseReceived != nil {
				own.ResponseReceived(subject, payload, header)
			}
			bank.SDKAnswer(subject, payload, header)
		},
	})
}

// tracedJetStream is conn's legacy JetStream context, built with opts and bank's trace
// (observedBy), with nothing else around it: what jetStreamObservedBy names, and what a handle's
// stream message reads name with no bank to count operations in (newStreamMessageReads).
func tracedJetStream(bank *JetStreamAPIBank, conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return conn.JetStream(observedBy(bank, opts)...)
}

// JetStreamCountedIn is conn's legacy JetStream context, built with opts and bank's trace, with
// nothing else around it (tracedJetStream): each SDK attempt and answer by its code counts in
// bank, and no operation does. A program that dials with Dial calls it, since no Client owns its
// connection for WithJetStreamAPIBank or JetStreamOn to find: the webhook intake receiver
// (cmd/intake-receiver), whose every API request is an SDK request of this context. It keeps the
// SDK's own errors, which the receiver's store classifies itself, where the client contexts'
// wrapper (namedRequests) names a reconnect's.
func JetStreamCountedIn(bank *JetStreamAPIBank, conn *nats.Conn, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	return tracedJetStream(bank, conn, opts...)
}

// jetStreamObservedBy is JetStreamOn with the bank named: the client's own contexts, which a
// constructor builds before the client is registered (install, clientOwning), and a handle's,
// whose client it found once (KeyValue.owner), name their client's bank. A bucketCreateWait that
// is not zero is the context's MaxWait and the wait of its copied buckets' raw creates
// (namedRequests.bucketCreateWait), which send to the default API prefix: only a client's own
// context (Client.jetStreamOn), built with no prefix option, sets it.
func jetStreamObservedBy(bank *JetStreamAPIBank, conn *nats.Conn, bucketCreateWait time.Duration, opts ...nats.JSOpt) (nats.JetStreamContext, error) {
	if bucketCreateWait != 0 {
		opts = append(opts, nats.MaxWait(bucketCreateWait))
	}
	js, err := tracedJetStream(bank, conn, opts...)
	if err != nil {
		return nil, err
	}
	return namedRequests{JetStreamContext: js, conn: conn, bank: bank, operations: bank, bucketCreateWait: bucketCreateWait}, nil
}

// NewJetStreamOn is conn's typed JetStream context, built with opts, with the trace of the bank of
// the client that owns conn (JetStreamAPIBankOn): each RequestSent an SDK attempt and each
// ResponseReceived an SDK answer by its code. Every typed context this package builds is built
// here: a bucket handle's (wrapKeyValue, with the owning client's jetStreamOptions), whose KV
// handle and the legacy push context nats.go derives from it for each watch copy the trace, and
// the census's (OpenCensus, StoredSubjects). On a connection whose client counts nothing it is
// jetstream.New(conn, opts...). The trace is put after opts, so it is the context's one trace.
func NewJetStreamOn(conn *nats.Conn, opts ...jetstream.JetStreamOpt) (jetstream.JetStream, error) {
	bank := JetStreamAPIBankOn(conn)
	if bank == nil {
		return jetstream.New(conn, opts...)
	}
	return jetstream.New(conn, append(slices.Clip(opts), jetstream.WithClientTrace(&jetstream.ClientTrace{
		RequestSent:      func(subject string, _ []byte) { bank.SDKAttempt(subject) },
		ResponseReceived: bank.SDKAnswer,
	}))...)
}

// rawSend is the send of one raw request a request of the client's own makes on conn
// (requestConfirmedOn), counted in bank under caller: publishMsg is the publish it hands
// publishConfirmed, which calls it only once its own checks have passed, so a request they end is
// no attempt. It is made only for a client that counts (newRawSend), so a client that counts
// nothing publishes with conn.PublishMsg as before and allocates nothing more.
type rawSend struct {
	bank    *JetStreamAPIBank
	caller  JetStreamCaller
	conn    *nats.Conn
	attempt RawAPIAttempt
}

// newRawSend is the send of a raw request of caller on conn, counted in bank, and nil when bank is.
func newRawSend(bank *JetStreamAPIBank, caller JetStreamCaller, conn *nats.Conn) *rawSend {
	if bank == nil {
		return nil
	}
	return &rawSend{bank: bank, caller: caller, conn: conn}
}

// publishMsg publishes msg on the send's connection, its attempt counted as it is made, and its
// proved refusal from nats.go's own result, before any wrapping of it (refusalCause).
func (s *rawSend) publishMsg(msg *nats.Msg) error {
	s.attempt = s.bank.RawAttempt(s.caller, msg.Subject)
	err := s.conn.PublishMsg(msg)
	s.attempt.Refused(err)
	return err
}

// answered counts reply, the answer the request's boundary took, against the send's attempt; a nil
// send counts nothing.
func (s *rawSend) answered(reply *nats.Msg) {
	if s != nil {
		s.attempt.Answered(reply.Data, reply.Header)
	}
}

// operationReturned counts the outcome of an operation of caller and kind that returned err: a
// success for no error, a coded error for one that carries a JetStream API error's code
// (returnedCode), and a returned error for any other. A nil bank reads nothing of err.
func (b *JetStreamAPIBank) operationReturned(caller JetStreamCaller, kind JetStreamOperationKind, err error) {
	if b == nil {
		return
	}
	if err == nil {
		b.OperationSucceeded(caller, kind)
		return
	}
	if code, coded := returnedCode(err); coded {
		b.OperationCodedError(caller, kind, code)
		return
	}
	b.OperationReturnedError(caller, kind)
}

// operationAnswered counts the outcome of an operation of caller and kind that is one request,
// which returned reply and err: operationReturned's of err, and where the request returned no error,
// of the error its answer's JSON error object carries (a coded error), a body that holds that key
// and does not decode (a returned error), or none (a success).
func (b *JetStreamAPIBank) operationAnswered(caller JetStreamCaller, kind JetStreamOperationKind, reply *nats.Msg, err error) {
	if b == nil {
		return
	}
	if err == nil && reply != nil && bytes.Contains(reply.Data, errorKey) {
		var answer struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err = json.Unmarshal(reply.Data, &answer); err == nil && answer.Error != nil {
			err = answer.Error
		}
	}
	b.operationReturned(caller, kind, err)
}

// apiRequest reports whether a request on subject is a JetStream API request
// (docs/architecture.md, "JetStream API requests"): one on jetStreamAPIPrefix. A publish to a
// stream that answers with its acknowledgement, such as a selection record's write to its key, is
// none.
func apiRequest(subject string) bool {
	return strings.HasPrefix(subject, jetStreamAPIPrefix)
}

// countedOperation is value and err, the answer of an operation of caller, kind api, with its
// outcome counted in bank (operationReturned).
func countedOperation[T any](bank *JetStreamAPIBank, caller JetStreamCaller, value T, err error) (T, error) {
	bank.operationReturned(caller, OperationAPI, err)
	return value, err
}

// returnedCode is the code of the JetStream API error err carries, of either of nats.go's packages,
// however wrapped: its err_code, or its status where it has none, as a header-only answer has. It
// describes the returned value: nats.go names some answers with an error of its own that carries
// the code (nats.ErrConsumerNotFound), and a local error of its own carries none.
func returnedCode(err error) (int, bool) {
	var legacy nats.JetStreamError
	if errors.As(err, &legacy) {
		if api := legacy.APIError(); api != nil {
			return apiCode(int(api.ErrorCode), api.Code)
		}
	}
	var typed jetstream.JetStreamError
	if errors.As(err, &typed) {
		if api := typed.APIError(); api != nil {
			return apiCode(int(api.ErrorCode), api.Code)
		}
	}
	return 0, false
}

// apiCode is an API error's code: its err_code, or its status where it has no err_code, and no code
// where it has neither.
func apiCode(errCode, status int) (int, bool) {
	switch {
	case errCode != 0:
		return errCode, true
	case status != 0:
		return status, true
	}
	return 0, false
}
