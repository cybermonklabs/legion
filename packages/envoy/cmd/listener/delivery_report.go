package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	EnvDispatchURL              = "ENVOY_DISPATCH_URL"
	EnvDispatchAccountTokenFile = "ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE"
	EnvDispatchGoogleAudience   = "ENVOY_DISPATCH_GOOGLE_AUDIENCE"
)

const deliveryReportNotConfigured = "report_not_configured"

const deliveryReportTimeout = 5 * time.Second

const deliveryReportAnswerLimit = 4 << 10

type deliveryReporter func(ctx context.Context, report listenerwire.DeliveryReport) error

type deliveryReportConfig struct {
	url              string
	accountTokenFile string
	googleAudience   string
}

func resolveDeliveryReportConfig(getenv func(string) string) (deliveryReportConfig, error) {
	config := deliveryReportConfig{
		url:              strings.TrimSpace(getenv(EnvDispatchURL)),
		accountTokenFile: strings.TrimSpace(getenv(EnvDispatchAccountTokenFile)),
		googleAudience:   strings.TrimSpace(getenv(EnvDispatchGoogleAudience)),
	}
	switch {
	case config == deliveryReportConfig{}:
		return config, nil
	case config.url == "":
		return deliveryReportConfig{}, fmt.Errorf("%s is required to report deliveries to Dispatch, which %s or %s asks for",
			EnvDispatchURL, EnvDispatchAccountTokenFile, EnvDispatchGoogleAudience)
	case config.accountTokenFile != "" && config.googleAudience != "":
		return deliveryReportConfig{}, fmt.Errorf("%s and %s are two identities to call %s as; set one",
			EnvDispatchAccountTokenFile, EnvDispatchGoogleAudience, EnvDispatchURL)
	case config.accountTokenFile == "" && config.googleAudience == "":
		return deliveryReportConfig{}, fmt.Errorf("%s or %s is required when %s is set: Dispatch takes a delivery report from a listener's own identity alone",
			EnvDispatchAccountTokenFile, EnvDispatchGoogleAudience, EnvDispatchURL)
	}
	base, err := url.Parse(config.url)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil || strings.ContainsAny(config.url, "?#") {
		return deliveryReportConfig{}, fmt.Errorf("%s is no absolute http(s) URL with no user, query or fragment", EnvDispatchURL)
	}
	return config, nil
}

func (c deliveryReportConfig) configured() bool { return c.url != "" }

func (c deliveryReportConfig) reporter() deliveryReporter {
	if !c.configured() {
		return nil
	}
	var account ciphertoken.Account = ciphertoken.NewGoogleAccount(c.googleAudience)
	if c.accountTokenFile != "" {
		account = ciphertoken.NewAccountToken(EnvDispatchAccountTokenFile, c.accountTokenFile)
	}
	return newDeliveryReportClient(c.url, account).report
}

func (c deliveryReportConfig) logStart(logger *logging.Logger) {
	if c.configured() {
		logger.Info("listener reports to Dispatch each delivery attempt that it withholds from a session or hands on as a card", slog.String("dispatch_url", c.url))
		return
	}
	logger.Warn("listener has no Dispatch to report to: "+EnvDispatchURL+" is not set, so Dispatch keeps reading as sent each delivery attempt that this listener withholds from a session",
		slog.String("report", deliveryReportNotConfigured))
}

func (c deliveryReportConfig) health(health *listenerwire.Health) {
	reports := c.configured()
	health.DeliveryReports = &reports
}

type deliveryReportRefused struct {
	status int
	answer string
}

func (e deliveryReportRefused) Error() string {
	return fmt.Sprintf("Dispatch refused the report with %d: %s", e.status, e.answer)
}

type deliveryReportClient struct {
	route   string
	account ciphertoken.Account
	client  *http.Client
}

func newDeliveryReportClient(dispatchURL string, account ciphertoken.Account) *deliveryReportClient {
	return &deliveryReportClient{
		route:   strings.TrimRight(dispatchURL, "/") + listenerwire.DeliveryReportRoute,
		account: account,
		client:  redirects.Refused(http.DefaultClient),
	}
}

