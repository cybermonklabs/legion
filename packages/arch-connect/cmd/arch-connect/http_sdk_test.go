package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const httpSDKRequires = `require (
	cloud.google.com/go v0.123.0
	cloud.google.com/go/kms v1.33.0
	cloud.google.com/go/secretmanager v1.22.0
	cloud.google.com/go/storage v1.71.0
	github.com/1password/onepassword-sdk-go v0.4.1
	github.com/aws/aws-sdk-go-v2/service/bedrockruntime v1.63.1
	github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider v1.75.0
	github.com/aws/aws-sdk-go-v2/service/s3 v1.113.4
	github.com/google/go-github/v93 v93.0.0
	github.com/grafana/ai-sdk v0.1.0-alpha.5
	go.opentelemetry.io/proto/otlp v1.11.1
	google.golang.org/api v0.312.0
)
`

func httpSDKFixture(t *testing.T, source string) *world {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.org/fixture\n\ngo 1.27.3\n\n" + httpSDKRequires, "fixture.go": "package fixture\n" + source} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "mod", "tidy", "-e")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func httpSDKRowsAt(w *world) map[string]row {
	out := map[string]row{}
	for _, r := range w.httpSDKRows() {
		out[r.From[0].Expr] = r
	}
	return out
}

func httpWantThing(t *testing.T, rows map[string]row, expr, service, name string) {
	t.Helper()
	r, ok := rows[expr]
	if !ok {
		t.Errorf("no row at %s: %v", expr, rows)
		return
	}
	to, ok := r.To.(httpThingEnd)
	v := r.Via[0]
	if !ok || to.Thing != "outside|"+service || v.Name != name || (name == "") != (v.Open != "") || !strings.Contains(v.How, "an operation of the "+service+" SDK") || v.Role != "call" || !v.Waits {
		t.Errorf("the row at %s reaches %s named %q: %+v", expr, service, name, r)
	}
}

// go-github: the service methods and Client.Do send a request (each returns *github.Response);
// NewRequest only builds one. The rows are GitHub's, through the github medium.
func TestHTTPSDKGoGitHubCallsAreGitHubRows(t *testing.T) {
	w := httpSDKFixture(t, `
import ("context"; "github.com/google/go-github/v93/github")
func Use(ctx context.Context, c *github.Client) {
	c.Repositories.Get(ctx, "o", "r")
	req, _ := c.NewRequest(ctx, "GET", "app/hook/deliveries", nil)
	c.Do(req, nil)
}
`)
	rows := httpSDKRowsAt(w)
	for expr, op := range map[string]string{`c.Repositories.Get(ctx, "o", "r")`: "GET /repos/{x}/{x}", "c.Do(req, nil)": ""} {
		r := rows[expr]
		to, ok := r.To.(openEnd)
		if len(r.Via) != 1 || r.Via[0].Medium != "github" || r.Via[0].Name != op || !ok || !strings.HasPrefix(to.Reason, "GitHub serves this request") {
			t.Errorf("the row at %s is GitHub's %s: %+v", expr, op, r)
		}
	}
	if r, ok := rows[`c.NewRequest(ctx, "GET", "app/hook/deliveries", nil)`]; ok {
		t.Errorf("NewRequest builds a request and sends none: %+v", r)
	}
	if !slices.ContainsFunc(w.httpCallRows(nil), func(r row) bool { return r.Name == "GitHub github.Client.Do" }) {
		t.Error("the http rows leave out the SDK rows")
	}
}

// A Google Cloud client: the handle methods that take a context send; Bucket and Object only name
// a handle, and SignedURL signs locally.
func TestHTTPSDKCloudStorageHandleCalls(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; "cloud.google.com/go/storage")
func Use(ctx context.Context, c *storage.Client) error {
	object := c.Bucket("b").Object("o")
	w := object.NewWriter(ctx)
	_, err := storage.SignedURL("b", "o", nil)
	_ = w
	return err
}
`))
	httpWantThing(t, rows, "object.NewWriter(ctx)", "Google Cloud Storage", "")
	for _, expr := range []string{`c.Bucket("b")`, `c.Bucket("b").Object("o")`, `storage.SignedURL("b", "o", nil)`} {
		if r, ok := rows[expr]; ok {
			t.Errorf("%s sends nothing: %+v", expr, r)
		}
	}
}

// An AWS service client: its operations take a context and send; the presign client signs a URL
// locally and is not a client type of the table.
func TestHTTPSDKAWSClientCalls(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; "github.com/aws/aws-sdk-go-v2/service/s3"; "github.com/aws/aws-sdk-go-v2/service/bedrockruntime")
func Use(ctx context.Context, c *s3.Client, b *bedrockruntime.Client) {
	c.HeadObject(ctx, &s3.HeadObjectInput{})
	s3.NewPresignClient(c).PresignGetObject(ctx, &s3.GetObjectInput{})
	b.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{})
}
`))
	httpWantThing(t, rows, "c.HeadObject(ctx, &s3.HeadObjectInput{})", "Amazon S3", "")
	httpWantThing(t, rows, "b.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{})", "Amazon Bedrock", "POST /model/{x}/invoke")
	if r, ok := rows["s3.NewPresignClient(c).PresignGetObject(ctx, &s3.GetObjectInput{})"]; ok {
		t.Errorf("a presigned URL is signed locally: %+v", r)
	}
}

