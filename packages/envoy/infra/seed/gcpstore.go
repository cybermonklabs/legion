package seed

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/googleapis/gax-go/v2"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/sjawhar/envoy/internal/bus"
)

const GCPSecretManager = "gcp-secret-manager"

var GCP = StoreType{
	Open:      OpenGCP,
	CheckName: gcpName,
	Help: "Google Cloud Secret Manager. --name is projects/<project>/secrets/<secret>, which names its " +
		"project; --region and --expect-account are refused.",
}

const gcpLatest = "latest"

var (
	gcpSecretName  = regexp.MustCompile(`^projects/[^/\s]+/secrets/[A-Za-z0-9_-]{1,255}$`)
	gcpVersionName = regexp.MustCompile(`^projects/[^/]+/secrets/[^/]+/versions/([0-9]+)$`)
)

var gcpConfigEnv = []string{
	"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_QUOTA_PROJECT",
	"GOOGLE_CLOUD_UNIVERSE_DOMAIN", "GCE_METADATA_HOST", "SECRET_MANAGER_ENDPOINT",
}

type gcpConfigSource struct {
	lookupEnv     func(string) (string, bool)
	clientOptions []option.ClientOption
}

func OpenGCP(ctx context.Context, region, account string) (Store, error) {
	store, err := openGCP(ctx, region, account, gcpConfigSource{lookupEnv: os.LookupEnv})
	if err != nil {
		return nil, err
	}
	return store, nil
}

// OpenGCPAnnotated opens Secret Manager as OpenGCP does, with its secrets' annotations.
func OpenGCPAnnotated(ctx context.Context) (AnnotatedStore, error) {
	store, err := openGCP(ctx, "", "", gcpConfigSource{lookupEnv: os.LookupEnv})
	if err != nil {
		return nil, err
	}
	return store, nil
}

func openGCP(ctx context.Context, region, account string, source gcpConfigSource) (*gcpStore, error) {
	if account != "" {
		return nil, refuse("--expect-account is not accepted with --store %s: it checks an AWS account, and the secret's name names its project", GCPSecretManager)
	}
	if region != "" {
		return nil, refuse("--region is not accepted with --store %s: its secrets are global, named projects/<project>/secrets/<secret>", GCPSecretManager)
	}
	for _, name := range gcpConfigEnv {
		if value, _ := source.lookupEnv(name); bus.HoldsSeed(value) {
			return nil, gcpConfigSeed(name)
		}
	}
	opts, err := gcpClientOptions(source)
	if err != nil {
		return nil, err
	}
	client, err := secretmanager.NewClient(ctx, opts...)
	if err != nil {
		return nil, refuse("open Secret Manager: %v", err)
	}
	return &gcpStore{client: client}, nil
}

func gcpClientOptions(source gcpConfigSource) ([]option.ClientOption, error) {
	opts := make([]option.ClientOption, 0, len(source.clientOptions)+3)
	opts = append(opts, source.clientOptions...)
	opts = append(opts, option.WithLogger(slog.New(slog.DiscardHandler)))
	if token, ok := source.lookupEnv("GOOGLE_OAUTH_ACCESS_TOKEN"); ok {
		if token == "" {
			return nil, refuse("GOOGLE_OAUTH_ACCESS_TOKEN is set but empty; unset it to use Application Default Credentials")
		}
		opts = append(opts, option.WithTokenSource(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})))
	}
	if raw, ok := source.lookupEnv("SECRET_MANAGER_ENDPOINT"); ok {
		endpoint, err := gcpEndpoint(raw)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithEndpoint(endpoint))
	}
	return opts, nil
}

func gcpEndpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", refuse("SECRET_MANAGER_ENDPOINT is https://<host>[:<port>], as https://secretmanager.googleapis.com")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

func gcpConfigSeed(source string) error {
	return refuse("%s: an nkey user seed, which is never Google Cloud configuration (not echoed)", source)
}

type gcpStore struct{ client *secretmanager.Client }

func (s *gcpStore) Label() string { return gcpLatest }

