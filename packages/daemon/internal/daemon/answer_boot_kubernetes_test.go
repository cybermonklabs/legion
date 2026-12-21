package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Boot the real Kubernetes runtime and answer loop with the broker, Dispatch, Envoy listener,
// JetStream, database, and Unix answer runner all serving. The Kubernetes API/worker image and
// GitHub are fixtures; neither the release probe through the runner nor attachment is replaced.
func TestStockKubernetesBootAttachesAnswersUnderTheBroker(t *testing.T) {
	broker := newBrokerRig(t)
	const project = ciphertest.ExchangeProject
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	brokerToken := writeSecret(t, "daemon-enrollment-token", broker.MintAccountToken(t, ciphertest.DaemonAccount, time.Hour))
	machineToken := writeSecret(t, "projected-exchange-token", broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "k1-daemon-pod"))
	natsURL := workflowNATS(t)
	socket, port := heldSocket(t)
	listener := startIdleRigListenerOn(t, natsURL, "stock-kube-answers", socket, port,
		"ENVOY_API_TOKEN=", "ENVOY_EDGE_PROJECTS=",
		"ENVOY_AGENT_SECRETS_URL="+broker.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+writeSecret(t, "listener-account-token", broker.ListenerToken),
		"ENVOY_PROOF_ORIGINS=", "ENVOY_PUBLIC_URL=http://127.0.0.1:"+strconv.Itoa(port))
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: []string{
		"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeSecret(t, "dispatch-account-token", broker.UIToken),
		"ENVOY_URL=" + listener.url,
	}})
	createAnswerBootProject(t, board.base, project, broker.Operator)
	js := workflowJetStream(t, natsURL)
	registry, err := js.KeyValue(t.Context(), "legion_agents")
	if err != nil {
		t.Fatal(err)
	}
	projectKey := "project." + projectToken

	for _, row := range []struct {
		name       string
		withRunner bool
	}{
		{"control without the runner socket", false},
		{"runner available", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			previous, err := registry.Get(t.Context(), projectKey)
			if err != nil && !errors.Is(err, jetstream.ErrKeyNotFound) {
				t.Fatal(err)
			}
			var revision uint64
			if previous != nil {
				revision = previous.Revision()
			}
			cfg := kubernetesConfig(t, answerBootKubernetesAPI(t))
			cfg.Bind, cfg.AdvertiseHost = "0.0.0.0", "legion-daemon.example.test"
			cfg.Port = holdPortOn(t, cfg.Bind)
			cfg.DaemonURL = "http://" + cfg.AdvertiseHost + ":" + strconv.Itoa(cfg.Port)
			cfg.Project, cfg.Projects = project, map[string]config.Project{project: {}}
			cfg.DispatchURL, cfg.DispatchTokenBroker, cfg.EnvoyURL = board.base, true, listener.url
			cfg.NatsURLs = []string{natsURL}
			cfg.Runtime.Kubernetes.AgentSecrets = &config.AgentSecretsConfig{
				URL: broker.URL, TokenFile: brokerToken, Audience: "agent-secrets", ExchangeAudience: "broker-exchange", TokenExpirySeconds: 3600,
			}
			cfg.Runtime.Kubernetes.SessionStore = ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "SESSION_DSN"}
			cfg.Answers = answersConfig(filepath.Join(t.TempDir(), "key-command"), dsnFileOf(t, cfg.PostgresDSN))
			cfg.Answers.RoutesFile = answerRoutesFile(t)
			runnerSocket := testtmp.Socket(t, "answer-runner.sock")
			if row.withRunner {
				runnerFixture(t, runnerSocket)
				cfg.Answers.RunnerSocket = runnerSocket
			}
			// Serve the check's GitHub tarball, not a replacement of the runtime's leak checker.
			github, manifest := answerBootGitHub(t)
			cfg.LeakCheck = leakguard.Setting{Repository: leakCheckSetting.Repository, ManifestSHA256: manifest}
			bootEnv := append(answersEnvironment(t, cfg.StateDir),
				kubernetesServiceHost+"=fixture", leakguard.TagVariable+"="+leakCheckTag,
				cipherclient.BrokerURLVar+"="+broker.URL,
				cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
				cipherclient.MachineTokenFileVar+"="+machineToken)
			startDaemon(t, cfg, overrides{
				listen: heldListen, environ: bootEnv, githubAPI: github, workflowTokens: &workflowTokenRecorder{},
				answerLaunch: answerLaunchOptions{legion: relayExecutable(t)},
				probe: func(_ context.Context, rt runtime.Runtime) (bootprobe.ImageReport, error) {
					if _, ok := rt.(*sandbox.Runtime); !ok {
						return bootprobe.ImageReport{}, fmt.Errorf("image probe fixture received %T, want the real Kubernetes runtime", rt)
					}
					return bootprobe.ImageReport{OmpVersion: fixtureOMPVersion}, nil
				},
			})
			var beat struct {
				Answering *bool  `json:"answering"`
				UpdatedAt string `json:"updated_at"`
			}
			testwait.Eventually(t, "the real Envoy listener storing this boot's heartbeat", func() bool {
				entry, err := registry.Get(t.Context(), projectKey)
				if errors.Is(err, jetstream.ErrKeyNotFound) {
					return false
				}
				if err != nil {
					t.Fatal(err)
				}
				if entry.Revision() <= revision {
					return false
				}
				if err := json.Unmarshal(entry.Value(), &beat); err != nil || beat.Answering == nil || beat.UpdatedAt == "" {
					t.Fatalf("invalid heartbeat %s: %v", entry.Value(), err)
				}
				return true
			})
			durable := "legion-go-" + projectToken + "-answers"
			consumer, consumerErr := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", durable)
			_, engineErr := os.Stat(filepath.Join(filepath.Dir(runnerSocket), "engine", "home", ".omp", "agent", "models.yml"))
			attached := *beat.Answering && consumerErr == nil && engineErr == nil
			if attached != row.withRunner {
				t.Fatalf("answer attachments: heartbeat answering=%t, consumer=%v, engine=%v; want attached=%t", *beat.Answering, consumerErr, engineErr, row.withRunner)
			}
			if !row.withRunner && (*beat.Answering || !errors.Is(consumerErr, jetstream.ErrConsumerNotFound) || !errors.Is(engineErr, os.ErrNotExist)) {
				t.Fatalf("control must boot without every attachment: heartbeat answering=%t, consumer=%v, engine=%v", *beat.Answering, consumerErr, engineErr)
			}
			if attached {
				// An inactive durable can exist without a connected loop. Wait for the real
				// hand-off consumer's pull, not merely for the durable's configuration.
				testwait.Eventually(t, "the answer hand-off consumer waiting for messages", func() bool {
					info, err := consumer.Info(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					return info.NumWaiting > 0
				})
			}
		})
	}
}

