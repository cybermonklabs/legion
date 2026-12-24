package actors

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

type LauncherRegistrar interface {
	Register(context.Context, cipherclient.ActorRegistration) (cipherclient.ActorRegistrationResult, error)
	End(context.Context, cipherclient.ActorRegistration) error
}

// ActorBootstrap registers the guest key, then accepts only a live launcher proof.
type ActorBootstrap struct {
	Runtime             *Runtime
	Registrar           LauncherRegistrar
	DeleteToken         func(context.Context, store.ActorOwnerRecord, [32]byte) error
	Restart             func(context.Context, store.ActorOwnerKey, int64) error
	CredentialVerifier  *cipherclient.LauncherVerifier
	WorkerHTTPSURL      string
	Diagnostics         bool
	SessionFrontDoorURL string
	// The actor lifecycle lock is held while a role start waits for its
	// launcher. Enrollment must not wait on that lock to open the stream.
	bindingWrites sync.Mutex
}

func (b *ActorBootstrap) Install(listener *stream.Listener) error {
	if b.Runtime == nil || listener == nil || b.Registrar == nil || b.DeleteToken == nil || b.Restart == nil || b.CredentialVerifier == nil || b.WorkerHTTPSURL == "" || b.SessionFrontDoorURL == "" {
		return errors.New("actor bootstrap requires its real registrar, owner proof, volume cleanup, session front door and fenced restart")
	}
	if err := listener.SetActorBootstrap(b.Register); err != nil {
		return err
	}
	b.Runtime.bootstrap = b
	b.Runtime.opts.ResolveLauncher = b.ResolveLauncher
	b.Runtime.opts.PrepareRole = b.PrepareRole
	listener.SetLauncherResolver(b.Runtime.LauncherResolver())
	return nil
}

func (b *ActorBootstrap) Register(ctx context.Context, frame shimwire.ActorBootstrap) (shimwire.ActorBootstrapAck, error) {
	var ack shimwire.ActorBootstrapAck
	if err := frame.Validate(); err != nil {
		return ack, store.ErrActorBootstrapRefused
	}
	if b.Registrar == nil || b.DeleteToken == nil || b.Restart == nil {
		return ack, errors.New("actor bootstrap lacks its registrar, token Job or fenced restart")
	}
	r := b.Runtime
	owner, err := r.store.ActorOwnerByUID(ctx, r.project, frame.ActorUID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ack, store.ErrActorBootstrapRefused
	}
	if err != nil {
		return ack, err
	}
	var replay bool
	b.bindingWrites.Lock()
	err = func() error {
		defer b.bindingWrites.Unlock()
		var use store.ActorBootstrapUse
		if err := r.UpdateActorOwner(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var first bool
			var err error
			use, first, err = store.ConsumeActorBootstrap(ctx, tx, owner.Key, frame.ActorUID, sha256.Sum256([]byte(frame.StartToken)), frame.Thumbprint)
			replay = !first
			return err
		}); err != nil {
			return err
		}
		if replay {
			r.launchers.fence(use.ActorUID, use.Generation)
			r.log.Error("actor launcher start token was used again", "actor_uid", use.ActorUID, "launcher_generation", use.Generation)
			return nil
		}
		registered, err := b.Registrar.Register(ctx, cipherclient.ActorRegistration{Kind: "launcher", ActorUID: use.ActorUID, Generation: use.Generation, Thumbprint: use.Thumbprint})
		if err != nil {
			return err
		}
		if registered.Owner != "legion-"+owner.Key.Project {
			return errors.New("Cipher registered the launcher under another owner")
		}
		if err := b.DeleteToken(ctx, owner, use.Hash); err != nil {
			return err
		}
		if err := b.changeUse(ctx, use, store.ActorBootstrapRegistered, registered.ID); err != nil {
			return err
		}
		ack = shimwire.ActorBootstrapAck{BindingID: registered.ID, LauncherGeneration: use.Generation}
		return nil
	}()
	if err == nil && replay {
		_, err := b.endPending(ctx, owner.Key)
		return ack, errors.Join(store.ErrActorBootstrapRefused, err)
	}
	return ack, err
}

func (b *ActorBootstrap) changeUse(ctx context.Context, use store.ActorBootstrapUse, state, bindingID string) error {
	return b.Runtime.UpdateActorOwner(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.ChangeActorBootstrapUse(ctx, tx, use, state, bindingID)
	})
}

// Reconcile keeps a revoked generation fenced even when Cipher or the worker
// cannot confirm its end during the original request.
func (b *ActorBootstrap) Reconcile(ctx context.Context, key store.ActorOwnerKey) error {
	ended, err := b.endPending(ctx, key)
	if err != nil {
		return err
	}
	for _, use := range ended {
		if err := b.Restart(ctx, key, use.Generation); err != nil {
			return err
		}
		if err := b.changeUse(ctx, use, store.ActorBootstrapReset, ""); err != nil && !errors.Is(err, store.ErrActorOwnerChanged) {
			return err
		}
	}
	return nil
}

func (b *ActorBootstrap) endPending(ctx context.Context, key store.ActorOwnerKey) ([]store.ActorBootstrapUse, error) {
	b.bindingWrites.Lock()
	defer b.bindingWrites.Unlock()
	pending, err := b.Runtime.store.PendingActorBootstraps(ctx, key)
	if err != nil {
		return nil, err
	}
	for i := range pending {
		use := &pending[i]
		if use.State != store.ActorBootstrapRevoking {
			continue
		}
		if err := b.Registrar.End(ctx, cipherclient.ActorRegistration{Kind: "launcher", ActorUID: use.ActorUID, Generation: use.Generation}); err != nil {
			return nil, err
		}
		if err := b.changeUse(ctx, *use, store.ActorBootstrapEnded, ""); err != nil {
			return nil, err
		}
		use.State = store.ActorBootstrapEnded
	}
	return pending, nil
}

func (b *ActorBootstrap) ResolveLauncher(ctx context.Context, hello shimwire.LauncherHello) (store.ActorOwnerRecord, error) {
	var zero store.ActorOwnerRecord
	r := b.Runtime
	if hello.Proof == "" || b.CredentialVerifier == nil {
		return zero, store.ErrActorBootstrapRefused
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, b.WorkerHTTPSURL, nil)
	if err != nil {
		return zero, err
	}
	request.Header.Set("Authorization", "DPoP "+hello.Token)
	request.Header.Set("DPoP", hello.Proof)
	identity, err := b.CredentialVerifier.Verify(ctx, request)
	if err != nil {
		return zero, err
	}
	if identity.Kind != "launcher" || identity.ActorUID != hello.PodUID || identity.Owner != "legion-"+r.project ||
		identity.Generation <= 0 || identity.Thumbprint == "" {
		return zero, store.ErrActorBootstrapRefused
	}
	owner, err := r.store.ActorOwnerByUID(ctx, r.project, identity.ActorUID)
	if err != nil {
		return zero, err
	}
	if owner.IntendedState == "deleted" || owner.ActorName != hello.Sandbox || owner.LauncherGeneration != identity.Generation {
		return zero, store.ErrActorBootstrapRefused
	}
	_, bound, err := r.store.ActorLauncherBinding(ctx, identity.ActorUID, identity.Generation)
	if err != nil {
		return zero, fmt.Errorf("cannot read live launcher binding: %w", err)
	}
	if identity.Thumbprint != bound {
		return zero, store.ErrActorBootstrapRefused
	}
	return owner, nil
}
