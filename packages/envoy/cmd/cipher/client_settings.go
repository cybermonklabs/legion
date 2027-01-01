package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// Settings is GET /v1/settings's answer (wire.Settings) as this client reads it: the store and
// namespace every agent secret lives under, and the store's own fields (Fields: on AWS the key and
// the account and region that hold the secrets, on GCP the key and the project, on the memory store
// its file); on any store, the Google exchange audience a machine's own identity token must carry,
// from which the use command finds that identity with no setting (machineSource); whether the
// broker reads a secret's type from the type tag (SecretTypeTag), without which the secret forms
// write no typed secret (requireTypeTag); and the kinds its profiles file declares (Kinds). A
// broker from before the store field answers none, and holds them in AWS Secrets Manager
// (secretstore.DefaultName); one from before the audience, or one that accepts no machine
// identity, names none; one from before the type tag answers no secret_type_tag; and one from
// before the kinds answers no kinds. GoogleExchangeAudience is the google identity provider's
// google_exchange_audience field, which this client takes out of Fields, so no store reads it;
// answeredBy is the broker that answered, whose words the forms print.
type Settings struct {
	wire.Settings
	GoogleExchangeAudience string
	answeredBy             cipheraddr.Address
}

const googleExchangeAudienceField = "google_exchange_audience"

func settingsOf(body wire.Settings, answeredBy cipheraddr.Address) Settings {
	settings := Settings{Settings: body, answeredBy: answeredBy}
	if audience, ok := body.Fields[googleExchangeAudienceField]; ok {
		settings.GoogleExchangeAudience = audience
		settings.Fields = maps.Clone(body.Fields)
		delete(settings.Fields, googleExchangeAudienceField)
	}
	return settings
}

func (s *Settings) UnmarshalJSON(data []byte) error {
	var body wire.Settings
	if err := json.Unmarshal(data, &body); err != nil {
		return err
	}
	*s = settingsOf(body, s.answeredBy)
	return nil
}

func (s Settings) MarshalJSON() ([]byte, error) {
	body := s.Settings
	if s.GoogleExchangeAudience != "" {
		body.Fields = maps.Clone(body.Fields)
		if body.Fields == nil {
			body.Fields = map[string]string{}
		}
		body.Fields[googleExchangeAudienceField] = s.GoogleExchangeAudience
	}
	return json.Marshal(body)
}

func (s Settings) words(text string) string { return s.answeredBy.Words(text) }

func (s Settings) store() secretstore.Settings {
	return secretstore.Settings{Store: s.Store, Prefix: s.SecretsPrefix, Fields: maps.Clone(s.Fields), Words: s.words}
}

// JudgeKey is one key in Settings.JudgeKeys: wire.JudgeKey itself.
type JudgeKey = wire.JudgeKey

// SettingsKind is one kind in Settings.Kinds: wire.SettingsKind itself.
type SettingsKind = wire.SettingsKind

func (c *client) Settings(ctx context.Context) (Settings, error) {
	raw, err := c.do(ctx, http.MethodGet, c.route("/v1/settings"), nil, nil)
	if err != nil {
		return Settings{}, err
	}
	var body wire.Settings
	if err := c.decode(raw, &body, "decode settings"); err != nil {
		return Settings{}, err
	}
	return settingsOf(body, c.baseURL), nil
}

// Reread is POST /v1/secrets/{name}/reread's answer to a call a session signed: wire.Reread
// itself. It says whether the broker serves the secret now, as which type ("" for a stored secret,
// and from a broker older than the field), and, when it does not serve it, why.
type Reread = wire.Reread

// rereadAnswer is what RereadSecret learned: the broker's answer, and Told, whether the broker said
// so at all. A broker answers a call with no proof 202, the same for every name, and says nothing
// of what it serves, only that it took the reread.
type rereadAnswer struct {
	Reread
	Told bool
}

func (c *client) RereadSecret(ctx context.Context, signer proofSigner, name string, confirmVersion bool) (rereadAnswer, error) {
	path := "/v1/secrets/" + name + "/reread"
	if confirmVersion {
		path += "?confirm_version=true"
	}
	var status int
	var raw []byte
	var err error
	if signer != nil {
		status, raw, err = c.doProofStatus(ctx, signer, http.MethodPost, path, nil)
	} else {
		status, raw, err = c.doStatus(ctx, http.MethodPost, c.route(path), nil, nil)
	}
	if err != nil {
		return rereadAnswer{}, err
	}
	if status == http.StatusAccepted {
		return rereadAnswer{Reread: Reread{Name: name}}, nil
	}
	var body wire.Reread
	if err := c.decode(raw, &body, "decode reread"); err != nil {
		return rereadAnswer{}, err
	}
	return rereadAnswer{Reread: body, Told: true}, nil
}
