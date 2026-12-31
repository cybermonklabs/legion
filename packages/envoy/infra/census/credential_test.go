package census

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/stretchr/testify/require"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestCensusMintsForEachReadWithoutChangingApplyIdentity(t *testing.T) {
	for _, operator := range []bool{false, true} {
		t.Run(fmt.Sprint("operator=", operator), func(t *testing.T) {
			w := newStartWorld(t)
			var holdSigner ed25519.PrivateKey
			if operator {
				public, private := holdKey(t)
				holdSigner = private
				credential, err := OperatorReader(w.fixture.CredentialsFile, w.fixture.ReaderServiceAccount, "operators", "envoy-operator", w.fixture.BrokerAudience, []ed25519.PublicKey{public})
				require.NoError(t, err)
				w.req.Credential = credential
				w.fixture.SetHoldOperator("operators", "envoy-operator")
				answerHold(t, w, signedRelease(t, private, 1))
			}
			before, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			for _, hold := range []string{"", "own"} {
				w.req.HoldID = hold
				if hold != "" {
					if operator {
						row := signedRelease(t, holdSigner, 1)
						row.Row.Phase, row.HoldID, row.Effective.Phase = "held", hold, "held"
						signedAt, err := utc(row.SignedAt)
						require.NoError(t, err)
						row.Sig, err = signedrecord.Sign(holdSigner, signedrecord.HoldRow(uint64(row.Gen), row.Row.Phase, hold, signedAt))
						require.NoError(t, err)
						answerHold(t, w, row)
					} else {
						holdOwnRow(t, w)
					}
				}
				require.NotNil(t, w.run(t).Reading)
			}
			require.Equal(t, 4, w.fixture.Effects().Mints)
			require.Equal(t, 4, w.fixture.Effects().HoldReads)
			requests := w.fixture.TokenRequests()
			if operator {
				require.Len(t, requests, 4)
				for _, request := range requests {
					require.Equal(t, censusfixturetest.TokenRequest{Namespace: "operators", Name: "envoy-operator", Audiences: []string{w.fixture.BrokerAudience}, ExpirationSeconds: 3600}, request)
				}
			} else {
				require.Empty(t, requests)
			}
			after, err := os.ReadFile(w.fixture.CredentialsFile)
			require.NoError(t, err)
			require.Equal(t, before, after)
			w.deps.clock.(advancingClock).fake.Advance(40 * time.Minute)
			require.NotNil(t, w.run(t).Reading, "a census 40 minutes after the first needs a token minted at its own read")
			require.Equal(t, 6, w.fixture.Effects().Mints)
			require.Equal(t, 6, w.fixture.Effects().HoldReads)
		})
	}
	t.Run("operator entry refuses a Google ID token", func(t *testing.T) {
		w := newStartWorld(t)
		w.fixture.SetHoldOperator("operators", "envoy-operator")
		noReading(t, w.run(t), ReasonHoldUnreadable)
		require.Equal(t, 1, w.fixture.Effects().Mints)
		require.Zero(t, w.fixture.Effects().HoldReads)
		require.Empty(t, w.fixture.TokenRequests())
	})
	t.Run("explicit credentials required", func(t *testing.T) {
		w := newStartWorld(t)
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", w.fixture.CredentialsFile)
		w.req.Credential = Credential{}
		result, err := Start(t.Context(), w.req)
		require.NoError(t, err)
		noReading(t, result, ReasonInvalidInput)
		require.Zero(t, w.fixture.Effects().Mints)
	})
	t.Run("impersonating source rejected", func(t *testing.T) {
		w := newStartWorld(t)
		raw, err := os.ReadFile(w.fixture.CredentialsFile)
		require.NoError(t, err)
		var source map[string]any
		require.NoError(t, json.Unmarshal(raw, &source))
		source["service_account_impersonation_url"] = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/foreign@example.iam.gserviceaccount.com:generateAccessToken"
		raw, err = json.Marshal(source)
		require.NoError(t, err)
		path := filepath.Join(t.TempDir(), "credentials.json")
		require.NoError(t, os.WriteFile(path, raw, 0600))
		credential, err := GoogleReader(path, w.fixture.ReaderServiceAccount, w.fixture.BrokerAudience)
		require.NoError(t, err)
		w.req.Credential = credential
		noReading(t, w.run(t), ReasonTokenMint)
	})
	t.Run("foreign federation source refused", func(t *testing.T) {
		w := newStartWorld(t)
		raw, err := os.ReadFile(w.fixture.CredentialsFile)
		require.NoError(t, err)
		var source map[string]any
		require.NoError(t, json.Unmarshal(raw, &source))
		path := source["credential_source"].(map[string]any)["file"].(string)
		require.NoError(t, os.WriteFile(path, []byte("foreign-staging-principal"), 0600))
		noReading(t, w.run(t), ReasonTokenMint)
		require.Zero(t, w.fixture.Effects().HoldReads)
	})
	for _, remaining := range []time.Duration{29 * time.Minute, 30 * time.Minute} {
		t.Run("initial token "+remaining.String(), func(t *testing.T) {
			w := newStartWorld(t)
			w.fixture.SetIDTokenSigner(func(map[string]any) string { return tokenExpiring(w.deps.clock.Now().Add(remaining)) })
			result := w.run(t)
			if remaining < 30*time.Minute {
				noReading(t, result, ReasonTokenExpiry)
				require.NotContains(t, result.NoReading.Message, "eyJ")
				require.Zero(t, w.fixture.Effects().HoldReads)
				require.Zero(t, w.fixture.Effects().Jobs)
			} else {
				require.NotNil(t, result.Reading)
			}
		})
	}
}