func (c *deliveryReportClient) report(ctx context.Context, report listenerwire.DeliveryReport) error {
	bearer, err := c.account.Read()
	if err != nil {
		return fmt.Errorf("read the listener's own identity at Dispatch: %w", err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode the report: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.route, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("make the report's request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		return fmt.Errorf("send the report: %w", err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, deliveryReportAnswerLimit))
	if err != nil {
		return fmt.Errorf("read Dispatch's answer to the report: %w", err)
	}
	switch status := response.StatusCode; {
	case status == http.StatusOK:
		var taken listenerwire.DeliveryReportResponse
		if err := json.Unmarshal(answer, &taken); err != nil {
			return fmt.Errorf("decode Dispatch's answer to the report: %w", err)
		}
		return nil
	case status == http.StatusRequestTimeout, status == http.StatusTooEarly, status == http.StatusTooManyRequests,
		status < http.StatusBadRequest, status >= http.StatusInternalServerError:
		return fmt.Errorf("the report was not taken: Dispatch answered %d: %s", status, excerpt(answer))
	default:
		return deliveryReportRefused{status: status, answer: excerpt(answer)}
	}
}

func deliveryAttemptOf(sessionID string, data []byte) (listenerwire.DeliveryReport, bool) {
	var none listenerwire.DeliveryReport
	if !bytes.Contains(data, []byte("delivery")) {
		return none, false
	}
	if source, _, err := exactFrameField(data, "source"); err != nil || source != "dispatch" {
		return none, false
	}
	eventID, _, err := exactFrameField(data, "event_id")
	if err != nil {
		return none, false
	}
	event, delivery, err := dispatchFrameEvent(data)
	if err != nil || event == nil || delivery == nil {
		return none, false
	}
	line, err := exactJSONObject(delivery)
	if err != nil || line == nil {
		return none, false
	}
	report := listenerwire.DeliveryReport{SessionID: sessionID, Mode: jsonText(line["mode"]), EventID: eventID,
		Post:   listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: jsonText(line["comment_id"])},
		Target: jsonText(line["target"])}
	if line["comment_id"] == nil {
		message, err := exactJSONObject(event["payload"])
		if err != nil {
			return none, false
		}
		report.Post = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: jsonText(message["id"])}
		report.Target = jsonText(message["target"])
	}
	if json.Unmarshal(line["attempt"], &report.Attempt) != nil || report.Attempt < 1 ||
		report.Post.ID == "" || report.Target == "" || report.Mode == "" || report.EventID == "" {
		return none, false
	}
	return report, true
}

func (m *sessionRelays) reportAttempt(parent context.Context, attempt listenerwire.DeliveryReport, reason string) (settled bool) {
	attempt.Reason = reason
	attrs := []slog.Attr{slog.String("session_id", attempt.SessionID), slog.String("reason", reason), slog.String("post_kind", attempt.Post.Kind),
		slog.String("post_id", attempt.Post.ID), slog.String("target", attempt.Target), slog.Int("attempt", attempt.Attempt), slog.String("event_id", attempt.EventID)}
	if m.reports == nil {
		m.logger.Warn("listener could not report a delivery attempt to Dispatch: "+EnvDispatchURL+" is not set, so the attempt keeps the state it has there",
			append(attrs, slog.String("report", deliveryReportNotConfigured))...)
		return true
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), parent, deliveryReportTimeout)
	defer cancel()
	err := m.reports(ctx, attempt)
	var refused deliveryReportRefused
	switch {
	case err == nil:
		m.logger.Info("listener reported a delivery attempt to Dispatch", attrs...)
		return true
	case errors.As(err, &refused):
		m.logger.Warn("Dispatch refused the listener's report of a delivery attempt; the frame is acknowledged and not reported again", append(attrs, slog.String("error", err.Error()))...)
		return true
	}
	m.logger.Warn("listener's report of a delivery attempt did not reach Dispatch; the frame goes back to the stream", append(attrs, slog.String("error", err.Error()))...)
	return false
}

func (m *sessionRelays) withhold(ctx context.Context, run *relayRun, streamID string, msg bus.SessionMessage, reason string) {
	if attempt, named := deliveryAttemptOf(run.sessionID, msg.Data); named {
		if !m.reportAttempt(ctx, attempt, reason) {
			if err := msg.NakWithDelay(relayNakDelayFor(m.nakDelay, msg.Delivered)); err != nil {
				m.logger.Warn("listener could not give back a frame whose report did not reach Dispatch; the consumer delivers it again once its ack wait has passed",
					slog.String("session_id", run.sessionID), slog.String("subject", msg.Subject), slog.String("error", err.Error()))
			}
			return
		}
	}
	m.refuse(run, streamID, msg, reason, m.acknowledgeWithheld(run.sessionID, streamID, msg, reason))
}

func (f *relayFrame) owedReport(notice, withheld bool, reason string) string {
	switch {
	case f.attempt == nil || notice:
		return ""
	case withheld && listenerwire.IsWithheldReason(reason):
		return reason
	case !withheld && f.card:
		return listenerwire.ReportBtwShownAsComment
	}
	return ""
}

func (m *sessionRelays) settleDone(parent context.Context, frame *relayFrame, owesReceipt bool, report string) time.Time {
	if report != "" && !m.reportAttempt(parent, *frame.attempt, report) {
		delay := relayNakDelayFor(m.nakDelay, frame.delivered)
		m.answerConsumer(frame, bus.RelayReplyNak, frame.acker.NakWithDelay(delay))
		return m.clk().Now().Add(delay)
	}
	if owesReceipt {
		return m.settleOwedReceipt(parent, frame)
	}
	m.answerConsumer(frame, bus.RelayReplyDone, frame.acker.Ack())
	return time.Time{}
}
