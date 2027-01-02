//go:build unix

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const besideMachine = "example-hub"

type besideStand struct {
	*pathStand
	listener *listenertest.Listener
	token    string
	program  string
}

func deployedListener(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../envoy82")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "listener-82")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", out, "./cmd/listener")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if said, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the listener of 82.0.0: %v\n%s", err, said)
	}
	return out
}

func newBesideStand(t *testing.T) *besideStand {
	t.Helper()
	adminSeed, adminKey := testnats.User(t)
	listenerSeed, listenerKey := testnats.User(t)
	grant := natsgrant.Listener(besideMachine, natslayout.StoreAccountWords())
	programDir, err := filepath.Abs("../envoy-agent")
	if err != nil {
		t.Fatal(err)
	}
	s := &besideStand{token: id.New(), program: cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-agent", Dir: programDir})}
	s.pathStand = newPathStandOn(t, storetest.URL(t), deployedTimesBuild(),
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: listenerKey, Publish: grant.Publish, Subscribe: grant.Subscribe})
	bustest.ProvisionURL(t, s.hub, 1, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	s.start(t, []string{})
	s.listener = listenertest.Start(t, listenertest.Options{
		Binary: deployedListener(t), NATSURL: s.hub, MachineID: besideMachine, Token: s.token, PublicURL: true, Unprovisioned: true,
		Env: []string{
			bus.NkeySeedEnvVar + "=" + listenerSeed,
			"ENVOY_AGENT_SECRETS_URL=http://" + s.brokers[0].Addr,
			"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + besideFile(t, accountToken(t, s.cluster, s.key, listenerAccount)),
		},
	})
	s.listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", s.listener.Output.String())
		}
	})
	return s
}

func besideFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (s *besideStand) call(t *testing.T, method, path string, body any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), method, s.listener.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answer)
}

type besideRun struct {
	*cmdtest.Process
	launcher *fakeLauncher
	session  string
	env      map[string]string
}

func (s *besideStand) run(t *testing.T, session, podToken string) *besideRun {
	t.Helper()
	launcher := startFakeLauncher(t)
	launcher.session = session
	r := &besideRun{launcher: launcher, session: session, env: map[string]string{
		legionacp.SocketVariable:         launcher.listen(),
		"AGENT_ACP_STATE_DIR":            t.TempDir(),
		"ENVOY_URL":                      s.listener.URL,
		"ENVOY_NATS_URL":                 s.hub,
		"ENVOY_SESSION_TITLE":            "the program beside",
		cipherclient.BrokerURLVar:        "http://" + s.brokers[0].Addr,
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: besideFile(t, podToken),
		cipherclient.KeyDirVar:           besideKeyDir(t),
	}}
	cmd := exec.Command(s.program)
	cmd.Dir = t.TempDir()
	for name, value := range r.env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	r.Process = cmdtest.Start(t, "envoy-agent of "+session, cmd)
	return r
}

