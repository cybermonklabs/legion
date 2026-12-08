package gcp

import (
	"context"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
)

// Options are the collaborators the GCP writer reaches Google through, a secretstore.StoreOptions
// keyed "gcp". Each field left unset is the production default.
type Options struct {
	// CredentialsFile loads a credentials file; unset, loadCredentialsFile.
	CredentialsFile func(ctx context.Context, path string) (*google.Credentials, error)
	// MetadataToken answers the machine's own credentials; unset, metadataToken.
	MetadataToken func(ctx context.Context) (*google.Credentials, error)
	// MetadataPrincipal names the machine's own account, best effort; unset, metadataPrincipal.
	MetadataPrincipal func(ctx context.Context) string
	// Userinfo reads the email of the account behind creds; unset, userinfo.
	Userinfo func(ctx context.Context, creds *google.Credentials) (string, error)
	// ClientDial builds the Secret Manager client, every call through interceptor; unset,
	// dialClient.
	ClientDial func(ctx context.Context, creds *google.Credentials, interceptor grpc.UnaryClientInterceptor) (*secretmanager.Client, error)
	// FindGcloud is the path of the gcloud a gcloud source runs; unset, lookPathGcloud.
	FindGcloud func() (string, error)
	// GcloudSettingsDeadline bounds the read of gcloud's auth settings (readGcloudSettings); unset,
	// DefaultGcloudSettingsDeadline.
	GcloudSettingsDeadline time.Duration
	// Clock is the clock the gcloud settings read's bound (GcloudSettingsDeadline) runs on; unset,
	// clock.Real().
	Clock clock.Clock
}

// StoreID is the GCP store's ID, Backend.ID.
func (Options) StoreID() string { return Backend{}.ID() }

// WithDefaults is o with each unset field its production default: the zero Options, main's, reach
// Google itself.
func (o Options) WithDefaults() Options {
	if o.CredentialsFile == nil {
		o.CredentialsFile = loadCredentialsFile
	}
	if o.MetadataToken == nil {
		o.MetadataToken = metadataToken
	}
	if o.MetadataPrincipal == nil {
		o.MetadataPrincipal = metadataPrincipal
	}
	if o.Userinfo == nil {
		o.Userinfo = userinfo
	}
	if o.ClientDial == nil {
		o.ClientDial = dialClient
	}
	if o.FindGcloud == nil {
		o.FindGcloud = lookPathGcloud
	}
	if o.GcloudSettingsDeadline <= 0 {
		o.GcloudSettingsDeadline = DefaultGcloudSettingsDeadline
	}
	if o.Clock == nil {
		o.Clock = clock.Real()
	}
	return o
}