func createAnswerBootProject(t *testing.T, base, project, person string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"key": project, "name": "Kubernetes answer boot"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/api/v1/projects", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", person)
	resp, err := scratchDispatchClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("create the Dispatch project: %s: %s", resp.Status, body)
	}
}

func answerBootKubernetesAPI(t *testing.T) string {
	t.Helper()
	objects := newIssueSandboxAPI()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
			_, _ = io.WriteString(w, `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"sandboxes.agents.x-k8s.io"},"spec":{"versions":[{"name":"v1beta1","served":true}]}}`)
		case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
			_, _ = io.WriteString(w, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"agent-sandbox-controller","namespace":"agent-sandbox-system"},"status":{"availableReplicas":1}}`)
		default:
			objects.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(api.Close)
	return api.URL
}

func answerBootGitHub(t *testing.T) (string, string) {
	t.Helper()
	tarball := leakCheckTarball(t)
	_, manifest, err := leakguard.PackTarballManifest(bytes.NewReader(tarball))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == leakCheckTarballRoute+leakCheckTag {
			if r.Header.Get("Authorization") != "Bearer "+workflowAppToken+"-read" {
				t.Error("the leak check did not use the GitHub fixture's read lease")
			}
			_, _ = w.Write(tarball)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}))
	t.Cleanup(server.Close)
	return server.URL, manifest
}
