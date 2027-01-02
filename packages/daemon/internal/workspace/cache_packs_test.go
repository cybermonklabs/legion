package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache/fakegcs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const testPacksBucket = "example-legion-packs"

const testPacksPrefix = "acme/widgets/objects/pack/"

type packsCache struct {
	tar    *fakeCache
	clone  string
	double *fakegcs.Server
	host   string
	skew   atomic.Int64
	gitDir string

	mu           sync.Mutex
	manifest     PackManifest
	packs        http.HandlerFunc
	packsAsked   int
	packsBearers []string
	leftAtTar    []string
}

func newPacksCache(t *testing.T, clone string, notReady int) *packsCache {
	t.Helper()
	c := &packsCache{tar: &fakeCache{body: cacheTar(t, clone), notReady: notReady}, clone: clone}
	double, err := fakegcs.New(fakegcs.Options{Root: t.TempDir(), Now: func() time.Time { return time.Now().Add(time.Duration(c.skew.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(double)
	t.Cleanup(server.Close)
	c.double, c.host = double, server.Listener.Addr().String()
	c.manifest = c.publish(t)
	return c
}

func (c *packsCache) publish(t *testing.T) PackManifest {
	t.Helper()
	manifest := PackManifest{Bucket: testPacksBucket}
	err := filepath.WalkDir(c.clone, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == c.clone {
			return err
		}
		relative, err := filepath.Rel(c.clone, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if !CacheEntry(name, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, pack := strings.CutPrefix(name, "objects/pack/")
		if !pack {
			manifest.Refs = append(manifest.Refs, PackRef{Path: name, Bytes: body})
			return nil
		}
		manifest.Objects = append(manifest.Objects, c.put(t, testPacksPrefix+file, body))
		return nil
	})
	if err != nil {
		t.Fatalf("publish the clone %s: %v", c.clone, err)
	}
	slices.SortFunc(manifest.Objects, func(a, b PackObject) int { return strings.Compare(packFirst(a.Name), packFirst(b.Name)) })
	if len(manifest.Objects) != 2 {
		t.Fatalf("the clone %s holds the objects %v, not one pack and its index", c.clone, manifest.Objects)
	}
	return manifest
}

func packFirst(name string) string {
	if stem, pack := strings.CutSuffix(name, ".pack"); pack {
		return stem + ".0"
	}
	return strings.TrimSuffix(name, ".idx") + ".1"
}

func (c *packsCache) put(t *testing.T, name string, body []byte) PackObject {
	t.Helper()
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if _, err := c.double.Put(testPacksBucket, name, bytes.NewReader(body), map[string]string{"sha256": digest}); err != nil {
		t.Fatal(err)
	}
	return PackObject{Name: name, Size: int64(len(body)), SHA256: digest, URL: c.sign(t, name)}
}

func (c *packsCache) sign(t *testing.T, name string) string {
	t.Helper()
	date := time.Now().UTC().Format("20060102T150405Z")
	scope := date[:8] + "/auto/storage/goog4_request"
	query := "X-Goog-Algorithm=GOOG4-RSA-SHA256&X-Goog-Credential=" + v4Escape(fakegcs.DefaultEmail+"/"+scope) +
		"&X-Goog-Date=" + date + "&X-Goog-Expires=900&X-Goog-SignedHeaders=host"
	objectPath := "/" + testPacksBucket + "/" + name
	host, _, ok := strings.Cut(c.host, ":")
	if !ok {
		t.Fatalf("the double's address %s names no port", c.host)
	}
	canonical := strings.Join([]string{http.MethodGet, objectPath, query, "host:" + host, "", "host", "UNSIGNED-PAYLOAD"}, "\n")
	digest := sha256.Sum256([]byte(canonical))
	toSign := strings.Join([]string{"GOOG4-RSA-SHA256", date, scope, hex.EncodeToString(digest[:])}, "\n")
	return "http://" + c.host + objectPath + "?" + query + "&X-Goog-Signature=" + hex.EncodeToString(c.signBlob(t, []byte(toSign)))
}

func (c *packsCache) signBlob(t *testing.T, payload []byte) []byte {
	t.Helper()
	request, err := json.Marshal(map[string]string{"payload": base64.StdEncoding.EncodeToString(payload)})
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post("http://"+c.host+"/v1/projects/-/serviceAccounts/"+fakegcs.DefaultEmail+":signBlob", "application/json", bytes.NewReader(request))
	if err != nil {
		t.Fatalf("signBlob: %v", err)
	}
	defer response.Body.Close()
	var answer struct {
		SignedBlob string `json:"signedBlob"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("signBlob answered %s (%v)", response.Status, err)
	}
	signature, err := base64.StdEncoding.DecodeString(answer.SignedBlob)
	if err != nil {
		t.Fatal(err)
	}
	return signature
}

func v4Escape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
	}
	return b.String()
}

func (c *packsCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/packs":
		c.mu.Lock()
		c.packsAsked++
		c.packsBearers = append(c.packsBearers, r.Header.Get("Authorization"))
		answer, manifest := c.packs, c.manifest
		c.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+testCacheToken {
			http.Error(w, "the repository cache's token is required", http.StatusUnauthorized)
			return
		}
		w.Header().Set(CacheRepositoryHeader, "acme/widgets")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
	case r.Method == http.MethodGet && r.URL.Path == "/tar":
		left := c.staged()
		c.mu.Lock()
		c.leftAtTar = append(c.leftAtTar, left...)
		c.mu.Unlock()
		c.tar.ServeHTTP(w, r)
	default:
		c.tar.ServeHTTP(w, r)
	}
}

func (c *packsCache) staged() []string {
	var found []string
	if c.gitDir == "" {
		return found
	}
	for _, part := range []string{"objects/pack", "refs", "packed-refs"} {
		_ = filepath.WalkDir(filepath.Join(c.gitDir, part), func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() {
				found = append(found, path)
			}
			return nil
		})
	}
	return found
}

func (c *packsCache) serve(t *testing.T, gitDir string) string {
	t.Helper()
	server := httptest.NewServer(c)
	t.Cleanup(server.Close)
	c.gitDir = gitDir
	return server.URL
}

func (c *packsCache) edit(change func(m *PackManifest)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.manifest)
}

func (c *packsCache) answer(answer http.HandlerFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.packs = answer
}

func (m *PackManifest) object(suffix string) *PackObject {
	for i := range m.Objects {
		if strings.HasSuffix(m.Objects[i].Name, suffix) {
			return &m.Objects[i]
		}
	}
	return nil
}

func (c *packsCache) elsewhere(t *testing.T, serve func(w http.ResponseWriter, r *http.Request, body []byte)) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, ok := strings.CutPrefix(r.URL.Path, "/"+testPacksBucket+"/"+testPacksPrefix)
		body, err := os.ReadFile(filepath.Join(c.clone, "objects", "pack", path.Base(file)))
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		serve(w, r, body)
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		testwait.Returns(t, "the bucket double's handlers to return", server.Close)
	})
	return server.Listener.Addr().String()
}

func moved(t *testing.T, address, host string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = host
	return u.String()
}

//nolint:paralleltest // the stalled-download row replaces downloadWindow, which every bucket read uses. It runs alone before the other rows start together.
func TestStreamCacheFallsBackFromPacksToTar(t *testing.T) {
	unavailable := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(CacheRepositoryHeader, "acme/widgets")
		http.Error(w, "the repository cache has listed no complete set of packs in its bucket yet", http.StatusServiceUnavailable)
	}
	for _, tc := range []struct {
		name                 string
		edit                 func(t *testing.T, run *recordingRunner, c *packsCache)
		took                 map[string]time.Duration
		source, reason, says string
		fails                string
		outside              bool
		alone                bool
	}{
		{name: "a bucket whose every part holds fills the clone", source: SourceBucket},
		{name: "a cache with no bucket answers the mux's plain 404", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) { c.answer(http.NotFound) },
			source: SourceTar, reason: reasonNotServed},
		{name: "a cache with no listed set answers 503", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) { c.answer(unavailable) },
			source: SourceTar, reason: reasonUnavailable + ": GET ", says: "/packs answered 503 Service Unavailable"},
		{name: "an answer that is no manifest", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.answer(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(CacheRepositoryHeader, "acme/widgets")
				_, _ = w.Write([]byte(`{"bucket":"` + testPacksBucket + `","refs":[`))
			})
		}, source: SourceTar, reason: reasonInvalid + ": GET ", says: "/packs answered no manifest"},
		{name: "a manifest with an invalid S3 bucket name", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			const bucket = "example_legion_packs"
			const signing = "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature="
			signature := strings.Repeat("a", 64)
			c.edit(func(m *PackManifest) {
				m.Bucket = "s3://" + bucket
				for i := range m.Objects {
					object := &m.Objects[i]
					object.URL = "http://" + c.host + "/" + bucket + "/" + object.Name + signing + signature
				}
			})
		}, source: SourceTar, reason: reasonInvalid, says: `it names the bucket "example_legion_packs", which is no general-purpose Amazon S3 bucket's name`},
		{name: "a manifest that lists no ref", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) { m.Refs = []PackRef{} })
		}, source: SourceTar, reason: reasonInvalid, says: "it lists no ref"},
		{name: "a manifest that lists no object", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) { m.Objects = []PackObject{} })
		}, source: SourceTar, reason: reasonInvalid, says: "it lists no object"},
		{name: "a manifest that lists neither a ref nor an object", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) { m.Refs, m.Objects = []PackRef{}, []PackObject{} })
		}, source: SourceTar, reason: reasonInvalid, says: "it lists no ref"},
		{name: "a pack listed without its index", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				m.Objects = slices.DeleteFunc(m.Objects, func(o PackObject) bool { return strings.HasSuffix(o.Name, ".idx") })
			})
		}, source: SourceTar, reason: reasonInvalid, says: ".pack without " + testPacksPrefix},
		{name: "a pack and its index listed twice", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) { m.Objects = append(m.Objects, m.Objects...) })
		}, source: SourceTar, reason: reasonInvalid, says: "twice"},
		{name: "a ref a clone does not take", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				m.Refs = append(m.Refs, PackRef{Path: "config", Bytes: []byte("[core]\n\tfsmonitor = true\n")})
			})
		}, source: SourceTar, reason: reasonInvalid, says: `the ref "config", which is not one of a repository's refs`},
		{name: "an object of another repository", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				m.object(".pack").Name = strings.Replace(m.object(".pack").Name, "acme/widgets/", "acme/gadgets/", 1)
			})
		}, source: SourceTar, reason: reasonInvalid, says: "which is no pack or index of acme/widgets"},
		{name: "an address at another host", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				u, err := url.Parse(m.object(".pack").URL)
				if err != nil {
					t.Fatal(err)
				}
				u.Scheme, u.Host = "https", "storage.example.invalid"
				m.object(".pack").URL = u.String()
			})
		}, source: SourceTar, reason: reasonInvalid, says: "an address that is neither at https://storage.googleapis.com nor at http:// on a loopback address"},
		{name: "an object of another size", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) { m.object(".pack").Size-- })
		}, source: SourceTar, reason: reasonSize, says: ".pack: the bucket sends "},
		{name: "a pack whose bytes the bucket changed", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			if err := c.double.Corrupt(testPacksBucket, c.manifest.object(".pack").Name); err != nil {
				t.Fatal(err)
			}
		}, source: SourceTar, reason: reasonSHA256, says: ".pack: its bytes have the SHA-256 "},
		{name: "an index whose bytes the bucket changed", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			if err := c.double.Corrupt(testPacksBucket, c.manifest.object(".idx").Name); err != nil {
				t.Fatal(err)
			}
		}, source: SourceTar, reason: reasonSHA256, says: ".idx: its bytes have the SHA-256 "},
		{name: "a download of an object the bucket does not hold", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			absent := testPacksPrefix + "pack-" + strings.Repeat("0", 40)
			c.edit(func(m *PackManifest) {
				for i := range m.Objects {
					m.Objects[i].Name = absent + path.Ext(m.Objects[i].Name)
					m.Objects[i].URL = c.sign(t, m.Objects[i].Name)
				}
			})
		}, source: SourceTar, reason: reasonDownload, says: "the bucket answered 404 Not Found (NoSuchKey)"},
		{name: "a download cut off mid-body", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			host := c.elsewhere(t, func(w http.ResponseWriter, _ *http.Request, body []byte) {
				_, _ = w.Write(body[:len(body)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			})
			c.edit(func(m *PackManifest) { m.object(".pack").URL = moved(t, m.object(".pack").URL, host) })
		}, source: SourceTar, reason: reasonDownload, says: ".pack: unexpected EOF"},
		{name: "a download whose signature the bucket refuses", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				u, err := url.Parse(m.object(".pack").URL)
				if err != nil {
					t.Fatal(err)
				}
				query := u.Query()
				signature := []byte(query.Get("X-Goog-Signature"))
				if last := len(signature) - 1; signature[last] == '0' {
					signature[last] = '1'
				} else {
					signature[last] = '0'
				}
				query.Set("X-Goog-Signature", string(signature))
				u.RawQuery = query.Encode()
				m.object(".pack").URL = u.String()
			})
		}, source: SourceTar, reason: reasonDownload, says: ".pack: the bucket answered 403 Forbidden (SignatureDoesNotMatch)"},
		{name: "a download past its address's expiry", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.skew.Store(int64(BucketFetchTimeout + time.Minute))
		}, source: SourceTar, reason: reasonDownload, says: "the bucket answered 403 Forbidden (ExpiredToken)"},
		{name: "a download that stalls below the low-speed bound", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			released := make(chan time.Time)
			var reached atomic.Int32
			host := c.elsewhere(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				_, _ = w.Write(body[:len(body)/2])
				w.(http.Flusher).Flush()
				if reached.Add(1) == 2 {
					close(released)
				}
				<-r.Context().Done()
			})
			saved := downloadWindow
			downloadWindow = func(time.Duration) <-chan time.Time { return released }
			t.Cleanup(func() { downloadWindow = saved })
			c.edit(func(m *PackManifest) {
				for i := range m.Objects {
					m.Objects[i].URL = moved(t, m.Objects[i].URL, host)
				}
			})
		}, source: SourceTar, reason: reasonDownload, says: "the bucket delivered less than 1048576 bytes in 5m0s, the low-speed bound below which a download is ended", alone: true},
		{name: "a pack whose trailer git refuses, whatever its SHA-256 vouches for", edit: func(t *testing.T, _ *recordingRunner, c *packsCache) {
			body, err := os.ReadFile(packOf(t, c.clone))
			if err != nil {
				t.Fatal(err)
			}
			body[len(body)/2] ^= 0xff
			c.edit(func(m *PackManifest) { *m.object(".pack") = c.put(t, m.object(".pack").Name, body) })
		}, source: SourceTar, reason: reasonGit, says: ".pack, which does not verify"},
		{name: "refs that name a commit the packs do not hold", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.edit(func(m *PackManifest) {
				m.Refs = append(m.Refs, PackRef{Path: "refs/heads/broken", Bytes: []byte(strings.Repeat("1234567890", 4) + "\n")})
			})
		}, source: SourceTar, reason: reasonGit, says: "the repository cache's history is not whole: git fsck --connectivity-only failed"},
		{name: "a history check that runs past what is left of the attempt's bound", took: map[string]time.Duration{"bucket fsck": BucketFetchTimeout + time.Second},
			source: SourceTar, reason: reasonGit + ": the bucket attempt's " + BucketFetchTimeout.String() + " bound ran out while checking the history is whole"},
		{name: "an answer naming another repository is refused", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.answer(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(CacheRepositoryHeader, "acme/gadgets")
				_, _ = w.Write([]byte(`{}`))
			})
		}, fails: "is the repository cache of acme/gadgets, not of acme/widgets", outside: true},
		{name: "an answer refusing the pod's token is refused", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.answer(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "the repository cache's token is required", http.StatusUnauthorized)
			})
		}, fails: "/packs answered 401 Unauthorized: it is not the cache whose token this pod holds", outside: true},
		{name: "a /tar naming another repository after the bucket failed", edit: func(_ *testing.T, _ *recordingRunner, c *packsCache) {
			c.answer(unavailable)
			c.tar.tarRepo = "acme/gadgets"
		}, source: SourceTar, reason: reasonUnavailable, fails: "is the repository cache of acme/gadgets, not of acme/widgets", outside: true},
		{name: "a /tar whose history does not verify after the bucket failed", edit: func(t *testing.T, run *recordingRunner, c *packsCache) {
			c.answer(unavailable)
			c.tar.body = cacheTar(t, corruptCacheOf(t, run.remote))
		}, source: SourceTar, reason: reasonUnavailable, fails: "which does not verify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.alone {
				t.Parallel()
			}
			run := newLocalRunner(t)
			pushRemoteBranch(t, run.remote, "main", "history.txt")
			c := newPacksCache(t, cacheOf(t, run.remote), 0)
			work := t.TempDir()
			runSetup(t, work, "git", "init", "--quiet", work)
			gitDir := filepath.Join(work, ".git")
			address := c.serve(t, gitDir)
			if tc.edit != nil {
				tc.edit(t, run, c)
			}
			var runner Runner = run
			var streamClock Clock = clock.Real()
			if tc.took != nil {
				test := newTestClock()
				streamClock = test
				runner = &slowSteps{recordingRunner: run, clock: test, step: bucketFirst(fillStep), took: tc.took, timeouts: map[string][]time.Duration{}}
			}
			report, err := StreamCache(context.Background(), runner, cacheStream(address, streamClock, func(string) {}), gitDir)
			t.Logf("the clone's source: %q, because %q; the fill's failure: %v", report.Source, report.TarReason, err)
			if tc.fails == "" && err != nil {
				t.Fatalf("StreamCache = %+v, %v", report, err)
			}
			if tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails) || errors.Is(err, ErrOutsideVolume) != tc.outside) {
				t.Fatalf("StreamCache = %+v, %v; want it failed naming %q, outside the volume %t", report, err, tc.fails, tc.outside)
			}
			if report.Source != tc.source || !strings.HasPrefix(report.TarReason, tc.reason) || !strings.Contains(report.TarReason, tc.says) ||
				tc.reason == reasonNotServed && report.TarReason != reasonNotServed {
				t.Errorf("the report says the source %q for %q, want %q for a reason beginning %q and holding %q", report.Source, report.TarReason, tc.source, tc.reason, tc.says)
			}
			secrets := []string{"X-Goog-", testCacheToken}
			for _, object := range c.manifest.Objects {
				if u, err := url.Parse(object.URL); err == nil {
					secrets = append(secrets, u.RawQuery, u.Query().Get("X-Goog-Signature"))
				}
			}
			for _, secret := range secrets {
				if secret != "" && (strings.Contains(report.TarReason, secret) || err != nil && strings.Contains(err.Error(), secret)) {
					t.Errorf("the reason %q or the failure %v names %q", report.TarReason, err, secret)
				}
			}
			downloads := c.double.Count(fakegcs.RouteDownload)
			if downloads.WithAuthorization != 0 {
				t.Errorf("%d of the bucket's %d downloads carried an Authorization header", downloads.WithAuthorization, downloads.Requests)
			}
			if tc.reason == reasonInvalid && downloads.Requests != 0 {
				t.Errorf("the fill refused the manifest as invalid after it asked the bucket for %d downloads, not before any", downloads.Requests)
			}
			if c.packsAsked != 1 || c.packsBearers[0] != "Bearer "+testCacheToken {
				t.Errorf("/packs was asked %d times, presenting %q, want once with the cache's token", c.packsAsked, c.packsBearers)
			}
			if len(c.leftAtTar) != 0 {
				t.Errorf("/tar was asked while the clone's .git held %q, which the bucket's attempt left", c.leftAtTar)
			}
			wantTars := 0
			if tc.source == SourceTar {
				wantTars = 1
			}
			if c.tar.tarAsked != wantTars {
				t.Errorf("StreamCache asked /tar %d times, want %d", c.tar.tarAsked, wantTars)
			}
			assertNoGitHubTransfer(t, run)
			if tc.fails != "" {
				return
			}
			switch tc.source {
			case SourceBucket:
				var want []BucketObject
				var size int64
				for _, object := range c.manifest.Objects {
					want = append(want, BucketObject{Name: object.Name, Size: object.Size, SHA256: object.SHA256})
					size += object.Size
				}
				if !slices.Equal(report.Objects, want) || report.BucketBytes != size || report.Bytes != 0 || report.TarReason != "" {
					t.Errorf("StreamCache reported %+v, want the bucket's objects %+v, %d bytes and nothing from /tar", report, want, size)
				}
				if downloads := c.double.Count(fakegcs.RouteDownload).Requests; downloads != len(want) {
					t.Errorf("the double served %d downloads, want one for each of the %d objects", downloads, len(want))
				}
				for _, call := range run.Calls() {
					if slices.Contains(call.Argv, "index-pack") {
						t.Errorf("StreamCache indexed a pack the bucket gave its index with: %q", call.Argv)
					}
				}
			case SourceTar:
				if report.Bytes != int64(len(c.tar.body)) || len(report.Objects) != 0 || report.BucketBytes != 0 {
					t.Errorf("StreamCache reported %+v, want the tar's %d bytes and nothing from the bucket", report, len(c.tar.body))
				}
			}
			runSetup(t, work, "git", "--git-dir="+gitDir, "fsck", "--connectivity-only")
			if got, want := strings.TrimSpace(runSetup(t, work, "git", "--git-dir="+gitDir, "rev-parse", "refs/heads/main")), strings.TrimSpace(runSetup(t, work, "git", "--git-dir="+run.remote, "rev-parse", "main")); got != want {
				t.Errorf("the clone's main is %s, want the remote's %s", got, want)
			}
			if bare := strings.TrimSpace(runSetup(t, work, "git", "-C", work, "rev-parse", "--is-bare-repository")); bare != "false" {
				t.Errorf("the clone's .git reads as bare %q after the fill, want the work tree's .git it was", bare)
			}
		})
	}
}

