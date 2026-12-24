package launcher

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func actorRoleKeyDir(root, role string) (string, error) {
	if role == "" || role == "." || role == ".." || role == "launcher" || strings.ContainsAny(role, "/\\") {
		return "", errors.New("role does not name its own actor key directory")
	}
	dir := filepath.Join(root, role)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("role actor key directory is not private")
	}
	return dir, nil
}

func actorRoleKey(dir string) (*ecdsa.PrivateKey, error) {
	info, err := os.Lstat(filepath.Join(dir, cipherclient.RoleKeyFile))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("the namespace has not made a private actor role key")
	}
	return cipherclient.MachineKey(func(name string) string {
		if name == cipherclient.KeyDirVar {
			return dir
		}
		return ""
	})
}

func (m *manager) acquireRoleKey(ctx context.Context, req shimwire.LauncherRoleKey) (reply shimwire.LauncherRoleKeyResult) {
	reply.ID = req.ID
	if req.ID == "" || req.Generation == 0 || m.actor == nil {
		reply.Error = "role key request requires an authenticated actor launcher and generation"
		return reply
	}
	if err := m.prepareRoleKey(ctx, req.Generation, &reply); err != nil {
		reply.Error = err.Error()
	}
	return reply
}

func (m *manager) prepareRoleKey(ctx context.Context, generation uint64, reply *shimwire.LauncherRoleKeyResult) error {
	m.mu.Lock()
	running := m.child != nil
	fenced := m.transitionID != "" || m.freezerErr != nil
	m.mu.Unlock()
	if running || fenced {
		return errors.New("role key preparation requires no running or frozen role")
	}
	cover := m.cfg.cover()
	dir, err := actorRoleKeyDir(cover.ActorKeys, m.role)
	if err != nil {
		return err
	}
	key, err := actorRoleKey(dir)
	if err != nil {
		p, err := newRoleProcess(RoleInitConfig{RoleCover: cover, Role: m.role, Generation: generation, Actor: true, ActorKeyOnly: true}, os.Environ(), io.Discard, m.stderr)
		if err != nil {
			return err
		}
		defer p.closeUnstarted()
		pid, err := m.guard.start(p.cmd)
		if err != nil {
			return err
		}
		defer m.guard.done(pid)
		_ = p.write.Close()
		cancel := context.AfterFunc(ctx, func() { _ = p.cmd.Process.Kill() })
		defer cancel()
		if err := p.cmd.Wait(); err != nil {
			return fmt.Errorf("role namespace key setup: %w", err)
		}
	}
	key, err = actorRoleKey(dir)
	if err != nil {
		return err
	}
	thumb, err := (jose.JSONWebKey{Key: &key.PublicKey}).Thumbprint(crypto.SHA256)
	if err != nil {
		return err
	}
	reply.Thumbprint = base64.RawURLEncoding.EncodeToString(thumb)
	return nil
}

const actorRoleTokenName = "cipher-role-token"
const actorHolderDir = "omp-session"

type actorRoleCredential struct {
	cfg          cipherclient.ActorRoleConfig
	dir          string
	session      string
	once         sync.Mutex
	latestExpiry time.Time
	cancel       context.CancelFunc
}

func (m *manager) installActorRole(ctx context.Context, frame shimwire.LauncherStart, dir string, env []string) (*actorRoleCredential, []string, error) {
	binding := frame.ActorBinding
	if m.actor == nil {
		if binding != nil {
			return nil, nil, errors.New("actor role credential sent to a Kubernetes launcher")
		}
		return nil, env, nil
	}
	if binding == nil || binding.Session == "" || binding.ID == "" || binding.Owner == "" || binding.Generation <= 0 {
		return nil, nil, errors.New("actor role has no registrar-confirmed binding")
	}
	cover := m.cfg.cover()
	keyDir, err := actorRoleKeyDir(cover.ActorKeys, m.role)
	if err != nil {
		return nil, nil, err
	}
	key, err := actorRoleKey(keyDir)
	if err != nil {
		return nil, nil, err
	}
	role := &actorRoleCredential{dir: dir, session: binding.Session, cfg: cipherclient.ActorRoleConfig{
		BrokerURL: cipheraddr.New(os.Getenv(cipherclient.BrokerURLVar)), Key: key, HTTP: cipherclient.HTTPClient(),
		BindingID: binding.ID, Owner: binding.Owner, Generation: binding.Generation,
	}}
	if err := role.refresh(ctx); err != nil {
		return nil, nil, err
	}
	guestDir := shimwire.GenerationDir(frame.Generation)
	settings := []string{
		"DISPATCH_BROKER_TOKEN_FILE=" + filepath.Join(guestDir, actorRoleTokenName),
		"DISPATCH_BROKER_DPOP_KEY_FILE=" + filepath.Join(cover.ActorKeys, cipherclient.RoleKeyFile),
		"AGENT_SECRETS_KEY_DIR=" + cover.ActorKeys,
		"AGENT_SECRETS_SESSION=" + binding.Session,
	}
	if frame.AgentExecutable != "" {
		frontDoor := shimwire.EnvValue(env, "OMP_SESSION_FRONT_DOOR_URL")
		url, err := url.Parse(frontDoor)
		if err != nil || url.Scheme != "https" || url.Hostname() == "" || url.User != nil {
			return nil, nil, errors.New("actor Oh My Pi needs its HTTPS session front door")
		}
		holder := filepath.Join(dir, actorHolderDir)
		if err := os.MkdirAll(holder, 0700); err != nil {
			return nil, nil, err
		}
		settings = append(settings, "OMP_SESSION_STORAGE=module", "OMP_SESSION_STORAGE_MODULE=/opt/legion/pi-envoy/dist/session-front-door.js",
			"OMP_SESSION_HOLDER_FILE="+filepath.Join(guestDir, actorHolderDir, "holder"))
	}
	return role, mergeEnv(env, settings), nil
}

func (r *actorRoleCredential) refresh(ctx context.Context) error {
	r.once.Lock()
	defer r.once.Unlock()
	client, err := cipherclient.NewActorRole(r.cfg)
	if err != nil {
		return err
	}
	token, err := client.Token(ctx)
	if err != nil {
		return err
	}
	if err := writeActorPrivateFile(r.dir, filepath.Join(r.dir, actorRoleTokenName), []byte(token.AccessToken+"\n")); err != nil {
		return err
	}
	r.latestExpiry = token.Expiry
	return nil
}

func (r *actorRoleCredential) run(ctx context.Context, report func(string, ...any)) {
	for {
		r.once.Lock()
		left := time.Until(r.latestExpiry)
		r.once.Unlock()
		delay := max(time.Second, left/2)
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := r.refresh(call)
		cancel()
		if err != nil && ctx.Err() == nil {
			report("launcher: actor role credential did not renew: %v", err)
		}
	}
}
