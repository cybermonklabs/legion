package codegraphbases

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReadyRequiresMatchingLiveRegistration(t *testing.T) {
	const (
		endpointEnv = "CODEGRAPH_BASES_REGISTRATION_URL"
		tokenEnv    = "CODEGRAPH_BASES_REGISTRATION_TOKEN"
		testEnv     = "CODEGRAPH_BASES_REGISTRATION_TEST"
		endpoint    = "/api/v1/codegraph-engine/registration"
		release     = "v1.6.7"
		fakeToken   = "example-registration-token"
	)
	settingsDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"CODEGRAPH_PARSE_TIMEOUT_MS":"15000","CODEGRAPH_VALUE_REFS":"0"}`)))

	for _, tc := range []struct {
		name         string
		testMode     string
		token        string
		status       int
		override     map[string]any
		omit         string
		malformed    bool
		oversized    bool
		redirect     bool
		disconnect   bool
		configError  string
		changeRegion string
		changeEngine func(*Engine)
		wantReady    bool
	}{
		{name: "active default production", wantReady: true},
		{name: "preparing explicit production", testMode: "false", override: map[string]any{"state": "preparing"}, wantReady: true},
		{name: "active explicit test with bearer", testMode: "true", token: fakeToken, wantReady: true},
		{name: "endpoint missing", configError: endpointEnv},
		{name: "invalid row set selector", testMode: "1", configError: testEnv},
		{name: "registration missing", status: http.StatusNotFound},
		{name: "registration unavailable", status: http.StatusServiceUnavailable},
		{name: "registration disconnected", disconnect: true},
		{name: "registration unauthorized", status: http.StatusUnauthorized, token: fakeToken},
		{name: "malformed response", malformed: true},
		{name: "oversized response", oversized: true},
		{name: "redirected response", token: fakeToken, redirect: true},
		{name: "retired registration", override: map[string]any{"state": "retired"}},
		{name: "missing state", omit: "state"},
		{name: "wrong hash", override: map[string]any{"hash": gateOtherHash}},
		{name: "swapped bucket regions", override: map[string]any{"buckets": BucketPair{"central": gateBuckets["west"], "west": gateBuckets["central"]}}},
		{name: "extra bucket region", override: map[string]any{"buckets": BucketPair{"central": gateBuckets["central"], "west": gateBuckets["west"], "east": "example-bases-east"}}},
		{name: "wrong release", override: map[string]any{"release": "v1.6.8"}},
		{name: "wrong settings digest", override: map[string]any{"settings_digest": gateOtherHash}},
		{name: "uppercase settings digest", override: map[string]any{"settings_digest": strings.ToUpper(settingsDigest)}},
		{name: "central index release mismatch", changeRegion: "central", changeEngine: func(engine *Engine) { engine.Release = "v1.6.8" }},
		{name: "west index release mismatch", changeRegion: "west", changeEngine: func(engine *Engine) { engine.Release = "v1.6.8" }},
		{name: "central index settings mismatch", changeRegion: "central", changeEngine: func(engine *Engine) {
			engine.Settings["CODEGRAPH_VALUE_REFS"] = "1"
		}},
		{name: "west index settings mismatch", changeRegion: "west", changeEngine: func(engine *Engine) {
			engine.Settings["CODEGRAPH_VALUE_REFS"] = "1"
		}},
		{name: "test registration for production", override: map[string]any{"test": true}},
		{name: "production registration for test", testMode: "true", override: map[string]any{"test": false}},
		{name: "production row set missing", omit: "test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(testEnv, tc.testMode)
			if tc.testMode == "" {
				if err := os.Unsetenv(testEnv); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv(tokenEnv, tc.token)

			fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
			for region, bucket := range gateBuckets {
				fixture.sources(t, bucket, 1, gateRepo)
				entry := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
				index := gateTestIndex(entry)
				index.Engine.Release = release
				index.Engine.Settings = map[string]string{
					"CODEGRAPH_VALUE_REFS":       "0",
					"CODEGRAPH_PARSE_TIMEOUT_MS": "15000",
				}
				if region == tc.changeRegion {
					tc.changeEngine(&index.Engine)
				}
				fixture.index(t, bucket, gateRepo, index)
			}
			store, client := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))

			wantTest := tc.testMode == "true"
			evidence := map[string]any{
				"buckets":         gateBuckets,
				"hash":            gateHash,
				"release":         release,
				"settings_digest": settingsDigest,
				"state":           "active",
				"test":            wantTest,
			}
			for field, value := range tc.override {
				evidence[field] = value
			}
			delete(evidence, tc.omit)
			body, err := json.Marshal(evidence)
			if err != nil {
				t.Fatal(err)
			}
			if tc.malformed {
				body = []byte(`{"state":`)
			}
			if tc.oversized {
				body = append(body, bytes.Repeat([]byte(" "), 1<<20)...)
			}
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			var wantAuth []string
			if tc.token != "" {
				wantAuth = []string{"Bearer " + tc.token}
			}
			wantQuery := "hash=" + gateHash + "&test=" + strconv.FormatBool(wantTest)
			var requested atomic.Bool
			var redirected atomic.Bool
			registration := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect-target" {
					redirected.Store(true)
					_, _ = w.Write(body)
					return
				}
				requested.Store(true)
				query, err := url.ParseQuery(r.URL.RawQuery)
				if r.Method != http.MethodGet || r.URL.EscapedPath() != endpoint || err != nil || query.Encode() != wantQuery {
					t.Errorf("registration request = %s %s, want GET %s?%s", r.Method, r.URL, endpoint, wantQuery)
					http.NotFound(w, r)
					return
				}
				if got := r.Header.Values("Authorization"); !slices.Equal(got, wantAuth) {
					t.Errorf("registration Authorization did not match configuration (header count %d, want %d)", len(got), len(wantAuth))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if tc.disconnect {
					panic(http.ErrAbortHandler)
				}
				if tc.redirect {
					http.Redirect(w, r, "/redirect-target", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if tc.oversized {
					_, _ = w.Write(body)
					return
				}
				if _, err := w.Write(body); err != nil {
					t.Errorf("write registration response: %v", err)
				}
			}))
			t.Cleanup(registration.Close)
			registrationURL := registration.URL + endpoint
			if tc.configError == endpointEnv {
				registrationURL = ""
			}
			t.Setenv(endpointEnv, registrationURL)

			var out bytes.Buffer
			image := ImageIdentity{Hash: gateHash, Release: release, Settings: map[string]string{
				"CODEGRAPH_VALUE_REFS":       "0",
				"CODEGRAPH_PARSE_TIMEOUT_MS": "15000",
			}}
			err = Ready(t.Context(), store, gateBuckets, image, client, &out)
			if (err == nil) != tc.wantReady {
				t.Fatalf("Ready error = %v, want ready %t\n%s", err, tc.wantReady, &out)
			}
			if tc.configError != "" && !strings.Contains(err.Error(), tc.configError) {
				t.Errorf("Ready error = %v, want %s", err, tc.configError)
			}
			if tc.configError == "" && tc.changeEngine == nil && !requested.Load() {
				t.Error("Ready did not read the registration endpoint")
			}
			if redirected.Load() {
				t.Error("Ready followed the registration redirect")
			}
			if tc.wantReady {
				lines := strings.Split(out.String(), "\n")
				for _, bucket := range gateBuckets {
					checkGateLine(t, lines, "repo="+gateRepo+" bucket="+bucket+" status=ready", "generation="+gateGeneration)
				}
			}
		})
	}
}

func TestRegistrationEndpointProtectsBearer(t *testing.T) {
	const remote = "http://192.0.2.1/api/v1/codegraph-engine/registration"
	if _, err := registrationEndpoint(remote, "example-token"); err == nil {
		t.Fatal("registration endpoint accepted a bearer token over non-loopback HTTP")
	}
	for _, endpoint := range []string{remote, "https://192.0.2.1/api/v1/codegraph-engine/registration", "http://127.0.0.1/api/v1/codegraph-engine/registration", "http://[::1]/api/v1/codegraph-engine/registration"} {
		token := "example-token"
		if endpoint == remote {
			token = ""
		}
		if _, err := registrationEndpoint(endpoint, token); err != nil {
			t.Errorf("registration endpoint %q: %v", endpoint, err)
		}
	}
}