func TestOperatorTokenExpiresAtTheEarlierOfItsClaimAndItsStatus(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		claim, status time.Duration
		want          ReasonCode
	}{
		{"claim first", 29 * time.Minute, time.Hour, ReasonTokenExpiry},
		{"status first", time.Hour, 29 * time.Minute, ReasonTokenExpiry},
		{"both later", 31 * time.Minute, 31 * time.Minute, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			public, _ := holdKey(t)
			w := operatorWorld(t, public)
			w.hook = func(out http.ResponseWriter, r *http.Request) bool {
				if !strings.HasSuffix(r.URL.Path, "/serviceaccounts/envoy-operator/token") {
					return false
				}
				now := w.deps.clock.Now()
				response(out, http.StatusCreated, authenticationv1.TokenRequest{
					TypeMeta: metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"},
					Status:   authenticationv1.TokenRequestStatus{Token: tokenExpiring(now.Add(row.claim)), ExpirationTimestamp: metav1.NewTime(now.Add(row.status))},
				})
				return true
			}
			result := w.run(t)
			if row.want == "" {
				require.NotNil(t, result.NoReading, "the fixture's route issued no such token")
				require.Equal(t, ReasonHoldUnreadable, result.NoReading.Code)
				require.Contains(t, w.sent(), "GET /v1/nats-hold")
				return
			}
			noReading(t, result, row.want)
			require.NotContains(t, w.sent(), "GET /v1/nats-hold")
			require.Zero(t, w.fixture.Effects().Jobs)
		})
	}
}

func tokenExpiring(at time.Time) string {
	return "e30." + base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, at.Unix())) + ".c2ln"
}

