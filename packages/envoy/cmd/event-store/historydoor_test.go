package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The front door's history route as its deployment configures it, held to the same rules: a
// request to a path under /history/ carries one projected service-account token of the cluster's
// issuer, signed RS256, naming the door's audience, the history Job's service account and a pod
// of the Job (event-store-history-<five lowercase letters or digits>), issued for at most 600
// seconds and valid at the door's clock within 60 seconds; a body over 64 MiB is refused 413
// before anything else; an admitted request reaches ClickHouse as the history login, with the
// prefix stripped, its Authorization header dropped and the subject as the quota key. Every
// refusal is 403 with its reason kept.
const (
	standInIssuer   = "https://issuer.cluster.test"
	standInAudience = "store.test"
	standInSubject  = "system:serviceaccount:example:history"
	standInPod      = "event-store-history-a1b2c"
	tokenLifetime   = 600 * time.Second
	clockLeeway     = 60 * time.Second
	doorBodyLimit   = 64 << 20
)

var historyPodName = regexp.MustCompile(`^event-store-history-[a-z0-9]{5}$`)

type standInDoor struct {
	key  *rsa.PrivateKey
	kid  string
	next http.Handler
	user string
	pass string

	mu  sync.Mutex
	now time.Time
	// step advances the door's clock after each admitted request, so a copy spans as many token
	// lifetimes as a test needs without waiting for them.
	step time.Duration
	// afterRequest runs after each admitted request, with the door's clock already advanced: the
	// kubelet's refresh of the projected token file.
	afterRequest func(now time.Time)
	// intercept sees each admitted request first, as the door would forward it; a true answer
	// means it answered the request itself.
	intercept func(w http.ResponseWriter, forward *http.Request) bool
	refusals  []string
	admitted  int
	// codes are the ClickHouse exception codes of the answers the door passed on.
	codes []string
}

func newStandInDoor(t *testing.T, next http.Handler, user, pass string) *standInDoor {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &standInDoor{key: key, kid: "k1", next: next, user: user, pass: pass, now: time.Now()}
}

func (d *standInDoor) clock() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *standInDoor) refused() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.refusals...)
}

func (d *standInDoor) admittedRequests() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.admitted
}

func (d *standInDoor) refuse(w http.ResponseWriter, status int, reason string) {
	d.mu.Lock()
	d.refusals = append(d.refusals, reason)
	d.mu.Unlock()
	http.Error(w, reason, status)
}

// token signs claims with the door's issuer key.
func (d *standInDoor) token(t *testing.T, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": d.kid, "typ": "JWT"})
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, d.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// jobToken is the history Job's projected token as the kubelet writes it at issued.
func (d *standInDoor) jobToken(t *testing.T, issued time.Time) string {
	t.Helper()
	return d.token(t, map[string]any{
		"iss": standInIssuer, "aud": []string{standInAudience}, "sub": standInSubject,
		"iat": issued.Unix(), "nbf": issued.Unix(), "exp": issued.Add(tokenLifetime).Unix(),
		"kubernetes.io": map[string]any{"namespace": "example", "pod": map[string]any{"name": standInPod}},
	})
}

// setHooks sets intercept and afterRequest while no request runs.
func (d *standInDoor) setHooks(intercept func(http.ResponseWriter, *http.Request) bool, afterRequest func(time.Time)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.intercept, d.afterRequest = intercept, afterRequest
}

// kubelet keeps a projected token file: it writes a token when it starts, and a new one once the
// held token has lived 80% of its lifetime, as the kubelet refreshes a projected token. The door's
// request goroutines refresh it while a test writes it, so one write runs at a time.
type kubelet struct {
	t    *testing.T
	door *standInDoor
	path string

	mu     sync.Mutex
	issued time.Time
	writes int
}

func newKubelet(t *testing.T, door *standInDoor) *kubelet {
	t.Helper()
	k := &kubelet{t: t, door: door, path: filepath.Join(t.TempDir(), "token")}
	k.write(door.clock())
	return k
}

func (k *kubelet) write(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.writeLocked(now)
}

func (k *kubelet) writeLocked(now time.Time) {
	k.issued = now
	k.writes++
	// The kubelet replaces the file whole, so a reader sees the old token or the new one.
	next := k.path + ".next"
	if err := os.WriteFile(next, []byte(k.door.jobToken(k.t, now)+"\n"), 0o600); err != nil {
		k.t.Error(err)
		return
	}
	if err := os.Rename(next, k.path); err != nil {
		k.t.Error(err)
	}
}

func (k *kubelet) refresh(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if now.Sub(k.issued) >= tokenLifetime*8/10 {
		k.writeLocked(now)
	}
}

// written is how many tokens the kubelet has written.
func (k *kubelet) written() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.writes
}

