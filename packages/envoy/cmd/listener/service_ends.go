package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/listenerwire"
)

const EnvOwnServiceURL = "ENVOY_OWN_SERVICE_URL"

const (
	serviceRecheck = time.Second
	ownServiceWait = time.Second
)

const waitsForServiceEnds = "the secrets broker has not answered this copy yet whether a service has ended, and another copy serves"

func admitsServices(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("ENVOY_OIDC_ISSUER")) != "" || strings.TrimSpace(getenv("ENVOY_OIDC_GOOGLE_AUDIENCE")) != ""
}

func newServiceEnds(getenv func(string) string, logger *slog.Logger) *serviceend.Checker {
	broker := readBrokerSettings(getenv)
	if broker.BrokerURL == "" || !admitsServices(getenv) {
		return nil
	}
	return serviceend.New(serviceend.NewCipher(broker.BrokerURL, broker.account(), nil), clock.Real(), logger)
}

func describeServiceEnds(ends *serviceend.Checker) string {
	if ends == nil {
		return "no question about ended pods and accounts, since " + EnvBrokerURL + " is unset or no service is admitted"
	}
	return "each service's pod or account is asked about at " + EnvBrokerURL
}

type serviceCaller struct {
	principal       string
	service         serviceend.Service
	issued, expires time.Time
}

func (a listenerAPIAuth) judgeService(r *http.Request, caller serviceCaller) error {
	err := a.ends.Judge(r.Context(), caller.service, caller.issued)
	if err != nil {
		reason := refusal.ServiceEndUnknown
		if errors.Is(err, serviceend.ErrEnded) {
			reason = refusal.ServiceEnded
		}
		a.logger.Warn("listener: service refused",
			slog.String("reason", reason.String()),
			slog.String("account", caller.principal),
			slog.String("pod_uid", caller.service.Pod),
			requestPath(r))
	}
	return err
}

func (a listenerAPIAuth) serveService(caller serviceCaller, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		grace := time.Duration(0)
		if r.URL.Path == listenerwire.CheckWaitPath {
			ctx, release := a.whileAdmitted(r.Context(), caller)
			defer release()
			r, grace = r.WithContext(ctx), serviceRecheck
		}
		serviceend.Running(grace, func(w http.ResponseWriter, r *http.Request) {
			a.ends.Watch(r.Context(), caller.service, caller.issued)
			next(w, r)
		})(w, r)
	}
}

func (a listenerAPIAuth) whileAdmitted(ctx context.Context, caller serviceCaller) (context.Context, context.CancelFunc) {
	if a.ends == nil {
		return ctx, func() {}
	}
	ctx, end := context.WithCancelCause(ctx)
	go func() {
		for a.clk().Sleep(ctx, serviceRecheck) == nil {
			if err := a.ends.Judge(ctx, caller.service, caller.issued); err != nil {
				end(err)
				return
			}
		}
	}()
	return ctx, func() { end(nil) }
}

func serviceRefused(ctx context.Context) error {
	if err := context.Cause(ctx); errors.Is(err, serviceend.ErrEnded) || errors.Is(err, serviceend.ErrUnanswered) {
		return err
	}
	return nil
}

func serviceRefusal(err error) (status int, cause refusal.Cause, answer listenerwire.APIError) {
	if errors.Is(err, serviceend.ErrEnded) {
		return http.StatusUnauthorized, refusal.ServiceEnded, listenerwire.APIError{
			Code:  listenerwire.CodeServiceEnded,
			Error: "the operator has ended the pod or the account of this identity token",
		}
	}
	return http.StatusServiceUnavailable, refusal.ServiceEndUnknown, listenerwire.APIError{
		Code:  listenerwire.CodeIdentityUnchecked,
		Error: "the secrets broker does not say whether the pod or the account of this identity token has ended; try again in a minute",
	}
}

type serviceEndsGate struct {
	ends    *serviceend.Checker
	service string
	http    *http.Client
	open    atomic.Bool
	asking  sync.Mutex
}

func newServiceEndsGate(ends *serviceend.Checker, service string) *serviceEndsGate {
	return &serviceEndsGate{ends: ends, service: service, http: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}}
}

func (g *serviceEndsGate) waits(ctx context.Context) bool {
	if g == nil || g.open.Load() {
		return false
	}
	if !g.ends.AnsweredOnce() && g.service != "" && g.anotherAdmits(ctx) {
		return true
	}
	g.open.Store(true)
	return false
}

func (g *serviceEndsGate) anotherAdmits(ctx context.Context) bool {
	if !g.asking.TryLock() {
		return true
	}
	defer g.asking.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ownServiceWait)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, g.service+"/healthz", nil)
	if err != nil {
		return false
	}
	response, err := g.http.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var health listenerwire.Health
	return response.StatusCode == http.StatusOK && json.NewDecoder(response.Body).Decode(&health) == nil &&
		(health.ServiceEnds == nil || *health.ServiceEnds)
}

func resolveOwnServiceURL(getenv func(string) string) (string, error) {
	value := strings.TrimSpace(getenv(EnvOwnServiceURL))
	if value == "" {
		return "", nil
	}
	origin, ok := originOf(value)
	if !ok {
		return "", fmt.Errorf("%s must be the address of the Service that this listener's copies stand behind: an absolute http(s) URL with no path, query, fragment or user", EnvOwnServiceURL)
	}
	return origin, nil
}
