package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

const (
	dispatchLoginFile = "dispatch-login.json"
	reportSendBound   = 15 * time.Second
	reportLateAfter   = 30 * time.Minute
	// startWaitsForReports bounds the wait of a start in the launcher, and leaves time for one whole try. The
	// daemon then gives the order again.
	startWaitsForReports = 20 * time.Second
)

// dispatchLogin is what the launcher needs beside the key of a run to send the reports of that run. It lies beside
// the key, in memory, so a launcher that started again needs no order of the daemon. Made is from before the key
// was made: a report that was saved before belongs to an earlier run.
type dispatchLogin struct {
	Dispatch     string    `json:"dispatch_url"`
	AgentSecrets string    `json:"agent_secrets_url"`
	Made         time.Time `json:"made"`
}

// dispatchLogin gives the login of the role's last run. In a pod that has had no run each saved report is of an
// earlier one, so the login is one that is made now. The login of a tmux pane is older than each report.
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

func (d agentDispatch) Send(ctx context.Context, key string, report launcherwire.SavedReport) (status int, body string, err error) {
	ctx, done := context.WithTimeout(ctx, reportSendBound)
	defer done()
	answer, err := d.m.sendReport(ctx, key, report)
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

func (m *manager) sendReport(ctx context.Context, key string, report launcherwire.SavedReport) (dispatch.ReportAnswer, error) {
	if m.cfg.PaneDispatch != nil {
		to, err := m.cfg.PaneDispatch()
		if err != nil {
			return dispatch.ReportAnswer{}, fmt.Errorf("log in to Dispatch: %w", err)
		}
		return submitReport(ctx, to, key, report)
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
		BrokerURL: cipheraddr.New(login.AgentSecrets), Key: key256, Subject: cipherclient.NewProjectedToken(podTokenFileOf(m.cfg)),
		Session: report.Session, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: m.agentLog(),
	})
	if err != nil {
		return dispatch.ReportAnswer{}, err
	}
	if _, err := client.Token(ctx); err != nil {
		return dispatch.ReportAnswer{}, refusedLogin(err)
	}
	return submitReport(ctx, dispatch.New(login.Dispatch, m.cfg.DispatchContract, cipherclient.NewTokenTransport(client, nil)), key, report)
}

// unreadKey says that a run without a key has no login. A key that cannot be read only now is still there.
func unreadKey(err error) error {
	if agentrun.OutOfReach(err) {
		return err
	}
	return fmt.Errorf("%w: %w", agentrun.ErrNoLogin, err)
}

func submitReport(ctx context.Context, to *dispatch.HTTPClient, key string, report launcherwire.SavedReport) (dispatch.ReportAnswer, error) {
	answer, err := to.SubmitRunReportBody(ctx, report.Issue, report.Attempt, key, []byte(report.Body))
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

// undecidedAnswer says why an answer of Dispatch is not final, or gives nil. An answer with a code of Dispatch
// comes from Dispatch itself, and not from a proxy before it.
func undecidedAnswer(answer dispatch.ReportAnswer) error {
	var said struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer.Body, &said)
	verdict := dispatch.KeyedVerdict(answer.Status, said.Code, answer.Echoed, answer.Replayed)
	why := fmt.Errorf("Dispatch answered %d %s", answer.Status, said.Code)
	switch {
	case said.Code == dispatch.IdempotencyKeyInFlight, answer.Status == http.StatusUnauthorized,
		answer.Status == http.StatusRequestTimeout, answer.Status == http.StatusTooManyRequests:
		return why
	case answer.Status == http.StatusForbidden && said.Code != "", said.Code == dispatch.IdempotencyAnswerNotKept:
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
		if failure := m.reportTries[report.Key]; failure == nil {
			return fmt.Sprintf("the report %s of the run before has not been sent yet", report.Key)
		} else if !errors.Is(failure, agentrun.ErrNotYet) {
			return fmt.Sprintf("the report %s of the run before has no answer of Dispatch yet: %v", report.Key, failure)
		}
	}
	return ""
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
