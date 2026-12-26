package fakegcs

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const DefaultEmail = "legion-cache@example-project.iam.gserviceaccount.com"

const (
	objectsDir = "objects"
	uploadsDir = "uploads"
)

const metadataPrefix = "/computeMetadata/v1/"

type Options struct {
	Root         string
	Email        string
	Now          func() time.Time
	RequireToken bool
	// EnableSDKMedia permits unsigned SDK media GETs; signed URLs always retain signature verification.
	EnableSDKMedia bool
}

type Route string

const (
	RouteList          Route = "list"
	RouteGet           Route = "get"
	RouteDelete        Route = "delete"
	RouteUpload        Route = "upload"
	RoutePatch         Route = "patch"
	RouteUploadChunk   Route = "upload-chunk"
	RouteSignBlob      Route = "signBlob"
	RouteMetadataEmail Route = "metadata-email"
	RouteMetadataToken Route = "metadata-token"
	RouteDownload      Route = "download"
	RouteOther         Route = "other"
)

func (r Route) authenticated() bool {
	switch r {
	case RouteList, RouteGet, RoutePatch, RouteDelete, RouteUpload, RouteUploadChunk, RouteSignBlob:
		return true
	}
	return false
}

type Count struct {
	Requests          int
	WithAuthorization int
}

type Request struct {
	Route  Route
	Method string
	URL    url.URL
}

type Server struct {
	root          string
	email         string
	now           func() time.Time
	requireToken  bool
	token         string
	key           *rsa.PrivateKey
	keyID         string
	verifier      Verifier

	enableSDKMedia bool
	metadata       metadataControl

	mu             sync.Mutex
	objects        map[objectKey]*object
	lastGeneration int64
	sessions       map[string]*session
	counts         map[Route]Count
	requests       []Request
	completions    int
	deletions      int
	uploadFaults   []fault
	deleteFaults   []fault
	holds          []*Hold
	refuseSigning  bool
}

type fault struct {
	at     int
	status int
}