func (s *gcpStore) Describe(ctx context.Context, name string) (Description, error) {
	if err := gcpName(name); err != nil {
		return Description{}, err
	}
	secret, err := s.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: name})
	if status.Code(err) == codes.NotFound {
		return Description{}, nil
	}
	if err != nil {
		return Description{}, failed("get-secret", name, err)
	}
	if expire := secret.GetExpireTime(); expire != nil {
		return Description{Exists: true, ScheduledForDeletion: true, DeletionDate: pythonDate(expire.AsTime(), time.Local)}, nil
	}
	d := Description{Exists: true}
	latest := name + "/versions/" + gcpLatest
	newest, err := s.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latest})
	if status.Code(err) == codes.NotFound {
		return d, nil
	}
	if err != nil {
		return Description{}, failed("get-secret-version", latest, err)
	}
	v, err := gcpDefault("get-secret-version", latest, newest)
	if err != nil {
		return Description{}, err
	}
	d.Default = &v
	return d, nil
}

func gcpDefault(call, resource string, v *secretmanagerpb.SecretVersion) (Version, error) {
	number, err := gcpVersionNumber(call, resource, v.GetName())
	if err != nil {
		return Version{}, err
	}
	if v.GetState() == secretmanagerpb.SecretVersion_ENABLED {
		return Version{ID: number}, nil
	}
	return Version{ID: number, State: v.GetState().String()}, nil
}

func (s *gcpStore) Versions(ctx context.Context, name string) (int, error) {
	if err := gcpName(name); err != nil {
		return 0, err
	}
	listing := s.client.ListSecretVersions(ctx, &secretmanagerpb.ListSecretVersionsRequest{Parent: name})
	count, err := countVersions("list-secret-versions", name, func(token string) (int, string, error) {
		page, next, err := listing.InternalFetch(0, token)
		if err != nil {
			return 0, "", failed("list-secret-versions", name, err)
		}
		return len(page), next, nil
	})
	if err != nil || count > 0 {
		return count, err
	}
	holds, err := s.holds(ctx, name, "1")
	if err != nil || !holds {
		return 0, err
	}
	return 1, nil
}

func (s *gcpStore) holds(ctx context.Context, name, number string) (bool, error) {
	version := name + "/versions/" + number
	read, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: version})
	switch status.Code(err) {
	case codes.OK:
		clear(read.GetPayload().GetData())
		return true, nil
	case codes.NotFound:
		return false, nil
	case codes.FailedPrecondition:
		return true, nil
	}
	return false, failed("access-secret-version", version, err)
}

func (s *gcpStore) Put(ctx context.Context, name string, value []byte) (string, error) {
	if err := gcpName(name); err != nil {
		return "", err
	}
	first := name + "/versions/1"
	taken, err := s.holds(ctx, name, "1")
	if err != nil {
		return "", refuse("%v; nothing was written", err)
	}
	if taken {
		return "", refuse("add-secret-version %s: %s already exists; another generate wrote this secret's first version, "+
			"with another seed", name, first)
	}
	added, err := s.client.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  name,
		Payload: &secretmanagerpb.SecretPayload{Data: value},
	})
	if err != nil {
		return "", failed("add-secret-version", name, err)
	}
	number, err := gcpVersionNumber("add-secret-version", name, added.GetName())
	if err != nil {
		return "", err
	}
	if number != "1" {
		return number, gcpOvertaken(name, number)
	}
	if added.GetState() != secretmanagerpb.SecretVersion_ENABLED {
		return number, fmt.Errorf("version %s was written but is %s; run check", number, added.GetState())
	}
	version := name + "/versions/" + number
	read, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: version})
	if err != nil {
		return number, fmt.Errorf("version %s was written, but reading it back by number failed: %v; run check",
			number, failed("access-secret-version", version, err))
	}
	stored := read.GetPayload().GetData()
	defer clear(stored)
	if !bytes.Equal(stored, value) {
		return number, fmt.Errorf("version %s was written, but %s reads back another value; run check", number, version)
	}
	return number, nil
}

func (s *gcpStore) First(ctx context.Context, name string) ([]byte, error) {
	if err := gcpName(name); err != nil {
		return nil, err
	}
	first := name + "/versions/1"
	read, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: first})
	switch status.Code(err) {
	case codes.OK:
		return read.GetPayload().GetData(), nil
	case codes.NotFound:
		return nil, notServed{failed("access-secret-version", first, err)}
	}
	return nil, failed("access-secret-version", first, err)
}

