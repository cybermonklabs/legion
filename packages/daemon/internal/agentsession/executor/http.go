package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Commander is the executor protocol the driver calls: an *Executor in one process, a *Client
// when the executor runs in another.
type Commander interface {
	Run(ctx context.Context, r Run) error
	Kill(ctx context.Context, k Kill) error
	Reconcile(ctx context.Context, r Reconcile) (Reconciliation, error)
	ListTools(context.Context, ListTools) ([]mcpclient.ServerTools, error)
	Worktree(ctx context.Context, w Worktree) (string, error)
}

var (
	_ Commander = (*Executor)(nil)
	_ Commander = (*Client)(nil)
)

// ErrUnauthorized is a request to an executor's Handler without its bearer token.
var ErrUnauthorized = errors.New("executor: the request carries no valid bearer token")

// ErrUnreachable marks a transport failure; the command may already have run.
var ErrUnreachable = errors.New("executor: no answer from the executor")

const maxCommand = 64 << 20

const (
	codeFenced        = "fenced"
	codeStale         = "stale"
	codeHasRecord     = "has_record"
	codeStarted       = "started"
	codeResultExists  = "result_exists"
	codeCancelled     = "cancelled"
	codeUnauthorized  = "unauthorized"
	codeRecordDirLost = "record_dir_lost"
	codeWorkspace     = "workspace"
	codeNotStarted    = "not_started"
)

type failure struct {
	Code  string `json:"code,omitempty"`
	Error string `json:"error"`
}

// Handler serves executor commands over HTTP, each taking its command as JSON and
// each refused with 401 unless it carries `Authorization: Bearer <token>`. A Run whose call's turn
// was cancelled answers 410; any other refusal answers 409; each carries the code a Client reads.
// If a call's record is gone but its start or result is in the log, the refusal carries the log's
// error. Any other failure answers 500. An empty token is refused: it would let every caller in.
func Handler(c Commander, token string) (http.Handler, error) {
	if token == "" {
		return nil, errors.New("executor: the HTTP handler needs a bearer token")
	}
	want := sha256.Sum256([]byte(token))
	mux := http.NewServeMux()
	mux.HandleFunc("POST /run", serve(func(ctx context.Context, r Run) (any, error) { return nil, c.Run(ctx, r) }))
	mux.HandleFunc("POST /kill", serve(func(ctx context.Context, k Kill) (any, error) { return nil, c.Kill(ctx, k) }))
	mux.HandleFunc("POST /list-tools", serve(func(ctx context.Context, l ListTools) (any, error) { return c.ListTools(ctx, l) }))
	mux.HandleFunc("POST /reconcile", serve(func(ctx context.Context, r Reconcile) (any, error) { return c.Reconcile(ctx, r) }))
	registerHookRoute(mux, c)
	mux.HandleFunc("POST /worktree", serve(func(ctx context.Context, w Worktree) (any, error) { return c.Worktree(ctx, w) }))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		bearer, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
		got := sha256.Sum256([]byte(bearer))
		if !ok || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			reply(w, http.StatusUnauthorized, failure{Code: codeUnauthorized, Error: ErrUnauthorized.Error()})
			return
		}
		mux.ServeHTTP(w, req)
	}), nil
}

