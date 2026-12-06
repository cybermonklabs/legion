// The tests of captureclaims. Every token here is a synthetic test input: the test's own oidctest
// issuer signs claims the test makes up, in the shape each platform mints, and no file a test
// writes is a capture. Each value a *Private list holds stands for a name of a capture's private
// source, which no written file and no printed line may hold.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// captureAudience is the audience the synthetic tokens are minted for. It stands for a private
// value, so no written file holds it.
const captureAudience = "capture-audience-7d2e"

// TestCaptureRefusesAnUnverifiedPayload: a token whose signature, issuer, audience or expiry
// fails, or that is no compact token, is refused with the class of the failure, and the command
// writes no file and prints no part of the token and none of its private names. One row signs a
// valid token's header and signature over another payload: what the command reads is the payload
// the signature covers, so that token is refused as unsigned. Another row's token is signed by an
// issuer that publishes its own key, not the issuer the command trusts. Controls: the same tokens
// signed by the trusted issuer for the audience are written, from a file and from standard input.
func TestCaptureRefusesAnUnverifiedPayload(t *testing.T) {
	// Not parallel: its issuers' Close, at its end, closes http.DefaultTransport's idle
	// connections, which the command's verifiers of other tests would be reading through.
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "cluster-key")
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger-key")
	unpublished := oidctest.NewKey(t, key.KeyID())
	pod := func(change func(claims map[string]any)) map[string]any {
		claims := podClaims(issuer)
		if change != nil {
			change(claims)
		}
		return claims
	}
	for _, row := range []struct {
		name string
		// mode is kubernetes, which reads the token from a file, or google-iam, which reads it
		// from standard input.
		mode  string
		token func(t *testing.T) string
		// reason is the class oidc.Reason names the failure by, which the refusal names as a word of
		// its own; a control, which is written, has none.
		reason string
	}{
		{name: "control: a pod's token the trusted issuer signed for the audience", mode: "kubernetes",
			token: func(t *testing.T) string { return issuer.Mint(t, key, pod(nil)) }},
		{name: "control: a Google token the trusted issuer signed, on standard input", mode: "google-iam",
			token: func(t *testing.T) string { return issuer.Mint(t, key, machineClaims(issuer, true)) }},
		{name: "a signature of a key the issuer does not publish, under its key id", mode: "kubernetes",
			token: func(t *testing.T) string { return issuer.Mint(t, unpublished, pod(nil)) }, reason: "signature"},
		{name: "another payload under the trusted issuer's own header and signature", mode: "kubernetes",
			token: func(t *testing.T) string {
				return withPayload(t, issuer.Mint(t, key, pod(nil)), pod(func(claims map[string]any) {
					claims["sub"] = "system:serviceaccount:capture-ns-4q7:capture-admin-0z9"
				}))
			}, reason: "signature"},
		{name: "a token another issuer signed with its own published key", mode: "kubernetes",
			token: func(t *testing.T) string {
				return stranger.Mint(t, strangerKey, pod(func(claims map[string]any) { claims["iss"] = stranger.URL() }))
			}, reason: "issuer"},
		{name: "a Google token for another audience, on standard input", mode: "google-iam",
			token: func(t *testing.T) string {
				claims := machineClaims(issuer, true)
				claims["aud"] = "capture-other-audience-1k"
				return issuer.Mint(t, key, claims)
			}, reason: "audience"},
		{name: "an expired token", mode: "kubernetes",
			token: func(t *testing.T) string {
				return issuer.Mint(t, key, pod(func(claims map[string]any) { claims["exp"] = time.Now().Add(-time.Hour).Unix() }))
			}, reason: "expired"},
		{name: "no compact token at all", mode: "kubernetes",
			token: func(*testing.T) string { return "capture-not-a-token-3j" }, reason: "malformed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			token := row.token(t)
			out := filepath.Join(t.TempDir(), "claims.json")
			args, stdin := present(t, row.mode, token, issuer.URL(), out)
			var stderr bytes.Buffer
			code := run(testwait.Context(t), args, strings.NewReader(stdin), &stderr)
			_, statErr := os.Lstat(out)
			if row.reason == "" {
				if code != 0 || statErr != nil {
					t.Fatalf("control: exit %d, --out %v; stderr:\n%s\nwant exit 0 and the file written", code, statErr, stderr.String())
				}
				return
			}
			if code != exitRefused {
				t.Errorf("exit %d, want %d for a token that does not verify", code, exitRefused)
			}
			if !errors.Is(statErr, fs.ErrNotExist) {
				t.Errorf("--out after the refusal: %v, want no file: nothing of a token that does not verify is written", statErr)
			}
			words := strings.FieldsFunc(stderr.String(), func(r rune) bool { return !unicode.IsLetter(r) && r != '-' })
			if !slices.Contains(words, row.reason) {
				t.Errorf("stderr:\n%s\nwant it to name the failure's class, %s, as a word", stderr.String(), row.reason)
			}
			requireNone(t, "stderr", stderr.String(),
				slices.Concat(tokenParts(token), podPrivate, machinePrivate, []string{"capture-admin-0z9", "capture-other-audience-1k"})...)
		})
	}
}

