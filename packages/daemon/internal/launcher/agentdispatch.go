package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	dispatchLoginFile = "dispatch-login.json"
	reportSendBound   = 15 * time.Second
	reportLateAfter   = 30 * time.Minute
	// startWaitsForReports bounds the wait of a start in the launcher, and leaves time for one whole try. The
	// daemon then gives the order again.
	startWaitsForReports = 20 * time.Second
)

// dispatchLogin is what the launcher needs beside the key of a run to send what that run saved. It lies beside
// the key, in memory, so a launcher that started again needs no order of the daemon. Made is from before the key
// was made: what was saved before belongs to an earlier run.
type dispatchLogin struct {
	Dispatch     string    `json:"dispatch_url"`
	AgentSecrets string    `json:"agent_secrets_url"`
	Made         time.Time `json:"made"`
}

func (m *manager) inPane() bool { return m.cfg.PaneDispatch != nil }

// dispatchLogin gives the login of the role's last run. In a pod that has had no run each saved request is of an
// earlier one, so the login is one that is made now. The login of a tmux pane is older than each request.
func (m *manager) dispatchLogin() (login dispatchLogin, err error) {
	if m.cfg.PaneDispatch != nil {
		return login, nil
	}
	data, err := readBesideKey(roleKeyDirHere(m.cfg, m.role), dispatchLoginFile)
	if agentrun.OutOfReach(err) {
		return login, fmt.Errorf("read the login of the last run: %w", err)
	}
	if err != nil || json.Unmarshal(data, &login) != nil {
		return dispatchLogin{Made: time.Now()}, nil
	}
	return login, nil
}

type agentDispatch struct{ m *manager }

func (d agentDispatch) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (status int, body string, err error) {
	ctx, done := context.WithTimeout(ctx, reportSendBound)
	defer done()
	var session string
	var send func(to *dispatch.HTTPClient) (dispatch.ReportAnswer, error)
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		session, send = saved.Session, func(to *dispatch.HTTPClient) (dispatch.ReportAnswer, error) {
			return to.SubmitRunReportBody(ctx, saved.Issue, saved.Attempt, key, []byte(saved.Body))
		}
	case launcherwire.SavedWait:
		session, send = saved.Session, func(to *dispatch.HTTPClient) (dispatch.ReportAnswer, error) {
			return to.DeclareTaskWaitBody(ctx, saved.Issue, key, []byte(saved.Body))
		}
	}
	answer, err := d.m.sendAs(ctx, session, send)
	d.m.mu.Lock()
	defer d.m.mu.Unlock()
	if d.m.reportTries == nil {
		d.m.reportTries = map[string]error{}
	}
	d.m.reportTries[key] = err
	if d.m.reportTried != nil {
		close(d.m.reportTried)
		d.m.reportTried = nil
	}
	return answer.Status, string(answer.Body), err
}

func (m *manager) sendAs(ctx context.Context, session string, send func(to *dispatch.HTTPClient) (dispatch.ReportAnswer, error)) (dispatch.ReportAnswer, error) {
	if m.cfg.PaneDispatch != nil {
		to, err := m.cfg.PaneDispatch()
		if err != nil {
			return dispatch.ReportAnswer{}, fmt.Errorf("log in to Dispatch: %w", err)
		}
		return decided(send(to))
	}
	login, err := m.dispatchLogin()
	if err != nil {
		return dispatch.ReportAnswer{}, err
	}
	if login.Dispatch == "" || login.AgentSecrets == "" {
		return dispatch.ReportAnswer{}, fmt.Errorf("%w: this pod has none", agentrun.ErrNoLogin)
	}
	settings := map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.KeyDirVar: roleKeyDirHere(m.cfg, m.role),
	}
	key256, err := cipherclient.MachineKey(func(name string) string { return settings[name] })
	if err != nil {
		return dispatch.ReportAnswer{}, unreadKey(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(login.AgentSecrets), Key: key256, Subject: cipherclient.NewProjectedToken(exchangeTokenFileOf(m.cfg)),
		Session: session, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: m.agentLog(),
	})
	if err != nil {
		return dispatch.ReportAnswer{}, err
	}
	if _, err := client.Token(ctx); err != nil {
		return dispatch.ReportAnswer{}, refusedLogin(err)
	}
	return decided(send(dispatch.New(login.Dispatch, m.cfg.DispatchContract, cipherclient.NewTokenTransport(client, nil))))
}

// unreadKey says that a run without a key has no login. A key that cannot be read only now is still there.
func unreadKey(err error) error {
	if agentrun.OutOfReach(err) {
		return err
	}
	return fmt.Errorf("%w: %w", agentrun.ErrNoLogin, err)
}

func decided(answer dispatch.ReportAnswer, err error) (dispatch.ReportAnswer, error) {
	if err != nil {
		return dispatch.ReportAnswer{}, err
	}
	return answer, undecidedAnswer(answer)
}

