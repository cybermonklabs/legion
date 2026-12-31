package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const probeTimeout = 10 * time.Second

type Liveness string

const (
	Live    Liveness = "live"
	Gone    Liveness = "gone"
	Unknown Liveness = "unknown"
)

// ProberOptions says whom a Prober asks. RoleHolder is set on a stack whose roles the listener does not serve, and the
// probe then sends the listener nothing.
type ProberOptions struct {
	EnvoyURL, EnvoyToken string
	Transport            http.RoundTripper
	RoleHolder           func(ctx context.Context, role string) (notify.Holder, error)
	Project              string
	Log                  *slog.Logger
}

type Prober struct {
	lookup, shown, host, port string
	user                      *url.Userinfo
	token                     string
	log                       *slog.Logger
	client                    *http.Client
	role                      string
	roleHolder                func(ctx context.Context, role string) (notify.Holder, error)
}

func NewProber(opts ProberOptions) *Prober {
	p := &Prober{token: opts.EnvoyToken, log: opts.Log, role: string(claim.ControllerToken(opts.Project)), roleHolder: opts.RoleHolder, client: &http.Client{
		Timeout:       probeTimeout,
		Transport:     opts.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	envoyURL := strings.TrimRight(opts.EnvoyURL, "/")
	if parsed, err := url.Parse(envoyURL); err == nil {
		path := "/v1/roles/" + url.PathEscape(p.role)
		if parsed.User != nil {
			p.host, p.port = parsed.Hostname(), parsed.Port()
		}
		p.user, parsed.User = parsed.User, nil
		p.lookup = parsed.String() + path
		p.shown = redact.URL(envoyURL) + path
	}
	if p.log == nil {
		p.log = slog.Default()
	}
	return p
}

func (p *Prober) errorShown(err error) string {
	var transport *url.Error
	if errors.As(err, &transport) {
		err = transport.Err
	}
	return redact.HostShown(p.host, p.port, err)
}

func (p *Prober) probeHolder(ctx context.Context, session string) Liveness {
	asking, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	holder, err := p.roleHolder(asking, p.role)
	switch {
	case err != nil:
		p.log.Warn("controller liveness: no answer says who holds the controller role; the controller is left as it is",
			"role", p.role, "session", session, "error", err)
		return Unknown
	case holder.Session != "" && holder.State == notify.StateUnresponsive:
		p.log.Info("controller liveness: the controller role's holder is unresponsive, not gone; the controller is left as it is",
			"role", p.role, "session", session, "holder", holder.Session)
		return Unknown
	case holder.Session != session || holder.Gone:
		p.log.Info("controller liveness: the recorded controller does not hold its role; the controller is gone",
			"role", p.role, "session", session, "holder", holder.Session, "holderState", holder.State)
		return Gone
	}
	return Live
}

func (p *Prober) Probe(ctx context.Context, session string) Liveness {
	if p.roleHolder != nil {
		return p.probeHolder(ctx, session)
	}
	if p.lookup == "" {
		p.log.Warn("controller liveness: envoy_url does not parse as a URL, so the controller role lookup cannot be sent")
		return Unknown
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.lookup, nil)
	if err != nil {
		p.log.Warn("controller liveness: build the role lookup", "url", p.shown, "error", p.errorShown(err))
		return Unknown
	}
	if p.token != "" {
		request.Header.Set("Authorization", "Bearer "+p.token)
	} else if p.user != nil {
		password, _ := p.user.Password()
		request.SetBasicAuth(p.user.Username(), password)
	}
	response, err := p.client.Do(request)
	if err != nil {
		p.log.Warn("controller liveness: the Envoy listener is unreachable", "url", p.shown, "error", p.errorShown(err))
		return Unknown
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(response.Body)
	answerKind, _ := fault.EnvoyStatus(fault.EnvoyControllerProbe, response.StatusCode)
	if answerKind == fault.EnvoyRoleRefusal {
		refusal, failure := fault.EnvoyRoleRefusalBody(fault.EnvoyControllerProbe, body, false, readErr)
		if failure.Class == fault.Transient {
			if readErr != nil {
				p.log.Warn("controller liveness: the Envoy listener's 404 to the controller role lookup could not be read to its end",
					"url", p.shown, "session", session, "error", p.errorShown(readErr))
			} else {
				p.log.Warn("controller liveness: the Envoy listener's 404 to the controller role lookup is not its role refusal; the controller is left as it is",
					"url", p.lookup, "session", session, "body", redact.Runes(string(body), excerptRunes))
			}
			return Unknown
		}
		if refusal.HolderState == notify.StateUnresponsive {
			p.log.Info("controller liveness: the controller role's holder is unresponsive, not gone; the controller is left as it is",
				"url", p.shown, "session", session, "reason", refusal.Reason, "lastSeen", refusal.LastSeen)
			return Unknown
		}
		p.log.Info("controller liveness: the controller role has no live holder; the controller is gone",
			"url", p.shown, "session", session, "reason", refusal.Reason, "holderState", refusal.HolderState)
		return Gone
	}
	if answerKind != fault.EnvoyWithBody {
		reason := "the Envoy listener refused the controller role lookup"
		if answerKind == fault.EnvoyRedirect {
			reason = "the Envoy listener answered the controller role lookup with a redirect, which the probe does not follow"
		}
		if p.token == "" && p.client.Transport == nil {
			reason += " with no bearer token sent"
		}
		p.log.Warn("controller liveness: "+reason, "url", p.shown, "status", response.StatusCode)
		return Unknown
	}
	var answer listenerwire.RoleHolder
	if readErr != nil || json.Unmarshal(body, &answer) != nil || answer.Holder == "" || answer.LastSeen == nil {
		p.log.Warn("controller liveness: the Envoy listener answered the controller role lookup with an unreadable body", "url", p.shown)
		return Unknown
	}
	if answer.Holder != session {
		p.log.Info("controller liveness: another session holds the controller role; the recorded controller is gone",
			"holder", answer.Holder, "session", session)
		return Gone
	}
	return Live
}

const excerptRunes = 200
