package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
)

func TestActorBootstrapClientUsesSeparateRenewal(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan *http.Request, 3)
	serve := func(label string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests <- r.Clone(r.Context())
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":%q,"expires_in":60,"token_type":"DPoP","binding_id":"binding-1","owner":"registered-owner","binding_generation":42}`, label)
		}))
	}
	bootstrap := serve("first")
	defer bootstrap.Close()
	renewal := serve("renewed")
	defer renewal.Close()
	c, err := NewActorBootstrap(ActorBootstrapConfig{BrokerURL: cipheraddr.New(bootstrap.URL), RenewalURL: cipheraddr.New(renewal.URL), Key: key})
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if first.AccessToken != "first" || first.BindingID != "binding-1" || first.BindingGeneration != 42 || first.Owner != "registered-owner" || c.Key() != key {
		t.Fatal("first response did not preserve the binding and private key")
	}
	c.Drop(first)
	again, err := c.Token(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if again.AccessToken != "renewed" || again.BindingID != first.BindingID {
		t.Fatal("renewal did not keep the binding")
	}
	a, b := <-requests, <-requests
	if a.Method != "POST" || a.URL.Path != "/v1/oauth/token" || a.Header.Get("X-Cipher-Actor-Assertion") != "actor-jwt" {
		t.Fatal("first exchange did not carry the gateway placeholder")
	}
	if b.Method != "POST" || b.URL.Path != "/v1/oauth/exchange/actor-bindings/binding-1/renew" || b.Header.Get("X-Cipher-Actor-Assertion") != "" {
		t.Fatal("renewal did not use the ordinary binding route alone")
	}
	if a.Header.Get("DPoP") == "" || b.Header.Get("DPoP") == "" || a.Header.Get("DPoP") == b.Header.Get("DPoP") || a.Header.Get("Authorization") != "" || b.Header.Get("Authorization") != "" {
		t.Fatal("expected two fresh key proofs without an authorization header")
	}
}
