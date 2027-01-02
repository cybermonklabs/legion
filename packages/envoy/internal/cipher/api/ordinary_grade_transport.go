package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/roundtrip"
)

const ordinaryGradeGitHubOrigin = "https://api.github.com"

var errOrdinaryGradeBudgetUnsettled = errors.New("ordinary grade forward budget settlement unconfirmed")

var errOrdinaryGradeNotSent = errors.Join(ordinarygrade.ErrForwardUnknown, errors.New("ordinary grade request did not reach the transport"))

var ordinaryGradeHTTPS = func() *http.Transport {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		Protocols:          protocols,
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
}()

// OrdinaryGradeTransport is the transport of the forwards and the roster's reads, which the
// broker's other GitHub reads for ordinary grades take too: HTTP/1.1 alone, no proxy, a new
// connection for each request and no compression.
func OrdinaryGradeTransport() http.RoundTripper { return ordinaryGradeHTTPS }

type ordinaryGradeBudgetStore interface {
	ReserveOrdinaryGradeBudget(context.Context, int64) (store.OrdinaryGradeBudgetLease, error)
	FinishOrdinaryGradeBudget(context.Context, store.OrdinaryGradeBudgetLease, *store.OrdinaryGradeRateReading) error
}

// ordinaryGradeLeasedBudget picks the lease kind of an outbound GitHub read: a forward of one
// observation leg, or, with no observation, one of the roster's own reads, which spends the
// installation allowance and not the writer's forward ceiling.
type ordinaryGradeLeasedBudget struct {
	*store.Store
	observation *store.OrdinaryGradeObservationReservation
}

func (b ordinaryGradeLeasedBudget) ReserveOrdinaryGradeBudget(ctx context.Context, installationID int64) (store.OrdinaryGradeBudgetLease, error) {
	if b.observation == nil {
		return b.Store.ReserveOrdinaryGradeRosterBudget(ctx, installationID)
	}
	return b.Store.ReserveOrdinaryGradeObservationBudget(ctx, installationID, *b.observation)
}

