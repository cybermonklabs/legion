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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	dispatchLoginFile    = "dispatch-login.json"
	reportLoginBound     = 15 * time.Second
	reportLateAfter      = 30 * time.Minute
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

func (d agentDispatch) Send(ctx context.Context, key string, request launcherwire.SavedRequest) (int, string, error) {
	answer, err := d.m.sendSaved(ctx, key, request)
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
	return answer.Status, answer.Body, err
}

type savedRequestDoer func(*http.Request) (*http.Response, error)

func (do savedRequestDoer) Do(request *http.Request) (*http.Response, error) {
	return do(request)
}

func (m *manager) sendSaved(ctx context.Context, key string, request launcherwire.SavedRequest) (launcherwire.SavedAnswer, error) {
	var session, savedKey string
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		session, savedKey = saved.Session, saved.Key
	case launcherwire.SavedWait:
		session, savedKey = saved.Session, saved.Key
	}
	if savedKey != key {
		return launcherwire.SavedAnswer{}, errors.New("saved request key does not match its filename")
	}
	to, err := m.dispatchForSession(ctx, session)
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	url, do := dispatch.SavedRequestEndpoint(to)
	result, err := dispatchlauncher.SendSaved(ctx, savedRequestDoer(do), clock.Real(), url, request, true)
	if err != nil {
		return launcherwire.SavedAnswer{}, err
	}
	switch result.State {
	case dispatchlauncher.SendFinal, dispatchlauncher.SendRefused:
		return result.Answer, nil
	default:
		return launcherwire.SavedAnswer{}, pendingDispatchAnswer(result)
	}
}

func (m *manager) dispatchForSession(ctx context.Context, session string) (*dispatch.HTTPClient, error) {
	if m.cfg.PaneDispatch != nil {
		to, err := m.cfg.PaneDispatch()
		if err != nil {
			return nil, fmt.Errorf("log in to Dispatch: %w", err)
		}
		return to, nil
	}
	login, err := m.dispatchLogin()
	if err != nil {
		return nil, err
	}
	if login.Dispatch == "" || login.AgentSecrets == "" {
		return nil, fmt.Errorf("%w: this pod has none", agentrun.ErrNoLogin)
	}
	settings := map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.KeyDirVar: roleKeyDirHere(m.cfg, m.role),
	}
	key256, err := cipherclient.OwnKeyMachineKey(func(name string) string { return settings[name] }, "the Legion daemon's report as a role")
	if err != nil {
		return nil, unreadKey(err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(login.AgentSecrets), Key: key256, Subject: cipherclient.NewProjectedToken(exchangeTokenFileOf(m.cfg)),
		Session: session, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: m.agentLog(),
	})
	if err != nil {
		return nil, err
	}
	ctx, done := context.WithTimeout(ctx, reportLoginBound)
	defer done()
	if _, err := client.Token(ctx); err != nil {
		return nil, refusedLogin(err)
	}
	return dispatch.New(login.Dispatch, m.cfg.DispatchContract, cipherclient.NewTokenTransport(client, nil)), nil
}

// unreadKey says that a run without a key has no login. A key that cannot be read only now is still there.
func unreadKey(err error) error {
	if agentrun.OutOfReach(err) {
		return err
	}
	return fmt.Errorf("%w: %w", agentrun.ErrNoLogin, err)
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

func pendingDispatchAnswer(result dispatchlauncher.SendResult) error {
	why := errors.New(result.Detail)
	if result.Answer.Status != 0 {
		var problem dispatchwire.Problem
		_ = json.Unmarshal([]byte(result.Answer.Body), &problem)
		why = fmt.Errorf("Dispatch answered %d", result.Answer.Status)
		if problem.Code != "" {
			why = fmt.Errorf("%w %s", why, problem.Code)
		}
		if problem.Error != "" {
			why = fmt.Errorf("%w: %s", why, problem.Error)
		}
	}
	if result.NotYet {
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
		switch failure := m.reportTries[report.Key]; {
		case !m.unanswered(report):
		case failure == nil:
			return fmt.Sprintf("the report %s of the run before has not been sent yet", report.Key)
		default:
			return fmt.Sprintf("the report %s of the run before has no answer of Dispatch yet: %v", report.Key, failure)
		}
	}
	return ""
}

// unanswered is called with mu held. An answer that can still change is an answer.
func (m *manager) unanswered(report launcherwire.SavedReport) bool {
	return !errors.Is(m.reportTries[report.Key], agentrun.ErrNotYet)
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