func TestS3PackManifestRestrictsSignedDownloadAddresses(t *testing.T) {
	t.Parallel()
	const key = "acme/widgets/objects/pack/pack-0123456789abcdef0123456789abcdef01234567"
	const objectPath = "/example-legion-packs/" + key
	const signature = "aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6aa6a"
	const signingFields = "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=example%2F20261231%2Fus-west-2%2Fs3%2Faws4_request&X-Amz-Date=20261231T000000Z&X-Amz-Expires=900&X-Amz-SignedHeaders=host"
	const signed = signingFields + "&X-Amz-Signature=" + signature
	for _, tc := range []struct {
		name   string
		cache  string
		prefix string
		query  string
		accept bool
	}{
		{"regional S3", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com" + objectPath, signed, true},
		{"same key in another bucket", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com/other-bucket/" + key, signed, false},
		{"encoding changes the key path", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com/example-legion-packs/acme%2Fwidgets/objects/pack/pack-0123456789abcdef0123456789abcdef01234567", signed, false},
		{"host outside S3", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com.example.net" + objectPath, signed, false},
		{"GCS address in an S3 manifest", "http://cache.legion.svc", "https://storage.googleapis.com" + objectPath, signed, false},
		{"unencrypted S3", "http://cache.legion.svc", "http://s3.us-west-2.amazonaws.com" + objectPath, signed, false},
		{"unsigned S3", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com" + objectPath, "", false},
		{"signing fields without a signature", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com" + objectPath, signingFields, false},
		{"unsupported signing algorithm", "http://cache.legion.svc", "https://s3.us-west-2.amazonaws.com" + objectPath, strings.Replace(signed, "AWS4-HMAC-SHA256", "UNSUPPORTED", 1), false},
		{"loopback from a cluster cache", "http://cache.legion.svc", "http://127.0.0.1:8419" + objectPath, signed, false},
		{"loopback from a local cache", "http://127.0.0.1:8418", "http://127.0.0.1:8419" + objectPath, signed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			manifest := PackManifest{
				Bucket: "s3://example-legion-packs",
				Refs:   []PackRef{{Path: "HEAD", Bytes: []byte("ref: refs/heads/main\n")}},
				Objects: []PackObject{
					{Name: key + ".pack", Size: 100, SHA256: digest, URL: tc.prefix + ".pack" + tc.query},
					{Name: key + ".idx", Size: 200, SHA256: digest, URL: tc.prefix + ".idx" + tc.query},
				},
			}
			err := manifest.check(cacheStream(tc.cache, clock.Real(), func(string) {}))
			if (err == nil) != tc.accept {
				t.Errorf("S3 manifest check returned %v, want accepted=%t", err, tc.accept)
			}
			if err != nil && (strings.Contains(err.Error(), "X-Amz-") || strings.Contains(err.Error(), signature)) {
				t.Error("S3 manifest refusal exposed the signed query")
			}
		})
	}
}
