package actors

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// PrepareRole runs with the actor's operation lock held, but only after the
// role's launcher has authenticated. The launcher supplies only a thumbprint;
// it does not choose the role, session, generation or grant being registered.
func (b *ActorBootstrap) PrepareRole(ctx context.Context, owner store.ActorOwnerRecord, spec runtime.SpawnSpec, start *shimwire.LauncherStart) error {
	if owner.ActorUID == "" || owner.LauncherGeneration <= 0 || owner.Key.Project != spec.Project || start.Generation != spec.Generation ||
		spec.Generation == 0 || spec.Generation > math.MaxInt64 {
		return errors.New("role preparation did not identify the held actor generation")
	}
	if _, _, err := b.Runtime.store.ActorLauncherBinding(ctx, owner.ActorUID, owner.LauncherGeneration); err != nil {
		return fmt.Errorf("look up the held launcher binding: %w", err)
	}
	prior, err := b.Runtime.store.ActorRoleBinding(ctx, owner.ActorUID, string(spec.Role))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if runtime.Of(spec.Backend) == runtime.BackendOmp {
		start.Env = append(slices.DeleteFunc(start.Env, func(entry string) bool {
			return strings.HasPrefix(entry, "OMP_SESSION_FRONT_DOOR_URL=")
		}), "OMP_SESSION_FRONT_DOOR_URL="+b.SessionFrontDoorURL)
	}
	session, err := actorRoleSession(owner, spec, start, prior.Session)
	if err != nil {
		return err
	}
	if prior.LauncherGeneration == owner.LauncherGeneration && prior.ProcessGeneration == int64(spec.Generation) {
		if prior.Session != session {
			return errors.New("role start retry selected another session")
		}
		start.ActorBinding = roleBindingFrame(owner, prior)
		return nil
	}
	if prior.ProcessGeneration > int64(spec.Generation) || prior.BindingGeneration == math.MaxInt64 {
		return errors.New("role start belongs to a superseded generation")
	}
	launcher, err := b.Runtime.Launcher(ctx, owner)
	if err != nil {
		return err
	}
	link, err := launcher.wait(ctx, spec.Role)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("role-key-%d", spec.Generation)
	frame, err := link.ask(ctx, responseKey(shimwire.LauncherRoleKeyResult{ID: id}), shimwire.LauncherRoleKey{ID: id, Generation: spec.Generation})
	if err != nil {
		return err
	}
	key, ok := frame.(shimwire.LauncherRoleKeyResult)
	if !ok || key.Error != "" {
		return errors.New("launcher did not prepare the role key")
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(key.Thumbprint)
	if err != nil || len(digest) != 32 {
		return errors.New("launcher did not present the role key thumbprint")
	}
	next := store.ActorRoleBinding{ActorUID: owner.ActorUID, Role: string(spec.Role), Session: session,
		Thumbprint: key.Thumbprint, LauncherGeneration: owner.LauncherGeneration,
		ProcessGeneration: int64(spec.Generation), BindingGeneration: prior.BindingGeneration + 1}
	next, err = b.registerRole(ctx, owner, prior, next)
	if err != nil {
		return err
	}
	start.ActorBinding = roleBindingFrame(owner, next)
	return nil
}

func roleBindingFrame(owner store.ActorOwnerRecord, row store.ActorRoleBinding) *shimwire.LauncherActorBinding {
	return &shimwire.LauncherActorBinding{ID: row.BindingID, Owner: "legion-" + owner.Key.Project, Session: row.Session, Generation: row.BindingGeneration}
}

func (b *ActorBootstrap) registerRole(ctx context.Context, owner store.ActorOwnerRecord, prior, next store.ActorRoleBinding) (store.ActorRoleBinding, error) {
	result, err := b.Registrar.Register(ctx, cipherclient.ActorRegistration{Kind: "role", ActorUID: next.ActorUID, Generation: next.BindingGeneration,
		Thumbprint: next.Thumbprint, Session: next.Session, Role: next.Role, LauncherGeneration: next.LauncherGeneration})
	if err != nil {
		return next, err
	}
	if result.Owner != "legion-"+owner.Key.Project {
		return next, errors.New("Cipher registered the role under another owner")
	}
	next.BindingID = result.ID
	return next, b.Runtime.store.PutActorRoleBinding(ctx, owner, prior, next)
}

func actorRoleSession(owner store.ActorOwnerRecord, spec runtime.SpawnSpec, start *shimwire.LauncherStart, prior string) (string, error) {
	if runtime.Of(spec.Backend) == runtime.BackendClaude {
		session := shimwire.EnvValue(start.Env, claudelaunch.SessionVariable)
		if !claudelaunch.IsSessionID(session) {
			return "", errors.New("the Claude role launch did not name its session")
		}
		if prior != "" && prior != session && spec.ResumeSessionID == "" && spec.ResumeSession == "" && spec.ResumeSessionFile == "" {
			for i, arg := range start.Argv {
				if arg == session {
					start.Argv[i] = prior
				}
			}
			for i, entry := range start.Env {
				if strings.HasPrefix(entry, claudelaunch.SessionVariable+"=") {
					start.Env[i] = claudelaunch.SessionVariable + "=" + prior
				}
			}
			session = prior
		}
		return session, nil
	}
	if runtime.Of(spec.Backend) != runtime.BackendOmp {
		return "", errors.New("the actor role backend did not name a session")
	}
	session := spec.ResumeSessionID
	if session == "" {
		session = spec.ResumeSession
	}
	if session == "" && spec.ResumeSessionFile != "" {
		return "", errors.New("actor Oh My Pi recovery requires the stored session ID")
	}
	if session == "" {
		session = prior
	}
	if session == "" {
		session = uuid.NewSHA1(uuid.NameSpaceOID, []byte(owner.ActorUID+"/"+string(spec.Role))).String()
	}
	if _, err := uuid.Parse(session); err != nil {
		return "", errors.New("the Oh My Pi role launch did not name a valid session ID")
	}
	// The provider looks up the session at the front door, not through the
	// legacy local database lookup. No filesystem path can select an actor row.
	start.ResumeFile, start.ResumeSession = "", ""
	args := start.Argv[:0]
	for i := 0; i < len(start.Argv); i++ {
		switch arg := start.Argv[i]; {
		case arg == "--resume":
			i++
		case arg == "--resume-in-cwd" || strings.HasPrefix(arg, "--resume="):
		default:
			args = append(args, arg)
		}
	}
	start.Argv = append(args, "--session-id", session)
	return session, nil
}