// A Google API discovery client: the service's methods build a call, and Do sends it.
func TestHTTPSDKGoogleAPICallDo(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; iam "google.golang.org/api/iamcredentials/v1")
func Use(ctx context.Context, s *iam.Service) {
	call := s.Projects.ServiceAccounts.GenerateAccessToken("n", &iam.GenerateAccessTokenRequest{})
	call.Context(ctx).Do()
}
`))
	httpWantThing(t, rows, "call.Context(ctx).Do()", "Google IAM Credentials", "POST /v1/{x}:generateAccessToken")
	if r, ok := rows[`s.Projects.ServiceAccounts.GenerateAccessToken("n", &iam.GenerateAccessTokenRequest{})`]; ok {
		t.Errorf("building the call sends nothing: %+v", r)
	}
	if r, ok := rows["call.Context(ctx)"]; ok {
		t.Errorf("setting the call's context sends nothing: %+v", r)
	}
}

// An SDK whose client is an interface (1Password's ItemsAPI), and a model SDK whose package
// function and model interface send (ai-sdk's StreamText and LanguageModel.DoStream).
func TestHTTPSDKInterfaceClientsAndSendingFunctions(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; sdk "github.com/1password/onepassword-sdk-go"; aisdk "github.com/grafana/ai-sdk"; "github.com/grafana/ai-sdk/provider")
func Use(ctx context.Context, items sdk.ItemsAPI, model provider.LanguageModel) {
	items.List(ctx, "vault")
	aisdk.StreamText(ctx, model)
	model.DoStream(ctx, provider.CallOptions{})
}
`))
	if r := rows[`items.List(ctx, "vault")`]; len(r.Via) != 1 || r.Via[0].Name != "" || !strings.Contains(httpOpenReason(r), "the 1Password SDK runs List in an embedded WebAssembly core") {
		t.Errorf("a 1Password operation runs in the SDK's WebAssembly core and is held open: %+v", r)
	}
	httpWantThing(t, rows, "aisdk.StreamText(ctx, model)", "Model provider API", "")
	httpWantThing(t, rows, "model.DoStream(ctx, provider.CallOptions{})", "Model provider API", "")
}

// A KMS client the code keeps behind an interface of its own (kmssign's keyManagement, filled by a
// closure that returns kms.NewKeyManagementClient): the call through the interface is the SDK's
// operation. An interface that can also hold a value of the code's own (either) gives no row, nor
// does one whose values are all the code's own (signer).
func TestHTTPSDKClientBehindTheCodesInterface(t *testing.T) {
	w := httpSDKFixture(t, `
import (
	"context"

	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
)
type keyManagement interface {
	AsymmetricSign(ctx context.Context, req *kmspb.AsymmetricSignRequest, opts ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error)
}
type Client struct {
	client    keyManagement
	newClient func(ctx context.Context, opts ...option.ClientOption) (keyManagement, error)
}
func (c *Client) keyManagement(ctx context.Context) (keyManagement, error) {
	if c.client != nil {
		return c.client, nil
	}
	newClient := c.newClient
	if newClient == nil {
		newClient = func(ctx context.Context, opts ...option.ClientOption) (keyManagement, error) {
			return kms.NewKeyManagementClient(ctx, opts...)
		}
	}
	client, err := newClient(ctx)
	if err != nil {
		return nil, err
	}
	c.client = client
	return client, nil
}
func (c *Client) Sign(ctx context.Context) error {
	client, err := c.keyManagement(ctx)
	if err != nil {
		return err
	}
	_, err = client.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{Name: "k"})
	return err
}
type either interface {
	AsymmetricSign(ctx context.Context, req *kmspb.AsymmetricSignRequest, opts ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error)
}
type fake struct{}
func (fake) AsymmetricSign(context.Context, *kmspb.AsymmetricSignRequest, ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error) {
	return nil, nil
}
func pick(ctx context.Context, real bool) (either, error) {
	if real {
		return kms.NewKeyManagementClient(ctx)
	}
	return fake{}, nil
}
func Mixed(ctx context.Context) {
	e, _ := pick(ctx, true)
	e.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{Name: "m"})
}
type signer interface{ Sign(ctx context.Context) error }
func Signs(ctx context.Context, c *Client) {
	var s signer = c
	s.Sign(ctx)
}
`)
	rows := httpSDKRowsAt(w)
	expr := `client.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{Name: "k"})`
	httpWantThing(t, rows, expr, "Google Cloud KMS", "POST /google.cloud.kms.v1.KeyManagementService/AsymmetricSign")
	if r := rows[expr]; len(r.Via) == 1 && !strings.Contains(r.Via[0].How, "keyManagement is an interface of package fixture whose only values in the loaded code are *cloud.google.com/go/kms/apiv1.KeyManagementClient (put into it at fixture.go:") {
		t.Errorf("the how names the interface and the value put into it: %s", r.Via[0].How)
	}
	for _, other := range []string{`e.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{Name: "m"})`, "s.Sign(ctx)"} {
		if r, ok := rows[other]; ok {
			t.Errorf("an interface that can hold the code's own value gives no SDK row: %+v", r)
		}
	}
}

