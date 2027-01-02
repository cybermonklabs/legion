// Package eventstoreaccess is how a program reaches the event store, the ClickHouse that holds the
// events of every product: the client, the roles that its migrations make, what the logins of a
// deployment are granted, and the configuration of the reader that fills it.
package eventstoreaccess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const requestTimeout = 6 * time.Minute

const errorBodyLimit = 2 << 10

// PinnedAnswerLimit bounds the answer a pinned client reads for one statement. Its callers send
// fixed statements whose answers are counts and the definitions of the store's objects, well
// under a megabyte; a larger answer is an error, not a read of it.
const PinnedAnswerLimit = 16 << 20

// Login is a user of the event store.
type Login struct {
	User     string
	Password string
}

// Client sends statements to the event store as one user.
type Client struct {
	url   string
	login Login
	http  *http.Client
	// answerLimit bounds the bytes of one answer; 0 reads an answer of any size.
	answerLimit int64
}

// NewClient answers a client of the ClickHouse at base. It opens a new connection for each statement,
// because ClickHouse can stop reading a connection at rest without the client seeing it close.
func NewClient(base string, login Login) *Client {
	return newClient(base, login, newTransport())
}

// NewClientAt is NewClient, with every connection made to address instead of the host that base names.
func NewClientAt(base string, login Login, address string) *Client {
	transport := newTransport()
	transport.Proxy = nil
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, hostPort string) (net.Conn, error) {
		_, port, err := net.SplitHostPort(hostPort)
		if err != nil {
			return nil, err
		}
		return dial(ctx, network, net.JoinHostPort(address, port))
	}
	return newClient(base, login, transport)
}

// ErrRedirectRefused is what a pinned client's statement answers when the server names another
// place for it: a pinned client sends its login to the one endpoint its caller named, and to no
// other.
var ErrRedirectRefused = errors.New("the event store answered with a redirect, which a pinned client does not follow")

// NewPinnedClient is NewClient for an endpoint named in trusted deploy configuration: it takes no
// proxy from the environment, follows no redirect (a 3xx answer is ErrRedirectRefused, and the
// login goes nowhere else), and keeps the scheme base names, with Go's certificate and host-name
// checks for https. Each statement's ctx bounds it.
func NewPinnedClient(base string, login Login) *Client {
	transport := newTransport()
	transport.Proxy = nil
	client := newClient(base, login, transport)
	client.http.CheckRedirect = func(*http.Request, []*http.Request) error { return ErrRedirectRefused }
	client.answerLimit = PinnedAnswerLimit
	return client
}

func newTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives:   true,
	}
}

func newClient(base string, login Login, transport *http.Transport) *Client {
	return &Client{url: strings.TrimRight(base, "/") + "/", login: login, http: &http.Client{Timeout: requestTimeout, Transport: transport}}
}

// Error is a statement that ClickHouse refused. Code is its exception code.
type Error struct {
	Status int
	Code   int
	Detail string
}

func (e *Error) Error() string {
	return fmt.Sprintf("clickhouse answered %d (exception %d): %s", e.Status, e.Code, e.Detail)
}

func (c *Client) Exec(ctx context.Context, statement string) error {
	_, err := c.Query(ctx, statement)
	return err
}

func (c *Client) Query(ctx context.Context, statement string) (string, error) {
	params := url.Values{"wait_end_of_query": {"1"}, "output_format_json_quote_64bit_integers": {"0"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		return "", err
	}
	request.Header.Set("X-ClickHouse-User", c.login.User)
	if c.login.Password != "" {
		request.Header.Set("X-ClickHouse-Key", c.login.Password)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return "", fmt.Errorf("send a statement to clickhouse: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	var body io.Reader = response.Body
	if c.answerLimit > 0 {
		body = io.LimitReader(response.Body, c.answerLimit+1)
	}
	answer, err := io.ReadAll(body)
	if err != nil {
		return "", fmt.Errorf("read clickhouse's answer: %w", err)
	}
	if c.answerLimit > 0 && int64(len(answer)) > c.answerLimit {
		return "", &Error{Status: response.StatusCode, Detail: fmt.Sprintf("an answer of more than %d bytes, which this client does not read", c.answerLimit)}
	}
	if response.StatusCode != http.StatusOK {
		code, _ := strconv.Atoi(response.Header.Get("X-ClickHouse-Exception-Code"))
		detail := strings.TrimSpace(string(answer))
		if len(detail) > errorBodyLimit {
			detail = detail[:errorBodyLimit]
		}
		return "", &Error{Status: response.StatusCode, Code: code, Detail: detail}
	}
	return string(answer), nil
}

// IsCode says whether err is a refusal by ClickHouse with this exception code.
func IsCode(err error, code int) bool {
	var refused *Error
	return errors.As(err, &refused) && refused.Code == code
}
