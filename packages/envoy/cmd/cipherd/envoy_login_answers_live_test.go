//go:build unix

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natscred"
)

const (
	lookSession      = "envoy-login-look"
	brokersPublicURL = "https://broker.example"
)

// innerAddress sends each request to the broker's address inside the cluster, whatever address the client signed for.
type innerAddress string

func (address innerAddress) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.URL.Scheme, request.URL.Host, request.Host = "http", string(address), ""
	return http.DefaultTransport.RoundTrip(request)
}

// The broker holds each proof against its public address, and the program calls it at another one.
func TestTheTestSessionGetsItsToken(t *testing.T) {
	t.Parallel()
	s := newPathStandWithDeployedTimes(t)
	settings := []string{
		offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + storetest.DatabaseURL(t), "BROKER_PUBLIC_URL=" + brokersPublicURL,
		"BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount, "BROKER_EXCHANGE_JOB_ACCOUNTS=" + judgeAccount + "=" + oauthwire.ProjectScopePublic + "=" + lookSession,
	}
	s.start(t, settings)
	login, deps := s.loginBeside(t, settings)
	subject := writeTempFile(t, "exchange-token", []byte(mintPodToken(t, s.cluster, s.key, judgeAccount, exchangeAudience, "envoy-login-0")))
	trades := func(brokerURL string) *cipherclient.Client {
		client, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(brokerURL), Key: proofKey(t), Subject: cipherclient.NewProjectedToken(subject), Session: lookSession,
			Paths: []string{"legacy", "native"}, HTTP: &http.Client{Transport: innerAddress(s.brokers[0].Addr)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}

	if _, err := trades("http://" + s.brokers[0].Addr).Token(t.Context()); err == nil {
		t.Error("the broker takes a proof for the address inside the cluster, want one for its public address alone")
	}
	client := trades(brokersPublicURL)
	if token, err := client.Token(t.Context()); err != nil || token.Path != "native" || token.PathProblem != "" {
		t.Fatalf("the trade answers %+v (%v), want a token that names the path native", token, err)
	}
	decision, err := natscallout.Decide(t.Context(), deps, login.NATS.Services, signInRequest(t, client))
	if err != nil {
		t.Fatalf("the login refuses the test session: %v", err)
	}
	if decision.Path != sessionpath.Native {
		t.Errorf("the login lets the test session in on the path %q, want native", decision.Path)
	}
}

// loginBeside is the login of a program beside the stand's broker, in this process, with what it decides by.
func (s *pathStand) loginBeside(t *testing.T, settings []string) (config.NATSLogin, natscallout.Deps) {
	t.Helper()
	given := map[string]string{}
	for _, setting := range slices.Concat(s.env, settings) {
		name, value, _ := strings.Cut(setting, "=")
		given[name] = value
	}
	read, err := config.LoadNATSLogin(func(name string) string { return given[name] })
	if err != nil {
		t.Fatal(err)
	}
	login, err := natslogin.OpenToAnswer(t.Context(), natslogin.Options{NATS: read.NATS, Registry: metrics.New(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	if err := login.Database.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	identities, err := identityboot.Open(t.Context(), read.Identity, identityboot.KeysOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	account := ciphertoken.NewAccountToken("the login's token", writeTempFile(t, "cipher-token", []byte(accountToken(t, s.cluster, s.key, judgeAccount))))
	reader, err := ciphertoken.NewLoginReader("http://"+s.brokers[0].Addr, account, nil, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	return read, login.Deps(identities, func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, _, err := reader.Read(ctx, token)
		return answer, err
	})
}

// signInRequest is the hub's question about a connection of client's session, signed as natscred signs one.
func signInRequest(t *testing.T, client *cipherclient.Client) natscallout.Request {
	t.Helper()
	var options nats.Options
	option, _ := natscred.Session(client)
	if err := option(&options); err != nil {
		t.Fatal(err)
	}
	request := natscallout.Request{Received: time.Now(), Nonce: rand.Text()}
	signature, err := options.SignatureCB([]byte(request.Nonce))
	if err != nil {
		t.Fatal(err)
	}
	request.Sig, request.Token = base64.RawURLEncoding.EncodeToString(signature), options.TokenHandler()
	return request
}
