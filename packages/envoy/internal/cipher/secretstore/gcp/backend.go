package gcp

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

var RereadBudget = ratelimit.Limit{Every: time.Second, Burst: 10}

type Backend struct{}

func (Backend) Name() string { return Name }
func (Backend) ID() string   { return "gcp" }

func (Backend) ServiceSDKs() []string {
	return []string{"cloud.google.com/go/secretmanager"}
}

func (Backend) Development() bool             { return false }
func (Backend) RereadBudget() ratelimit.Limit { return RereadBudget }
func (Backend) Variables() []string           { return []string{keyVariable} }

func (Backend) OpenVariables() []string { return nil }
func (Backend) ParseOpen(cfg secretstore.Config, _ func(string) string) (secretstore.Config, error) {
	return cfg, nil
}

func (Backend) OpenStore(ctx context.Context, cfg secretstore.Config, _ secretstore.OpenEnv) (secretstore.Opened, error) {
	client, err := NewClient(ctx)
	if err != nil {
		return secretstore.Opened{}, err
	}
	store := New(client, cfg.(config).keyName)
	return secretstore.Opened{Store: store, Credentials: "application-default", Close: client.Close, Writer: newBrokerWriter(store, cfg.(config).prefix)}, nil
}

func (Backend) Kind() string { return "GCP Secret Manager" }

func (Backend) Place(s secretstore.Settings) string {
	settings := settingsOf(s)
	if settings.GCPProject == "" {
		return ""
	}
	return "project " + settings.words(settings.GCPProject)
}

func (Backend) OpenWriter(ctx context.Context, s secretstore.Settings, opts secretstore.WriterOptions) (secretstore.Writer, error) {
	own, err := secretstore.OptionsFor[Options](opts)
	if err != nil {
		return nil, err
	}
	settings := settingsOf(s)
	if err := checkSettingsKMSKeyName(settings); err != nil {
		return nil, err
	}
	w, err := newWriter(ctx, settings, opts.Run, opts.CallDeadline, own.WithDefaults())
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (Backend) HelpRows() []secretstore.HelpRow {
	return []secretstore.HelpRow{
		{Variable: "CLOUDSDK_AUTH_ACCESS_TOKEN", Lines: []string{
			"a Google access token the secret forms sign in with against a broker",
			"on Google Cloud; it outranks every other Google source",
		}},
		{Variable: "GOOGLE_APPLICATION_CREDENTIALS", Lines: []string{
			"a Google credentials file the secret forms sign in with where no",
			"token is lent; it outranks the gcloud variables below",
		}},
		{Variable: "CLOUDSDK_ACTIVE_CONFIG_NAME", Lines: []string{
			"the gcloud configuration whose login the secret forms sign in with,",
			"before the well-known credentials file, the active gcloud account",
			"and the metadata server",
		}},
		{Variable: "CLOUDSDK_CORE_ACCOUNT", Lines: []string{
			"the gcloud login the secret forms sign in with, at the same place in",
			"that order; the store's IAM decides what each may do",
		}},
	}
}

func (Backend) ProfileHint() (secretstore.ProfileHint, bool) {
	return secretstore.ProfileHint{Rank: 10, Clause: "on Google Cloud set CLOUDSDK_ACTIVE_CONFIG_NAME (a gcloud configuration) or CLOUDSDK_CORE_ACCOUNT (a gcloud account), which CLOUDSDK_AUTH_ACCESS_TOKEN and GOOGLE_APPLICATION_CREDENTIALS outrank when set"}, true
}
