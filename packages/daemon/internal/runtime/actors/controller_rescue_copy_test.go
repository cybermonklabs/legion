package actors

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestV1ControllerRescueRequiresExactOperatorAndCompleteArchive(t *testing.T) {
	const uid = "12345678-0123-4567-8123-123456789abc"
	const atespace = "legion-test"
	var source bytes.Buffer
	tw := tar.NewWriter(&source)
	content := []byte("unpushed controller files")
	if err := tw.WriteHeader(&tar.Header{Name: "work.txt", Mode: 0600, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                      string
		complete, valid, operator bool
	}{
		{"complete", true, true, true}, {"missing trailer", false, true, true}, {"truncated tar", true, false, true}, {"operator refused", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/actor-rescue" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-operator" {
					t.Error("consumer did not send the V1 operator request")
					w.WriteHeader(403)
					return
				}
				var req struct {
					Ref struct {
						Atespace string `json:"atespace"`
						UID      string `json:"actor_uid"`
					} `json:"ref"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Ref.Atespace != atespace || req.Ref.UID != uid {
					t.Errorf("wrong rescue target: %+v %v", req, err)
					w.WriteHeader(400)
					return
				}
				if !tc.operator {
					w.WriteHeader(403)
					return
				}
				w.Header().Set("Content-Type", "application/x-tar")
				w.Header().Set("Trailer", "Theorem-Rescue-Result")
				archive := source.Bytes()
				if !tc.valid {
					archive = archive[:516]
				}
				_, _ = w.Write(archive)
				if tc.complete {
					w.Header().Set("Theorem-Rescue-Result", "complete")
				}
			}))
			defer server.Close()
			rescue := V1ControllerRescue{Origin: server.URL, Destination: dir, HTTP: server.Client(), ReadOperator: func(context.Context) (string, error) { return "fixture-operator", nil }}
			proof, err := rescue.Copy(t.Context(), atespace, uid)
			if !tc.complete || !tc.valid || !tc.operator {
				entries, readErr := os.ReadDir(dir)
				if err == nil || proof != "" || readErr != nil || len(entries) != 0 {
					t.Fatalf("unverified copy recorded: %q %v, files %v, read %v", proof, err, entries, readErr)
				}
				return
			}
			digest := sha256.Sum256(source.Bytes())
			encoded := hex.EncodeToString(digest[:])
			if err != nil || proof != "sha256:"+encoded {
				t.Fatalf("completed copy: %q %v", proof, err)
			}
			saved, err := os.ReadFile(filepath.Join(dir, uid+"-"+encoded+".tar"))
			if err != nil || !bytes.Equal(saved, source.Bytes()) {
				t.Fatalf("durable copy changed the archive: %v", err)
			}
		})
	}
}
