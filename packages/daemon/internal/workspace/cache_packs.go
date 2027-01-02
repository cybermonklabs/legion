package workspace

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type PackManifest struct {
	Bucket  string       `json:"bucket"`
	Refs    []PackRef    `json:"refs"`
	Objects []PackObject `json:"objects"`
}

type PackRef struct {
	Path  string `json:"path"`
	Bytes []byte `json:"bytes"`
}

type PackObject struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

const CloudStorageHost = "storage.googleapis.com"

func PackPrefix(repo ghrepo.Repository) string {
	return strings.ToLower(repo.Owner()) + "/" + strings.ToLower(repo.Name()) + "/objects/pack/"
}

func PackFileName(file string) bool {
	return file != "" && !strings.Contains(file, "/") && CacheEntry("objects/pack/"+file, false)
}

const BucketFetchTimeout = 15 * time.Minute

const (
	SourceBucket = "bucket"
	SourceTar    = "/tar"
)

type BucketObject struct {
	Name   string
	Size   int64
	SHA256 string
}

const (
	reasonNotServed   = "/packs is not served"
	reasonUnavailable = "unavailable manifest"
	reasonInvalid     = "invalid manifest"
	reasonDownload    = "failed download"
	reasonSize        = "wrong size"
	reasonSHA256      = "wrong SHA-256"
	reasonWrite       = "failed write"
	reasonGit         = "failed git verification"
)

type bucketFailure struct {
	reason string
	err    error
}

func (f *bucketFailure) Error() string {
	if f.err == nil {
		return f.reason
	}
	return f.reason + ": " + f.err.Error()
}

const packsAsk = time.Minute

const packManifestLimit = 64 << 20

const bucketDownloads = 4

const (
	downloadChunk  = 1 << 20
	downloadChunks = 8
)

var downloadWindow = time.After

var bucketClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.MaxIdleConnsPerHost = bucketDownloads
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errBucketRedirect },
	}
}()

func bucketFillClient(base *http.Client, stream CacheStream) *http.Client {
	record := stream.tlsTimeouts
	record.Client, record.Start = "legion", stream.Start
	if record.Stderr == nil {
		record.Stderr = os.Stderr
	}
	fill := *base
	fill.Transport = tlstimeout.Transport(base.Transport, &record)
	return &fill
}

var errBucketRedirect = errors.New("the bucket answered a redirect, which a download from a signed address never follows")

var errDownloadStalled = fmt.Errorf("the bucket delivered less than %d bytes in %s, the low-speed bound below which a download is ended", CacheStreamLowSpeedBytes, CacheStreamLowSpeedTime)

func (r *StreamReport) fromBucket(ctx context.Context, run Runner, stream CacheStream, gitDir string) error {
	stream.Steps.Begin("bucket-attempt")
	started := stream.Clock.Now()
	deadline := started.Add(BucketFetchTimeout)
	bounded, cancel := context.WithTimeout(ctx, BucketFetchTimeout)
	defer cancel()
	manifest, err := askPacks(bounded, stream)
	if err != nil {
		return err
	}
	if err := manifest.check(stream); err != nil {
		return &bucketFailure{reasonInvalid, err}
	}
	objects, size, err := downloadObjects(bounded, bucketFillClient(bucketClient, stream), manifest, gitDir)
	if err != nil {
		if bounded.Err() != nil && ctx.Err() == nil {
			return &bucketFailure{reasonDownload, fmt.Errorf("the bucket attempt's %s bound ran out", BucketFetchTimeout)}
		}
		return err
	}
	if err := writeRefs(gitDir, manifest.Refs); err != nil {
		return err
	}
	verifying := stream.Clock.Now()
	if _, _, err := verifyCache(ctx, run, stream.Clock, stream.Steps, gitDir, deadline, "bucket attempt's", BucketFetchTimeout, false, ""); err != nil {
		switch {
		case errors.Is(err, errHistoryNotWhole):
			err = fmt.Errorf("%w: git fsck --connectivity-only failed", errHistoryNotWhole)
		case errors.Is(err, errHistoryCheckRanOut):
			err = fmt.Errorf("the bucket attempt's %s bound ran out while checking the history is whole", BucketFetchTimeout)
		}
		return &bucketFailure{reasonGit, err}
	}
	r.Source, r.Objects, r.BucketBytes = SourceBucket, objects, size
	r.BucketDuration, r.VerifyDuration = verifying.Sub(started), stream.Clock.Now().Sub(verifying)
	return nil
}