//nolint:paralleltest // t.Setenv puts the ambient AWS key and the executable switch in the environment x/oauth2 reads.
func TestCredentialsAcceptOnlyFileAndURLSources(t *testing.T) {
	const (
		ambientKeyID = "AKIAIOSFODNN7EXAMPLE"
		jwtType      = "urn:ietf:params:oauth:token-type:jwt"
		awsType      = "urn:ietf:params:aws:token-type:aws4_request"
	)
	t.Setenv("AWS_ACCESS_KEY_ID", ambientKeyID)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "census-ambient-secret")
	t.Setenv("AWS_SESSION_TOKEN", "census-ambient-session")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES", "1")
	for _, row := range []struct {
		name, subjectType string
		source            func(recorder, subjectFile, program string) map[string]any
		reached           []string
	}{
		{"file", jwtType, func(_, subjectFile, _ string) map[string]any { return map[string]any{"file": subjectFile} },
			[]string{"POST /sts/token subject_token=fixture-workload-subject", "POST /sts/token subject_token=fixture-workload-subject"}},
		{"url", jwtType, func(recorder, _, _ string) map[string]any { return map[string]any{"url": recorder + "/subject"} },
			[]string{"GET /subject", "POST /sts/token subject_token=fixture-workload-subject", "GET /subject", "POST /sts/token subject_token=fixture-workload-subject"}},
		{"url JSON named field and header", jwtType, func(recorder, _, _ string) map[string]any {
			return map[string]any{"url": recorder + "/subject-json", "headers": map[string]string{"X-Census-Source": "named-field"},
				"format": map[string]string{"type": "json", "subject_token_field_name": "census_subject"}}
		}, []string{"GET /subject-json", "POST /sts/token subject_token=fixture-workload-subject", "GET /subject-json", "POST /sts/token subject_token=fixture-workload-subject"}},
		{"environment_id aws1", awsType, func(recorder, _, _ string) map[string]any {
			return map[string]any{"environment_id": "aws1", "region_url": recorder + "/region", "url": recorder + "/security-credentials",
				"regional_cred_verification_url": recorder + "/aws-sts?Action=GetCallerIdentity&Version=2011-06-15", "imdsv2_session_token_url": recorder + "/session-token"}
		}, nil},
		{"executable", jwtType, func(_, _, program string) map[string]any {
			return map[string]any{"executable": map[string]any{"command": program, "timeout_millis": 5000}}
		}, nil},
		{"file beside a key x/oauth2 does not know", jwtType, func(_, subjectFile, _ string) map[string]any {
			return map[string]any{"file": subjectFile, "certificate": map[string]any{"use_default_certificate_config": true}}
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newStartWorld(t)
			var mu sync.Mutex
			var reached []string
			recorder := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				seen := r.Method + " " + r.URL.Path
				if r.URL.Path == "/sts/token" && r.ParseForm() == nil {
					subject, _ := url.QueryUnescape(r.PostForm.Get("subject_token"))
					seen += " subject_token=" + subject
				}
				mu.Lock()
				reached = append(reached, seen)
				mu.Unlock()
				switch r.URL.Path {
				case "/subject":
					_, _ = io.WriteString(out, "fixture-workload-subject")
				case "/subject-json":
					if r.Header.Get("X-Census-Source") != "named-field" {
						http.Error(out, "missing credential-source header", http.StatusBadRequest)
						return
					}
					_, _ = io.WriteString(out, `{"unused":"not-the-subject","census_subject":"fixture-workload-subject"}`)
				case "/sts/token":
					response(out, http.StatusOK, map[string]any{"access_token": "not-a-secret-sts", "token_type": "Bearer", "expires_in": 3600})
				default:
					http.Error(out, "the recording fixture serves no "+r.URL.Path, http.StatusNotFound)
				}
			}))
			t.Cleanup(recorder.Close)
			dir := t.TempDir()
			subjectFile, program, ran := filepath.Join(dir, "subject"), filepath.Join(dir, "program"), filepath.Join(dir, "program-ran")
			require.NoError(t, os.WriteFile(subjectFile, []byte("fixture-workload-subject"), 0600))
			require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\n: > "+ran+"\nprintf '%s' '{\"version\":1,\"success\":true,\"token_type\":\""+jwtType+"\",\"id_token\":\"fixture-workload-subject\"}'\n"), 0700))
			credentials, err := json.Marshal(map[string]any{"type": "external_account", "audience": "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/example/providers/example",
				"subject_token_type": row.subjectType, "token_url": recorder.URL + "/sts/token", "credential_source": row.source(recorder.URL, subjectFile, program)})
			require.NoError(t, err)
			path := filepath.Join(dir, "credentials.json")
			require.NoError(t, os.WriteFile(path, credentials, 0600))
			w.req.Credential, err = GoogleReader(path, w.fixture.ReaderServiceAccount, w.fixture.BrokerAudience)
			require.NoError(t, err)

			result := w.run(t)
			mu.Lock()
			defer mu.Unlock()
			if row.reached == nil {
				require.Empty(t, reached, "a refused credential source reaches nothing before the exchange")
				require.NoFileExists(t, ran, "a refused credential source runs no program")
				require.Zero(t, w.fixture.Effects().Mints)
				noReading(t, result, ReasonTokenMint)
				return
			}
			require.NotNil(t, result.Reading, "%+v", result.NoReading)
			require.Equal(t, row.reached, reached)
			require.Equal(t, 2, w.fixture.Effects().Mints, "the census mints for each of its two hold reads")
		})
	}
}

func listenOffLoopback(t *testing.T) (listener net.Listener, host string) {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok || !network.IP.IsGlobalUnicast() {
			continue
		}
		if listener, err := net.Listen("tcp", net.JoinHostPort(network.IP.String(), "0")); err == nil {
			return listener, listener.Addr().String()
		}
	}
	listener, err = testport.ListenLoopback()
	require.NoError(t, err)
	return listener, "off-loopback.example:80"
}