// TestCaptureWritesOnlySanitizedClaims: each mode acquires its token through its own client (a
// mounted file, a metadata server, the security token service and IAM Credentials, a pipe, and a
// person's device sign-in), each served here by a stand-in answering a token the test's own issuer
// signed. The file retains only allowlisted claims, preserving their JSON types. Neither the
// file nor stderr holds the token, its segments, OAuth credentials or private source names.
// The exponent-form iat and alternate string email_verified are explicitly derived controls.
func TestCaptureWritesOnlySanitizedClaims(t *testing.T) {
	// Not parallel: t.Setenv (GCE_METADATA_HOST, the sign-in client's variables), and
	// cipherclient.SetTransport, which every client cipherclient.HTTPClient makes reads.
	t.Run("kubernetes", func(t *testing.T) {
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "cluster-key")
		claims := podClaims(issuer)
		token := issuer.Mint(t, key, claims)
		out := filepath.Join(t.TempDir(), "kubernetes-pod.json")
		args, stdin := present(t, "kubernetes", token, issuer.URL(), out)
		requireWritten(t, args, stdin, &bytes.Buffer{}, out,
			slices.Concat(tokenParts(token), podPrivate, []string{issuer.URL()}), `{
				"aud": ["example-audience"],
				"exp": `+timeText(claims, "exp")+`,
				"iat": 1.795461365e9,
				"iss": "https://issuer.example",
				"jti": "<jti>",
				"kubernetes.io": {
					"namespace": "example-namespace",
					"node": {"name": "<kubernetes.io/node/name>", "uid": "<kubernetes.io/node/uid>"},
					"pod": {"name": "<kubernetes.io/pod/name>", "uid": "00000000-0000-4000-8000-000000000001"},
					"serviceaccount": {"name": "example-account", "uid": "<kubernetes.io/serviceaccount/uid>"},
					"warnafter": 1795464965
				},
				"sub": "system:serviceaccount:example-namespace:example-account"
			}`, report{
				Example: []string{"/aud/0", "/iss", "/kubernetes.io/namespace", "/kubernetes.io/pod/uid",
					"/kubernetes.io/serviceaccount/name", "/sub"},
				Placeholder: []string{"/jti", "/kubernetes.io/node/name", "/kubernetes.io/node/uid",
					"/kubernetes.io/pod/name", "/kubernetes.io/serviceaccount/uid"},
				Kept: []string{"/exp", "/iat", "/kubernetes.io/warnafter"},
			})
	})

	t.Run("google-compute", func(t *testing.T) {
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "google-key")
		claims := computeClaims(issuer)
		token := issuer.Mint(t, key, claims)
		metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" || r.Header.Get("Metadata-Flavor") != "Google" ||
				query.Get("format") != "full" || query.Get("audience") != captureAudience {
				http.Error(w, "not the identity request of a Compute Engine machine", http.StatusBadRequest)
				return
			}
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = io.WriteString(w, token)
		}))
		t.Cleanup(metadata.Close)
		t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
		out := filepath.Join(t.TempDir(), "google-compute.json")
		_, source := requireWritten(t, []string{"google-compute", "--issuer", issuer.URL(), "--audience", captureAudience, "--out", out},
			"", &bytes.Buffer{}, out, slices.Concat(tokenParts(token), computePrivate, []string{issuer.URL(), metadata.URL}), `{
				"aud": "example-audience",
				"azp": "<azp>",
				"email": "example-account@example-project.iam.gserviceaccount.com",
				"email_verified": true,
				"exp": `+timeText(claims, "exp")+`,
				"google": {"compute_engine": {
					"instance_creation_timestamp": 1111111111,
					"instance_id": "1234567890",
					"instance_name": "example-vm-1",
					"project_id": "example-project",
					"project_number": 111111111111,
					"zone": "example-zone-a"
				}},
				"iat": `+timeText(claims, "iat")+`,
				"iss": "https://issuer.example",
				"sub": "100000000000000000001"
			}`, report{
				Example: []string{"/aud", "/email", "/google/compute_engine/instance_id", "/google/compute_engine/instance_name",
					"/google/compute_engine/project_id", "/google/compute_engine/zone", "/iss", "/sub"},
				Placeholder: []string{"/azp"},
				Masked:      []string{"/google/compute_engine/instance_creation_timestamp", "/google/compute_engine/project_number"},
				Kept:        []string{"/email_verified", "/exp", "/iat"},
			})
		if !strings.Contains(source.Acquisition, googleidentity.MetadataHostVar) {
			t.Errorf("source.acquisition = %q: a token from the metadata server %s names must say so, since that server need not be a VM's own",
				source.Acquisition, googleidentity.MetadataHostVar)
		}
	})

	t.Run("google-iam", func(t *testing.T) {
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "google-key")
		claims := machineClaims(issuer, "true")
		token := issuer.Mint(t, key, claims)
		out := filepath.Join(t.TempDir(), "google-noncompute.json")
		args, stdin := present(t, "google-iam", token, issuer.URL(), out)
		requireWritten(t, args, stdin, &bytes.Buffer{}, out, slices.Concat(tokenParts(token), machinePrivate, []string{issuer.URL()}),
			machineWant(claims, `"true"`), machineReport)
	})

	t.Run("google-pool", func(t *testing.T) {
		const (
			external  = "capture-external.credential.9p4"
			federated = "capture-federated-access-token-2h6"
			account   = "capture-pool-account@capture-proj-5k.iam.gserviceaccount.com"
			provider  = "//iam.googleapis.com/projects/000000000000/locations/global/workloadIdentityPools/capture-pool-7r/providers/capture-provider-1e"
		)
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "google-key")
		claims := machineClaims(issuer, true)
		token := issuer.Mint(t, key, claims)
		tokenService := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["subjectToken"] != external || body["audience"] != provider {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": federated, "token_type": "Bearer", "expires_in": 3600})
		}))
		t.Cleanup(tokenService.Close)
		credentials := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Audience     string `json:"audience"`
				IncludeEmail bool   `json:"includeEmail"`
			}
			if r.URL.Path != "/v1/projects/-/serviceAccounts/"+account+":generateIdToken" || r.Header.Get("Authorization") != "Bearer "+federated ||
				json.NewDecoder(r.Body).Decode(&body) != nil || body.Audience != captureAudience || !body.IncludeEmail {
				http.Error(w, `{"error":{"status":"PERMISSION_DENIED"}}`, http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
		}))
		t.Cleanup(credentials.Close)
		answers := standIn(t, map[string]string{
			hostOf(t, cipherclient.DefaultSecurityTokenServiceURL): tokenService.URL,
			hostOf(t, cipherclient.DefaultIAMCredentialsURL):       credentials.URL,
		})
		out := filepath.Join(t.TempDir(), "google-noncompute.json")
		var stderr bytes.Buffer
		data, _ := requireWritten(t, []string{
			"google-pool", "--external-token-file", writeFile(t, "external-token", external), "--pool-audience", provider,
			"--service-account", account, "--issuer", issuer.URL(), "--audience", captureAudience, "--out", out,
		}, "", &stderr, out, slices.Concat(tokenParts(token), machinePrivate, []string{issuer.URL(), external, federated, account, provider}),
			machineWant(claims, "true"), machineReport)
		credentialsSeen := answers.credentials(t, "access_token", "token")
		requireNone(t, "the written file", string(data), credentialsSeen...)
		requireNone(t, "stderr", stderr.String(), credentialsSeen...)
	})

	t.Run("google-person", func(t *testing.T) {
		const (
			clientID     = "capture-client-3n.apps.googleusercontent.example"
			clientSecret = "fake-6q"
		)
		start := time.Now()
		issuer := oidctest.NewOn(t, clocktest.New(start))
		issuer.EnableDeviceFlow(issuer.PublishKey(t, "google-key"), clientID, clientSecret)
		issuer.SignInByDefault(personSignIn())
		t.Setenv(cipherclient.SignInIssuerVar, issuer.URL())
		t.Setenv(cipherclient.SignInClientIDVar, clientID)
		t.Setenv(cipherclient.SignInClientSecretFileVar, writeFile(t, "client-secret", clientSecret))
		answers := standIn(t, nil)
		stderr := &consentingStderr{approve: issuer.ApproveDeviceCode}
		out := filepath.Join(t.TempDir(), "google-person.json")
		data, _ := requireWritten(t, []string{"google-person", "--out", out}, "", stderr, out,
			slices.Concat(personPrivate, []string{clientID, clientSecret}), `{
				"aud": "example-client.apps.googleusercontent.com",
				"email": "person@example.com",
				"email_verified": true,
				"exp": `+strconv.FormatInt(start.Add(time.Hour).Unix(), 10)+`,
				"hd": "example.com",
				"iat": `+strconv.FormatInt(start.Add(-time.Minute).Unix(), 10)+`,
				"iss": "https://issuer.example",
				"sub": "100000000000000000002"
			}`, report{
				Example: []string{"/aud", "/email", "/hd", "/iss", "/sub"},
				Kept:    []string{"/email_verified", "/exp", "/iat"},
			})
		if stderr.typed != 1 || stderr.err != nil {
			t.Errorf("the person typed %d codes in (%v), want the one the command printed", stderr.typed, stderr.err)
		}
		credentialsSeen := answers.credentials(t, "device_code", "id_token", "access_token", "refresh_token")
		requireNone(t, "the written file", string(data), append(credentialsSeen, issuer.URL())...)
		requireNone(t, "stderr", stderr.String(), credentialsSeen...)
	})

	t.Run("derived controls omit unlisted fields and sanitize arbitrary allowed strings", func(t *testing.T) {
		issuer := oidctest.New(t)
		key := issuer.PublishKey(t, "google-key")
		innerToken := issuer.Mint(t, key, machineClaims(issuer, true))
		claims := machineClaims(issuer, "capture-private-verified-string")
		claims["auth_time"] = "capture-private-time-string"
		claims["empty_array"] = []any{}
		claims["empty_object"] = map[string]any{}
		claims["private_context"] = []any{nil, false, json.Number("-20.50e+2"), map[string]any{"token": innerToken}}
		claims["capture-private-root-key"] = innerToken
		token := issuer.Mint(t, key, claims)
		out := filepath.Join(t.TempDir(), "nested-controls.json")
		args, stdin := present(t, "google-iam", token, issuer.URL(), out)
		requireWritten(t, args, stdin, &bytes.Buffer{}, out,
			slices.Concat(tokenParts(token), tokenParts(innerToken), machinePrivate,
				[]string{issuer.URL(), "capture-private-verified-string", "capture-private-time-string", "-20.50e+2", "capture-private-root-key", "private_context", "empty_array", "empty_object"}), `{
				"aud": "example-audience",
				"auth_time": "<auth_time>",
				"azp": "<azp>",
				"email": "example-account@example-project.iam.gserviceaccount.com",
				"email_verified": "<email_verified>",
				"exp": `+timeText(claims, "exp")+`,
				"iat": `+timeText(claims, "iat")+`,
				"iss": "https://issuer.example",
				"sub": "100000000000000000001"
			}`, report{
				Example:     []string{"/aud", "/email", "/iss", "/sub"},
				Placeholder: []string{"/auth_time", "/azp", "/email_verified"},
				Kept:        []string{"/exp", "/iat"},
			})
	})

	t.Run("Google's own issuer is kept as it signed it", func(t *testing.T) {
		claims, sanitized, err := sanitize(map[string]json.RawMessage{
			"iss":   json.RawMessage(`"https://accounts.google.com"`),
			"email": json.RawMessage(`"capture-reader@capture-proj-5k.iam.gserviceaccount.com"`),
		}, machineExamples)
		if err != nil {
			t.Fatal(err)
		}
		want := `{"email": "example-account@example-project.iam.gserviceaccount.com", "iss": "https://accounts.google.com"}`
		if !reflect.DeepEqual(decodeJSON(t, claims), decodeJSON(t, []byte(want))) {
			t.Errorf("claims = %s, want %s: Google's issuer is public and kept", claims, want)
		}
		if !slices.Equal(sanitized.Kept, []string{"/iss"}) || !slices.Equal(sanitized.Example, []string{"/email"}) {
			t.Errorf("sanitization = %+v, want /iss kept and /email an example", sanitized)
		}
	})
}