func refusedLogin(err error) error {
	var refused *cipherclient.RefusedError
	switch {
	case !errors.As(err, &refused):
		return fmt.Errorf("log in to Dispatch: %w", err)
	case refused.PodSessionUnregistered():
		return fmt.Errorf("%w: %w", agentrun.ErrNoLogin, err)
	case refused.Status == http.StatusBadRequest && refused.Code == "invalid_grant":
		return fmt.Errorf("%w: %w", agentrun.ErrNotYet, err)
	}
	return fmt.Errorf("log in to Dispatch: %w", err)
}

type reportAuthorityRefused struct{ error }

func (e reportAuthorityRefused) Unwrap() error { return e.error }

// undecidedAnswer says why an answer of Dispatch is not final, or gives nil. An answer with a code of Dispatch
// comes from Dispatch itself, and not from a proxy before it.
func undecidedAnswer(answer dispatch.ReportAnswer) error {
	var said struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(answer.Body, &said)
	verdict := dispatch.KeyedVerdict(answer.Status, said.Code, answer.Echoed, answer.Replayed)
	why := fmt.Errorf("Dispatch answered %d", answer.Status)
	if said.Code != "" {
		why = fmt.Errorf("%w %s", why, said.Code)
	}
	if said.Error != "" {
		why = fmt.Errorf("%w: %s", why, said.Error)
	}
	switch {
	case said.Code == dispatch.IdempotencyKeyInFlight, answer.Status == http.StatusUnauthorized,
		answer.Status == http.StatusRequestTimeout, answer.Status == http.StatusTooManyRequests:
		return why
	case answer.Status == http.StatusForbidden && said.Code == "RUN_REPORT_FORBIDDEN":
		return reportAuthorityRefused{fmt.Errorf("%w: %w", agentrun.ErrNotYet, why)}
	case answer.Status == http.StatusForbidden && said.Code == "":
		return why
	case answer.Status == http.StatusForbidden, said.Code == dispatch.IdempotencyAnswerNotKept:
		return fmt.Errorf("%w: %w", agentrun.ErrNotYet, why)
	case verdict == dispatch.Landed, verdict == dispatch.Refused:
		return nil
	case said.Code != "":
		return fmt.Errorf("%w: %w", agentrun.ErrNotYet, why)
	}
	return why
}

// unsentReports gives the reports of the last run that can still be sent. A report whose login is gone is none,
// once no agent runs: only the daemon's orders for a run can bring a login back.
func (m *manager) unsentReports() (reports []launcherwire.SavedReport, err error) {
	login, err := m.dispatchLogin()
	if err != nil {
		return nil, err
	}
	saved, err := agentrun.UnsentReports(filepath.Join(m.stateHome(), agentSavedDir), login.Made)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, report := range saved {
		failure, tried := m.reportTries[report.Key]
		if !tried || failure != nil && (m.reporting != nil || !errors.Is(failure, agentrun.ErrNoLogin)) {
			reports = append(reports, report)
		}
	}
	return reports, err
}

// unsentWaits names the waits of an agent that is gone. While an agent runs, its launch is open anyway.
func (m *manager) unsentWaits() ([]string, error) {
	m.mu.Lock()
	runs := m.reporting != nil
	m.mu.Unlock()
	if runs {
		return nil, nil
	}
	return agentrun.UnsentWaits(m.savedSettings())
}

// nextTry ends when the next send of a report has its result.
func (m *manager) nextTry() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reportTried == nil {
		m.reportTried = make(chan struct{})
	}
	return m.reportTried
}

func (m *manager) undecidedReport() (why string) {
	reports, err := m.unsentReports()
	if err != nil {
		return "nobody knows whether the run before left a report that Dispatch does not have: " + err.Error()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, report := range reports {
		switch failure := m.reportTries[report.Key]; {
		case !m.unanswered(report.Key):
		case failure == nil:
			return fmt.Sprintf("the report %s of the run before has not been sent yet", report.Key)
		default:
			return fmt.Sprintf("the report %s of the run before has no answer of Dispatch yet: %v", report.Key, failure)
		}
	}
	return ""
}

// unanswered is called with mu held. An answer that can still change is an answer.
func (m *manager) unanswered(key string) bool {
	return !errors.Is(m.reportTries[key], agentrun.ErrNotYet)
}

// waitForReports waits until Dispatch has answered each report of the run before, because the next run gets a key
// of its own, and then nobody can send them any more. It says why the run cannot start yet, or gives "".
func (m *manager) waitForReports(ctx context.Context, mark startMark) (why string) {
	if m.undecidedReport() == "" {
		return ""
	}
	m.takeReports(nil)
	m.sendReports(ctx)
	bound := time.After(startWaitsForReports)
	for {
		tried := m.nextTry()
		if why = m.undecidedReport(); why == "" {
			return ""
		}
		select {
		case <-tried:
			continue
		case <-bound:
		case <-ctx.Done():
		case <-mark.stopped:
		case <-mark.connectionEnded:
		}
		return why
	}
}