func askPacks(ctx context.Context, request CacheStream) (PackManifest, error) {
	asking, cancel := context.WithTimeout(ctx, packsAsk)
	defer cancel()
	response, err := askCache(asking, request, "/packs", true)
	if response != nil {
		defer response.Body.Close()
	}
	cache := strings.TrimSuffix(request.URL, "/")
	switch {
	case response == nil:
		return PackManifest{}, &bucketFailure{reasonUnavailable, err}
	case response.StatusCode == http.StatusNotFound && len(response.Header.Values(CacheRepositoryHeader)) == 0:
		return PackManifest{}, &bucketFailure{reason: reasonNotServed}
	case err != nil:
		return PackManifest{}, OutsideVolume(err)
	case response.StatusCode != http.StatusOK:
		return PackManifest{}, &bucketFailure{reasonUnavailable, fmt.Errorf("GET %s/packs answered %s", cache, response.Status)}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, packManifestLimit+1))
	if err != nil {
		return PackManifest{}, &bucketFailure{reasonUnavailable, fmt.Errorf("read GET %s/packs: %w", cache, err)}
	}
	if len(body) > packManifestLimit {
		return PackManifest{}, &bucketFailure{reasonInvalid, fmt.Errorf("GET %s/packs answered more than %d bytes", cache, packManifestLimit)}
	}
	var manifest PackManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return PackManifest{}, &bucketFailure{reasonInvalid, fmt.Errorf("GET %s/packs answered no manifest: %w", cache, err)}
	}
	return manifest, nil
}

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`)

func ValidBucketName(name string) bool {
	if len(name) < 3 || len(name) > 222 || !bucketName.MatchString(name) {
		return false
	}
	for part := range strings.SplitSeq(name, ".") {
		if part == "" || len(part) > 63 {
			return false
		}
	}
	return true
}

var s3BucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]+[a-z0-9]$`)

// ValidS3BucketName accepts the name of a general-purpose Amazon S3 bucket.
func ValidS3BucketName(name string) bool {
	if len(name) > 63 || !s3BucketName.MatchString(name) || strings.Contains(name, "..") || net.ParseIP(name) != nil {
		return false
	}
	switch {
	case strings.HasPrefix(name, "xn--"), strings.HasPrefix(name, "sthree-"), strings.HasPrefix(name, "amzn-s3-demo-"):
		return false
	case strings.HasSuffix(name, "-s3alias"), strings.HasSuffix(name, "--ol-s3"), strings.HasSuffix(name, ".mrap"),
		strings.HasSuffix(name, "--x-s3"), strings.HasSuffix(name, "--table-s3"):
		return false
	default:
		return true
	}
}

var s3RegionalHost = regexp.MustCompile(`^s3(?:-fips)?\.(?:dualstack\.)?[a-z]+(?:-[a-z0-9]+)+-[0-9]+\.amazonaws\.com(?:\.cn)?$`)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m PackManifest) check(request CacheStream) error {
	bucket, s3 := strings.CutPrefix(m.Bucket, "s3://")
	switch {
	case s3 && !ValidS3BucketName(bucket):
		return fmt.Errorf("it names the bucket %q, which is no general-purpose Amazon S3 bucket's name", bucket)
	case !s3 && !ValidBucketName(bucket):
		return fmt.Errorf("it names the bucket %q, which is no Cloud Storage bucket's name", m.Bucket)
	}
	if len(m.Refs) == 0 {
		return errors.New("it lists no ref, so it is no whole set of the cache's clone, which lists at least one")
	}
	if len(m.Objects) == 0 {
		return errors.New("it lists no object, so it is no whole set of the cache's clone, which lists at least one pack with its index")
	}
	refs := map[string]bool{}
	for _, ref := range m.Refs {
		if why := refPathRefusal(ref.Path); why != "" {
			return fmt.Errorf("it lists the ref %q, which %s", ref.Path, why)
		}
		if refs[ref.Path] {
			return fmt.Errorf("it lists the ref %q twice", ref.Path)
		}
		refs[ref.Path] = true
	}
	for ref := range refs {
		for dir := path.Dir(ref); dir != "."; dir = path.Dir(dir) {
			if refs[dir] {
				return fmt.Errorf("it lists the ref %q, which is the directory of the ref %q", dir, ref)
			}
		}
	}
	prefix := PackPrefix(request.Repo)
	loopback := onLoopback(request.URL)
	objects := map[string]bool{}
	for _, object := range m.Objects {
		file, ours := strings.CutPrefix(object.Name, prefix)
		if !ours || !PackFileName(file) {
			return fmt.Errorf("it lists the object %q, which is no pack or index of %s (%spack-<id>.pack or .idx)", object.Name, request.Repo, prefix)
		}
		if objects[object.Name] {
			return fmt.Errorf("it lists the object %s twice", object.Name)
		}
		objects[object.Name] = true
		if object.Size < 0 {
			return fmt.Errorf("it lists %s with a size of %d bytes", object.Name, object.Size)
		}
		if !sha256Hex.MatchString(object.SHA256) {
			return fmt.Errorf("it lists %s with the SHA-256 %q, which is not 64 lower-case hex digits", object.Name, object.SHA256)
		}
		if why := addressRefusal(object.URL, bucket, object.Name, loopback, s3); why != "" {
			return fmt.Errorf("it gives %s an address that %s", object.Name, why)
		}
	}
	for name := range objects {
		stem, pack := strings.CutSuffix(name, ".pack")
		other := stem + ".idx"
		if !pack {
			other = strings.TrimSuffix(name, ".idx") + ".pack"
		}
		if !objects[other] {
			return fmt.Errorf("it lists %s without %s", name, other)
		}
	}
	return nil
}