func (r *besideRun) thumbprint(t *testing.T) string {
	t.Helper()
	key, err := cipherclient.MachineKey(func(name string) string { return r.env[name] })
	if err != nil {
		t.Fatal(err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return thumbprint
}

func (r *besideRun) holds(text string) bool {
	r.launcher.mu.Lock()
	defer r.launcher.mu.Unlock()
	for _, one := range r.launcher.texts {
		if strings.Contains(one, text) {
			return true
		}
	}
	return false
}

func (s *besideStand) register(t *testing.T, session, pod, thumbprint string) {
	t.Helper()
	live := newLiveBroker(s.brokers[0].Addr, proofKey(t))
	status, body := live.registerPodSession(t, mintPodToken(t, s.cluster, s.key, podAccount, enrolmentAudience, pod), session, thumbprint,
		accountToken(t, s.cluster, s.key, registrarAccount))
	if status != http.StatusOK {
		t.Fatalf("the registration of %s = %d %v", session, status, body)
	}
}

func (s *besideStand) send(t *testing.T, session, text string) (int, string) {
	t.Helper()
	return s.call(t, http.MethodPost, "/v1/messages/send", map[string]any{
		"target_session": session, "source": "agent", "source_session": "the-sender", "message": text, "idempotency_key": id.New(),
	})
}

func TestScratchTheProgramsLoginAtStagingsVersions(t *testing.T) {
	s := newBesideStand(t)

	t.Run("accepted", func(t *testing.T) {
		const session, pod = "11111111-1111-4111-8111-111111111111", "pod-accepted"
		r := s.run(t, session, mintPodToken(t, s.cluster, s.key, podAccount, exchangeAudience, pod))
		time.Sleep(3 * time.Second)
		if status, answer := s.call(t, http.MethodGet, "/v1/registry/"+session, nil); status != http.StatusNotFound {
			t.Errorf("before the daemon registers the session, the registry answers %d %s, want 404", status, answer)
		}
		t.Logf("before the registration of the session at the broker:\n%s", r.Output.String())
		began := time.Now()
		s.register(t, session, pod, r.thumbprint(t))
		entry := testwait.Until(t, "the listener to hold the session", func() (string, bool) {
			status, answer := s.call(t, http.MethodGet, "/v1/registry/"+session, nil)
			return answer, status == http.StatusOK
		})
		t.Logf("registered %s after the daemon's registration: %s", time.Since(began).Round(100*time.Millisecond), entry)
		status, answer := s.send(t, session, "the message of the scratch test")
		t.Logf("send = %d %s", status, answer)
		testwait.Eventually(t, "the message to reach the conversation", func() bool { return r.holds("the message of the scratch test") })

		client, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(r.env[cipherclient.BrokerURLVar]), Subject: besideIdentity(t, r), Session: session,
			Key: besideKey(t, r), NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
		})
		if err != nil {
			t.Fatal(err)
		}
		plugin := &http.Client{Transport: cipherclient.NewTokenTransport(client, nil)}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.URL+"/v1/roles/set",
			strings.NewReader(`{"session_id":"`+session+`","role":"example-implementer","soft":true,"client_instance_id":"the-plugin"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := plugin.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		said, _ := io.ReadAll(response.Body)
		t.Logf("the plugin's claim of a role with another client instance = %d %s", response.StatusCode, said)
		if response.StatusCode != http.StatusOK {
			t.Errorf("the plugin's claim = %d", response.StatusCode)
		}
		t.Logf("the program's log at the end:\n%s", r.Output.String())
	})

	for _, control := range []struct{ name, session, audience, pod, registered string }{
		{"refused: the token of the wrong audience", "22222222-2222-4222-8222-222222222222", enrolmentAudience, "pod-2", "pod-2"},
		{"refused: the token of another pod", "33333333-3333-4333-8333-333333333333", exchangeAudience, "pod-other", "pod-3"},
		{"refused: another key than the registered one", "44444444-4444-4444-8444-444444444444", exchangeAudience, "pod-4", "pod-4"},
	} {
		t.Run(control.name, func(t *testing.T) {
			r := s.run(t, control.session, mintPodToken(t, s.cluster, s.key, podAccount, control.audience, control.pod))
			own := r.thumbprint(t)
			if strings.Contains(control.name, "another key") {
				other, err := proof.Thumbprint(&proofKey(t).PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				own = other
			}
			s.register(t, control.session, control.registered, own)
			time.Sleep(25 * time.Second)
			if status, answer := s.call(t, http.MethodGet, "/v1/registry/"+control.session, nil); status != http.StatusNotFound {
				t.Errorf("the registry answers %d %s, want 404: the login must be refused", status, answer)
			}
			status, answer := s.send(t, control.session, "nobody may read this")
			if r.holds("nobody may read this") {
				t.Error("the message reached the conversation")
			}
			t.Logf("send = %d %s\nthe program's log:\n%s", status, answer, r.Output.String())
		})
	}
}

func besideKey(t *testing.T, r *besideRun) *ecdsa.PrivateKey {
	t.Helper()
	key, err := cipherclient.MachineKey(func(name string) string { return r.env[name] })
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func besideIdentity(t *testing.T, r *besideRun) cipherclient.Source {
	t.Helper()
	source, err := cipherclient.MachineIdentity(func(name string) string { return r.env[name] })
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func besideKeyDir(t *testing.T) string {
	t.Helper()
	raw, err := x509.MarshalPKCS8PrivateKey(proofKey(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, cipherclient.RoleKeyFile), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}
