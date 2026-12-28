package codexbridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestManagedCodexStartupRequiresNativeDispatchPolicy(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("managed Codex startup reads Linux procfs")
	}
	for _, tc := range []struct {
		name         string
		key          string
		config       string
		requirements string
		afterOpen    bool
	}{
		{name: "admitted", requirements: `null`},
		{name: "wrong effective question setting", key: "tools.experimental_request_user_input.enabled", config: `{
			"tools":{"experimental_request_user_input":{"enabled":true}},
			"features":{"send_message_to_user_async":false},"model_catalog_json":%q
		}`, requirements: `null`},
		{name: "wrong effective feature", key: "features.send_message_to_user_async", config: `{"features":{"send_message_to_user_async":true},"model_catalog_json":%q}`, requirements: `null`},
		{name: "wrong catalog", key: "model_catalog_json", config: `{"features":{"send_message_to_user_async":false},"model_catalog_json":"/unverified/models.json"}`, requirements: `null`},
		{name: "managed feature", key: "send_message_to_user_async", requirements: `{"featureRequirements":{"send_message_to_user_async":true}}`},
		{name: "managed catalog", key: "managed requirements declare modelCatalogJson", requirements: `{"modelCatalogJson":"/managed/catalog.json"}`},
		{name: "managed sqlite", key: "sqliteHome", requirements: `{"sqliteHome":"/shared/db"}`},
		{name: "other origin", key: "session flag origin", requirements: `null`},
		{name: "local setting outranked by flags", key: "non-session layer", requirements: `null`},
		{name: "managed question at returned cwd", key: "tools.experimental_request_user_input.enabled", requirements: `{"tools":{"experimental_request_user_input":{"enabled":true}}}`, afterOpen: true},
		{name: "replaced filtered catalog", key: "filtered catalog", requirements: `null`, afterOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const filtered = "{\"models\":[{\"slug\":\"fixture\",\"experimental_supported_tools\":[\"exec\"]}]}\n"
			var catalog, proof, cwd, returnedCwd string
			registered := make(chan error, 1)
			r := bridgeFixture(t, func(cfg *Config) {
				cwd = cfg.Dir
				returnedCwd = filepath.Join(cwd, "returned-worktree")
				dir := filepath.Join(cwd, ".legion-dispatch")
				catalog = filepath.Join(dir, "models.json")
				proof = filepath.Join(dir, "17.json")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(returnedCwd, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(catalog, []byte(filtered), 0o600); err != nil {
					t.Fatal(err)
				}
				peer, err := readWorkerProcess(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				cfg.dispatch = &workerDispatchPolicy{
					proof: proof, catalog: catalog, digest: sha256.Sum256([]byte(filtered)), generation: 17, peer: peer,
				}
				cfg.Register = func(context.Context, []string) error {
					_, err := os.Stat(proof)
					registered <- err
					return err
				}
			})
			r.initialize()
			goodConfig := `{"features":{"send_message_to_user_async":false},"model_catalog_json":%q}`
			if tc.afterOpen || tc.name == "admitted" {
				r.answerWorkerPolicy(cwd, catalog, goodConfig, "sessionFlags", "", `null`)
				r.result(r.read(r.nativeRead, "method", "thread/start"), map[string]any{
					"thread": map[string]string{"id": rootThread, "path": r.transcript}, "cwd": returnedCwd,
				})
				cwd = returnedCwd
			}
			if tc.name == "replaced filtered catalog" {
				if err := os.WriteFile(catalog, []byte(`{"models":[{"experimental_supported_tools":["send_message_to_user_async"]}]}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			config, origin, extraLayer := tc.config, "sessionFlags", ""
			if config == "" {
				config = goodConfig
			}
			if tc.name == "other origin" {
				origin = "user"
			}
			if tc.name == "local setting outranked by flags" {
				extraLayer = `,{"name":{"type":"user","file":"/fixture/config.toml"},"config":{"tools":{"experimental_request_user_input":{"enabled":false}}}}`
			}
			r.answerWorkerPolicy(cwd, catalog, config, origin, extraLayer, tc.requirements)
			if tc.key != "" {
				var next map[string]any
				if err := r.nativeRead.Decode(&next); !errors.Is(err, io.EOF) {
					t.Fatalf("refused launch sent another native request %v: %v", next, err)
				}
				if err := r.wait(); err == nil || !strings.Contains(err.Error(), tc.key) {
					t.Fatalf("refusal = %v, want %q", err, tc.key)
				}
				if _, err := os.Stat(proof); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused launch published a proof: %v", err)
				}
				if _, err := os.Stat(r.marker); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused launch published a thread binding: %v", err)
				}
				select {
				case err := <-registered:
					t.Fatalf("refused launch registered: %v", err)
				default:
				}
				return
			}
			r.persist()
			r.negotiate()
			select {
			case err := <-registered:
				if err != nil {
					t.Fatalf("registration could not read the proof: %v", err)
				}
			default:
				t.Fatal("the bridge did not register the admitted thread")
			}
			data, err := os.ReadFile(proof)
			if err != nil {
				t.Fatal(err)
			}
			var record map[string]any
			if err := json.Unmarshal(data, &record); err != nil || len(record) != 7 || record["threadId"] != rootThread ||
				record["generation"] != float64(17) || record["pid"] != float64(os.Getpid()) || record["catalog"] != catalog {
				t.Fatalf("proof = %s, %v", data, err)
			}
			info, err := os.Stat(proof)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("proof mode = %v, %v", info, err)
			}
			r.send(r.shim, `{"type":"shutdown"}`)
			if err := r.wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func (r *bridgeRig) answerWorkerPolicy(cwd, catalog, effective, origin, extraLayer, requirements string) {
	r.t.Helper()
	request := r.read(r.nativeRead, "method", "config/read")
	params, _ := request["params"].(map[string]any)
	if params["cwd"] != cwd || params["includeLayers"] != true {
		r.t.Fatalf("policy query = %v, want layers for %s", params, cwd)
	}
	if strings.Contains(effective, "%q") {
		effective = fmt.Sprintf(effective, catalog)
	}
	r.result(request, json.RawMessage(fmt.Sprintf(`{
		"config":%s,
		"origins":{
			"tools.experimental_request_user_input.enabled":{"name":{"type":%q},"version":"0"},
			"features.send_message_to_user_async":{"name":{"type":"sessionFlags"},"version":"0"},
			"model_catalog_json":{"name":{"type":"sessionFlags"},"version":"0"}
		},
		"layers":[{"name":{"type":"sessionFlags"},"version":"0","config":{
			"tools":{"experimental_request_user_input":{"enabled":false}},
			"features":{"send_message_to_user_async":false},"model_catalog_json":%q
		}}%s]
	}`, effective, origin, catalog, extraLayer)))
	r.result(r.read(r.nativeRead, "method", "configRequirements/read"), json.RawMessage(`{"requirements":`+requirements+`}`))
}

func TestWorkerDispatchCatalogPreservesOtherModelMetadata(t *testing.T) {
	raw := `{"fallback":{"opaque":9007199254740993},"models":[
		{"slug":"first","experimental_supported_tools":["send_message_to_user_async","exec","send_message_to_user_async"]},
		{"slug":"second","experimental_supported_tools":["request_user_input_async"],"extra":{"anything":["a","b"]}},
		{"slug":"third","experimental_supported_tools":["send_message_to_user_async"]}
	]}`
	filtered, err := filterWorkerCatalog([]byte(raw))
	const want = `{"fallback":{"opaque":9007199254740993},"models":[{"experimental_supported_tools":["exec"],"slug":"first"},{"experimental_supported_tools":["request_user_input_async"],"extra":{"anything":["a","b"]},"slug":"second"},{"experimental_supported_tools":[],"slug":"third"}]}`
	if err != nil || string(filtered) != want {
		t.Fatalf("filtered catalog = %s, %v", filtered, err)
	}
	for _, broken := range []string{`{"models":[]}`, `{"models":[{"slug":"first"}]}`, `{"models":[{"experimental_supported_tools":null}]}`} {
		if _, err := filterWorkerCatalog([]byte(broken)); err == nil {
			t.Errorf("accepted an incomplete catalog: %s", broken)
		}
	}
}

func TestWorkerDispatchAuthenticatesThePrivateSocketPeer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("SO_PEERCRED is a Linux socket option")
	}
	root, err := os.MkdirTemp("", "codex-peer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	path := filepath.Join(root, "peer.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authenticateWorkerPeer(conn, os.Getpid()+1, exe); err == nil {
		t.Fatal("an unrelated PID authenticated on the listening socket")
	}
	if _, err := authenticateWorkerPeer(conn, os.Getpid(), "/bin/sh"); err == nil {
		t.Fatal("the peer authenticated with an unrelated executable")
	}
	peer, err := authenticateWorkerPeer(conn, os.Getpid(), exe)
	if err != nil || peer.PID != os.Getpid() || peer.Start == "" || peer.Device == "" || peer.Inode == "" {
		t.Fatalf("live socket peer = %+v, %v", peer, err)
	}
}