// The via of an SDK row is the request the SDK puts on the wire, read from the SDK's source: a
// discovery client's NewRequest of its base path and a relative template, a gRPC Invoke of the
// method constant (behind the client interface the constructor the code calls fills), an AWS
// operation schema's HTTP trait, a go-github NewRequest of a Sprintf path, and a Cloud Storage
// handle that sends through the storage/v1 discovery client its constructor makes. A path the SDK
// joins onto one its endpoint sets at run time, a schema with no HTTP binding and a Writer that
// sends later name no request and say why. An awsJson operation is POST / with the X-Amz-Target its
// protocol sets.
func TestHTTPSDKRowsAreNamedByTheWireRequest(t *testing.T) {
	w := httpSDKFixture(t, `
import (
	"context"
	"cloud.google.com/go/storage"
	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	cognito "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/go-github/v93/github"
	pubsub "google.golang.org/api/pubsub/v1"
)
func Use(ctx context.Context, cfg aws.Config) {
	ps, _ := pubsub.NewService(ctx)
	ps.Projects.Topics.Publish("t", &pubsub.PublishRequest{}).Do()
	k, _ := kms.NewKeyManagementClient(ctx)
	k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})
	bedrockruntime.NewFromConfig(cfg).InvokeModel(ctx, &bedrockruntime.InvokeModelInput{})
	gh, _ := github.NewClient(nil)
	gh.PullRequests.ListReviews(ctx, "o", "r", 1, nil)
	sc, _ := storage.NewClient(ctx)
	object := sc.Bucket("b").Object("o")
	object.Attrs(ctx)
	object.NewWriter(ctx)
	s3.NewFromConfig(cfg).HeadObject(ctx, &s3.HeadObjectInput{})
	cognito.NewFromConfig(cfg).InitiateAuth(ctx, &cognito.InitiateAuthInput{})
}
`)
	rows := httpSDKRowsAt(w)
	httpWantThing(t, rows, `ps.Projects.Topics.Publish("t", &pubsub.PublishRequest{}).Do()`, "Google Pub/Sub", "POST /v1/{x}:publish")
	httpWantThing(t, rows, "k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})", "Google Cloud KMS", "POST /google.cloud.kms.v1.KeyManagementService/AsymmetricSign")
	httpWantThing(t, rows, "bedrockruntime.NewFromConfig(cfg).InvokeModel(ctx, &bedrockruntime.InvokeModelInput{})", "Amazon Bedrock", "POST /model/{x}/invoke")
	httpWantThing(t, rows, "object.Attrs(ctx)", "Google Cloud Storage", "GET /storage/v1/b/{x}/o/{x}")
	httpWantThing(t, rows, "object.NewWriter(ctx)", "Google Cloud Storage", "")
	httpWantThing(t, rows, "s3.NewFromConfig(cfg).HeadObject(ctx, &s3.HeadObjectInput{})", "Amazon S3", "")
	httpWantThing(t, rows, "cognito.NewFromConfig(cfg).InitiateAuth(ctx, &cognito.InitiateAuthInput{})", "Amazon Cognito", "POST /")
	for expr, how := range map[string]string{
		`ps.Projects.Topics.Publish("t", &pubsub.PublishRequest{}).Do()`:                         "the SDK builds the request POST /v1/{+topic}:publish at google.golang.org/api@v0.312.0/pubsub/v1/pubsub-gen.go:",
		"k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})":                                  "the SDK builds the request gRPC POST /google.cloud.kms.v1.KeyManagementService/AsymmetricSign at cloud.google.com/go/kms@v1.33.0/apiv1/kmspb/service_grpc.pb.go:",
		"bedrockruntime.NewFromConfig(cfg).InvokeModel(ctx, &bedrockruntime.InvokeModelInput{})": "the SDK builds the request POST /model/{modelId}/invoke at schemas.InvokeModel (github.com/aws/aws-sdk-go-v2/service/bedrockruntime@v1.63.1/schemas/schemas.go:53)",
		"object.Attrs(ctx)": "the SDK builds the request GET /storage/v1/b/{bucket}/o/{object} at google.golang.org/api@v0.312.0/storage/v1/storage-gen.go:",
		"cognito.NewFromConfig(cfg).InitiateAuth(ctx, &cognito.InitiateAuthInput{})": "the SDK builds the request POST / with header X-Amz-Target: AWSCognitoIdentityProviderService.InitiateAuth, which the awsJson 1.1 protocol the client makes at github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider@v1.75.0/api_client.go:216 sets",
	} {
		if r := rows[expr]; len(r.Via) != 1 || !strings.Contains(r.Via[0].How, how) {
			t.Errorf("the how of %s says where the SDK builds the request: %+v", expr, r)
		}
	}
	if r := rows[`gh.PullRequests.ListReviews(ctx, "o", "r", 1, nil)`]; len(r.Via) != 1 || r.Via[0].Name != "GET /repos/{x}/{x}/pulls/{x}/reviews" || !r.Via[0].Pattern || r.Via[0].Medium != "github" {
		t.Errorf("a go-github call is named by the path its NewRequest builds: %+v", r)
	}
	for expr, open := range map[string]string{
		"s3.NewFromConfig(cfg).HeadObject(ctx, &s3.HeadObjectInput{})": "the SDK builds the request HEAD /{Key+} at github.com/aws/aws-sdk-go-v2/service/s3@v1.113.4/serializers.go:5328; the serializer joins it onto the request URL's path",
		"object.NewWriter(ctx)": "builds no request whose method and path it fixes",
	} {
		if r := rows[expr]; len(r.Via) != 1 || !strings.Contains(r.Via[0].Open, open) {
			t.Errorf("the row at %s names no request and says why: %+v", expr, r)
		}
	}
}

