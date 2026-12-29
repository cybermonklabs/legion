package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const captureAudience = "capture-audience-7d2e"

func TestCaptureRefusesAnUnverifiedPayload(t *testing.T) {
	// Not parallel: its issuers' Close, at its end, closes http.DefaultTransport's idle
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
		name   string
		mode   string
		token  func(t *testing.T) string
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

func TestCaptureWritesOnlySanitizedClaims(t *testing.T) {
	// Not parallel: t.Setenv (GCE_METADATA_HOST, the sign-in client's variables), and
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

func TestCaptureRefusesAVerifiedTokenOfAnotherShape(t *testing.T) {
	// Not parallel: its issuer's Close, at its end, closes http.DefaultTransport's idle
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
		name          string
		shape         shape
		claims        map[string]any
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

func podClaims(issuer *oidctest.Issuer) map[string]any {
	claims := issuer.Claims("system:serviceaccount:capture-ns-4q7:capture-account-6t1", captureAudience)
	claims["iat"] = json.Number("1.795461365e9")
	claims["jti"] = "capture-jti-8f2c"
	claims["kubernetes.io"] = map[string]any{
		"namespace": "capture-ns-4q7",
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

var podPrivate = []string{
	captureAudience, "capture-ns-4q7", "capture-account-6t1", "capture-jti-8f2c", "capture-node-9x2",
	"a0c3e2f4-0b1d-4c2d-9e8f-0123456789ab", "capture-pod-3m8", "5d1b7c9e-4a2f-4f3a-8b6c-abcdef012345",
	"7e2a9c4b-6d3e-4b1f-9a0d-fedcba987654",
	"capture-private-node-key", "capture-private-node-value",
}

func machineClaims(issuer *oidctest.Issuer, emailVerified any) map[string]any {
	claims := issuer.Claims("104000000000000000777", captureAudience)
	claims["aud"] = captureAudience
	claims["azp"] = "104000000000000000777"
	claims["email"] = "capture-reader@capture-proj-5k.iam.gserviceaccount.com"
	claims["email_verified"] = emailVerified
	return claims
}

var machinePrivate = []string{captureAudience, "104000000000000000777", "capture-reader@capture-proj-5k.iam.gserviceaccount.com", "capture-proj-5k"}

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

var machineReport = report{
	Example:     []string{"/aud", "/email", "/iss", "/sub"},
	Placeholder: []string{"/azp"},
	Kept:        []string{"/email_verified", "/exp", "/iat"},
}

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

var computePrivate = append([]string{
	"capture-vm@capture-proj-5k.iam.gserviceaccount.com", "1795400000", "8812345678901234567", "capture-vm-2w",
	"123456789012", "capture-zone-1c",
}, machinePrivate...)

func personSignIn() map[string]any {
	return map[string]any{
		"sub": "109876543210987654321", "email": "capture.person@capture-domain-8w.example",
		"email_verified": true, "hd": "capture-domain-8w.example",
	}
}

var personPrivate = []string{"109876543210987654321", "capture.person@capture-domain-8w.example", "capture-domain-8w.example"}

func personClaims(issuer *oidctest.Issuer) map[string]any {
	claims := issuer.Claims("109876543210987654321", captureAudience)
	claims["aud"] = captureAudience
	maps.Copy(claims, personSignIn())
	return claims
}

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

func timeText(claims map[string]any, name string) string {
	switch value := claims[name].(type) {
	case int64:
		return strconv.FormatInt(value, 10)
	case json.Number:
		return string(value)
	}
	panic("the test time claim is neither int64 nor json.Number")
}

func tokenParts(token string) []string {
	return append([]string{token}, strings.Split(token, ".")...)
}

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

func requireNone(t *testing.T, what, text string, values ...string) {
	t.Helper()
	for _, value := range values {
		if value != "" && strings.Contains(text, value) {
			t.Errorf("%s holds %q, which it must never hold", what, value)
		}
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hostOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Host
}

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
