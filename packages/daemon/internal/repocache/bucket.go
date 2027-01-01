package repocache

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"cloud.google.com/go/storage"
	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iamcredentials/v1"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const signedLife = workspace.BucketFetchTimeout

const expiresRounding = time.Second / 2

const emulatorHostEnv = "STORAGE_EMULATOR_HOST"

const EmulatorEmail = "legion-repository-cache@emulator.invalid"

const sha256Metadata = "sha256"

const packContentType = "application/octet-stream"

const packDir = "objects/pack/"

const tokenScope = iamcredentials.CloudPlatformScope

const tokenEarlyExpiry = 225 * time.Second

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type bucketStore interface {
	objectName(string) (string, error)
	list(context.Context) (map[string]storedObject, []string, error)
	put(context.Context, string, localObject) (bool, error)
	deleteObject(context.Context, storedObject) (deleted bool, err error)
	sign(context.Context, string) (string, error)
	close() error
}

type bucketScope struct {
	name   string
	prefix string
}

type bucket struct {
	bucketScope
	client   *storage.Client
	handle   *storage.BucketHandle
	email    string
	signer   signer
	hostname string
	insecure bool
}

type objectVersion struct {
	Generation int64
	etag       string
	modified   time.Time
}

type storedObject struct {
	Name string
	objectVersion
	Size   int64
	CRC32C uint32
	SHA256 string
}

type localObject struct {
	Path   string
	Size   int64
	SHA256 string
	CRC32C uint32
}

type signer interface {
	Sign(ctx context.Context, payload []byte) ([]byte, error)
}

type googleEndpoints struct {
	storage string
	iam     string
}

type bucketAccess struct {
	email    string
	hostname string
	insecure bool
	storage  []option.ClientOption
	iam      []option.ClientOption
}

func openCacheBucket(ctx context.Context, selector string, repo ghrepo.Repository) (bucketStore, error) {
	if name, s3 := strings.CutPrefix(selector, "s3://"); s3 {
		return openS3Bucket(ctx, name, repo)
	}
	return openBucket(ctx, selector, repo)
}

func openBucket(ctx context.Context, name string, repo ghrepo.Repository) (*bucket, error) {
	return openBucketAt(ctx, name, repo, googleEndpoints{})
}

func openBucketAt(ctx context.Context, name string, repo ghrepo.Repository, at googleEndpoints) (*bucket, error) {
	if name == "" {
		return nil, nil
	}
	if repo.IsZero() {
		return nil, errors.New("a bucket's repository is required")
	}
	if value := os.Getenv(emulatorHostEnv); value != "" {
		host, err := emulatorHost(value)
		if err != nil {
			return nil, err
		}
		return newBucket(ctx, name, repo, bucketAccess{
			email:    EmulatorEmail,
			hostname: host,
			insecure: true,
			storage:  []option.ClientOption{option.WithoutAuthentication(), option.WithEndpoint("http://" + host + "/storage/v1/")},
			iam:      []option.ClientOption{option.WithoutAuthentication(), option.WithEndpoint("http://" + host + "/")},
		})
	}
	identity := metadata.NewWithOptions(&metadata.Options{})
	email, err := identity.EmailWithContext(ctx, "default")
	if err != nil {
		return nil, fmt.Errorf("read the cache's Google service account from the metadata server: %w", err)
	}
	if email == "" {
		return nil, errors.New("the metadata server names no Google service account for the cache")
	}
	tokens := option.WithTokenSource(oauth2.ReuseTokenSourceWithExpiry(nil, metadataTokens{identity}, tokenEarlyExpiry))
	production := bucketAccess{email: email, hostname: workspace.CloudStorageHost, storage: []option.ClientOption{tokens}, iam: []option.ClientOption{tokens}}
	if at.storage != "" {
		production.storage = append(production.storage, option.WithEndpoint(at.storage))
	}
	if at.iam != "" {
		production.iam = append(production.iam, option.WithEndpoint(at.iam))
	}
	return newBucket(ctx, name, repo, production)
}

func newBucket(ctx context.Context, name string, repo ghrepo.Repository, through bucketAccess) (*bucket, error) {
	client, err := storage.NewClient(ctx, append(through.storage, storage.WithDisabledClientMetrics())...)
	if err != nil {
		return nil, fmt.Errorf("make the Cloud Storage client of bucket %s: %w", name, err)
	}
	iam, err := iamcredentials.NewService(ctx, through.iam...)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("make the IAM Credentials client that signs as %s: %w", through.email, err)
	}
	return &bucket{
		bucketScope: bucketScope{name: name, prefix: workspace.PackPrefix(repo)},
		client:      client,
		handle:      client.Bucket(name),
		email:       through.email,
		signer:      iamSigner{service: iam, email: through.email},
		hostname:    through.hostname,
		insecure:    through.insecure,
	}, nil
}

