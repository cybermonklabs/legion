package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

const (
	broker = "https://fence-proof-broker"
	devDispatch = "http://127.0.0.1:18777"
	person = "fence-proof@example.invalid"
)

type actorInput struct {
	Session string
	Projects []string
	PodUID, PodAccount string
}

type actorCredential struct {
	Session, TokenFile, KeyFile string
}

func provisionActors() error {
	dir := os.Getenv("LISTENER_FENCE_ACTOR_DIR")
	if !filepath.IsAbs(dir) || !strings.HasPrefix(filepath.Base(dir), "row.") {
		return fmt.Errorf("actors need an absolute isolated row directory")
	}
	read := func(name string) (string, error) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(data)), err
	}
	var inputs []actorInput
	encoded, err := read("actors.json")
	if err != nil { return err }
	if err := json.Unmarshal([]byte(encoded), &inputs); err != nil { return err }
	if len(inputs) != 6 { return fmt.Errorf("expected six distinct fixture actors") }
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "fence-proof-broker:443" { addr = "127.0.0.1:18380" }
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	client := &http.Client{Transport: transport, Timeout: 10*time.Second, CheckRedirect: noRedirect}
	var registrar, approver string
	switch os.Getenv("LISTENER_FENCE_TRANSPORT") {
	case "socket":
		client.Jar, err = cookiejar.New(nil)
		if err != nil { return err }
		if err := request(ctx, client, http.MethodGet, devDispatch+"/auth/_dev/signin?login="+url.QueryEscape(person), "", "", nil, http.StatusFound, nil); err != nil { return err }
	case "nats":
		registrar, err = read("registrar.token")
		if err != nil || registrar == "" { return fmt.Errorf("missing projected registrar token") }
		approver, err = read("approver.token")
		if err != nil || approver == "" { return fmt.Errorf("missing projected Dispatch relay token") }
	default:
		return fmt.Errorf("invalid fixture transport")
	}
	credentials := make(map[string]actorCredential, len(inputs))
	for _, in := range inputs {
		if in.Session == "" || strings.ContainsAny(in.Session, "/\\.") || len(in.Projects) == 0 || credentials[in.Session].Session != "" {
			return fmt.Errorf("missing or repeated actor identity")
		}
		c := actorCredential{Session: in.Session, TokenFile: filepath.Join(dir, in.Session+".token")}
		var token string
		if registrar == "" {
			token, err = mintPersonal(ctx, client, in)
		} else {
			var key *ecdsa.PrivateKey
			key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil { return err }
			var subject, subjectType string
			if in.PodAccount == "" {
				subject, err = loginMachine(ctx, client, approver, strings.ReplaceAll(in.Session, "_", "-")+".invalid", key)
				subjectType = oauthwire.SubjectTokenTypeAccessToken
			} else {
				subject, err = registerPod(ctx, client, registrar, read, in, key)
				subjectType = oauthwire.SubjectTokenTypeKubernetes
			}
			if err != nil { return fmt.Errorf("prepare %s: %w", in.Session, err) }
			token, err = tradeActor(ctx, client, approver, in, key, subject, subjectType)
			if err != nil { return fmt.Errorf("exchange %s: %w", in.Session, err) }
			der, err := x509.MarshalECPrivateKey(key)
			if err != nil { return err }
			c.KeyFile = filepath.Join(dir, in.Session+".pem")
			if err := os.WriteFile(c.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600); err != nil { return err }
		}
		if err != nil { return fmt.Errorf("mint %s: %w", in.Session, err) }
		if err := os.WriteFile(c.TokenFile, []byte(token), 0o600); err != nil { return err }
		credentials[in.Session] = c
	}
	out, err := json.Marshal(credentials)
	if err != nil { return err }
	return os.WriteFile(filepath.Join(dir, "credentials.json"), out, 0o600)
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func request(ctx context.Context, client *http.Client, method, endpoint, bearer, content string, body io.Reader, status int, result any) error {
	r, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil { return err }
	if bearer != "" { r.Header.Set("Authorization", "Bearer "+bearer) }
	if content != "" { r.Header.Set("Content-Type", content) }
	if strings.HasPrefix(endpoint, devDispatch+"/") { r.Header.Set("Origin", devDispatch) }
	resp, err := client.Do(r)
	if err != nil { return err }
	defer resp.Body.Close()
	if resp.StatusCode != status { return fmt.Errorf("%s %s returned HTTP %d, want %d", method, r.URL.Path, resp.StatusCode, status) }
	if result != nil { return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(result) }
	return nil
}

func jsonPost(ctx context.Context, client *http.Client, endpoint, bearer string, fields any, status int, out any) error {
	data, err := json.Marshal(fields)
	if err != nil { return err }
	return request(ctx, client, http.MethodPost, endpoint, bearer, "application/json", bytes.NewReader(data), status, out)
}