func (s *gcpStore) Annotations(ctx context.Context, name string) (Annotations, error) {
	if err := gcpName(name); err != nil {
		return Annotations{}, err
	}
	// gRPC answers Unauthenticated itself, before it sends the call, when it can fetch no access
	// token. Such a call has no peer, where one that Secret Manager answered Unauthenticated has.
	var answered peer.Peer
	secret, err := s.client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: name}, gax.WithGRPCOptions(grpc.Peer(&answered)))
	if err == nil {
		return Annotations{Values: secret.GetAnnotations(), ETag: secret.GetEtag()}, nil
	}
	code := status.Code(err)
	err = failed("get-secret", name, err)
	if code == codes.PermissionDenied || code == codes.Unauthenticated && answered.Addr == nil {
		return Annotations{}, notAdmitted{err}
	}
	return Annotations{}, err
}

func (s *gcpStore) SetAnnotations(ctx context.Context, name string, a Annotations) error {
	if err := gcpName(name); err != nil {
		return err
	}
	_, err := s.client.UpdateSecret(ctx, &secretmanagerpb.UpdateSecretRequest{
		Secret:     &secretmanagerpb.Secret{Name: name, Annotations: a.Values, Etag: a.ETag},
		UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"annotations"}},
	})
	if err != nil {
		return failed("update-secret", name, err)
	}
	return nil
}

func gcpOvertaken(name, number string) error {
	mine := name + "/versions/" + number
	first := name + "/versions/1"
	return fmt.Errorf("version %[2]s was written, not version 1: another generate wrote version 1 of %[1]s between "+
		"this run's read of version 1 and its write, so this run's version %[2]s is now the newest, the one latest serves.\n"+
		"The public key the other run printed does not derive the served seed, so a client given it is refused; the "+
		"public key above does.\n"+
		"To keep this run's seed, put the public key above in the NATS authorization in place of the other run's, then "+
		"destroy the other run's version:\n"+
		"  gcloud secrets versions destroy %[3]s\n"+
		"To keep the other run's seed instead, copy version 1 to a new version, then destroy this run's (destroying or "+
		"disabling version %[2]s alone leaves latest naming it, and no seed is served):\n"+
		"  gcloud secrets versions access %[3]s --format='get(payload.data)' | tr '_-' '/+' | base64 -d | gcloud "+
		"secrets versions add %[1]s --data-file=-\n"+
		"  gcloud secrets versions destroy %[4]s\n"+
		"Then check the secret, and verify the key you kept:\n"+
		"  envoy-infra seed check --store %[5]s --name %[1]s\n"+
		"  envoy-infra seed verify --store %[5]s --name %[1]s --public-key <the key you kept>",
		name, number, first, mine, GCPSecretManager)
}

func (s *gcpStore) Current(ctx context.Context, name string) (string, []byte, error) {
	if err := gcpName(name); err != nil {
		return "", nil, err
	}
	latest := name + "/versions/" + gcpLatest
	read, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: latest})
	switch status.Code(err) {
	case codes.OK:
	case codes.NotFound:
		return "", nil, notServed{failed("access-secret-version", latest, err)}
	case codes.FailedPrecondition:
		refused := failed("access-secret-version", latest, err)
		newest, gerr := s.client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latest})
		if gerr != nil {
			return "", nil, refused
		}
		if v, verr := gcpDefault("get-secret-version", latest, newest); verr == nil && v.State != "" {
			return "", nil, &Unserved{Version: v, Err: refused}
		}
		return "", nil, refused
	default:
		return "", nil, failed("access-secret-version", latest, err)
	}
	value := read.GetPayload().GetData()
	number, err := gcpVersionNumber("access-secret-version", latest, read.GetName())
	if err != nil {
		clear(value)
		return "", nil, err
	}
	return number, value, nil
}

func gcpName(name string) error {
	if err := seededName(name); err != nil {
		return err
	}
	if !gcpSecretName.MatchString(name) {
		return fmt.Errorf("--name for --store %s is a secret's name, projects/<project>/secrets/<secret>", GCPSecretManager)
	}
	return nil
}

func gcpVersionNumber(call, resource, version string) (string, error) {
	match := gcpVersionName.FindStringSubmatch(version)
	if match == nil {
		return "", fmt.Errorf("%s %s answered no version number", call, resource)
	}
	return match[1], nil
}