// A 1Password operation runs in the SDK's embedded WebAssembly core, which Go code calls through
// extism; no HTTP request is visible in Go, so the row is held open rather than drawn as HTTP.
func TestHTTPSDKWebAssemblyOperationIsHeld(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; "github.com/1password/onepassword-sdk-go")
func Use(ctx context.Context) {
	client, _ := onepassword.NewClient(ctx, onepassword.WithServiceAccountToken("t"))
	client.Items().List(ctx, "vault")
}
`))
	r := rows[`client.Items().List(ctx, "vault")`]
	if len(r.Via) != 1 || r.Via[0].Name != "" ||
		!strings.Contains(httpOpenReason(r), "the 1Password SDK runs List in an embedded WebAssembly core ((*github.com/extism/go-sdk.Plugin).CallWithContext at github.com/1password/onepassword-sdk-go@v0.4.1/internal/extism_core.go:92)") {
		t.Errorf("the 1Password operation is held open, naming the WebAssembly call: %+v", r)
	}
}

// KMS has a gRPC and a REST client behind one interface. Code that calls both constructors can
// send either request, so the operation names none.
func TestHTTPSDKBothConstructorsNameNoRequest(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; kms "cloud.google.com/go/kms/apiv1"; "cloud.google.com/go/kms/apiv1/kmspb")
func Use(ctx context.Context, rest bool) {
	k, _ := kms.NewKeyManagementClient(ctx)
	if rest {
		k, _ = kms.NewKeyManagementRESTClient(ctx)
	}
	k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})
}
`))
	httpWantThing(t, rows, "k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})", "Google Cloud KMS", "")
	if r := rows["k.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{})"]; len(r.Via) != 1 ||
		!strings.Contains(r.Via[0].Open, "the SDK sends one of several requests, chosen at run time") || !strings.Contains(r.Via[0].Open, "gRPC POST /google.cloud.kms.v1.KeyManagementService/AsymmetricSign") {
		t.Errorf("the open reason lists the gRPC and the REST request: %+v", r)
	}
}

