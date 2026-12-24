package launcher

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

type actorLauncherClient struct {
	dial       transport.Dial
	credential *cipherclient.Client
	proof      http.RoundTripper
}

func openActorLauncher(ctx context.Context, cfg Config) (*actorLauncherClient, error) {
	if cfg.Workspace == "" || cfg.PodUID == "" || !strings.HasPrefix(cfg.Connect, "wss://") {
		return nil, errors.New("actor launcher needs its volume, actor UID and WSS worker endpoint")
	}
	dial, err := transport.NewDial("wss", os.Getenv(transport.CAFileEnv))
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cfg.Workspace, ".legion", "keys", "launcher")
	prior, err := readActorLauncherBinding(dir, cfg.PodUID)
	if err != nil {
		return nil, err
	}
	renewal := cipheraddr.New(os.Getenv(cipherclient.BrokerURLVar))
	if prior.BindingID != "" {
		key, err := actorRoleKey(dir)
		if err != nil {
			return nil, err
		}
		broker, err := cipherclient.NewActorRole(cipherclient.ActorRoleConfig{
			BrokerURL: renewal, Key: key, HTTP: cipherclient.HTTPClient(), BindingID: prior.BindingID, Owner: prior.Owner, Generation: prior.Generation,
		})
		if err != nil {
			return nil, err
		}
		if _, err := broker.Token(ctx); err == nil {
			return &actorLauncherClient{dial: dial, credential: broker, proof: cipherclient.NewDPoPTransport(key, launcherProofSink{})}, nil
		} else if refused := new(cipherclient.RefusedError); !errors.As(err, &refused) || !refused.Permanent() {
			return nil, err
		}
	}
	// The owner writes the token only after Substrate mounts the volume.
	startToken, err := waitActorStartToken(ctx, cfg.Workspace, prior.TokenHash)
	if err != nil {
		return nil, err
	}
	key, err := rotateActorLauncherKey(dir)
	if err != nil {
		return nil, err
	}
	broker, err := cipherclient.NewActorBootstrap(cipherclient.ActorBootstrapConfig{
		BrokerURL:  cipheraddr.New(os.Getenv("LEGION_ACTOR_BOOTSTRAP_URL")),
		RenewalURL: renewal,
		Key:        key, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	req, err := actorBootstrapFrame(cfg.PodUID, startToken, key)
	if err != nil {
		return nil, err
	}
	pending := actorLauncherBinding{ActorUID: cfg.PodUID, TokenHash: tokenHash(startToken)}
	if err := saveActorLauncherBinding(dir, pending); err != nil {
		return nil, err
	}
	ack, err := bootstrapLauncherOnce(ctx, dial, cfg.Connect, req)
	if err != nil {
		return nil, err
	}
	token, err := broker.Token(ctx)
	if err != nil {
		return nil, err
	}
	if token.BindingID != ack.BindingID || token.BindingGeneration != ack.LauncherGeneration {
		return nil, errors.New("Cipher returned a different launcher binding")
	}
	pending.BindingID, pending.Owner, pending.Generation = token.BindingID, token.Owner, token.BindingGeneration
	if err := saveActorLauncherBinding(dir, pending); err != nil {
		return nil, err
	}
	return &actorLauncherClient{dial: dial, credential: broker, proof: cipherclient.NewDPoPTransport(key, launcherProofSink{})}, nil
}

type actorLauncherBinding struct {
	ActorUID   string `json:"actor_uid"`
	TokenHash  string `json:"start_token_hash"`
	BindingID  string `json:"binding_id,omitempty"`
	Owner      string `json:"owner,omitempty"`
	Generation int64  `json:"generation,omitempty"`
}

func readActorLauncherBinding(dir, uid string) (actorLauncherBinding, error) {
	var state actorLauncherBinding
	data, err := os.ReadFile(filepath.Join(dir, "binding.json"))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal(data, &state); err != nil || state.ActorUID != uid || state.TokenHash == "" {
		return state, errors.New("persisted launcher binding does not belong to this actor")
	}
	return state, nil
}

func saveActorLauncherBinding(dir string, state actorLauncherBinding) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return writeActorPrivateFile(dir, filepath.Join(dir, "binding.json"), data)
}

func tokenHash(token string) string {
	digest := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func actorLauncherKey(dir string) (*ecdsa.PrivateKey, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, cipherclient.RoleKeyFile)
	info, err := os.Lstat(name)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return nil, errors.New("launcher key is not a private regular file")
		}
		return cipherclient.MachineKey(func(name string) string {
			if name == cipherclient.KeyDirVar {
				return dir
			}
			return ""
		})
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return rotateActorLauncherKey(dir)
}

func rotateActorLauncherKey(dir string) (*ecdsa.PrivateKey, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, cipherclient.RoleKeyFile)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	if err := writeActorPrivateFile(dir, name, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded})); err != nil {
		return nil, err
	}
	return key, nil
}

func writeActorPrivateFile(dir, name string, body []byte) error {
	f, err := os.CreateTemp(dir, ".credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func actorBootstrapFrame(uid, token string, key *ecdsa.PrivateKey) (shimwire.ActorBootstrap, error) {
	f := shimwire.ActorBootstrap{ActorUID: uid, StartToken: token}
	digest, err := (jose.JSONWebKey{Key: &key.PublicKey}).Thumbprint(crypto.SHA256)
	if err != nil {
		return f, err
	}
	f.Thumbprint = base64.RawURLEncoding.EncodeToString(digest)
	return f, f.Validate()
}

func waitActorStartToken(ctx context.Context, volume, tried string) (string, error) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		raw, err := os.ReadFile(filepath.Join(volume, ".legion", "start-token"))
		if err == nil {
			if token := strings.TrimSpace(string(raw)); tokenHash(token) != tried {
				return token, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-tick.C:
		}
	}
}

func bootstrapLauncherOnce(ctx context.Context, dial transport.Dial, address string, f shimwire.ActorBootstrap) (shimwire.ActorBootstrapAck, error) {
	var zero shimwire.ActorBootstrapAck
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	conn, err := dial(ctx, address)
	if err != nil {
		return zero, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := shimwire.NewWriter(conn).WriteFrame(f); err != nil {
		return zero, errors.New("launcher bootstrap send was not confirmed")
	}
	frame, err := readFrame(shimwire.NewReader(conn))
	ack, ok := frame.(shimwire.ActorBootstrapAck)
	if err != nil || !ok || ack.BindingID == "" || ack.LauncherGeneration <= 0 {
		return zero, errors.New("daemon did not acknowledge launcher bootstrap")
	}
	return ack, nil
}

// Use Cipher's resource proof transport to sign the worker endpoint, without
// making a second HTTP request or exposing the key to the application layer.
type launcherProofSink struct{}

func (launcherProofSink) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNoContent, Header: req.Header.Clone(), Body: http.NoBody, Request: req}, nil
}

func (c *actorLauncherClient) authorization(ctx context.Context, address string) (token, proof string, err error) {
	held, err := c.credential.Token(ctx)
	if err != nil {
		return "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+strings.TrimPrefix(address, "wss://"), nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "DPoP "+held.AccessToken)
	resp, err := c.proof.RoundTrip(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	proof = resp.Header.Get("DPoP")
	if proof == "" {
		return "", "", errors.New("Cipher did not sign the worker connection")
	}
	return held.AccessToken, proof, nil
}