func serve[T any](do func(context.Context, T) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var cmd T
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxCommand)).Decode(&cmd); err != nil {
			reply(w, http.StatusBadRequest, failure{Error: err.Error()})
			return
		}
		out, err := do(req.Context(), cmd)
		var f failure
		switch {
		case err == nil:
			if out == nil {
				out = struct{}{}
			}
			reply(w, http.StatusOK, out)
			return
		case errors.Is(err, sessionlog.ErrFenced):
			f.Code = codeFenced
		case errors.Is(err, ErrStale):
			f.Code = codeStale
		case errors.Is(err, ErrHasRecord):
			f.Code = codeHasRecord
		case errors.Is(err, sessionlog.ErrStarted):
			f.Code = codeStarted
		case errors.Is(err, sessionlog.ErrResultExists):
			f.Code = codeResultExists
		case errors.Is(err, sessionlog.ErrCancelled):
			f.Code = codeCancelled
		case errors.Is(err, ErrRecordDirLost):
			f.Code = codeRecordDirLost
		case errors.Is(err, ErrWorkspace):
			f.Code = codeWorkspace
		case errors.Is(err, ErrNotStarted):
			f.Code = codeNotStarted
		}
		f.Error = err.Error()
		status := http.StatusInternalServerError
		switch f.Code {
		case "":
		case codeCancelled:
			status = http.StatusGone
		default:
			status = http.StatusConflict
		}
		reply(w, status, f)
	}
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Client is the executor protocol over HTTP, to an executor's Handler at a base URL, with its
// bearer token.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient is a Client of the Handler at base that sends token, through hc (http.DefaultClient
// when nil).
func NewClient(base, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: hc}
}

func (c *Client) Run(ctx context.Context, r Run) error {
	return c.call(ctx, "/run", r, nil)
}

func (c *Client) Kill(ctx context.Context, k Kill) error {
	return c.call(ctx, "/kill", k, nil)
}

func (c *Client) Reconcile(ctx context.Context, r Reconcile) (Reconciliation, error) {
	var out Reconciliation
	err := c.call(ctx, "/reconcile", r, &out)
	return out, err
}

func (c *Client) Worktree(ctx context.Context, w Worktree) (string, error) {
	_, expected, err := w.destination()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeTimeout)
	defer cancel()
	// Checkout may take longer than a tool command's reply. Keep its transport and connection
	// pool, but let the operation's bounded context govern the timeout.
	hc, client := *c.http, *c
	hc.Timeout = 0
	client.http = &hc
	var dir string
	if err := client.call(ctx, "/worktree", w, &dir); err != nil {
		return "", err
	}
	if dir != expected {
		return "", fmt.Errorf("executor /worktree: unexpected directory %q, want %q", dir, expected)
	}
	return dir, nil
}

func (c *Client) call(ctx context.Context, path string, cmd, out any) error {
	body, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return commandTransportError(ctx, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCommand))
	if err != nil {
		return commandTransportError(ctx, path, err)
	}
	if resp.StatusCode == http.StatusOK {
		if out == nil {
			return nil
		}
		return json.Unmarshal(data, out)
	}
	var f failure
	if json.Unmarshal(data, &f) != nil || f.Error == "" {
		return fmt.Errorf("executor %s: %s: %s", path, resp.Status, bytes.TrimSpace(data))
	}
	switch f.Code {
	case codeFenced:
		return fmt.Errorf("%w: %s", sessionlog.ErrFenced, f.Error)
	case codeStale:
		return fmt.Errorf("%w: %s", ErrStale, f.Error)
	case codeHasRecord:
		return fmt.Errorf("%w: %s", ErrHasRecord, f.Error)
	case codeStarted:
		return fmt.Errorf("%w: %s", sessionlog.ErrStarted, f.Error)
	case codeResultExists:
		return fmt.Errorf("%w: %s", sessionlog.ErrResultExists, f.Error)
	case codeCancelled:
		return fmt.Errorf("%w: %s", sessionlog.ErrCancelled, f.Error)
	case codeRecordDirLost:
		return fmt.Errorf("%w: %s", ErrRecordDirLost, f.Error)
	case codeWorkspace:
		return fmt.Errorf("%w: %s", ErrWorkspace, f.Error)
	case codeNotStarted:
		return fmt.Errorf("%w: %s", ErrNotStarted, f.Error)
	case codeUnauthorized:
		return fmt.Errorf("%w (%s)", ErrUnauthorized, path)
	}
	return fmt.Errorf("executor %s: %s", path, f.Error)
}

func commandTransportError(ctx context.Context, path string, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return fmt.Errorf("executor %s: %w", path, err)
	}
	return fmt.Errorf("executor %s: %w: %w", path, ErrUnreachable, err)
}
