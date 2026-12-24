package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const actorStoreCheckExecutable = "/opt/legion/pi-envoy/bin/omp-session-store-check"

func (m *manager) actorStoreCheck(ctx context.Context, allowed bool, request shimwire.ActorStoreCheck) shimwire.ActorDiagnosticResult {
	result := shimwire.ActorDiagnosticResult{ID: request.ID}
	if m.actor == nil || m.cfg.actorClient == nil || !allowed {
		result.Error = "actor store diagnostics are disabled"
		return result
	}
	if err := m.runActorStoreCheck(ctx, request); err != nil {
		result.Error = err.Error()
	}
	return result
}

func (m *manager) runActorStoreCheck(ctx context.Context, request shimwire.ActorStoreCheck) error {
	if request.ID == "" || request.Session == "" || !strings.HasPrefix(request.FrontDoor, "https://") || len(request.Arguments) > 64 {
		return errors.New("invalid actor store check")
	}
	for _, arg := range request.Arguments {
		if len(arg) > 4096 || arg == "--session" || strings.HasPrefix(arg, "--session=") {
			return errors.New("the owner supplies the diagnostic session")
		}
	}
	m.mu.Lock()
	busy := m.child != nil
	m.mu.Unlock()
	if busy && !request.Launcher {
		return errors.New("store check requires a stopped role")
	}
	dir, err := os.MkdirTemp(m.private, "actor-store-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var token, keyPath string
	if request.Launcher {
		cred, err := m.cfg.actorClient.credential.Token(ctx)
		if err != nil {
			return err
		}
		token = cred.AccessToken
		keyPath = filepath.Join(m.cfg.cover().ActorKeys, "launcher", cipherclient.RoleKeyFile)
	} else {
		b := request.Binding
		if b == nil || b.Session != request.Session {
			return errors.New("missing registered role identity for store check")
		}
		keys, err := actorRoleKeyDir(m.cfg.cover().ActorKeys, m.role)
		if err != nil {
			return err
		}
		key, err := actorRoleKey(keys)
		if err != nil {
			return err
		}
		client, err := cipherclient.NewActorRole(cipherclient.ActorRoleConfig{BindingID: b.ID, Owner: b.Owner, Generation: b.Generation, Key: key,
			BrokerURL: cipheraddr.New(os.Getenv(cipherclient.BrokerURLVar)), HTTP: cipherclient.HTTPClient()})
		if err != nil {
			return err
		}
		cred, err := client.Token(ctx)
		if err != nil {
			return err
		}
		token = cred.AccessToken
		keyPath = filepath.Join(keys, cipherclient.RoleKeyFile)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := writeActorPrivateFile(dir, tokenFile, []byte(token+"\n")); err != nil {
		return err
	}
	args := append(append(make([]string, 0, len(request.Arguments)+2), request.Arguments...), "--session", request.Session)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, actorStoreCheckExecutable, args...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "OMP_SESSION_FRONT_DOOR_URL=" + request.FrontDoor,
		"DISPATCH_BROKER_TOKEN_FILE=" + tokenFile, "DISPATCH_BROKER_DPOP_KEY_FILE=" + keyPath,
		"OMP_SESSION_HOLDER_FILE=" + filepath.Join(dir, "holder")}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = io.Discard
	pid, err := m.guard.start(cmd)
	if err != nil {
		return err
	}
	defer m.guard.done(pid)
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 4096), 65536)
	for lines.Scan() {
		data := lines.Bytes()
		if json.Valid(data) && !strings.Contains(string(data), token) && !strings.Contains(string(data), "PRIVATE KEY") {
			m.logf("%s", data)
		}
	}
	if lines.Err() != nil {
		_ = cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil || lines.Err() != nil {
		return errors.New("actor store check failed; see its diagnostic lines")
	}
	return nil
}

func (m *manager) actorRoleRebind(ctx context.Context, allowed bool, request shimwire.ActorRoleRebind) shimwire.ActorDiagnosticResult {
	result := shimwire.ActorDiagnosticResult{ID: request.ID}
	if m.actor == nil || !allowed {
		result.Error = "actor store diagnostics are disabled"
		return result
	}
	m.mu.Lock()
	active := m.child
	m.mu.Unlock()
	if active == nil || active.generation != request.ProcessGeneration || active.actorCredential == nil {
		result.Error = "role generation is not the diagnostic target"
		return result
	}
	cred := active.actorCredential
	cred.once.Lock()
	if request.Binding.Owner != cred.cfg.Owner || request.Binding.Session != cred.session || request.Binding.Generation < cred.cfg.Generation || request.Binding.ID == "" {
		cred.once.Unlock()
		result.Error = "role binding does not name this live session and a fresh generation"
		return result
	}
	cred.cfg.BindingID, cred.cfg.Generation = request.Binding.ID, request.Binding.Generation
	cred.once.Unlock()
	if err := cred.refresh(ctx); err != nil {
		result.Error = "the new role token has not been installed"
	}
	return result
}