func forwardOrdinaryGradeWithTransport(ctx context.Context, budget ordinaryGradeBudgetStore, installationID int64, token string, forward *ordinarygrade.Forward, permit ordinarygrade.ForwardPermit, transport http.RoundTripper) (ordinarygrade.ForwardResponse, int, error) {
	target := permit.Target()
	if installationID <= 0 || forward == nil || !strings.HasPrefix(target, "/repos/") ||
		token == "" || strings.IndexFunc(token, func(r rune) bool { return r <= ' ' || r >= 0x7f }) >= 0 {
		return ordinarygrade.ForwardResponse{}, 0, ordinarygrade.ErrForwardDenied
	}
	if budget == nil || transport == nil {
		return ordinarygrade.ForwardResponse{}, 0, ordinarygrade.UnknownEvidence("the forward has no GitHub budget or transport", nil)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ordinaryGradeGitHubOrigin+target, nil)
	if err != nil || req.URL.RequestURI() != target {
		return ordinarygrade.ForwardResponse{}, 0, ordinarygrade.ErrForwardDenied
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")

	attempt, err := startOrdinaryGradeHTTPAttempt(ctx, budget, installationID)
	if err != nil {
		return ordinarygrade.ForwardResponse{}, 0, err
	}
	defer attempt.cancel()
	answer, redirect, reading, err := attempt.githubResponse(req.WithContext(attempt.ctx), transport, permit.ResponseLimit(), installationID)
	if err != nil {
		return ordinarygrade.ForwardResponse{}, 0, err
	}
	if redirect != nil {
		answer, err = followOrdinaryGradeDownload(attempt.ctx, budget, installationID, forward, permit, redirect, transport)
		if err != nil {
			return ordinarygrade.ForwardResponse{}, 0, err
		}
	}
	if reading == nil || !time.Now().Before(reading.ResetAt) {
		return answer, 0, nil
	}
	return answer, reading.Remaining, nil
}

type ordinaryGradeHTTPAttempt struct {
	ctx    context.Context
	cancel context.CancelFunc
	budget ordinaryGradeBudgetStore
	lease  store.OrdinaryGradeBudgetLease
}

func startOrdinaryGradeHTTPAttempt(ctx context.Context, budget ordinaryGradeBudgetStore, installationID int64) (*ordinaryGradeHTTPAttempt, error) {
	if ctx.Err() != nil {
		return nil, errOrdinaryGradeNotSent
	}
	lease, err := budget.ReserveOrdinaryGradeBudget(ctx, installationID)
	if err != nil {
		if errors.Is(err, ordinarygrade.ErrForwardDenied) {
			return nil, ordinarygrade.ErrForwardDenied
		}
		var refusal *store.OrdinaryGradeBudgetError
		if errors.As(err, &refusal) && refusal != nil {
			switch refusal.Reason {
			case "unverified_rate", "reserve_floor", "writer_ceiling", "in_flight":
				return nil, &store.OrdinaryGradeBudgetError{Reason: refusal.Reason}
			}
		}
		return nil, errOrdinaryGradeNotSent
	}
	ctx, cancel := context.WithDeadline(ctx, lease.Deadline)
	return &ordinaryGradeHTTPAttempt{ctx: ctx, cancel: cancel, budget: budget, lease: lease}, nil
}

func (a *ordinaryGradeHTTPAttempt) finish(reading *store.OrdinaryGradeRateReading) error {
	cleanup := context.WithoutCancel(a.ctx)
	for range 2 {
		attempt, cancel := context.WithTimeout(cleanup, time.Second)
		err := a.budget.FinishOrdinaryGradeBudget(attempt, a.lease, reading)
		cancel()
		if err == nil {
			return nil
		}
	}
	return errOrdinaryGradeBudgetUnsettled
}

func (a *ordinaryGradeHTTPAttempt) githubResponse(req *http.Request, transport http.RoundTripper, limit int64, installationID int64) (answer ordinarygrade.ForwardResponse, redirect *http.Response, reading *store.OrdinaryGradeRateReading, err error) {
	defer func() {
		if finishErr := a.finish(reading); finishErr != nil {
			err = finishErr
		}
	}()
	if req.Context().Err() != nil {
		return ordinarygrade.ForwardResponse{}, nil, nil, errOrdinaryGradeNotSent
	}
	// step names the read by its path alone: a query of the API can carry a cursor, never a
	// secret, but the path is all an operator needs.
	step := "read GitHub's " + req.URL.Path
	// arch: sends id=broker-github-artifacts in="Secrets broker" to="GitHub" via="HTTPS GitHub REST, and signed HTTPS downloads from Actions storage" crosses="Repository activity, workflow runs, job logs and artifact archives for ordinary grades" direction="two-way" when="BROKER_ORDINARY_GRADE_CONFIG_FILE"
	resp, transportErr := transport.RoundTrip(req)
	if resp != nil && resp.Body != nil {
		defer func() {
			if closeErr := resp.Body.Close(); closeErr != nil {
				// The class comes first: once a.cancel ends the context, the class would be its.
				cause := ordinaryGradeTransportFailure(req.Context(), closeErr)
				a.cancel()
				// An earlier failure of the read stays its cause.
				if err == nil {
					err = ordinarygrade.UnknownEvidence(step+": close the answer", cause)
				}
			}
		}()
	}
	if transportErr != nil {
		return ordinarygrade.ForwardResponse{}, nil, nil, ordinarygrade.UnknownEvidence(step, ordinaryGradeTransportFailure(req.Context(), transportErr))
	}
	if resp == nil {
		return ordinarygrade.ForwardResponse{}, nil, nil, ordinarygrade.UnknownEvidence(step+": the transport gave no answer", nil)
	}
	reading = ordinaryGradeRateReading(resp.Header, installationID, time.Now())
	if resp.Body == nil {
		return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(step+": the answer has no body", nil)
	}

	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusFound, http.StatusTemporaryRedirect:
			resp.Request = req
			return ordinarygrade.ForwardResponse{}, resp, reading, nil
		case http.StatusNotFound, http.StatusGone:
			return ordinarygrade.ForwardResponse{Status: resp.StatusCode}, nil, reading, nil
		default:
			return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: GitHub answered %d", step, resp.StatusCode), nil)
		}
	}
	if resp.ContentLength > limit {
		return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: the answer is over %d bytes", step, limit), nil)
	}
	header := make(http.Header)
	for name, values := range resp.Header {
		switch {
		case strings.EqualFold(name, "Location") && len(values) > 0:
			return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(step+": GitHub's 200 carries a Location", nil)
		case strings.EqualFold(name, "Link"):
			header["Link"] = append(header["Link"], values...)
		}
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	switch {
	case readErr != nil:
		return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(step+": read the answer", ordinaryGradeTransportFailure(req.Context(), readErr))
	case len(body) == 0:
		return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(step+": the answer is empty", nil)
	case int64(len(body)) > limit:
		return ordinarygrade.ForwardResponse{}, nil, reading, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: the answer is over %d bytes", step, limit), nil)
	}
	return ordinarygrade.ForwardResponse{Status: resp.StatusCode, Header: header, Body: body}, nil, reading, nil
}

