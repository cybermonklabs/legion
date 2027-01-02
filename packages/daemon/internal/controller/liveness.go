package controller

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

const probeTimeout = 10 * time.Second

type Liveness string

const (
	Live    Liveness = "live"
	Gone    Liveness = "gone"
	Unknown Liveness = "unknown"
)

// ProberOptions says whom a Prober asks: RoleHolder answers who holds a role.
type ProberOptions struct {
	RoleHolder func(ctx context.Context, role string) (notify.Holder, error)
	Project    string
	Log        *slog.Logger
}

type Prober struct {
	role       string
	roleHolder func(ctx context.Context, role string) (notify.Holder, error)
	log        *slog.Logger
}

func NewProber(opts ProberOptions) *Prober {
	p := &Prober{role: string(claim.ControllerToken(opts.Project)), roleHolder: opts.RoleHolder, log: opts.Log}
	if p.log == nil {
		p.log = slog.Default()
	}
	return p
}

func (p *Prober) Probe(ctx context.Context, session string) Liveness {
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