func formPost(ctx context.Context, client *http.Client, path, bearer string, form url.Values, out any) error {
	return request(ctx, client, http.MethodPost, broker+path, bearer, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), http.StatusOK, out)
}

func mintPersonal(ctx context.Context, client *http.Client, in actorInput) (string, error) {
	var result struct { ID, Token string }
	if err := jsonPost(ctx, client, devDispatch+"/api/v1/me/agent-tokens", "", map[string]any{"name": in.Session, "projects": in.Projects}, http.StatusCreated, &result); err != nil { return "", err }
	caller, err := agenttoken.New(agenttoken.Options{DispatchURL: "https://127.0.0.1:18443", HTTPClient: client}).Admit(ctx, result.Token)
	if err != nil { return "", err }
	if caller.Owner != person || caller.TokenID != result.ID || !slices.Equal(caller.Projects, in.Projects) {
		return "", fmt.Errorf("Dispatch whoami did not prove the minted token's owner, ID and scope")
	}
	return result.Token, nil
}

func loginMachine(ctx context.Context, client *http.Client, approver, host string, key *ecdsa.PrivateKey) (string, error) {
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil { return "", err }
	signed, err := record.Sign(key, broker, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", person, nil, time.Now())
	if err != nil { return "", err }
	var device struct { DeviceCode string `json:"device_code"`; UserCode string `json:"user_code"` }
	if err := formPost(ctx, client, "/v1/oauth/device_authorization", "", url.Values{"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope}, "dpop_jkt": {jkt}, "request": {signed}}, &device); err != nil { return "", err }
	if device.DeviceCode == "" || device.UserCode == "" { return "", fmt.Errorf("device login returned no codes") }
	var lookup struct { ID string `json:"record_id"` }
	if err := jsonPost(ctx, client, broker+"/v1/machine-logins/lookup", approver, map[string]string{"code": device.UserCode}, http.StatusOK, &lookup); err != nil { return "", err }
	if lookup.ID == "" { return "", fmt.Errorf("device login has no approval record") }
	if err := jsonPost(ctx, client, broker+"/v1/credential-requests/"+url.PathEscape(lookup.ID)+"/approve", approver, map[string]string{"code": device.UserCode, "approver": person}, http.StatusOK, nil); err != nil { return "", err }
	var answer struct { Token string `json:"access_token"` }
	err = formPost(ctx, proofClient(client, key), "/v1/oauth/token", "", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {device.DeviceCode}, "client_id": {oauthwire.ClientID}}, &answer)
	if err == nil && answer.Token == "" { err = fmt.Errorf("machine login returned no access token") }
	return answer.Token, err
}

func proofClient(client *http.Client, key *ecdsa.PrivateKey) *http.Client {
	return &http.Client{Transport: cipherclient.NewDPoPTransport(key, client.Transport), Timeout: client.Timeout, CheckRedirect: noRedirect}
}

func registerPod(ctx context.Context, client *http.Client, registrar string, read func(string) (string, error), in actorInput, key *ecdsa.PrivateKey) (string, error) {
	token, err := read(in.PodAccount+"-enrol.token")
	if err != nil { return "", err }
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil { return "", err }
	var reply struct { PodUID string `json:"pod_uid"`; Session string `json:"session"` }
	if err := jsonPost(ctx, client, broker+"/v1/oauth/exchange/pod-sessions", registrar, map[string]string{"pod_token": token, "session": in.Session, "thumbprint": jkt}, http.StatusOK, &reply); err != nil { return "", err }
	if reply.PodUID != in.PodUID || reply.Session != in.Session { return "", fmt.Errorf("broker did not register the actual projected pod and exact session") }
	return read(in.PodAccount+"-exchange.token")
}

func tradeActor(ctx context.Context, client *http.Client, approver string, in actorInput, key *ecdsa.PrivateKey, subject, subjectType string) (string, error) {
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID}, "subject_token": {subject}, "subject_token_type": {subjectType}, "session": {in.Session}}
	if in.PodAccount == "" { form.Set(oauthwire.FormProjects, strings.Join(in.Projects, " ")) }
	var answer struct { Token string `json:"access_token"` }
	if err := formPost(ctx, proofClient(client, key), "/v1/oauth/token", "", form, &answer); err != nil { return "", err }
	if answer.Token == "" { return "", fmt.Errorf("broker returned no actor access token") }
	var held oauthwire.Introspection
	if err := formPost(ctx, client, "/v1/oauth/introspect", approver, url.Values{"token": {answer.Token}}, &held); err != nil { return "", err }
	if !held.Active || held.Session != in.Session || held.SessionBindingID == "" || held.Person != person || !slices.Equal(held.Projects, in.Projects) {
		return "", fmt.Errorf("real broker introspection missed the requested holder or exact scope")
	}
	return answer.Token, nil
}
