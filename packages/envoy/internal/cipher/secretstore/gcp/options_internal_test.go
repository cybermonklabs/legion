package gcp

import (
	"context"
	"reflect"
	"testing"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc"

	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
)

// TestTheZeroOptionsReachGoogle: main passes no options, and its writer must reach Google through
// Google's own collaborators: the credentials file loader, the metadata server, the userinfo
// endpoint, the Secret Manager dial and the gcloud on PATH. So each of the zero Options' defaults
// is that function itself, and its gcloud settings read is bounded by
// DefaultGcloudSettingsDeadline on the wall clock. Control: options a test arms keep what it set,
// field by field.
func TestTheZeroOptionsReachGoogle(t *testing.T) {
	t.Parallel()
	zero := Options{}.WithDefaults()
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"CredentialsFile", zero.CredentialsFile, loadCredentialsFile},
		{"MetadataToken", zero.MetadataToken, metadataToken},
		{"MetadataPrincipal", zero.MetadataPrincipal, metadataPrincipal},
		{"Userinfo", zero.Userinfo, userinfo},
		{"ClientDial", zero.ClientDial, dialClient},
		{"FindGcloud", zero.FindGcloud, lookPathGcloud},
	} {
		if reflect.ValueOf(c.got).Pointer() != reflect.ValueOf(c.want).Pointer() {
			t.Errorf("the zero Options' %s is not Google's own", c.name)
		}
	}
	if zero.GcloudSettingsDeadline != DefaultGcloudSettingsDeadline {
		t.Errorf("the zero Options' GcloudSettingsDeadline is %s, want %s", zero.GcloudSettingsDeadline, DefaultGcloudSettingsDeadline)
	}
	if zero.Clock != clock.Real() {
		t.Errorf("the zero Options' Clock is a %T, want the wall clock (clock.Real())", zero.Clock)
	}
	armedClock := clocktest.New(time.Time{})
	armed := Options{
		CredentialsFile:   armedCredentialsFile,
		MetadataToken:     armedMetadataToken,
		MetadataPrincipal: armedMetadataPrincipal,
		Userinfo:          armedUserinfo,
		ClientDial:        armedClientDial,
		FindGcloud:        armedFindGcloud,
		// GcloudSettingsDeadline stands for a test's own bound.
		GcloudSettingsDeadline: time.Hour,
		Clock:                  armedClock,
	}.WithDefaults()
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"CredentialsFile", armed.CredentialsFile, armedCredentialsFile},
		{"MetadataToken", armed.MetadataToken, armedMetadataToken},
		{"MetadataPrincipal", armed.MetadataPrincipal, armedMetadataPrincipal},
		{"Userinfo", armed.Userinfo, armedUserinfo},
		{"ClientDial", armed.ClientDial, armedClientDial},
		{"FindGcloud", armed.FindGcloud, armedFindGcloud},
	} {
		if reflect.ValueOf(c.got).Pointer() != reflect.ValueOf(c.want).Pointer() {
			t.Errorf("control: WithDefaults replaced the %s a test armed", c.name)
		}
	}
	if armed.GcloudSettingsDeadline != time.Hour {
		t.Errorf("control: WithDefaults replaced the GcloudSettingsDeadline a test set with %s", armed.GcloudSettingsDeadline)
	}
	if armed.Clock != armedClock {
		t.Errorf("control: WithDefaults replaced the Clock a test armed with a %T", armed.Clock)
	}
}

// The armed* functions stand for a test's fakes.
func armedCredentialsFile(context.Context, string) (*google.Credentials, error) { return nil, nil }
func armedMetadataToken(context.Context) (*google.Credentials, error)           { return nil, nil }
func armedMetadataPrincipal(context.Context) string                             { return "" }
func armedUserinfo(context.Context, *google.Credentials) (string, error)        { return "", nil }
func armedFindGcloud() (string, error)                                          { return "", nil }
func armedClientDial(context.Context, *google.Credentials, grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
	return nil, nil
}