// TestCaptureRefusesAVerifiedTokenOfAnotherShape: a token that verifies is still refused when its
// payload is not the shape its mode is for, and the refusal holds none of the payload's values. A
// pod's token must be bound to a pod, so one bound to none (as `kubectl create token` mints) is
// refused. A Compute token must carry the instance, so a GKE pod's metadata answer, which carries
// none, is refused. A non-Compute token must carry none, and a person's token must name a
// Workspace domain, so a service account's is refused. Controls: each shape takes a token of its
// own kind, and its sanitized claims hold a claim the shape requires, in that claim's JSON type. A
// last row runs the command: a refused shape writes nothing.
func TestCaptureRefusesAVerifiedTokenOfAnotherShape(t *testing.T) {
	// Not parallel: its issuer's Close, at its end, closes http.DefaultTransport's idle
	// connections, which the command's verifiers of other tests would be reading through.
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "issuer-key")
	verifier, err := oidc.New(testwait.Context(t), issuer.URL(), captureAudience)
	if err != nil {
		t.Fatalf("read the test issuer: %v", err)
	}
	changed := func(claims map[string]any, change func(claims map[string]any)) map[string]any {
		change(claims)
		return claims
	}
	for _, row := range []struct {
		name   string
		shape  shape
		claims map[string]any
		// pointer and want are a control's, which verifies: its sanitized claims hold the JSON want
		// at pointer, a claim its shape requires, in that claim's JSON type. A row with neither is
		// refused.
		pointer, want string
	}{
		{name: "control: a pod-bound token", shape: podShape, claims: podClaims(issuer),
			pointer: "/kubernetes.io/pod/uid", want: `"00000000-0000-4000-8000-000000000001"`},
		{name: "a token bound to no pod, as kubectl create token mints", shape: podShape,
			claims: changed(podClaims(issuer), func(claims map[string]any) {
				delete(claims["kubernetes.io"].(map[string]any), "pod")
			})},
		{name: "a pod uid that is a number", shape: podShape,
			claims: changed(podClaims(issuer), func(claims map[string]any) {
				claims["kubernetes.io"].(map[string]any)["pod"] = map[string]any{"name": "capture-pod-3m8", "uid": json.Number("42")}
			})},
		{name: "an empty pod uid", shape: podShape,
			claims: changed(podClaims(issuer), func(claims map[string]any) {
				claims["kubernetes.io"].(map[string]any)["pod"] = map[string]any{"name": "capture-pod-3m8", "uid": ""}
			})},
		{name: "a pod claim that is not an object", shape: podShape,
			claims: changed(podClaims(issuer), func(claims map[string]any) {
				claims["kubernetes.io"].(map[string]any)["pod"] = "capture-private-pod-value"
			})},
		{name: "control: a token minted on a Compute Engine instance", shape: computeShape, claims: computeClaims(issuer),
			pointer: "/google/compute_engine/instance_id", want: `"1234567890"`},
		{name: "a GKE pod's metadata answer, which carries no Compute Engine claims", shape: computeShape,
			claims: machineClaims(issuer, true)},
		{name: "half a Compute Engine identity", shape: computeShape,
			claims: changed(computeClaims(issuer), func(claims map[string]any) {
				claims["google"] = map[string]any{"compute_engine": map[string]any{"project_id": "capture-proj-5k"}}
			})},
		{name: "a Compute instance id that is a number", shape: computeShape,
			claims: changed(computeClaims(issuer), func(claims map[string]any) {
				claims["google"].(map[string]any)["compute_engine"].(map[string]any)["instance_id"] = json.Number("8812345678901234567")
			})},
		{name: "an email_verified that is a number", shape: computeShape,
			claims: changed(computeClaims(issuer), func(claims map[string]any) { claims["email_verified"] = json.Number("1") })},
		{name: "control: a token minted off an instance", shape: nonComputeShape, claims: machineClaims(issuer, true),
			pointer: "/email_verified", want: `true`},
		{name: "a token minted on an instance, for a non-Compute capture", shape: nonComputeShape,
			claims: computeClaims(issuer)},
		{name: "control: a person's token", shape: personShape, claims: personClaims(issuer),
			pointer: "/hd", want: `"example.com"`},
		{name: "a service account's token, which names no Workspace domain", shape: personShape,
			claims: machineClaims(issuer, true)},
		{name: "an hd that is no string", shape: personShape,
			claims: changed(personClaims(issuer), func(claims map[string]any) { claims["hd"] = true })},
		{name: "an empty hosted domain", shape: personShape,
			claims: changed(personClaims(issuer), func(claims map[string]any) { claims["hd"] = "" })},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			claims, _, err := verified(testwait.Context(t), verifier, issuer.Mint(t, key, row.claims), row.shape)
			if row.pointer != "" {
				if err != nil {
					t.Fatalf("control: verified = %v; want the sanitized claims", err)
				}
				got := decodeJSON(t, claims)
				for _, step := range strings.Split(strings.TrimPrefix(row.pointer, "/"), "/") {
					object, _ := got.(map[string]any)
					got = object[step]
				}
				if want := decodeJSON(t, []byte(row.want)); !reflect.DeepEqual(got, want) {
					t.Errorf("control: the sanitized claims hold %#v at %s, want %s:\n%s", got, row.pointer, row.want, claims)
				}
				return
			}
			if err == nil {
				t.Fatalf("verified = %s, want a refusal", claims)
			}
			if claims != nil {
				t.Errorf("verified answered claims %s beside its refusal", claims)
			}
			requireNone(t, "the refusal", err.Error(), slices.Concat(podPrivate, computePrivate, personPrivate)...)
		})
	}

	t.Run("through the command, a refused shape writes nothing", func(t *testing.T) {
		t.Parallel()
		token := issuer.Mint(t, key, changed(podClaims(issuer), func(claims map[string]any) {
			delete(claims["kubernetes.io"].(map[string]any), "pod")
		}))
		out := filepath.Join(t.TempDir(), "kubernetes-pod.json")
		args, stdin := present(t, "kubernetes", token, issuer.URL(), out)
		var stderr bytes.Buffer
		if code := run(testwait.Context(t), args, strings.NewReader(stdin), &stderr); code != exitRefused {
			t.Errorf("exit %d, want %d for a token bound to no pod; stderr:\n%s", code, exitRefused, stderr.String())
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("--out after the refusal: %v, want no file", err)
		}
		requireNone(t, "stderr", stderr.String(), slices.Concat(tokenParts(token), podPrivate)...)
	})
}

