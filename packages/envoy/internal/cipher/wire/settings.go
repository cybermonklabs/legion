package wire

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
)

// Settings is GET /v1/settings's answer: the store the agent secrets live in, its prefix
// and, per store, where (Fields).
type Settings struct {
	// Which secret store holds the agent secrets, by its registry name (BROKER_SECRETS_STORE):
	// aws-secrets-manager, gcp-secret-manager or memory. A broker from before this field
	// answered none, and held them in AWS Secrets Manager.
	Store string `json:"store"`
	// The name prefix every agent secret sits under: with aws-secrets-manager a Secrets Manager
	// name prefix ending in "/", with gcp-secret-manager projects/<project number>/secrets/<secret-id
	// prefix>-. The secret a session asks for as DEEL_API_KEY is <prefix>deel-api-key.
	SecretsPrefix string `json:"secrets_prefix"`
	// JudgeKeys is each key the broker serves whose judge tag gives the model judge seconds of it
	// (policy.TagJudge), by name, with those seconds and the guidance the judge decides it on — the
	// key's own guidance tag, never a value — and absent where no key carries one. It is what
	// `agent-secrets secret show` reads to say who decides a request for a key and what the judge
	// will look for, so an agent can meet the guidance on its first request. It is the live
	// policy's answer; a broker that runs no judge sends such a request to its person. An
	// administrator's key or an Anthropic federation key is named here when its judge tag gives
	// it seconds, and its person decides it all the same (policy.Secret.PersonApprovesEveryRelease);
	// `secret show` reads its tags.
	JudgeKeys map[string]JudgeKey `json:"judge_keys,omitempty"`
	// Always true: this broker reads a secret's type from the type tag (policy.TagType), and the
	// old kind tag only where type is absent. A broker from before the type tag sends no such
	// field and reads no type tag, so it serves a secret that carries type alone as a stored
	// secret, and `agent-secrets` writes no typed secret through a broker that does not say this.
	SecretTypeTag bool `json:"secret_type_tag"`
	// True when the store can report the exact version returned with a fresh value read.
	// Omitted when the store cannot confirm a version.
	SecretVersionReadback bool `json:"secret_version_readback,omitempty"`
	// Always true: this broker takes approver_issuer, approver_subject and
	// approver_session_generation in a machine login's approve (decideBody), records the account on
	// the login it mints and refuses an approval they place before a replacement (403
	// APPROVER_REPLACED). It is for a Dispatch that records accounts, which would send them only
	// to a broker that says this, since a broker from before them refuses a decision body carrying
	// any of them 400 INVALID_DECISION. Dispatch in this tree sends none of them.
	ApproverFields bool `json:"approver_fields"`
	// Kinds is each kind the profiles file declares, in the file's order, with the variables it
	// declares, [] for a kind that declares none: a client reads it to find a dotted name's kind,
	// and where that name's placeholder goes, before it asks for the name. It is [] for a file that
	// declares no kind, as for a broker with no profiles file or no policy. Always written: a broker
	// from before this field writes none, which a client reads as nil.
	Kinds []SettingsKind `json:"kinds"`
	// PersonDomain is BROKER_PERSON_DOMAIN, the domain whose people store their own containers
	// through PUT /v1/operator/containers/{name}: what `agent-secrets container set` reads to name
	// the container a person stores in. It is absent on a broker that writes no container.
	PersonDomain string `json:"person_domain,omitempty"`
	// PersonContainers are the kinds of container BROKER_PERSON_CONTAINERS declares, each with its
	// type, tiers, scopes and github_owners: what `agent-secrets container set` reads to refuse an
	// undeclared kind or tier and to check a value's type before it sends it. It is absent on a
	// broker that writes no container.
	PersonContainers []ContainerKind `json:"person_containers,omitempty"`
	// Fields are the contributors' own fields (api.Deps.SettingsFields), written after the ones
	// above by MarshalJSON: the store's and the identity providers', each documented in its own
	// SettingsFields struct. UnmarshalJSON reads every other member whose value is a string into
	// it, and never nil.
	Fields map[string]string `json:"-" refgen:"store-settings"`
}

// SettingsFixedFields are the JSON names of Settings's own fields, read from its tags as
// encoding/json reads them, which no store's field may take (api's Register refuses one that
// does) and which Settings.UnmarshalJSON keeps out of Fields.
var SettingsFixedFields = func() []string {
	t := reflect.TypeFor[Settings]()
	var names []string
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			names = append(names, name)
		}
	}
	return names
}()

// MarshalJSON writes s's fields, and then the store's own Fields, as one object.
func (s Settings) MarshalJSON() ([]byte, error) {
	type fixed Settings
	body, err := json.Marshal(fixed(s))
	if err != nil || len(s.Fields) == 0 {
		return body, err
	}
	fields, err := json.Marshal(s.Fields)
	if err != nil {
		return nil, err
	}
	return append(append(body[:len(body)-1], ','), fields[1:]...), nil
}

