package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

// Settings is GET /v1/settings's exact response shape: the store and namespace every agent secret
// lives under, and the store's own fields (Fields: on AWS the key and the account and region that
// hold the secrets, on GCP the key and the project, on the memory store its file); on any store,
// the Google exchange audience a machine's own identity token must carry, from which the use
// command finds that identity with no setting (machineSource); whether the broker reads a
// secret's type from the type tag (SecretTypeTag), without which the secret forms write no typed
// secret (requireTypeTag); and the kinds its profiles file declares (Kinds). A broker from before
// the store field answers none, and holds them in AWS Secrets Manager (secretstore.DefaultName);
// one from before the audience, or one that accepts no machine identity, names none; one from
// before the type tag answers no secret_type_tag; and one from before the kinds answers no kinds.
type Settings struct {
	Store                  string `json:"store,omitempty"`
	SecretsPrefix          string `json:"secrets_prefix"`
	GoogleExchangeAudience string `json:"google_exchange_audience,omitempty"`
	SecretTypeTag          bool   `json:"secret_type_tag,omitempty"`
	SecretVersionReadback  bool   `json:"secret_version_readback,omitempty"`
	// JudgeKeys is each key whose judge tag gives the model judge seconds of it, with those
	// seconds and its guidance tag; absent where no key carries one. `secret show` reads it to
	// say who decides a request for a key and what the judge will look for.
	JudgeKeys map[string]JudgeKey `json:"judge_keys,omitempty"`
	// ApproverFields is the broker's own field, true where it takes a machine login's approver
	// account in a decision (api.settingsResponse.ApproverFields). No form reads it; it is held
	// here, among the fixed fields, so the settings this command reads and writes back are the
	// broker's answer member for member, and so no store may take its name.
	ApproverFields bool `json:"approver_fields,omitempty"`
	// Kinds is each kind the broker's profiles file declares, in the file's order, with the
	// variables it declares (api.settingsResponse.Kinds): nil where the member is absent, which is
	// a broker from before it, and empty where the broker declares no kind, which it writes back
	// as [].
	Kinds []SettingsKind `json:"kinds,omitzero"`
	// PersonDomain and PersonContainers are the domain whose people store their own containers
	// and the kinds of container the broker declares (api.settingsResponse.PersonContainers):
	// what `container set` reads to name the container a person stores in. Both are absent on a
	// broker that writes no container.
	PersonDomain     string                 `json:"person_domain,omitempty"`
	PersonContainers []policy.ContainerKind `json:"person_containers,omitempty"`
	Fields           map[string]string      `json:"-"`
	answeredBy       cipheraddr.Address
}

type settingsJSON Settings

var settingsFixedNames = map[string]bool{"store": true, "secrets_prefix": true, "google_exchange_audience": true, "secret_type_tag": true, "secret_version_readback": true, "judge_keys": true, "approver_fields": true, "kinds": true, "person_domain": true, "person_containers": true}

func (s *Settings) UnmarshalJSON(data []byte) error {
	var fixed settingsJSON
	if err := json.Unmarshal(data, &fixed); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	fields := map[string]string{}
	for name, raw := range members {
		var value string
		if settingsFixedNames[name] || json.Unmarshal(raw, &value) != nil {
			continue
		}
		fields[name] = value
	}
	fixed.Fields = fields
	*s = Settings(fixed)
	return nil
}

func (s Settings) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(settingsJSON(s))
	if err != nil || len(s.Fields) == 0 {
		return raw, err
	}
	members := map[string]any{}
	if err := json.Unmarshal(raw, &members); err != nil {
		return nil, err
	}
	for name, value := range s.Fields {
		if !settingsFixedNames[name] {
			members[name] = value
		}
	}
	return json.Marshal(members)
}

func (s Settings) words(text string) string { return s.answeredBy.Words(text) }

func (s Settings) store() secretstore.Settings {
	return secretstore.Settings{Store: s.Store, Prefix: s.SecretsPrefix, Fields: maps.Clone(s.Fields), Words: s.words}
}

// JudgeKey is one key in Settings.JudgeKeys.
type JudgeKey struct {
	// Seconds is the longest grant the judge makes of the key, and its default lifetime.
	Seconds uint32 `json:"seconds"`
	// Guidance is the key owner's instruction to the judge, "" for an entry that gives none.
	Guidance string `json:"guidance,omitempty"`
	// Source is the stored secret the name is a profile of, whose judge and guidance tags these
	// are, "" for a name served as itself; `secret show` of that source names its judged profiles.
	Source string `json:"source,omitempty"`
}

// SettingsKind is one kind in Settings.Kinds: its name, and the variables it declares, in its
// order, which the placeholder of a name behind it goes in; empty for a kind that declares none.
type SettingsKind struct {
	Name      string   `json:"name"`
	Variables []string `json:"variables"`
}

func (c *client) Settings(ctx context.Context) (Settings, error) {
	raw, err := c.do(ctx, http.MethodGet, c.route("/v1/settings"), nil, nil)
	if err != nil {
		return Settings{}, err
	}
	var settings Settings
	if err := c.decode(raw, &settings, "decode settings"); err != nil {
		return Settings{}, err
	}
	settings.answeredBy = c.baseURL
	return settings, nil
}

// Reread is POST /v1/secrets/{name}/reread's exact response shape to a call a session signed:
// whether the broker serves the secret now, as which type ("" for a stored secret, and from a
// broker older than the field), and, when it does not serve it, why. Told is whether the broker
// said so at all: a broker answers a call with no proof 202, the same for every name, and says
// nothing of what it serves, only that it took the reread.
type Reread struct {
	Name    string `json:"name"`
	Served  bool   `json:"served"`
	Reason  string `json:"reason"`
	Type    string `json:"type"`
	Version string `json:"version,omitempty"`
	Told    bool   `json:"-"`
}

func (c *client) RereadSecret(ctx context.Context, signer proofSigner, name string, confirmVersion bool) (Reread, error) {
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
		return Reread{}, err
	}
	if status == http.StatusAccepted {
		return Reread{Name: name}, nil
	}
	var reread Reread
	if err := c.decode(raw, &reread, "decode reread"); err != nil {
		return Reread{}, err
	}
	reread.Told = true
	return reread, nil
}