// podClaims are a synthetic pod-bound projected token's claims, in the shape Kubernetes mints for a
// pod, each name made up (podPrivate). iat is written as a float with an exponent, which no issuer
// is known to write: a derived control of the rule that a time is kept as the issuer wrote it,
// where a decode and a new encode would write 1795461365.
func podClaims(issuer *oidctest.Issuer) map[string]any {
	claims := issuer.Claims("system:serviceaccount:capture-ns-4q7:capture-account-6t1", captureAudience)
	claims["iat"] = json.Number("1.795461365e9")
	claims["jti"] = "capture-jti-8f2c"
	claims["kubernetes.io"] = map[string]any{
		"namespace": "capture-ns-4q7",
		// The extra key/value are derived controls of nested allowlist filtering, not a
		// Kubernetes observation.
		"node": map[string]any{
			"name": "capture-node-9x2", "uid": "a0c3e2f4-0b1d-4c2d-9e8f-0123456789ab",
			"capture-private-node-key": "capture-private-node-value",
		},
		"pod":            map[string]any{"name": "capture-pod-3m8", "uid": "5d1b7c9e-4a2f-4f3a-8b6c-abcdef012345"},
		"serviceaccount": map[string]any{"name": "capture-account-6t1", "uid": "7e2a9c4b-6d3e-4b1f-9a0d-fedcba987654"},
		"warnafter":      json.Number("1795464965"),
	}
	return claims
}