func refPathRefusal(name string) string {
	switch {
	case !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name:
		return "is not a path inside the clone's git directory"
	case strings.HasPrefix(name, "objects/pack/") || !CacheEntry(name, false):
		return "is not one of a repository's refs"
	}
	return ""
}

func addressRefusal(address, bucket, name string, loopback, s3 bool) string {
	u, err := url.Parse(address)
	if err != nil {
		return "does not parse"
	}
	want := "/" + bucket + "/" + name
	if u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawQuery == "" || u.Path != want || u.EscapedPath() != want {
		return "is not a signed GET of " + bucket + "/" + name
	}
	local := loopback && u.Scheme == "http" && loopbackHostPort(u.Host)
	if s3 {
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil || query.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || !sha256Hex.MatchString(query.Get("X-Amz-Signature")) {
			return "is not a signed Amazon S3 GET of " + bucket + "/" + name
		}
		if local || u.Scheme == "https" && s3RegionalHost.MatchString(u.Host) {
			return ""
		}
		return "does not use a regional Amazon S3 endpoint over HTTPS"
	}
	switch {
	case u.Scheme == "https" && u.Host == CloudStorageHost:
		return ""
	case local:
		return ""
	case loopback:
		return "is neither at https://" + CloudStorageHost + " nor at http:// on a loopback address"
	}
	return "is not at https://" + CloudStorageHost
}

func onLoopback(cacheURL string) bool {
	u, err := url.Parse(cacheURL)
	return err == nil && loopbackHost(u.Hostname())
}

func loopbackHostPort(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	return err == nil && port != "" && loopbackHost(host)
}

