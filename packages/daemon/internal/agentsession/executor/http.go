package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// Commander is the executor protocol the driver calls: an *Executor in one process, a *Client
// when the executor runs in another.
type Commander interface {
	Run(ctx context.Context, r Run) error
	Kill(ctx context.Context, k Kill) error
	Reconcile(ctx context.Context, r Reconcile) (Reconciliation, error)
}

var (
	_ Commander = (*Executor)(nil)
	_ Commander = (*Client)(nil)
)

// maxCommand bounds a command's body: a Run carries the call's arguments, a write's whole text
// among them.
const maxCommand = 64 << 20

// The codes of a refused command, which a Client turns back into the error it stands for.
const (
	codeFenced    = "fenced"
	codeStale     = "stale"
	codeHasRecord = "has_record"
	codeCancelled = "cancelled"
)

type failure struct {
	Code  string `json:"code,omitempty"`
	Error string `json:"error"`
}

// Handler serves c over HTTP: POST /run, /kill and /reconcile, each taking its command as JSON. A
// Run whose call's turn was cancelled answers 410; any other refusal answers 409; either carries
// the code a Client reads. Any other failure answers 500.
func Handler(c Commander) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /run", serve(func(ctx context.Context, r Run) (any, error) { return nil, c.Run(ctx, r) }))
	mux.HandleFunc("POST /kill", serve(func(ctx context.Context, k Kill) (any, error) { return nil, c.Kill(ctx, k) }))
	mux.HandleFunc("POST /reconcile", serve(func(ctx context.Context, r Reconcile) (any, error) { return c.Reconcile(ctx, r) }))
	return mux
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
		case errors.Is(err, sessionlog.ErrCancelled):
			f.Code = codeCancelled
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

// Client is the executor protocol over HTTP, to an executor's Handler at a base URL.
type Client struct {
	base string
	http *http.Client
}

// NewClient is a Client of the Handler at base, through hc (http.DefaultClient when nil).
func NewClient(base string, hc *http.Client) *Client {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{base: strings.TrimRight(base, "/"), http: hc}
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
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("executor %s: %w", path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCommand))
	if err != nil {
		return fmt.Errorf("executor %s: %w", path, err)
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
	case codeCancelled:
		return fmt.Errorf("%w: %s", sessionlog.ErrCancelled, f.Error)
	}
	return fmt.Errorf("executor %s: %s", path, f.Error)
}
