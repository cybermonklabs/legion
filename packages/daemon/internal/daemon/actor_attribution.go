package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type attributionOwnerStore interface {
	ActorOwnerByUID(context.Context, string, string) (store.ActorOwnerRecord, error)
	GatewayClass(context.Context, string, string) (runtime.GatewayClass, error)
}

type attributionActorReader interface {
	GetActor(context.Context, store.ActorOwnerRecord) (*ateapi.Actor, error)
}

func newActorAttributionHandler(st *store.Store, rt runtime.Runtime, project, dispatchProject string, tlsEnabled bool) (http.Handler, error) {
	audience := os.Getenv("LEGION_ACTOR_ATTRIBUTION_AUDIENCE")
	gateway := os.Getenv("LEGION_ACTOR_ATTRIBUTION_GATEWAY_PRINCIPAL")
	relay := os.Getenv("LEGION_ACTOR_ATTRIBUTION_RELAY_PRINCIPAL")
	if audience == "" && gateway == "" && relay == "" {
		return nil, nil
	}
	for _, value := range [...]string{audience, gateway, relay} {
		if value == "" || strings.ContainsAny(value, " \t\r\n") {
			return nil, errors.New("actor attribution requires the daemon's audience and two exact verifier principals")
		}
	}
	if gateway == relay {
		return nil, errors.New("actor attribution requires distinct gateway and relay verifier principals")
	}
	actors, ok := rt.(attributionActorReader)
	if !ok || !tlsEnabled {
		return nil, errors.New("actor attribution requires the actors runtime and the daemon TLS listener")
	}
	return api.NewActorAttribution(api.ActorAttributionOptions{
		Project: dispatchProject, Audience: audience, GatewayPrincipal: gateway, RelayPrincipal: relay,
		Lookup: actorAttributionLookup(project, st, actors.GetActor),
	}), nil
}

func actorAttributionLookup(project string, owners attributionOwnerStore, getActor func(context.Context, store.ActorOwnerRecord) (*ateapi.Actor, error)) func(context.Context, string) (api.ActorAttributionRecord, error) {
	return func(ctx context.Context, uid string) (api.ActorAttributionRecord, error) {
		var result api.ActorAttributionRecord
		owner, err := owners.ActorOwnerByUID(ctx, project, uid)
		if errors.Is(err, pgx.ErrNoRows) {
			return result, nil
		}
		if err != nil {
			return result, err
		}
		if owner.Key.Project != project || owner.ActorUID != uid || owner.IntendedState != "running" || owner.Phase != "" || owner.MaintenanceOperation != nil {
			return result, nil
		}
		actor, err := getActor(ctx, owner)
		if code := status.Code(err); code == codes.NotFound || code == codes.Aborted {
			return result, nil
		}
		if err != nil {
			return result, err
		}
		if actor.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
			return result, nil
		}
		switch owner.Key.Kind {
		case "controller":
			result.Controller = true
		case "issue":
			class, err := owners.GatewayClass(ctx, project, owner.Key.Key)
			if err != nil || !class.Recorded {
				return api.ActorAttributionRecord{}, err
			}
			result.Issue, result.High = owner.Key.Key, class.High
		default:
			return result, nil
		}
		// Fence both reads with the owner's revision. The live read alone cannot
		// tell whether this daemon has begun a transition or changed generation.
		latest, err := owners.ActorOwnerByUID(ctx, project, uid)
		if errors.Is(err, pgx.ErrNoRows) {
			return api.ActorAttributionRecord{}, nil
		}
		if err != nil {
			return api.ActorAttributionRecord{}, err
		}
		if latest.Key != owner.Key || latest.Revision != owner.Revision || latest.LauncherGeneration != owner.LauncherGeneration {
			return api.ActorAttributionRecord{}, nil
		}
		return result, nil
	}
}