func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func downloadObjects(ctx context.Context, client *http.Client, manifest PackManifest, gitDir string) ([]BucketObject, int64, error) {
	order := make([]int, len(manifest.Objects))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		first, second := manifest.Objects[a], manifest.Objects[b]
		if packA, packB := strings.HasSuffix(first.Name, ".pack"), strings.HasSuffix(second.Name, ".pack"); packA != packB {
			if packA {
				return -1
			}
			return 1
		}
		return cmp.Compare(second.Size, first.Size)
	})
	verified := make([]BucketObject, len(manifest.Objects))
	group, downloading := errgroup.WithContext(ctx)
	group.SetLimit(bucketDownloads)
	for _, i := range order {
		object := manifest.Objects[i]
		group.Go(func() error {
			got, err := downloadObject(downloading, client, object, filepath.Join(gitDir, "objects", "pack", path.Base(object.Name)))
			verified[i] = got
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, 0, err
	}
	var size int64
	for _, object := range verified {
		size += object.Size
	}
	return verified, size, nil
}

func downloadObject(ctx context.Context, client *http.Client, object PackObject, target string) (BucketObject, error) {
	fetching, stop := context.WithCancel(ctx)
	defer stop()
	stream := &countingReader{window: downloadWindow}
	stream.watchStall(fetching, stop)
	failed := func(reason string, err error) (BucketObject, error) {
		return BucketObject{}, &bucketFailure{reason, fmt.Errorf("%s: %w", object.Name, err)}
	}
	ask, err := http.NewRequestWithContext(fetching, http.MethodGet, object.URL, nil)
	if err != nil {
		return failed(reasonDownload, errors.New("its address cannot be asked"))
	}
	// arch: sends id=agent-storage-packs in="Agents (their plugins and worker shim)" to="Cloud Storage" via="HTTP or HTTPS signed object GET" crosses="Git packs and indexes from a repository cache manifest" direction="two-way" when="runtime.kubernetes.repository_cache.bucket"
	response, err := client.Do(ask)
	if err != nil {
		return failed(reasonDownload, downloadCause(err, object.URL, stream))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return failed(reasonDownload, fmt.Errorf("the bucket answered %s%s", response.Status, refusalCode(response.Body)))
	}
	if response.ContentLength >= 0 && response.ContentLength != object.Size {
		return failed(reasonSize, fmt.Errorf("the bucket sends %d bytes, not the %d the manifest states", response.ContentLength, object.Size))
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return failed(reasonWrite, err)
	}
	stream.reader = response.Body
	free := make(chan []byte, downloadChunks)
	for range downloadChunks {
		free <- nil
	}
	full, written := make(chan []byte, downloadChunks), make(chan []byte, downloadChunks)
	var readFailure error
	go func() {
		defer close(full)
		readFailure = readChunks(fetching, io.LimitReader(stream, object.Size+1), free, full)
	}()
	digest, hashed := sha256.New(), make(chan struct{})
	go func() {
		defer close(hashed)
		for chunk := range written {
			digest.Write(chunk)
			free <- chunk[:cap(chunk)]
		}
	}()
	var (
		n       int64
		reason  string
		failure error
	)
	for chunk := range full {
		switch {
		case failure != nil:
		case n+int64(len(chunk)) > object.Size:
			reason, failure = reasonSize, fmt.Errorf("the bucket sent more than the %d bytes the manifest states", object.Size)
			stop()
		default:
			_, err := file.Write(chunk)
			if err == nil {
				n += int64(len(chunk))
				written <- chunk
				continue
			}
			reason, failure = reasonWrite, err
			stop()
		}
		free <- chunk[:cap(chunk)]
	}
	close(written)
	<-hashed
	closed := file.Close()
	switch {
	case failure != nil:
		return failed(reason, failure)
	case readFailure != nil:
		return failed(reasonDownload, downloadCause(readFailure, object.URL, stream))
	case closed != nil:
		return failed(reasonWrite, closed)
	case n < object.Size:
		return failed(reasonSize, fmt.Errorf("the bucket sent %d bytes, not the %d the manifest states", n, object.Size))
	}
	sum := hex.EncodeToString(digest.Sum(nil))
	if sum != object.SHA256 {
		return failed(reasonSHA256, fmt.Errorf("its bytes have the SHA-256 %s, not the %s the manifest states", sum, object.SHA256))
	}
	return BucketObject{Name: object.Name, Size: n, SHA256: sum}, nil
}

func readChunks(ctx context.Context, body io.Reader, free <-chan []byte, full chan<- []byte) error {
	for {
		var buffer []byte
		select {
		case buffer = <-free:
		case <-ctx.Done():
			return ctx.Err()
		}
		if buffer == nil {
			buffer = make([]byte, downloadChunk)
		}
		var n int
		var err error
		for n < len(buffer) && err == nil {
			var read int
			read, err = body.Read(buffer[n:])
			n += read
		}
		if n > 0 {
			full <- buffer[:n]
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func downloadCause(err error, address string, stream *countingReader) error {
	if stream.stalled.Load() {
		return errDownloadStalled
	}
	var asked *url.Error
	if errors.As(err, &asked) {
		err = asked.Err
	}
	if errors.Is(err, errBucketRedirect) {
		return errBucketRedirect
	}
	text := err.Error()
	if u, parseErr := url.Parse(address); parseErr == nil && u.RawQuery != "" {
		text = strings.ReplaceAll(text, address, "<signed address>")
		text = strings.ReplaceAll(text, u.RawQuery, "<query>")
	}
	return errors.New(text)
}

func refusalCode(body io.Reader) string {
	text, err := io.ReadAll(io.LimitReader(body, 64<<10))
	if err != nil {
		return ""
	}
	var answer struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(text, &answer) != nil || !errorCode.MatchString(answer.Code) {
		return ""
	}
	return " (" + answer.Code + ")"
}

var errorCode = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

func writeRefs(gitDir string, refs []PackRef) error {
	for _, ref := range refs {
		target := filepath.Join(gitDir, filepath.FromSlash(ref.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return &bucketFailure{reasonWrite, fmt.Errorf("the ref %s: %w", ref.Path, err)}
		}
		if err := os.WriteFile(target, ref.Bytes, 0o644); err != nil {
			return &bucketFailure{reasonWrite, fmt.Errorf("the ref %s: %w", ref.Path, err)}
		}
	}
	return nil
}
