package actors

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"golang.org/x/oauth2"
	"google.golang.org/api/idtoken"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/oauth"
	"google.golang.org/grpc/status"
)

// DialControl uses the daemon's Application Default Credentials to get an ID
// token for the configured service audience. Neither the token nor its source
// is passed to the actor.
func DialControl(ctx context.Context, address, audience string) (ateapi.ControlClient, *grpc.ClientConn, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, nil, errors.New("the Agent Substrate API address must be an HTTPS origin")
	}
	if audience == "" {
		audience = u.Scheme + "://" + u.Host
	}
	source, err := idtoken.NewTokenSource(ctx, audience)
	if err != nil {
		return nil, nil, fmt.Errorf("prepare the daemon's Agent Substrate identity: %w", err)
	}
	target := u.Host
	if u.Port() == "" {
		target += ":443"
	}
	conn, err := grpc.NewClient("dns:///"+target,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()})),
		grpc.WithPerRPCCredentials(oauth.TokenSource{TokenSource: oauth2.ReuseTokenSource(nil, source)}))
	if err != nil {
		return nil, nil, err
	}
	return ateapi.NewControlClient(conn), conn, nil
}

func (r *Runtime) ref(row store.ActorOwnerRecord, requireUID bool) (*ateapi.ObjectRef, error) {
	if row.Key.Project != r.project || row.Atespace != r.atespace || row.ActorName == "" || (requireUID && row.ActorUID == "") {
		return nil, errors.New("actor owner record does not identify a held actor in this project")
	}
	return &ateapi.ObjectRef{Atespace: row.Atespace, Name: row.ActorName}, nil
}

func (r *Runtime) GetActor(ctx context.Context, row store.ActorOwnerRecord) (*ateapi.Actor, error) {
	ref, err := r.ref(row, true)
	if err != nil {
		return nil, err
	}
	actor, err := r.client.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		return nil, err
	}
	m := actor.GetMetadata()
	if m.GetUid() != row.ActorUID || m.GetAtespace() != ref.Atespace || m.GetName() != ref.Name {
		return nil, status.Error(codes.Aborted, "Agent Substrate returned a different actor than the owner holds")
	}
	return actor, nil
}

// Lifecycle calls outlive the initiating request; their already-recorded phase
// remains for reconciliation if the RPC fails or its bounded attempt expires.
func lifecycleContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(20 * time.Minute)
	if earlier, ok := ctx.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

func (r *Runtime) SuspendActor(ctx context.Context, row store.ActorOwnerRecord) error {
	ref, err := r.ref(row, true)
	if err != nil {
		return err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	_, err = r.client.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: ref,
		Options: &ateapi.SuspendOptions{Uid: row.ActorUID, Mode: ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS}})
	return err
}

func (r *Runtime) ResumeActor(ctx context.Context, row store.ActorOwnerRecord) error {
	ref, err := r.ref(row, true)
	if err != nil {
		return err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	_, err = r.client.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref, Options: &ateapi.ResumeActorRequest_Options{Uid: row.ActorUID}})
	return err
}

func (r *Runtime) RevertActor(ctx context.Context, row store.ActorOwnerRecord) error {
	ref, err := r.ref(row, true)
	if err != nil {
		return err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	_, err = r.client.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: ref, Options: &ateapi.RevertActorRequest_Options{Uid: row.ActorUID}})
	return err
}

func (r *Runtime) UpdateActor(ctx context.Context, row store.ActorOwnerRecord, actor *ateapi.Actor) (*ateapi.Actor, error) {
	ref, err := r.ref(row, true)
	if err != nil {
		return nil, err
	}
	m := actor.GetMetadata()
	if m.GetUid() != row.ActorUID || m.GetAtespace() != ref.Atespace || m.GetName() != ref.Name || m.GetVersion() == 0 {
		return nil, errors.New("actor update does not carry the held UID and a version")
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	return r.client.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: actor})
}

func (r *Runtime) deleteActor(ctx context.Context, row store.ActorOwnerRecord) error {
	ref, err := r.ref(row, true)
	if err != nil {
		return err
	}
	ctx, cancel := lifecycleContext(ctx)
	defer cancel()
	_, err = r.client.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: ref, Options: &ateapi.DeleteOptions{Uid: row.ActorUID}})
	if status.Code(err) == codes.NotFound {
		return nil
	}
	return err
}
