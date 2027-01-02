package ciphertoken

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// LoginIntrospectPath is the broker's route for the login of the hub.
const LoginIntrospectPath = "/v1/nats/login/introspect"

// loginTravel is what LoginReader keeps of its time for the way to the broker and back: the broker's clock for
// a question starts later than the login's.
const loginTravel = 100 * time.Millisecond

var (
	// ErrNoLoginRoute is a broker that does not have the route of the login of the hub.
	ErrNoLoginRoute error = &narrowerError{"brokertoken: the broker does not answer the login of the hub: it is older than this program", ErrBrokerUnreachable}
	// ErrNoAnswer is a question that the broker did not answer in time, or that no time was left to ask.
	ErrNoAnswer error = &narrowerError{"brokertoken: the broker gave no answer in time", ErrBrokerUnreachable}
	// ErrNotTheLoginsAccount is a broker that takes this account for another than the login's.
	ErrNotTheLoginsAccount error = &narrowerError{"brokertoken: the broker does not take this account for the login's: check its setting BROKER_NATS_LOGIN_ACCOUNT", ErrBrokerUnreachable}
)

// BrokerRefusal is an answer of the broker that is no introspection, with the code and the message of its body.
// It is ErrBrokerUnreachable, and also oauthwire.ErrHoldUncheckable, ErrNoLoginRoute or ErrNotTheLoginsAccount
// where that is the cause. Its text leaves out the message of an ErrNotTheLoginsAccount: that one names
// BROKER_API_ACCOUNTS, which must not name the login's account.
type BrokerRefusal struct {
	Status        int
	Code, Message string
}

func (r *BrokerRefusal) Error() string {
	text := fmt.Sprintf("%v: the broker answered %d", r.cause(), r.Status)
	switch {
	case r.Code == "":
		return text
	case errors.Is(r, ErrNotTheLoginsAccount):
		return text + " " + r.Code
	}
	return text + " " + r.Code + ": " + r.Message
}

func (r *BrokerRefusal) Unwrap() []error { return []error{ErrBrokerUnreachable, r.cause()} }

func (r *BrokerRefusal) cause() error {
	switch {
	case r.Status == http.StatusNotFound:
		return ErrNoLoginRoute
	case r.Code == "ACCOUNT_NOT_LISTED", r.Code == oauthwire.AccountLacksPower:
		return ErrNotTheLoginsAccount
	case r.Code == "HOLD_UNCHECKABLE":
		return oauthwire.ErrHoldUncheckable
	}
	return ErrBrokerUnreachable
}

// LoginReader asks the broker about a token as the login of the hub does.
type LoginReader struct {
	asker
	clock clock.Clock
}

// NewLoginReader makes a LoginReader that asks the broker at brokerURL with the token of account. A nil client is
// one with NewTransport.
func NewLoginReader(brokerURL string, account Account, client *http.Client, clock clock.Clock) (*LoginReader, error) {
	broker, err := newAsker(brokerURL, account, client)
	if err != nil {
		return nil, err
	}
	return &LoginReader{asker: broker, clock: clock}, nil
}

func (r *LoginReader) accountWithin(ctx context.Context) (string, error) {
	if account, bounded := r.account.(interface {
		ReadContext(ctx context.Context) (string, error)
	}); bounded {
		return account.ReadContext(ctx)
	}
	return r.account.Read()
}

// Read asks the broker about token within ctx, and answers the introspection and the id of the login's database,
// "" from a broker that does not name one. It tells the broker what is left until the deadline of ctx once it has
// the token of its account, and asks nothing where nothing is left.
func (r *LoginReader) Read(ctx context.Context, token string) (answer Introspection, database string, err error) {
	account, err := r.accountWithin(ctx)
	if err != nil {
		return Introspection{}, "", fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
	}
	left := introspectTimeout
	if deadline, bounded := ctx.Deadline(); bounded {
		left = deadline.Sub(r.clock.Now())
	}
	left = min(left-loginTravel, oauthwire.MaxLoginLeft)
	if left < time.Millisecond {
		return Introspection{}, "", fmt.Errorf("%w: no time is left to ask it", ErrNoAnswer)
	}
	question, err := r.question(ctx, account, LoginIntrospectPath, url.Values{
		"token": {token}, oauthwire.FormLeft: {strconv.FormatInt(left.Milliseconds(), 10)},
	})
	if err != nil {
		return Introspection{}, "", err
	}
	asking, cancel := r.clock.WithTimeout(ctx, left+loginTravel)
	defer cancel()
	status, _, body, err := r.ask(question.WithContext(asking))
	if err != nil {
		return Introspection{}, "", fmt.Errorf("%w: %w", ErrNoAnswer, err)
	}
	if status != http.StatusOK {
		var refusal struct{ Code, Error string }
		_ = json.Unmarshal(body, &refusal)
		return Introspection{}, "", &BrokerRefusal{Status: status, Code: refusal.Code, Message: refusal.Error}
	}
	var read struct {
		Introspection
		Login *oauthwire.LoginFacts `json:"login"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		return Introspection{}, "", fmt.Errorf("%w: decode the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if read.Login == nil {
		return Introspection{}, "", fmt.Errorf("%w: its answer has no member login, so it is not the answer to the login of the hub", ErrBrokerUnreachable)
	}
	facts := oauthwire.LoginIntrospection{Introspection: read.Introspection, Login: *read.Login}
	return facts.Answer(), facts.Login.Database, nil
}