// UnmarshalJSON reads s's own fields, and every other member whose value is a string into Fields.
func (s *Settings) UnmarshalJSON(data []byte) error {
	type fixed Settings
	var own fixed
	if err := json.Unmarshal(data, &own); err != nil {
		return err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	own.Fields = map[string]string{}
	for name, raw := range members {
		var value string
		if slices.Contains(SettingsFixedFields, name) || json.Unmarshal(raw, &value) != nil {
			continue
		}
		own.Fields[name] = value
	}
	*s = Settings(own)
	return nil
}

// JudgeKey is one key in Settings.JudgeKeys.
type JudgeKey struct {
	// Seconds is the longest grant the judge makes of the key, its default lifetime too.
	Seconds int64 `json:"seconds"`
	// Guidance is the key owner's instruction to the judge, "" for a key that carries none.
	Guidance string `json:"guidance,omitempty"`
	// Source is the stored secret a profile is made from, whose judge and guidance tags these
	// are, and absent for a name served as itself. A source that profiles of other names use is
	// served only through them, so `secret show` of it finds its judged profiles by this field.
	Source string `json:"source,omitempty"`
}

// SettingsKind is one kind in Settings.Kinds.
type SettingsKind struct {
	// The kind's name, one lowercase word, as a secret's proxy tag names it.
	Name string `json:"name"`
	// The variables the kind declares, in the kind's order, which a client puts the placeholder of
	// a name behind the kind in; [] for a kind that declares none.
	Variables []string `json:"variables"`
}

// ContainerKind is one kind of a person's container that the deployment declares
// (BROKER_PERSON_CONTAINERS), as Settings.PersonContainers answers it: the broker writes a
// container of it, named <Kind>.<the local part of the person's email>, for the person signed in
// on their own machine, with the person as owner (PUT /v1/operator/containers/{name}).
type ContainerKind struct {
	// Kind is the first label of each container of the kind and the airlock kind the container is
	// served behind, its proxy tag: a dotted name's first label must be its proxy tag's kind, and
	// a kind's name is one lowercase word.
	Kind string `json:"kind"`
	// Type is the container's type tag, "" for a stored value, github-app or google-login.
	Type string `json:"type"`
	// Tiers are the tiers a person may store the container at, the first the one a write that
	// names none gets.
	Tiers []string `json:"tiers"`
	// Scopes is a google-login kind's scopes tag, the scopes each login of the kind is consented
	// for; "" for every other type.
	Scopes string `json:"scopes"`
	// GitHubOwners is a github-app kind's github-owners tag; "" for every other type.
	GitHubOwners string `json:"github_owners"`
}

// Reread is POST /v1/secrets/{name}/reread's answer to a session.
type Reread struct {
	// The name reread, as the path gave it.
	Name string `json:"name"`
	// True when the broker now serves the secret.
	Served bool `json:"served"`
	// Why the broker does not serve it, absent when it does: "absent" (no secret under the prefix
	// carries the name, or the one that does is scheduled for deletion) or the reason the broker
	// refused the secret, the one its policy-refused log line names (such as owner-tag-missing or
	// no-current-value).
	Reason string `json:"reason,omitempty"`
	// The type the broker serves the secret as, while it serves it: github-app or google-login, or
	// absent for a stored secret, whose grants release its stored value. A person who retags a
	// secret to a type reads it here before storing the key the type mints from: a stale store read
	// can still serve the secret as stored.
	Type string `json:"type,omitempty"`
	// The full store version resource read fresh and validated by the answering broker.
	// Omitted unless the caller requests confirmation and policy permits it to use the secret.
	Version string `json:"version,omitempty"`
}

// ContainerBody is PUT /v1/operator/containers/{name}'s body.
type ContainerBody struct {
	// Tier is the tier the person stores it at, one the kind offers, and "" for the kind's first.
	Tier string `json:"tier"`
	// Value is the credential the container holds from then on, which no answer quotes.
	Value string `json:"value"`
}

// ContainerResponse is PUT /v1/operator/containers/{name}'s answer once the write landed.
type ContainerResponse struct {
	// Name is the container written, <kind>.<the local part of the person's email>.
	Name string `json:"name"`
	// Created is true where the broker made the container, and false where it added a value to
	// the person's own.
	Created bool `json:"created"`
	// Tier is the tier the container carries after the write.
	Tier string `json:"tier"`
	// Served is whether the broker serves the name after its reread of it; for a github-app
	// container, whether it serves the App's first access word, through which a dotted App is
	// served.
	Served bool `json:"served"`
	// Reason is the policy's reason the name is not served, or why its reread failed; absent when
	// it is served.
	Reason string `json:"reason,omitempty"`
}