// podPrivate are the private names of podClaims.
var podPrivate = []string{
	captureAudience, "capture-ns-4q7", "capture-account-6t1", "capture-jti-8f2c", "capture-node-9x2",
	"a0c3e2f4-0b1d-4c2d-9e8f-0123456789ab", "capture-pod-3m8", "5d1b7c9e-4a2f-4f3a-8b6c-abcdef012345",
	"7e2a9c4b-6d3e-4b1f-9a0d-fedcba987654",
	"capture-private-node-key", "capture-private-node-value",
}

// machineClaims are a synthetic Google identity token's claims for a service account, as IAM
// Credentials' generateIdToken mints them with includeEmail off an instance: aud a string, azp and
// sub the account's unique id, its email, and emailVerified as given. Each name is made up
// (machinePrivate).
func machineClaims(issuer *oidctest.Issuer, emailVerified any) map[string]any {
	claims := issuer.Claims("104000000000000000777", captureAudience)
	claims["aud"] = captureAudience
	claims["azp"] = "104000000000000000777"
	claims["email"] = "capture-reader@capture-proj-5k.iam.gserviceaccount.com"
	claims["email_verified"] = emailVerified
	return claims
}

// machinePrivate are the private names of machineClaims.
var machinePrivate = []string{captureAudience, "104000000000000000777", "capture-reader@capture-proj-5k.iam.gserviceaccount.com", "capture-proj-5k"}

