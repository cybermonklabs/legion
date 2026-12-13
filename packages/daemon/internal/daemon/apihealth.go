package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apihealth"
	"github.com/sjawhar/legion/daemon/internal/daemonwait"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type apiHealthProbe struct {
	health  *apihealth.Health
	clock   supervise.Clock
	client  *http.Client
	url     string
	project string
	pending func() bool
	log     *slog.Logger
}

func (p *apiHealthProbe) once(ctx context.Context) bool {
	ctx, cancel := context.WithCancel(ctx)
	bound := p.clock.AfterFunc(daemonwait.ContactTimeout, cancel)
	defer bound.Stop()
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return false
	}
	response, err := p.client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(body) > 64<<10 {
		return false
	}
	var answer api.Health
	return json.Unmarshal(body, &answer) == nil && answer.Status == "ok" &&
		answer.Project == p.project && ctx.Err() == nil
}

func (p *apiHealthProbe) run(ctx context.Context) {
	next := p.clock.Now().Add(daemonwait.ContactPeriod)
	for {
		fired := make(chan struct{}, 1)
		timer := p.clock.At(next, func() { fired <- struct{}{} })
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-fired:
		}
		if ctx.Err() != nil {
			return
		}
		if p.pending() {
			success := p.once(ctx)
			if ctx.Err() != nil {
				return
			}
			now := p.clock.Now()
			snapshot := p.health.Probe(now, success)
			supervise.LogContactHealth(p.log, snapshot)
			p.log.Info(supervise.ContactWitnessLine, "witness", "probe", "success", success,
				"project", p.project, "at", now, "episode", snapshot.Episode.Sequence)
		}
		now := p.clock.Now()
		next = next.Add(daemonwait.ContactPeriod)
		if !next.After(now) {
			next = next.Add((now.Sub(next)/daemonwait.ContactPeriod + 1) * daemonwait.ContactPeriod)
		}
	}
}

func (s *supervision) probeAPIHealth() {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	probe := apiHealthProbe{health: s.supervisor.deps.ContactHealth, clock: s.plan.clock,
		client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		url:    strings.TrimRight(s.cfg.DaemonURL, "/") + "/healthz", project: s.plan.project,
		pending: s.supervisor.registrationsPending, log: s.log}
	probe.run(s.supervisor.ctx)
}