func New(opts Options) (*Server, error) {
	if opts.Root == "" {
		return nil, errors.New("fakegcs: no scratch directory (Options.Root) to keep objects in")
	}
	email := cmp.Or(opts.Email, DefaultEmail)
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	for _, dir := range []string{objectsDir, uploadsDir} {
		if err := os.MkdirAll(filepath.Join(opts.Root, dir), 0o700); err != nil {
			return nil, fmt.Errorf("fakegcs: make the %s directory under %s: %w", dir, opts.Root, err)
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("fakegcs: make the signing key: %w", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("fakegcs: encode the signing key's public half: %w", err)
	}
	keyID := sha1.Sum(der)
	return &Server{
		root:           opts.Root,
		email:          email,
		now:            now,
		requireToken:   opts.RequireToken,
		enableSDKMedia: opts.EnableSDKMedia,
		token:          "fakegcs-" + rand.Text(),
		key:            key,
		keyID:          hex.EncodeToString(keyID[:]),
		verifier:       Verifier{Signers: map[string]*rsa.PublicKey{email: &key.PublicKey}, Now: now},
		objects:        map[objectKey]*object{},
		sessions:       map[string]*session{},
		counts:         map[Route]Count{},
	}, nil
}

func (s *Server) Email() string { return s.email }

func (s *Server) Token() string { return s.token }

func (s *Server) Count(route Route) Count {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[route]
}

func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) FailUpload(n, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploadFaults = append(s.uploadFaults, fault{at: s.completions + n, status: status})
}

func (s *Server) FailDelete(n, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteFaults = append(s.deleteFaults, fault{at: s.deletions + n, status: status})
}

func nextFault(seen *int, faults *[]fault) int {
	*seen++
	for i, f := range *faults {
		if f.at == *seen {
			*faults = append((*faults)[:i], (*faults)[i+1:]...)
			return f.status
		}
	}
	return 0
}

func (s *Server) RefuseSigning(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseSigning = on
}

type Hold struct {
	match   func(bucket, name string) bool
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *Server) HoldNext(match func(bucket, name string) bool) *Hold {
	h := &Hold{match: match, reached: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds = append(s.holds, h)
	return h
}

func (h *Hold) Reached() <-chan struct{} { return h.reached }

func (h *Hold) Release() { h.once.Do(func() { close(h.release) }) }

func (s *Server) waitAtHold(ctx context.Context, bucket, name string) bool {
	s.mu.Lock()
	var hold *Hold
	for i, h := range s.holds {
		if h.match(bucket, name) {
			hold = h
			s.holds = append(s.holds[:i], s.holds[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
	if hold == nil {
		return true
	}
	close(hold.reached)
	select {
	case <-hold.release:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route, serve := s.route(r)
	s.mu.Lock()
	count := s.counts[route]
	count.Requests++
	if r.Header.Get("Authorization") != "" {
		count.WithAuthorization++
	}
	s.counts[route] = count
	s.requests = append(s.requests, Request{Route: route, Method: r.Method, URL: *r.URL})
	s.mu.Unlock()
	if s.requireToken && route.authenticated() && r.Header.Get("Authorization") != "Bearer "+s.token {
		if route == RouteSignBlob {
			writeRPCError(w, http.StatusUnauthorized, "UNAUTHENTICATED", "Request had invalid authentication credentials. Expected OAuth 2 access token, login cookie or other valid authentication credential. See https://developers.google.com/identity/sign-in/web/devconsole-project.", nil)
			return
		}
		writeStorageError(w, http.StatusUnauthorized, storageErrorItem{Message: "Invalid Credentials", Reason: "authError", LocationType: "header", Location: "Authorization"})
		return
	}
	if trace := s.metadata.begin(r, route); trace != nil {
		traced := &metadataResponse{ResponseWriter: w, request: trace, contextDone: r.Context().Done()}
		defer trace.finish(r, traced)
		serve(traced, r)
		return
	}
	serve(w, r)
}

func (s *Server) route(r *http.Request) (Route, http.HandlerFunc) {
	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, metadataPrefix):
		switch strings.TrimPrefix(path, metadataPrefix) {
		case "instance/service-accounts/default/email":
			return RouteMetadataEmail, s.metadataEmail
		case "instance/service-accounts/default/token":
			return RouteMetadataToken, s.metadataToken
		}
		return RouteOther, http.NotFound
	case strings.HasPrefix(path, "/storage/v1/b/"):
		bucket, name, hasName, ok := objectPath(strings.TrimPrefix(path, "/storage/v1/b/"))
		switch {
		case !ok:
			return RouteOther, storageNotFound
		case !hasName && r.Method == http.MethodGet:
			return RouteList, func(w http.ResponseWriter, r *http.Request) { s.list(w, r, bucket) }
		case hasName && r.Method == http.MethodGet:
			if s.enableSDKMedia && r.URL.Query().Get("alt") == "media" {
				return RouteDownload, func(w http.ResponseWriter, r *http.Request) { s.sdkMedia(w, r, bucket, name) }
			}
			return RouteGet, func(w http.ResponseWriter, r *http.Request) { s.get(w, r, bucket, name) }
		case hasName && r.Method == http.MethodDelete:
			return RouteDelete, func(w http.ResponseWriter, r *http.Request) { s.delete(w, r, bucket, name) }
		case hasName && r.Method == http.MethodPatch:
			return RoutePatch, func(w http.ResponseWriter, r *http.Request) { s.patch(w, r, bucket, name) }
		}
		return RouteOther, storageMethodNotAllowed
	case strings.HasPrefix(path, "/upload/storage/v1/b/"):
		bucket, _, hasName, ok := objectPath(strings.TrimPrefix(path, "/upload/storage/v1/b/"))
		if !ok || hasName {
			return RouteOther, storageNotFound
		}
		query := r.URL.Query()
		if query.Get("upload_id") != "" {
			if r.Method != http.MethodPut && r.Method != http.MethodPost {
				return RouteUploadChunk, storageMethodNotAllowed
			}
			return RouteUploadChunk, s.uploadChunk
		}
		if r.Method != http.MethodPost {
			return RouteUpload, storageMethodNotAllowed
		}
		switch query.Get("uploadType") {
		case "multipart":
			return RouteUpload, func(w http.ResponseWriter, r *http.Request) { s.multipartUpload(w, r, bucket) }
		case "resumable":
			return RouteUpload, func(w http.ResponseWriter, r *http.Request) { s.startResumable(w, r, bucket) }
		}
		return RouteUpload, func(w http.ResponseWriter, r *http.Request) {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("fakegcs serves uploadType multipart and resumable, not %q", r.URL.Query().Get("uploadType"))))
		}
	case strings.HasPrefix(path, "/v1/projects/"):
		return RouteSignBlob, s.signBlob
	}
	if s.enableSDKMedia && r.Method == http.MethodGet && !slices.ContainsFunc(v4Parameters, r.URL.Query().Has) {
		bucket, name, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if ok && validBucket(bucket) && validName(name) {
			return RouteDownload, func(w http.ResponseWriter, r *http.Request) { s.sdkMedia(w, r, bucket, name) }
		}
	}
	return RouteDownload, s.download
}

func objectPath(rest string) (bucket, name string, hasName, ok bool) {
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || len(parts) > 3 || parts[1] != "o" {
		return "", "", false, false
	}
	bucket, err := url.PathUnescape(parts[0])
	if err != nil || !validBucket(bucket) {
		return "", "", false, false
	}
	if len(parts) == 2 {
		return bucket, "", false, true
	}
	name, err = url.PathUnescape(parts[2])
	if err != nil || name == "" {
		return "", "", false, false
	}
	return bucket, name, true, true
}

func validBucket(name string) bool {
	if len(name) < 3 || len(name) > 222 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		alnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || i == len(name)-1 || c != '-' && c != '_' && c != '.') {
			return false
		}
	}
	for part := range strings.SplitSeq(name, ".") {
		if part == "" || len(part) > 63 {
			return false
		}
	}
	return true
}

type Running struct {
	http    *http.Server
	addr    string
	cancel  context.CancelFunc
	stopped chan struct{}
	err     error
}

func (s *Server) Serve(listener net.Listener) *Running {
	base, cancel := context.WithCancel(context.Background())
	running := &Running{
		http:    &http.Server{Handler: s, BaseContext: func(net.Listener) context.Context { return base }},
		addr:    listener.Addr().String(),
		cancel:  cancel,
		stopped: make(chan struct{}),
	}
	go func() {
		defer close(running.stopped)
		if err := running.http.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			running.err = err
		}
	}()
	return running
}

func (r *Running) Addr() string { return r.addr }

func (r *Running) URL() string { return "http://" + r.addr }

func (r *Running) Wait() error {
	<-r.stopped
	return r.err
}

func (r *Running) Close() error {
	r.cancel()
	ended, end := context.WithCancel(context.Background())
	end()
	_ = r.http.Shutdown(ended)
	err := r.http.Close()
	<-r.stopped
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "fakegcs: encode the answer: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