// machineWant is the claims a file written from claims, machineClaims', holds, emailVerified being
// the JSON email_verified is written as.
func machineWant(claims map[string]any, emailVerified string) string {
	return `{
		"aud": "example-audience",
		"azp": "<azp>",
		"email": "example-account@example-project.iam.gserviceaccount.com",
		"email_verified": ` + emailVerified + `,
		"exp": ` + timeText(claims, "exp") + `,
		"iat": ` + timeText(claims, "iat") + `,
		"iss": "https://issuer.example",
		"sub": "100000000000000000001"
	}`
}

// machineReport is the sanitization of a file written from machineClaims.
var machineReport = report{
	Example:     []string{"/aud", "/email", "/iss", "/sub"},
	Placeholder: []string{"/azp"},
	Kept:        []string{"/email_verified", "/exp", "/iat"},
}

// computeClaims are machineClaims as a Compute Engine machine's metadata server mints them with
// format=full: the instance's own account, email_verified a boolean, and google → compute_engine,
// with project_number and instance_creation_timestamp numbers. Each name is made up
// (computePrivate).
func computeClaims(issuer *oidctest.Issuer) map[string]any {
	claims := machineClaims(issuer, true)
	claims["email"] = "capture-vm@capture-proj-5k.iam.gserviceaccount.com"
	claims["google"] = map[string]any{"compute_engine": map[string]any{
		"instance_creation_timestamp": json.Number("1795400000"),
		"instance_id":                 "8812345678901234567",
		"instance_name":               "capture-vm-2w",
		"project_id":                  "capture-proj-5k",
		"project_number":              json.Number("123456789012"),
		"zone":                        "capture-zone-1c",
	}}
	return claims
}