func (d *standInDoor) verify(r *http.Request) (string, bool) {
	authorizations := r.Header.Values("Authorization")
	if len(authorizations) != 1 || !strings.HasPrefix(authorizations[0], "Bearer ") {
		return "the request carries no Authorization header", false
	}
	parts := strings.Split(strings.TrimPrefix(authorizations[0], "Bearer "), ".")
	if len(parts) != 3 {
		return fmt.Sprintf("the token has %d parts separated by dots, not 3", len(parts)), false
	}
	var header map[string]any
	var claims map[string]any
	headerBytes, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	claimBytes, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	signature, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || json.Unmarshal(headerBytes, &header) != nil || json.Unmarshal(claimBytes, &claims) != nil {
		return "the token does not decode as base64url JSON", false
	}
	if claims["iss"] != standInIssuer {
		return "the issuer is none of the issuers this door is given", false
	}
	if header["alg"] != "RS256" || header["kid"] != d.kid {
		return "the token's header names another algorithm or key", false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&d.key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
		return "the signature does not verify", false
	}
	if !namesAudience(claims["aud"]) {
		return "the audience does not name the door's", false
	}
	issued, okIssued := claims["iat"].(float64)
	expires, okExpires := claims["exp"].(float64)
	if !okIssued || !okExpires {
		return "the token's exp or iat is not a time", false
	}
	now := d.clock()
	if now.After(time.Unix(int64(expires), 0).Add(clockLeeway)) || now.Before(time.Unix(int64(issued), 0).Add(-clockLeeway)) {
		return "the token's time does not cover now", false
	}
	if claims["sub"] != standInSubject {
		return "the token does not name the history service account", false
	}
	kube, _ := claims["kubernetes.io"].(map[string]any)
	pod, _ := kube["pod"].(map[string]any)
	name, _ := pod["name"].(string)
	if !historyPodName.MatchString(name) {
		return "the token does not name a history Job pod", false
	}
	if lifetime := expires - issued; lifetime != float64(int64(lifetime)) || issued != float64(int64(issued)) || lifetime <= 0 || lifetime > tokenLifetime.Seconds() {
		return "the token lifetime is not at most 600 seconds", false
	}
	return "", true
}

func namesAudience(claim any) bool {
	switch aud := claim.(type) {
	case string:
		return aud == standInAudience
	case []any:
		for _, a := range aud {
			if a == standInAudience {
				return true
			}
		}
	}
	return false
}

func (d *standInDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > doorBodyLimit {
		d.refuse(w, http.StatusRequestEntityTooLarge, "the body is over the door's limit")
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/history/") {
		d.refuse(w, http.StatusNotFound, "no route")
		return
	}
	if reason, ok := d.verify(r); !ok {
		d.refuse(w, http.StatusForbidden, reason)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, doorBodyLimit+1))
	if err != nil || len(body) > doorBodyLimit {
		d.refuse(w, http.StatusRequestEntityTooLarge, "the body is over the door's limit")
		return
	}
	forward := r.Clone(r.Context())
	forward.URL.Path = "/" + strings.TrimPrefix(r.URL.Path, "/history/")
	forward.RequestURI = ""
	forward.Body = io.NopCloser(bytes.NewReader(body))
	forward.ContentLength = int64(len(body))
	forward.Header.Del("Authorization")
	forward.Header.Set("X-ClickHouse-User", d.user)
	forward.Header.Set("X-ClickHouse-Key", d.pass)
	forward.Header.Set("X-ClickHouse-Quota", standInSubject)
	d.mu.Lock()
	d.admitted++
	intercept := d.intercept
	d.mu.Unlock()
	if intercept == nil || !intercept(w, forward) {
		d.next.ServeHTTP(w, forward)
	}
	d.mu.Lock()
	if code := w.Header().Get("X-ClickHouse-Exception-Code"); code != "" {
		d.codes = append(d.codes, code)
	}
	d.now = d.now.Add(d.step)
	now, after := d.now, d.afterRequest
	d.mu.Unlock()
	if after != nil {
		after(now)
	}
}

func (d *standInDoor) exceptionCodes() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.codes...)
}
