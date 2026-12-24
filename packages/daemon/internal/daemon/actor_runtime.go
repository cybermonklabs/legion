package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func actorStreamAddress(cfg config.Config, project string) (string, error) {
	a := cfg.Runtime.Actors
	if a == nil {
		return "", errors.New("runtime.actors is required")
	}
	if err := a.Validate(); err != nil {
		return "", err
	}
	if a.Atespace != "legion-"+project {
		return "", fmt.Errorf("runtime.actors.atespace must be legion-%s", project)
	}
	if cfg.TLSCertFile == "" || cfg.TLSKeyFile == "" {
		return "", errors.New("actor worker stream requires the daemon API's TLS certificate and key")
	}
	host, port, err := config.ActorEndpoint(a.Egress.DaemonStream)
	if err != nil {
		return "", err
	}
	return "wss://" + net.JoinHostPort(host, strconv.Itoa(int(port))) + transport.Path, nil
}

func prepareActors(cfg config.Config, o overrides, address string, log *slog.Logger, p *plan) error {
	p.stream = address
	p.paneActs = ownActs{}
	p.probe = o.probe
	if o.runtime != nil {
		p.newRuntime = o.runtime
		return nil
	}
	a := *cfg.Runtime.Actors
	p.newRuntime = func(ctx context.Context, listener *stream.Listener, dial string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository, held func() bool) (runtime.Runtime, error) {
		kcfg, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("connect to the cluster for actor start-token Jobs: %w", err)
		}
		client, err := kubernetes.NewForConfig(kcfg)
		if err != nil {
			return nil, err
		}
		control, conn, err := actors.DialControl(ctx, a.APIAddress, a.APIAudience)
		if err != nil {
			return nil, err
		}
		issuer := o.actorVolumeIssuer
		if issuer == nil {
			issuer, err = actors.NewVolumeClaimClient(ctx, a.VolumeIssuerURL, a.VolumeIssuerAudience, a.VolumeIssuerAccount, a.VolumeIssuerCAFile, control)
			if err != nil {
				_ = conn.Close()
				return nil, err
			}
		}
		rt, err := actors.New(actors.Options{Config: a, Project: p.project, Client: control, Store: st, Log: log,
			WriteStartToken: actors.JobStartTokens{Jobs: client.BatchV1().Jobs(a.StartTokenNamespace), Volumes: issuer, Image: a.StartTokenImage, WorkerClass: a.StartTokenWorkerClass},
			RoleList: func(row store.ActorOwnerRecord) []claim.Role {
				if row.Key.Kind == "controller" {
					return []claim.Role{claim.RoleController}
				}
				return claim.Roles
			},
			BuildStart: actors.RoleStart(dial, a.StreamCAFile), ProjectHeld: held,
		})
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		listener.SetLauncherResolver(rt.LauncherResolver())
		go func() { defer conn.Close(); rt.Run(ctx) }()
		return rt, nil
	}
	return nil
}