// computePrivate are the private names of computeClaims.
var computePrivate = append([]string{
	"capture-vm@capture-proj-5k.iam.gserviceaccount.com", "1795400000", "8812345678901234567", "capture-vm-2w",
	"123456789012", "capture-zone-1c",
}, machinePrivate...)

// personSignIn is a synthetic person's sign-in, as Google's ID token names a Workspace account:
// sub, email, email_verified and hd. Each name is made up (personPrivate).
func personSignIn() map[string]any {
	return map[string]any{
		"sub": "109876543210987654321", "email": "capture.person@capture-domain-8w.example",
		"email_verified": true, "hd": "capture-domain-8w.example",
	}
}

// personPrivate are the private names of personSignIn.
var personPrivate = []string{"109876543210987654321", "capture.person@capture-domain-8w.example", "capture-domain-8w.example"}

// personClaims are personSignIn as a token the issuer signs for captureAudience.
func personClaims(issuer *oidctest.Issuer) map[string]any {
	claims := issuer.Claims("109876543210987654321", captureAudience)
	claims["aud"] = captureAudience
	for name, value := range personSignIn() {
		claims[name] = value
	}
	return claims
}

// present is the command line that hands token to mode, out its --out: kubernetes in a file of
// its own, google-iam on standard input.
func present(t *testing.T, mode, token, issuer, out string) (args []string, stdin string) {
	t.Helper()
	trust := []string{"--issuer", issuer, "--audience", captureAudience, "--out", out}
	switch mode {
	case "kubernetes":
		return append([]string{mode, "--token-file", writeFile(t, "token", token)}, trust...), ""
	case "google-iam":
		return append([]string{mode, "--stdin-token"}, trust...), token + "\n"
	}
	t.Fatalf("no command line presents a token to the mode %s", mode)
	return nil, ""
}