func emulatorHost(value string) (string, error) {
	refuse := func() error {
		return fmt.Errorf("%s is %q, not a loopback host:port (an address of 127.0.0.0/8 or ::1, or localhost, then a port): the cache takes a Cloud Storage emulator only on its own host", emulatorHostEnv, value)
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return "", refuse()
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", refuse()
	}
	if host == "localhost" {
		return value, nil
	}
	if address, err := netip.ParseAddr(host); err != nil || !address.IsLoopback() || address.Zone() != "" {
		return "", refuse()
	}
	return value, nil
}

type metadataTokens struct {
	client *metadata.Client
}

func (m metadataTokens) Token() (*oauth2.Token, error) {
	answer, err := m.client.GetWithContext(context.Background(), "instance/service-accounts/default/token?scopes="+url.QueryEscape(tokenScope))
	if err != nil {
		return nil, fmt.Errorf("read the cache's access token from the metadata server: %w", err)
	}
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}
	if err := json.Unmarshal([]byte(answer), &token); err != nil || token.AccessToken == "" || token.ExpiresIn <= 0 {
		return nil, errors.New("the metadata server answered no access token with a lifetime")
	}
	return &oauth2.Token{AccessToken: token.AccessToken, TokenType: token.TokenType, Expiry: time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)}, nil
}

type iamSigner struct {
	service *iamcredentials.Service
	email   string
}

func (s iamSigner) Sign(ctx context.Context, payload []byte) ([]byte, error) {
	request := &iamcredentials.SignBlobRequest{Payload: base64.StdEncoding.EncodeToString(payload)}
	answer, err := s.service.Projects.ServiceAccounts.SignBlob("projects/-/serviceAccounts/"+s.email, request).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("sign as %s through IAM Credentials: %w", s.email, err)
	}
	signature, err := base64.StdEncoding.DecodeString(answer.SignedBlob)
	if err != nil || len(signature) == 0 {
		return nil, fmt.Errorf("IAM Credentials answered no signature in base64 for %s", s.email)
	}
	return signature, nil
}

func (b bucketScope) clonePath(name string) (string, error) {
	file, ok := strings.CutPrefix(name, b.prefix)
	if !ok || !workspace.PackFileName(file) {
		return "", fmt.Errorf("%q is no object of the cache's in bucket %s: it writes only %spack-<id>.pack and pack-<id>.idx", name, b.name, b.prefix)
	}
	return packDir + file, nil
}

func (b bucketScope) objectName(path string) (string, error) {
	file, ok := strings.CutPrefix(path, packDir)
	if !ok || !workspace.PackFileName(file) {
		return "", fmt.Errorf("%q is no pack or index of the clone: the bucket holds only %spack-<id>.pack and pack-<id>.idx", path, packDir)
	}
	return b.prefix + file, nil
}

func (b *bucket) list(ctx context.Context) (objects map[string]storedObject, ignored []string, err error) {
	objects = map[string]storedObject{}
	it := b.handle.Objects(ctx, &storage.Query{Prefix: b.prefix})
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return objects, ignored, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("list %s in bucket %s: %w", b.prefix, b.name, err)
		}
		if _, err := b.clonePath(attrs.Name); err != nil {
			ignored = append(ignored, attrs.Name)
			continue
		}
		objects[attrs.Name] = storedOf(attrs)
	}
}

func (b *bucket) put(ctx context.Context, name string, local localObject) (uploaded bool, err error) {
	if _, err := b.clonePath(name); err != nil {
		return false, err
	}
	if err := local.check(); err != nil {
		return false, fmt.Errorf("upload %s: %w", name, err)
	}
	object := b.handle.Object(name)
	attrs, err := object.Attrs(ctx)
	switch {
	case err == nil:
		return false, b.reuse(storedOf(attrs), local)
	case !errors.Is(err, storage.ErrObjectNotExist):
		return false, fmt.Errorf("read %s in bucket %s: %w", name, b.name, err)
	}
	created, err := upload(ctx, object, local)
	if statusOf(err) == http.StatusPreconditionFailed {
		attrs, err := object.Attrs(ctx)
		if err != nil {
			return false, fmt.Errorf("read %s in bucket %s again, after another upload created it first: %w", name, b.name, err)
		}
		return false, b.reuse(storedOf(attrs), local)
	}
	if err != nil {
		return false, fmt.Errorf("upload %s to bucket %s: %w", name, b.name, err)
	}
	if field := created.differs(local); field != "" {
		return false, fmt.Errorf("bucket %s stored %s with another %s than the cache sent", b.name, name, field)
	}
	return true, nil
}