func TestCredentialsSendNothingToAnUnencryptedAddress(t *testing.T) {
	t.Parallel()
	for _, operator := range []bool{false, true} {
		for _, field := range []string{"token_url", "credential_source.url"} {
			for _, row := range []struct {
				address  string
				redirect int
			}{
				{"http off loopback", 0},
				{"http off loopback", http.StatusFound},
				{"http off loopback", http.StatusTemporaryRedirect},
				{"http off loopback", http.StatusPermanentRedirect},
				{"http on loopback", 0},
				{"https off loopback", 0},
			} {
				t.Run(fmt.Sprintf("operator=%t/%s/%s/redirect=%d", operator, field, row.address, row.redirect), func(t *testing.T) {
					t.Parallel()
					w := newStartWorld(t)
					if operator {
						public, private := holdKey(t)
						w = operatorWorld(t, public)
						answerHold(t, w, signedRelease(t, private, 1))
					}
					received, asked := &recorder{}, &recorder{}
					server := httptest.NewUnstartedServer(received.before(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/subject" {
							_, _ = io.WriteString(out, "fixture-workload-subject")
							return
						}
						response(out, http.StatusOK, map[string]any{"access_token": "not-a-secret-sts", "token_type": "Bearer", "expires_in": 3600})
					})))
					origin := "http://" + server.Listener.Addr().String()
					routes := map[string]string{}
					trusted := httptest.NewTLSServer(http.NotFoundHandler())
					t.Cleanup(trusted.Close)
					switch row.address {
					case "http off loopback":
						require.NoError(t, server.Listener.Close())
						listener, host := listenOffLoopback(t)
						server.Listener = listener
						origin, routes[host] = "http://"+host, listener.Addr().String()
						server.Start()
						if row.redirect != 0 {
							unencrypted := origin
							redirecting := httptest.NewServer(asked.before(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
								http.Redirect(out, r, unencrypted+r.URL.Path, row.redirect)
							})))
							t.Cleanup(redirecting.Close)
							origin = redirecting.URL
						}
					case "http on loopback":
						server.Start()
					case "https off loopback":
						origin, routes["example.com:443"] = "https://example.com", server.Listener.Addr().String()
						server.StartTLS()
						trusted = server
					}
					t.Cleanup(server.Close)
					w.deps.http = &http.Client{Transport: brokerTransport(t, w, trusted, routes)}

					raw, err := os.ReadFile(w.fixture.CredentialsFile)
					require.NoError(t, err)
					var credentials map[string]any
					require.NoError(t, json.Unmarshal(raw, &credentials))
					want := "POST " + strings.SplitN(origin, "//", 2)[1] + "/sts/token "
					if field == "token_url" {
						credentials["token_url"] = origin + "/sts/token?key=address-query"
					} else {
						want = "GET " + strings.SplitN(origin, "//", 2)[1] + "/subject source-header"
						credentials["credential_source"] = map[string]any{"url": origin + "/subject?key=address-query", "headers": map[string]string{"Authorization": "source-header"}}
					}
					raw, err = json.Marshal(credentials)
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(w.fixture.CredentialsFile, raw, 0600))

					result := w.run(t)
					if row.address == "http off loopback" {
						require.Empty(t, received.requests(), "an unencrypted address receives nothing")
						require.Equal(t, censusfixturetest.Effects{}, w.fixture.Effects())
						noReading(t, result, ReasonTokenMint)
						if row.redirect == 0 {
							require.Contains(t, result.NoReading.Message, field)
						} else {
							require.Len(t, asked.requests(), 1)
						}
						require.NotContains(t, result.NoReading.Message, "address-query")
						require.NotContains(t, result.NoReading.Message, "source-header")
						return
					}
					require.NotNil(t, result.Reading, "%+v", result.NoReading)
					require.Equal(t, []string{want, want}, received.requests(), "the census mints for each of its two hold reads")
				})
			}
		}
	}
}

func TestCredentialsWithNoTokenURLExchangeAtGooglesOwnAddress(t *testing.T) {
	t.Parallel()
	w := newStartWorld(t)
	raw, err := os.ReadFile(w.fixture.CredentialsFile)
	require.NoError(t, err)
	var credentials map[string]any
	require.NoError(t, json.Unmarshal(raw, &credentials))
	delete(credentials, "token_url")
	raw, err = json.Marshal(credentials)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(w.fixture.CredentialsFile, raw, 0600))
	transport := w.fixture.Client().Transport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	var dialed []string
	transport.DialContext = func(_ context.Context, _, address string) (net.Conn, error) {
		dialed = append(dialed, address)
		return nil, errors.New("the fixture network has no such address")
	}
	w.deps.http = &http.Client{Transport: transport}
	noReading(t, w.run(t), ReasonTokenMint)
	require.Equal(t, []string{"sts.googleapis.com:443"}, dialed)
}

func TestCensusCredentialConstructorsRequireExplicitInputs(t *testing.T) {
	for _, row := range []struct{ file, account, audience string }{{"", "reader@example.iam.gserviceaccount.com", "audience"}, {"file", "", "audience"}, {"file", "reader@example.iam.gserviceaccount.com", ""}} {
		_, err := GoogleReader(row.file, row.account, row.audience)
		require.Error(t, err)
	}
	operator, _ := holdKey(t)
	keys := []ed25519.PublicKey{operator}
	_, err := OperatorReader("file", "operator@example.iam.gserviceaccount.com", "", "envoy-operator", "audience", keys)
	require.Error(t, err)
	for _, empty := range [][]ed25519.PublicKey{nil, {}} {
		_, err = OperatorReader("file", "operator@example.iam.gserviceaccount.com", "operators", "envoy-operator", "audience", empty)
		require.EqualError(t, err, "the operator's hold verify keys are required")
	}
	credential, err := OperatorReader("file", "operator@example.iam.gserviceaccount.com", "operators", "envoy-operator", "audience", keys)
	require.NoError(t, err)
	require.True(t, credential.valid())
}