// requireWritten runs args and requires the file out to be a capture document with no member
// beyond its four, its claims wantClaims, sanitized as wantReport lists, and neither the file nor
// what the command printed to hold any of secrets. It answers the file and its source.
func requireWritten(t *testing.T, args []string, stdin string, stderr interface {
	io.Writer
	String() string
}, out string, secrets []string, wantClaims string, wantReport report) ([]byte, provenance) {
	t.Helper()
	if code := run(testwait.Context(t), args, strings.NewReader(stdin), stderr); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s\nwant the verified token's claims written", code, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read --out: %v", err)
	}
	var written struct {
		About        []string        `json:"about"`
		Source       provenance      `json:"source"`
		Sanitization report          `json:"sanitization"`
		Claims       json.RawMessage `json:"claims"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&written); err != nil {
		t.Fatalf("the file is no capture document (%v):\n%s", err, data)
	}
	if got, want := decodeJSON(t, written.Claims), decodeJSON(t, []byte(wantClaims)); !reflect.DeepEqual(got, want) {
		t.Errorf("claims = %s\nwant %s", written.Claims, wantClaims)
	}
	for _, list := range []struct {
		rule      string
		got, want []string
	}{
		{"example", written.Sanitization.Example, wantReport.Example},
		{"placeholder", written.Sanitization.Placeholder, wantReport.Placeholder},
		{"masked", written.Sanitization.Masked, wantReport.Masked},
		{"kept", written.Sanitization.Kept, wantReport.Kept},
	} {
		if !slices.Equal(list.got, list.want) {
			t.Errorf("sanitization.%s = %q, want %q", list.rule, list.got, list.want)
		}
	}
	requireNone(t, "the written file", string(data), secrets...)
	requireNone(t, "stderr", stderr.String(), secrets...)
	return data, written.Source
}

// decodeJSON is data decoded with every number as its text (json.Number), so two numbers of one
// value written two ways differ.
func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return value
}

// timeText is the claim name of claims, a time the test or the issuer wrote, as JSON.
func timeText(claims map[string]any, name string) string {
	switch value := claims[name].(type) {
	case int64:
		return strconv.FormatInt(value, 10)
	case json.Number:
		return string(value)
	}
	panic("the test time claim is neither int64 nor json.Number")
}

// tokenParts are token and each segment of it.
func tokenParts(token string) []string {
	return append([]string{token}, strings.Split(token, ".")...)
}

// withPayload is token with its payload segment written from claims, its header and signature
// kept: a signature over another payload.
func withPayload(t *testing.T, token string, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	parts[1] = base64.RawURLEncoding.EncodeToString(payload)
	return strings.Join(parts, ".")
}

// requireNone fails the test for each of values that text holds.
func requireNone(t *testing.T, what, text string, values ...string) {
	t.Helper()
	for _, value := range values {
		if value != "" && strings.Contains(text, value) {
			t.Errorf("%s holds %q, which it must never hold", what, value)
		}
	}
}

// writeFile writes content to a file name of the test's own directory, and answers its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// hostOf is raw's host.
func hostOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Host
}

// consentingStderr is the person at the terminal: it keeps what the command prints, and types the
// code of the sign-in prompt in at the issuer, as the person does on a device of their own.
type consentingStderr struct {
	bytes.Buffer
	approve func(userCode string) error
	typed   int
	err     error
}

func (w *consentingStderr) Write(p []byte) (int, error) {
	if _, code, found := strings.Cut(string(p), "type the code "); found {
		w.typed++
		w.err = w.approve(strings.TrimSpace(code))
	}
	return w.Buffer.Write(p)
}

// standIn makes every client cipherclient.HTTPClient answers send over a transport of the test's
// own until the test ends. It sends a request to one of routes' hosts to the stand-in server that
// routes names for it, and keeps the body of every answer, so a row reads what Google's services or
// a sign-in issuer answered the command.
func standIn(t *testing.T, routes map[string]string) *answers {
	t.Helper()
	recorded := &answers{routes: map[string]*url.URL{}, base: &http.Transport{}}
	for host, target := range routes {
		parsed, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		recorded.routes[host] = parsed
	}
	cipherclient.SetTransport(recorded)
	t.Cleanup(func() {
		cipherclient.SetTransport(nil)
		recorded.base.CloseIdleConnections()
	})
	return recorded
}

// answers is standIn's transport.
type answers struct {
	routes map[string]*url.URL
	base   *http.Transport
	mu     sync.Mutex
	bodies [][]byte
}

func (a *answers) RoundTrip(r *http.Request) (*http.Response, error) {
	if target, ok := a.routes[r.URL.Host]; ok {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, ""
	}
	resp, err := a.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.bodies = append(a.bodies, body)
	a.mu.Unlock()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// credentials are the values the JSON answers carried under names, and each segment of each, and
// it fails the test for a name no answer carried, since a check against none of them holds
// nothing.
func (a *answers) credentials(t *testing.T, names ...string) []string {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	var found []string
	for _, name := range names {
		seen := false
		for _, body := range a.bodies {
			var answer map[string]any
			if json.Unmarshal(body, &answer) != nil {
				continue
			}
			if value, ok := answer[name].(string); ok && value != "" {
				found, seen = append(found, tokenParts(value)...), true
			}
		}
		if !seen {
			t.Errorf("no answer the command was given carried %s", name)
		}
	}
	return found
}