func upload(ctx context.Context, object *storage.ObjectHandle, local localObject) (storedObject, error) {
	file, err := os.Open(local.Path)
	if err != nil {
		return storedObject{}, err
	}
	defer file.Close()
	writing, stop := context.WithCancel(ctx)
	defer stop()
	w := object.If(storage.Conditions{DoesNotExist: true}).NewWriter(writing)
	w.ContentType = packContentType
	w.Metadata = map[string]string{sha256Metadata: local.SHA256}
	w.CRC32C, w.SendCRC32C = local.CRC32C, true
	sent, err := io.Copy(w, io.LimitReader(file, local.Size+1))
	if err == nil && sent != local.Size {
		err = fmt.Errorf("%s is no longer the %d bytes it was read as", local.Path, local.Size)
	}
	if err != nil {
		stop()
		_ = w.Close()
		return storedObject{}, err
	}
	if err := w.Close(); err != nil {
		return storedObject{}, err
	}
	return storedOf(w.Attrs()), nil
}

func (b *bucket) reuse(o storedObject, local localObject) error {
	if field := o.differs(local); field != "" {
		return fmt.Errorf("bucket %s already holds %s with another %s: the cache never replaces an object, so it leaves it as it is", b.name, o.Name, field)
	}
	return nil
}

func (b *bucket) deleteObject(ctx context.Context, object storedObject) (bool, error) {
	name, generation := object.Name, object.Generation
	if _, err := b.clonePath(name); err != nil {
		return false, err
	}
	if generation <= 0 {
		return false, fmt.Errorf("delete %s: %d is no generation of an object", name, generation)
	}
	err := b.handle.Object(name).If(storage.Conditions{GenerationMatch: generation}).Delete(ctx)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, storage.ErrObjectNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("delete %s (generation %d) from bucket %s: %w", name, generation, b.name, err)
	}
}

func (b *bucket) sign(ctx context.Context, name string) (string, error) {
	if _, err := b.clonePath(name); err != nil {
		return "", err
	}
	address, err := storage.SignedURL(b.name, name, &storage.SignedURLOptions{
		GoogleAccessID: b.email,
		SignBytes:      func(payload []byte) ([]byte, error) { return b.signer.Sign(ctx, payload) },
		Method:         http.MethodGet,
		Expires:        time.Now().Add(signedLife + expiresRounding),
		Scheme:         storage.SigningSchemeV4,
		Style:          storage.PathStyle(),
		Hostname:       b.hostname,
		Insecure:       b.insecure,
	})
	if err != nil {
		return "", fmt.Errorf("sign a download of %s: %w", name, err)
	}
	return address, nil
}

func (b *bucket) close() error {
	return b.client.Close()
}

func storedOf(attrs *storage.ObjectAttrs) storedObject {
	return storedObject{
		Name: attrs.Name, objectVersion: objectVersion{Generation: attrs.Generation},
		Size: attrs.Size, CRC32C: attrs.CRC32C, SHA256: attrs.Metadata[sha256Metadata],
	}
}

func (o storedObject) differs(local localObject) string {
	switch {
	case o.Size != local.Size:
		return fmt.Sprintf("size (%d bytes, the local file's %d)", o.Size, local.Size)
	case o.CRC32C != local.CRC32C:
		return fmt.Sprintf("CRC32C (%08x, the local file's %08x)", o.CRC32C, local.CRC32C)
	case o.SHA256 != local.SHA256:
		return fmt.Sprintf("%s metadata (%q, the local file's %s)", sha256Metadata, o.SHA256, local.SHA256)
	}
	return ""
}

func localObjectOf(path string) (localObject, error) {
	file, err := os.Open(path)
	if err != nil {
		return localObject{}, err
	}
	defer file.Close()
	digest, crc := sha256.New(), crc32.New(castagnoli)
	size, err := io.Copy(io.MultiWriter(digest, crc), file)
	if err != nil {
		return localObject{}, fmt.Errorf("read %s: %w", path, err)
	}
	return localObject{Path: path, Size: size, SHA256: hex.EncodeToString(digest.Sum(nil)), CRC32C: crc.Sum32()}, nil
}

func (l localObject) check() error {
	if l.Path == "" {
		return errors.New("no local file to upload")
	}
	if l.Size < 0 {
		return fmt.Errorf("%s has a negative size, %d", l.Path, l.Size)
	}
	if digest, err := hex.DecodeString(l.SHA256); err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != l.SHA256 {
		return fmt.Errorf("%s's SHA-256 %q is not 64 lower-case hex digits", l.Path, l.SHA256)
	}
	return nil
}

func statusOf(err error) int {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return 0
}