// A client whose every constructor call sets UsePathStyle puts the bucket first in the path the
// endpoint gives, so an S3 operation is named by /{Bucket} and its own path, joined as JoinPath does.
func TestHTTPSDKS3PathStyleNamesTheBucketFirst(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; "github.com/aws/aws-sdk-go-v2/aws"; "github.com/aws/aws-sdk-go-v2/service/s3")
func Use(ctx context.Context, cfg aws.Config, sha string) {
	c := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = true
	})
	c.HeadObject(ctx, &s3.HeadObjectInput{})
	c.HeadBucket(ctx, &s3.HeadBucketInput{})
	c.GetObject(ctx, &s3.GetObjectInput{Key: aws.String(key(sha))})
}
func key(sha string) string { return "files/sha256/" + sha }
`))
	httpWantThing(t, rows, "c.HeadObject(ctx, &s3.HeadObjectInput{})", "Amazon S3", "HEAD /{x}/{x}")
	httpWantThing(t, rows, "c.HeadBucket(ctx, &s3.HeadBucketInput{})", "Amazon S3", "HEAD /{x}")
	get := "c.GetObject(ctx, &s3.GetObjectInput{Key: aws.String(key(sha))})"
	httpWantThing(t, rows, get, "Amazon S3", "GET /{x}/files/sha256/{x}")
	if r := rows[get]; len(r.Via) != 1 || !strings.Contains(r.Via[0].How, "the SDK fills its path template /{Bucket}/{Key+} from the input: the call sets Key to files/sha256/{x} at fixture.go:10") {
		t.Errorf("the how says where the key's constant text comes from: %+v", r)
	}
	if r := rows["c.HeadObject(ctx, &s3.HeadObjectInput{})"]; len(r.Via) != 1 || !strings.Contains(r.Via[0].How, "the code sets UsePathStyle at fixture.go:6") {
		t.Errorf("the how says where the code sets UsePathStyle: %+v", r)
	}
}

// A Cloud Storage iterator sends at Next, and a writer at Write (the upload starts) and Close (it
// waits for the answer): the row starts at those calls, not at the call that builds the handle.
// A writer handed to io.Copy as an io.Writer is written in it, and a deferred Close still waits.
func TestHTTPSDKLazyHandlesSendWhereTheyAreUsed(t *testing.T) {
	rows := httpSDKRowsAt(httpSDKFixture(t, `
import ("context"; "io"; "strings"; "cloud.google.com/go/storage")
func Use(ctx context.Context, sc *storage.Client) {
	it := sc.Bucket("b").Objects(ctx, nil)
	for {
		if _, err := it.Next(); err != nil {
			break
		}
	}
	w := sc.Bucket("b").Object("o").NewWriter(ctx)
	_, _ = w.Write(nil)
	_ = w.Close()
	u := sc.Bucket("b").Object("p").NewWriter(ctx)
	_, _ = io.Copy(u, strings.NewReader("x"))
	defer u.Close()
}
`))
	if r, ok := rows["it.Next()"]; !ok || len(r.From) != 1 || !strings.Contains(r.Via[0].Open, "GET /storage/v1/b/{bucket}/o") || !strings.Contains(r.Via[0].How, "Objects only builds the ObjectIterator at fixture.go:5, which sends at Next at fixture.go:7") {
		t.Errorf("the listing starts at the iterator's Next: %+v", rows)
	}
	if r, ok := rows["w.Write(nil)"]; !ok || len(r.From) != 2 || r.From[1].Expr != "w.Close()" || !strings.Contains(r.Via[0].How, "NewWriter only builds the Writer at fixture.go:11, which sends at Write at fixture.go:12, Close at fixture.go:13") {
		t.Errorf("the upload starts at the writer's Write and Close: %+v", rows)
	}
	if r, ok := rows[`io.Copy(u, strings.NewReader("x"))`]; !ok || len(r.From) != 2 || !strings.Contains(r.Via[0].How, "NewWriter only builds the Writer at fixture.go:14, which sends at Write through io.Copy at fixture.go:15, Close at fixture.go:16") {
		t.Errorf("a writer handed to io.Copy as an io.Writer sends in it, and a deferred Close waits: %+v", rows)
	}
	for _, builder := range []string{`sc.Bucket("b").Objects(ctx, nil)`, `sc.Bucket("b").Object("o").NewWriter(ctx)`, `sc.Bucket("b").Object("p").NewWriter(ctx)`} {
		if r, ok := rows[builder]; ok {
			t.Errorf("no row starts at the call that only builds a handle: %+v", r)
		}
	}
}
