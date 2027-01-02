package gcp

import (
	"context"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/grpc"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const HeldForForTest = gcpHeldFor

const MetadataAttemptsForTest = gcpMetadataAttempts

func SetClockForTest(s Store, now func() time.Time) { s.held.now = now }

var (
	CredentialsFilePrincipal = credentialsFilePrincipal
	CredentialsFileRefusal   = credentialsFileRefusal
	LoadCredentialsFile      = loadCredentialsFile
	CallPermissions          = gcpCallPermissions
	Permissions              = gcpPermissions
)

func CheckSettingsForTest(s secretstore.Settings) error {
	return checkSettingsKMSKeyName(settingsOf(s))
}

func GcloudLoginsForTest(ctx context.Context, path string, run secretstore.RunChild, deadline secretstore.CallDeadline) error {
	_, _, err := gcloudLogins(ctx, gcloudCommand{path: path, run: run, deadline: deadline})
	return err
}

func GcloudSettingsForTest(ctx context.Context, path string, run secretstore.RunChild, deadline time.Duration) error {
	_, err := readGcloudSettings(ctx, gcloudCommand{path: path, run: run, settingsDeadline: deadline, clock: clock.Real()})
	return err
}

func RunGcloudForTest(ctx context.Context, path string, run secretstore.RunChild, args ...string) error {
	_, err := runGcloud(ctx, gcloudCommand{path: path, run: run}, args...)
	return err
}

func GcloudTokenForTest(ctx context.Context, path string, run secretstore.RunChild, deadline secretstore.CallDeadline, account string) oauth2.TokenSource {
	return gcloudToken{ctx: ctx, gcloud: gcloudCommand{path: path, run: run, deadline: deadline}, account: account}
}

func InterceptForTest(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return (&writer{}).storeInterceptor(ctx, method, req, reply, cc, invoker, opts...)
}

func NewBrokerWriterForTest(store Store, prefix string) secretstore.BrokerWriter {
	return newBrokerWriter(store, prefix)
}
