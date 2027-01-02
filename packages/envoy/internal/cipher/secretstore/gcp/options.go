package gcp

import (
	"context"
	"time"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"golang.org/x/oauth2/google"
	"google.golang.org/grpc"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type Options struct {
	CredentialsFile        func(ctx context.Context, path string) (*google.Credentials, error)
	MetadataToken          func(ctx context.Context) (*google.Credentials, error)
	MetadataPrincipal      func(ctx context.Context) string
	Userinfo               func(ctx context.Context, creds *google.Credentials) (string, error)
	ClientDial             func(ctx context.Context, creds *google.Credentials, interceptor grpc.UnaryClientInterceptor) (*secretmanager.Client, error)
	FindGcloud             func() (string, error)
	GcloudSettingsDeadline time.Duration
	Clock                  clock.Clock
}

func (Options) StoreID() string { return Backend{}.ID() }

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
