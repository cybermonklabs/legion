//go:build actorjobs

package actorjobs

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

type substrateFake struct {
	ate          *atefake.Server
	origin       string
	credentials  string
	idTokens     atomic.Int64
	client       substrate.Client
	conn         *grpc.ClientConn
	templates    map[string]atefake.Template
	stateDir     string
	googleIssuer string
}

func startSubstrate(t *testing.T, dir string, ca *testCA, templates map[string]atefake.Template) *substrateFake {
	t.Helper()
	s := &substrateFake{templates: templates, stateDir: filepath.Join(dir, "atefake")}
	ate, err := atefake.New(atefake.Config{StateDir: s.stateDir, Templates: templates, TerminationBudget: 2 * time.Minute, ProcessTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	s.ate = ate
	t.Cleanup(func() { _ = ate.Close() })
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(ca.serverConfig("localhost", "127.0.0.1"))))
	ate.Register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	s.origin = "https://localhost:" + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	s.credentials = s.googleIdentity(t, dir, ca)
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(ca.clientConfig())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s.conn, s.client = conn, substrate.New(conn)
	return s
}

func (s *substrateFake) googleIdentity(t *testing.T, dir string, ca *testCA) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/token" || r.ParseForm() != nil || r.PostForm.Get("assertion") == "" {
			http.Error(w, "the Google identity fake takes a JWT bearer grant at /token alone", http.StatusBadRequest)
			return
		}
		now := time.Now()
		idToken, err := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: "https://accounts.google.com", Subject: "actorjobs-daemon", Audience: jwt.Audience{s.origin},
			IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
		}).Serialize()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.idTokens.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": idToken, "token_type": "Bearer", "expires_in": 3600})
	}))
	server.TLS = ca.serverConfig("127.0.0.1", "localhost")
	server.StartTLS()
	t.Cleanup(server.Close)
	s.googleIssuer = server.URL
	account, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "actorjobs", "private_key_id": "actorjobs-key",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		"client_email": "actorjobs-daemon@actorjobs.iam.gserviceaccount.com", "client_id": "1",
		"token_uri": server.URL + "/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, filepath.Join(dir, "google-service-account.json"), string(account))
}

func (s *substrateFake) actor(ctx context.Context, atespace, name string) (*ateapi.Actor, error) {
	return s.ate.GetActor(ctx, &ateapi.GetActorRequest{Actor: &ateapi.ObjectRef{Atespace: atespace, Name: name}})
}

func (s *substrateFake) actors(ctx context.Context, atespace string) ([]*ateapi.Actor, error) {
	resp, err := s.ate.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: atespace})
	if err != nil {
		return nil, err
	}
	return resp.GetActors(), nil
}
