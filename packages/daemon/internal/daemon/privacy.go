package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// privatePlacer is a runtime that routes a launch, and the image probe, to the project's private
// placement: the placement router's promise. A public Sandbox runtime and tmux never implement
// it, so they never stand in for a private launch or a private probe. The router's own create
// still asks the gate for a fresh read immediately before it creates a pod.
type privatePlacer interface{ PlacesPrivate() bool }

// experimentPolicy reads the last known state at each draw or launch. A stale or failed
// last-public read does not alter draws; the separate launch gate still enforces freshness.
func experimentPolicy(cfg config.Config, gate *privacy.Gate) func() []config.Experiment {
	return func() []config.Experiment {
		declared := cfg.ExperimentsDeclared()
		if gate == nil {
			return declared
		}
		if gate.Last().Privacy.State == dispatch.PrivacyPublic {
			return declared
		}
		return config.PrivateExperiments(declared)
	}
}

func (s *supervision) privacyReads(ctx context.Context, g *privacy.Gate, confirmer privacyConfirmer) {
	confirmed, noAuthority := "", false
	for ctx.Err() == nil {
		changed := g.Changed()
		read := g.Last()
		if lifecycle, ok := s.runtime.(sandbox.PlacementLifecycle); ok && read.Err == nil {
			if err := lifecycle.DrainPlacement(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("privacy: the old placement still holds resources", "project", s.cfg.Project, "code", "DRAIN_PENDING")
			}
			stamp, returning := read.Privacy.ClosingSince, false
			if read.Privacy.State == dispatch.PrivacyPublic {
				stamp, returning = read.Privacy.PublicSince, true
			}
			if stamp != nil && (read.Privacy.State == dispatch.PrivacyClosing || returning) {
				epoch := string(read.Privacy.State) + "/" + stamp.UTC().Format(time.RFC3339Nano)
				if !s.cfg.DispatchTokenBroker {
					if !noAuthority {
						noAuthority = true
						s.log.Warn("privacy: a file-token daemon cannot confirm the placement drain", "project", s.cfg.Project, "code", "BROKER_DAEMON_REQUIRED")
					}
				} else if confirmed != epoch {
					empty, err := lifecycle.PlacementEmpty(ctx, returning, func(ctx context.Context) error {
						if returning {
							return confirmer.ConfirmReturn(ctx, s.cfg.Project, *stamp)
						}
						return confirmer.ConfirmClosing(ctx, s.cfg.Project, *stamp)
					})
					if err == nil && empty {
						confirmed = epoch
					} else if err != nil && ctx.Err() == nil {
						code := "CONFIRMATION_UNAVAILABLE"
						var refusal *dispatch.Error
						if errors.As(err, &refusal) {
							code = refusal.Code
						}
						s.log.Warn("privacy: the daemon confirmation was not accepted", "project", s.cfg.Project, "state", read.Privacy.State, "closing_since", read.Privacy.ClosingSince, "code", code)
						if code == "CLOSING_STATE_CHANGED" || code == "RETURN_STATE_CHANGED" {
							g.Refresh(ctx)
							changed = g.Changed()
						}
					}
				}
			}
		}
		for _, machine := range s.supervisor.supervised() {
			token := machine.Published().Token
			s.supervisor.post(token, supervise.PrivacyRead{Claim: token})
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

type privacyConfirmer interface {
	ConfirmClosing(context.Context, string, time.Time) error
	ConfirmReturn(context.Context, string, time.Time) error
}

// privacyLaunchHold is the supervisor's launch gate (supervise.Deps.LaunchHold): the gate's state
// holds, then the start rule of the launching claim's issue (claimAdmitted).
func privacyLaunchHold(g *privacy.Gate) func(context.Context, supervise.Claim) string {
	return func(ctx context.Context, c supervise.Claim) string {
		if reason := g.LaunchHold(ctx); reason != "" {
			return string(reason)
		}
		return string(claimAdmitted(ctx, g, c))
	}
}

func privacyTaskHold(g *privacy.Gate, cfg config.Config) func(context.Context, supervise.Claim) string {
	return func(ctx context.Context, c supervise.Claim) string {
		if reason := g.LaunchHold(ctx); reason != "" {
			return string(reason)
		}
		private := g.Last().Privacy.State != dispatch.PrivacyPublic
		if c.Locator == nil || c.Locator.Sandbox == nil {
			if private {
				return "wrongPlacement"
			}
			return ""
		}
		k := cfg.Runtime.Kubernetes
		if k == nil || private && (k.PrivatePlacement == nil || c.Locator.Sandbox.Namespace != k.PrivatePlacement.Namespace) ||
			!private && c.Locator.Sandbox.Namespace != k.Namespace {
			return "wrongPlacement"
		}
		return string(claimAdmitted(ctx, g, c))
	}
}

// claimAdmitted is the start rule for claim c (privacy.Gate.AdmitsClaim): the controller's
// claim names no issue, so it passes, and an issue's claim starts only on a repository its
// project admitted while the project is closing or private.
func claimAdmitted(ctx context.Context, g *privacy.Gate, c supervise.Claim) privacy.Reason {
	if c.Issue == "" || c.Token.IsController() {
		return ""
	}
	return g.AdmitsClaim(ctx, c.Issue, string(c.Token))
}

// admissionReads is what the gate's start rule reads (privacy.RepositoryReads), each with the
// daemon's own credential: the issue's row on issues, the daemon's own Dispatch client; the
// repository the start works, recorded's (the workflow's issueRepository, the record's, or
// Dispatch's for an issue the workflow does not record); and GitHub's answer for a repository on
// the implement App's token for its owner (implementClient), the App every read of an issue's own
// repository is made as. Names are compared, and GitHub is asked, through the deployment's
// renames (repositories.same and serving), as every other GitHub call for a recorded tree is.
func admissionReads(issues privacy.IssueReader, tokens appauth.Tokens, githubAPI string, repos *repositories,
	recorded func(context.Context, string) (ghrepo.Repository, string, error), log *slog.Logger) privacy.RepositoryReads {
	return privacy.RepositoryReads{
		Issues: issues,
		Recorded: func(ctx context.Context, issue string) (ghrepo.Repository, error) {
			repo, _, err := recorded(ctx, issue)
			return repo, err
		},
		GitHub: func(ctx context.Context, repo ghrepo.Repository) (githubrest.Client, error) {
			return implementClient(ctx, tokens, githubAPI, repo)
		},
		Same:    repos.same,
		Serving: repos.serving,
		Log:     log,
	}
}

func (s *supervision) placementDrift(issue, pod string) runtime.DriftReasons {
	if reader, ok := s.runtime.(runtime.PlacementDriftReader); ok {
		return reader.PlacementDrift(issue, pod)
	}
	return nil
}

// publicPrivacyProbe checks freshness before the synchronous probe. If public readiness is lost
// during it, cancellation runs the probe attempt's own Sandbox cleanup and boot goes on held.
func publicPrivacyProbe(ctx context.Context, g *privacy.Gate, probe func(context.Context) (bootprobe.ImageReport, error)) (bootprobe.ImageReport, bool, error) {
	read := g.Fresh(ctx)
	if read.Err != nil || !read.Privacy.PublicReady() {
		return bootprobe.ImageReport{}, true, nil
	}
	return privacyProbe(ctx, g, func(r privacy.Read) bool { return r.Err == nil && r.Privacy.PublicReady() }, probe)
}

func privacyProbe(ctx context.Context, g *privacy.Gate, allowed func(privacy.Read) bool, probe func(context.Context) (bootprobe.ImageReport, error)) (bootprobe.ImageReport, bool, error) {
	if !allowed(g.Last()) {
		return bootprobe.ImageReport{}, true, nil
	}
	probing, cancel := context.WithCancel(ctx)
	defer cancel()
	var changed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			signal := g.Changed()
			if !allowed(g.Last()) {
				changed.Store(true)
				cancel()
				return
			}
			select {
			case <-probing.Done():
				return
			case <-signal:
			}
		}
	}()
	report, err := probe(probing)
	if !allowed(g.Last()) {
		changed.Store(true)
	}
	cancel()
	<-done
	if changed.Load() {
		return report, true, nil
	}
	return report, false, err
}

// deferredPrivacyProbe never holds switch work: supervision is ready and every role's start is
// held by probePending, while rounds and confirmation reads continue. A refused public probe at
// the first readable state after an unread boot is fatal; other deferred failures retry with the
// same bootprobe.Retry policy used by boot, 30 seconds doubling to ten minutes.
func (s *supervision) deferredPrivacyProbe(ctx context.Context, g *privacy.Gate, clock privacy.Clock, probe func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error), unreadBoot bool) error {
	retry := bootprobe.Retry{Initial: 30 * time.Second, Max: 10 * time.Minute}
	failures := 0
	fatalPublic := false
	for ctx.Err() == nil {
		changed := g.Changed()
		r := g.Fresh(ctx)
		if r.Err == nil && unreadBoot {
			unreadBoot = false
			fatalPublic = r.Privacy.PublicReady()
		}
		allowed := func(r privacy.Read) bool {
			if r.Err != nil {
				return false
			}
			if r.Privacy.State == dispatch.PrivacyPublic {
				return r.Privacy.PublicReady()
			}
			placer, ok := s.runtime.(privatePlacer)
			return ok && placer.PlacesPrivate() && r.Privacy.PrivateReady()
		}
		if g.PlacementHold(ctx) == "" && allowed(r) {
			report, deferred, err := privacyProbe(ctx, g, allowed, func(probing context.Context) (bootprobe.ImageReport, error) { return probe(probing, s.runtime) })
			if deferred {
				fatalPublic = false
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			if err == nil {
				// The private probe carries no arm inventory or public arm mounts.
				// Only a successful public probe can update their classifications.
				if r.Privacy.PublicReady() {
					s.cfg.RecordOverlaySharedStore(report.OverlaySharedStore)
				}
				s.reportMu.Lock()
				s.imageReport, s.probed = report, true
				s.reportMu.Unlock()
				g.SetProbePending(false)
				s.reportCapabilities()
				return nil
			}
			if fatalPublic && r.Privacy.State == dispatch.PrivacyPublic {
				return err
			}
			s.log.Warn("privacy: the deferred image probe failed; launches remain held", "project", s.cfg.Project, "state", r.Privacy.State, "count", failures+1)
			delay := retry.Delay(failures)
			failures++
			if err := clock.Sleep(ctx, delay); err != nil {
				return nil
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		}
	}
	return nil
}