// ordinaryGradeTransportFailure is err, of a transport, a body read or a close, as its class alone
// (secrets.TransportFailure), such as "could not be reached" or "did not answer in time": the
// error itself can carry a host, a signed query or a token, and the line that a 503 or a roster
// logs must carry none of them.
func ordinaryGradeTransportFailure(ctx context.Context, err error) error {
	return errors.New(secrets.TransportFailure(ctx, err))
}

func followOrdinaryGradeDownload(ctx context.Context, budget ordinaryGradeBudgetStore, installationID int64, forward *ordinarygrade.Forward, permit ordinarygrade.ForwardPermit, redirect *http.Response, transport http.RoundTripper) (answer ordinarygrade.ForwardResponse, err error) {
	var attempt *ordinaryGradeHTTPAttempt
	var refusal error
	defer func() {
		if attempt == nil {
			return
		}
		attempt.cancel()
		if finishErr := attempt.finish(nil); finishErr != nil {
			err = finishErr
		}
	}()
	storageTransport := roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if attempt != nil || refusal != nil {
			return nil, ordinarygrade.ErrForwardUnknown
		}
		attempt, refusal = startOrdinaryGradeHTTPAttempt(req.Context(), budget, installationID)
		if refusal != nil {
			return nil, refusal
		}
		if attempt.ctx.Err() != nil {
			refusal = errOrdinaryGradeNotSent
			return nil, refusal
		}
		return transport.RoundTrip(req.WithContext(attempt.ctx))
	})
	answer, err = forward.FollowDownload(ctx, permit, redirect, storageTransport)
	if refusal != nil {
		return ordinarygrade.ForwardResponse{}, refusal
	}
	return answer, err
}

func ordinaryGradeRateReading(header http.Header, installationID int64, now time.Time) *store.OrdinaryGradeRateReading {
	if singleOrdinaryGradeHeader(header, "X-RateLimit-Resource") != "core" {
		return nil
	}
	limit, limitOK := ordinaryGradeRateNumber(singleOrdinaryGradeHeader(header, "X-RateLimit-Limit"))
	remaining, remainingOK := ordinaryGradeRateNumber(singleOrdinaryGradeHeader(header, "X-RateLimit-Remaining"))
	if !limitOK || limit <= 0 || limit > 15000 || !remainingOK || remaining > limit {
		return nil
	}
	date := singleOrdinaryGradeHeader(header, "Date")
	observed, err := time.Parse(http.TimeFormat, date)
	if err != nil || observed.IsZero() || observed.After(now) || observed.Format(http.TimeFormat) != date {
		return nil
	}
	reset, resetOK := ordinaryGradeRateNumber(singleOrdinaryGradeHeader(header, "X-RateLimit-Reset"))
	if !resetOK || reset <= now.Unix() || reset > observed.Add(time.Hour).Unix() {
		return nil
	}
	return &store.OrdinaryGradeRateReading{
		InstallationID: installationID, Remaining: int(remaining), ObservedAt: observed, ResetAt: time.Unix(reset, 0).UTC(),
	}
}

func ordinaryGradeRateNumber(value string) (int64, bool) {
	n, err := strconv.ParseInt(value, 10, 64)
	return n, err == nil && n >= 0 && strconv.FormatInt(n, 10) == value
}

func singleOrdinaryGradeHeader(header http.Header, name string) string {
	var value string
	found := false
	for key, values := range header {
		if strings.EqualFold(key, name) {
			if found || len(values) != 1 {
				return ""
			}
			value, found = values[0], true
		}
	}
	return value
}
