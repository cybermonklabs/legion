package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// PersonContainers is Deps.PersonContainers: the domain whose people own containers, the kinds
// the deployment declares, and the broker's own writer of its store, nil on a store the broker
// does not write and on a broker that names each policy's own (Deps.StoreOf).
type PersonContainers struct {
	Domain string
	Kinds  []policy.ContainerKind
	Writer secretstore.BrokerWriter
}

// kind is the declared kind named name, and whether one is.
func (p PersonContainers) kind(name string) (policy.ContainerKind, bool) {
	i := slices.IndexFunc(p.Kinds, func(k policy.ContainerKind) bool { return k.Kind == name })
	if i < 0 {
		return policy.ContainerKind{}, false
	}
	return p.Kinds[i], true
}

// maxContainerValueBytes is the longest value a container takes: Secret Manager's limit on one
// version's payload, 64 KiB (cloud.google.com/secret-manager/quotas), and far past any key or
// token a person stores.
const maxContainerValueBytes = 64 << 10

// containerBody is PUT /v1/operator/containers/{name}'s body.
type containerBody struct {
	// Value is the credential the container holds from then on, which no answer quotes.
	Value string `json:"value"`
	// Tier is the tier the person stores it at, one the kind offers, and "" for the kind's first.
	Tier string `json:"tier"`
}

// containerResponse is PUT /v1/operator/containers/{name}'s answer once the write landed.
type containerResponse struct {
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

// writePersonContainer is PUT /v1/operator/containers/{name}. The calling machine login's operator
// (operatorOf, which refuses a person's pod login and a service's) stores a credential in
// <kind>.<the local part of their email>, a container of a kind the deployment declares, and in no
// other person's. Its checks, in their order, each before the body's value is read past its
// shape, and none of whose answers quotes the value:
//
//   - 403 PERSON_CONTAINERS_OFF: the broker declares no kind, or writes no store.
//   - 400 CONTAINER_NAME: {name} is no dotted name of exactly two labels.
//   - 400 CONTAINER_KIND_UNDECLARED: its first label is no declared kind.
//   - 403 NOT_YOUR_CONTAINER: the operator's email is of another domain than BROKER_PERSON_DOMAIN,
//     the namespace is one the profiles file declares as the deployment's own, or the namespace is
//     not the local part of the operator's email.
//   - 400 CONTAINER_BODY: the body is no JSON object of the string fields value and tier.
//   - 400 TIER_NOT_OFFERED: the tier is not one the kind offers.
//   - 400 VALUE_MALFORMED: the value is empty, longer than maxContainerValueBytes, or not one the
//     kind's type's minter could mint from (secrets.ParseValue).
//   - 409 CONTAINER_HELD: a secret of the name is there, or scheduled for deletion, and is not a
//     container of the operator's of the kind's type, so the broker takes nothing over.
//
// The namespaces a profiles file declares, and the store and prefix a container is written under,
// belong to one policy, the one at the committed head (shownPolicy), and the body can take as long
// as its sender does to arrive. So once the body has passed, the refusals the policy decides are
// asked again of the policy at the head, which the write then goes by: a process that cannot reach
// it writes nothing, 500 INTERNAL.
//
// It then writes with the broker's own store credential: a new container with the kind's tags
// (policy.ContainerKind.Tags) and the value, or, for the operator's own, the tags where they
// differ and the value as a new one. A failed store call is 502 STORE_WRITE_FAILED, saying
// whether the write may have landed. Once the write lands it rereads the name and tells the other
// pods to (refreshAndTell), so the container is served at once, and logs who wrote which name.
func (s *server) writePersonContainer(w http.ResponseWriter, r *http.Request, cred enroll.Credential) {
	operator, ok := s.operatorOf(w, cred)
	if !ok {
		return
	}
	name := r.PathValue("name")
	answer.FromContext(r.Context()).NoteSecrets(name)
	containers, set := s.deps.PersonContainers, s.shownPolicy(r.Context())
	const off = "this broker writes no person's container: its deployment declares no container kind (BROKER_PERSON_CONTAINERS)"
	if len(containers.Kinds) == 0 || s.deps.storeOf(set).Writer == nil {
		writeError(w, http.StatusForbidden, "PERSON_CONTAINERS_OFF", off)
		return
	}
	dotted, err := policy.ParseDotted(name)
	if err != nil || dotted.Rest != nil {
		writeError(w, http.StatusBadRequest, "CONTAINER_NAME", "a person's container is named <kind>.<namespace>: two labels joined by a dot, each a lowercase letter followed by lowercase letters, digits and single hyphens")
		return
	}
	kind, declared := containers.kind(dotted.Kind)
	if !declared {
		kinds := make([]string, len(containers.Kinds))
		for i, k := range containers.Kinds {
			kinds[i] = k.Kind
		}
		writeError(w, http.StatusBadRequest, "CONTAINER_KIND_UNDECLARED", fmt.Sprintf("%s is no kind of container this broker declares; its kinds are %s", dotted.Kind, strings.Join(kinds, ", ")))
		return
	}
	if refusal := s.notYourContainer(set, operator, dotted); refusal != "" {
		writeError(w, http.StatusForbidden, "NOT_YOUR_CONTAINER", refusal)
		return
	}
	var body containerBody
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.More() {
		writeError(w, http.StatusBadRequest, "CONTAINER_BODY", "the body is one JSON object of the string fields value, the credential, and tier, optional")
		return
	}
	tier := body.Tier
	if tier == "" {
		tier = kind.Tiers[0]
	}
	if !slices.Contains(kind.Tiers, tier) {
		writeError(w, http.StatusBadRequest, "TIER_NOT_OFFERED", fmt.Sprintf("a %s container is stored at %s, not %q", kind.Kind, strings.Join(kind.Tiers, " or "), body.Tier))
		return
	}
	if refusal := containerValueFault(kind, body.Value); refusal != "" {
		writeError(w, http.StatusBadRequest, "VALUE_MALFORMED", refusal)
		return
	}
	slug, err := policy.NameToSlug(name)
	if err != nil {
		writeInternal(w, "name a person's container", err)
		return
	}
	if current := s.deps.policy(); current != nil {
		if set, err = current.AtHeadGeneration(r.Context()); err != nil {
			if !writePolicyUnusable(w, "write a person's container", err) {
				writeInternal(w, "write a person's container", err)
			}
			return
		}
	}
	store := s.deps.storeOf(set)
	if store.Writer == nil {
		writeError(w, http.StatusForbidden, "PERSON_CONTAINERS_OFF", off)
		return
	}
	if refusal := s.notYourContainer(set, operator, dotted); refusal != "" {
		writeError(w, http.StatusForbidden, "NOT_YOUR_CONTAINER", refusal)
		return
	}
	created, ok := s.storeContainer(w, r, store.Writer, store.Prefix+slug, name, operator, kind, tier, body.Value)
	if !ok {
		return
	}
	slog.Info("broker: person container written", "person", operator, "name", name, "created", created, "tier", tier)
	lk, err := s.refreshAndTell(r.Context(), name, nil)
	if err == nil && kind.Type == policy.TypeGitHubApp && lk.Reason == policy.ReasonGitHubAppByName {
		lk, err = s.deps.Policy.RefreshOne(r.Context(), name+"."+policy.AccessWords()[0])
	}
	resp := containerResponse{Name: name, Created: created, Tier: tier}
	if err == nil {
		resp.Served, resp.Reason = lk.Served, lk.Reason
	} else {
		resp.Reason = "the write landed, and the broker's reread of it failed; the next read of the store serves it"
		slog.Warn("broker: reread of a person container failed", "name", name, "error", err)
	}
	writeJSON(w, http.StatusOK, resp)
}

// notYourContainer is why operator may not store in the container dotted names, "" when it is
// theirs: an operator of another domain owns no container, a namespace set's profiles file declares
// is the deployment's and no person's, and any other namespace is the person's whose email's local
// part it is (policy.ReasonNamespaceOwnerMismatch).
func (s *server) notYourContainer(set *policy.Set, operator string, dotted policy.Dotted) string {
	local, domain, _ := strings.Cut(operator, "@")
	own := dotted.Kind + "." + local
	if _, err := policy.ParseDotted(own); err != nil {
		own = ""
	}
	switch {
	case domain != s.deps.PersonContainers.Domain:
		return fmt.Sprintf("this broker writes the containers of the people of %s, and %s is not one", s.deps.PersonContainers.Domain, operator)
	case slices.Contains(set.FileProfiles().Namespaces(), dotted.Namespace):
		return fmt.Sprintf("the namespace %s is one the deployment's profiles file declares as its own, so no person's container is in it", dotted.Namespace)
	case dotted.Namespace == local:
		return ""
	case own == "":
		return fmt.Sprintf("%s is the container of %s@%s, and %s has no container: the part of an email before its @ names a person's containers only where it is one label", dotted.String(), dotted.Namespace, s.deps.PersonContainers.Domain, operator)
	}
	return fmt.Sprintf("%s is the container of %s@%s; %s stores in %s", dotted.String(), dotted.Namespace, s.deps.PersonContainers.Domain, operator, own)
}

// containerValueFault is why value is no credential a container of kind holds, "" when it is one:
// a container holds a value, at most maxContainerValueBytes, and a typed one only a value its
// type's minter mints from, whose refusal names the field it lacks and never the value
// (secrets.ParseValue).
func containerValueFault(kind policy.ContainerKind, value string) string {
	switch {
	case value == "":
		return "the value is empty"
	case len(value) > maxContainerValueBytes:
		return fmt.Sprintf("the value is %d bytes, past the %d a container holds", len(value), maxContainerValueBytes)
	case kind.Type == "":
		return ""
	}
	if _, err := secrets.ParseValue(kind.Type, value); err != nil {
		return fmt.Sprintf("a %s container holds a %s value, and this one is not: %v", kind.Kind, kind.Type, err)
	}
	return ""
}

// storeContainer writes value to the container id, name to a session, of operator, of kind, at
// tier, with writer, answering whether it made the container. It writes the refusal itself and
// reports false when the write did not land: 409 CONTAINER_HELD for a secret of the name that is
// not the operator's container of the kind's type, and 502 for a store call that failed.
func (s *server) storeContainer(w http.ResponseWriter, r *http.Request, writer secretstore.BrokerWriter, id, name, operator string, kind policy.ContainerKind, tier, value string) (created, ok bool) {
	ctx := r.Context()
	listing, err := writer.Describe(ctx, id, secretstore.ReadOptions{IncludeDeleted: true})
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		create := writer.PrepareCreate(id, kind.Tags(operator, tier, ""))
		if _, err := create.Begin(ctx); err != nil {
			writeStoreFailure(w, "create "+name, err, create.Unsettled())
			return false, false
		}
		if err := create.Store(ctx, value); err != nil {
			left := create.Unsettled()
			if create.MadeBeforeValue() && !secretstore.Unknown(err) {
				if _, discardErr := create.Discard(ctx); discardErr != nil {
					left = discardErr.Error()
				}
			}
			writeStoreFailure(w, "store "+name+"'s value", err, left)
			return false, false
		}
		return true, true
	case err != nil:
		writeStoreFailure(w, "read "+name, err, "")
		return false, false
	}
	switch {
	case !listing.Deleted.IsZero():
		writeError(w, http.StatusConflict, "CONTAINER_HELD", fmt.Sprintf("%s is scheduled for deletion; it is restored, or its deletion ends, before it holds a value again", name))
		return false, false
	case listing.Tags[policy.TagOwner] != operator:
		writeError(w, http.StatusConflict, "CONTAINER_HELD", fmt.Sprintf("%s is a secret %s does not own, and the broker takes no secret over", name, operator))
		return false, false
	case policy.TypeFromTags(listing.Tags) != kind.Type:
		writeError(w, http.StatusConflict, "CONTAINER_HELD", fmt.Sprintf("%s holds a value of another type than a %s container's, and the broker changes no secret's type", name, kind.Kind))
		return false, false
	}
	held, err := writer.CurrentTags(ctx, id)
	if err != nil {
		writeStoreFailure(w, "read "+name+"'s tags", err, "")
		return false, false
	}
	retag := !tagsHold(held.Tags, kind.Tags(operator, tier, held.Tags[policy.TagRequesters]))
	valueFirst := held.Tags[policy.TagTier] == policy.TierHuman && tier == policy.TierAgent
	if retag && !valueFirst && !retagContainer(ctx, w, writer, id, name, operator, kind, tier, held, "") {
		return false, false
	}
	if err := writer.Set(ctx, id, value); err != nil {
		left := ""
		if retag && !valueFirst {
			left = "the retag before it landed: " + name + " now carries tier " + tier + " over its earlier value"
		}
		writeStoreFailure(w, "store "+name+"'s value", err, left)
		return false, false
	}
	if retag && valueFirst {
		const left = "the new value landed before it, and stays at human tier"
		if held, err = writer.CurrentTags(ctx, id); err != nil {
			writeStoreFailure(w, "read "+name+"'s tags", err, left)
			return false, false
		}
		if !retagContainer(ctx, w, writer, id, name, operator, kind, tier, held, left) {
			return false, false
		}
	}
	return false, true
}

// retagContainer gives the container id the tags of kind for operator at tier, over held. The
// retag is conditional on held's etag, so the owner and type it keeps are checked here, on held:
// where held shows another owner or another type, the answer is 409 CONTAINER_HELD. left is what
// a failed retag leaves in the store, as writeStoreFailure takes it.
func retagContainer(ctx context.Context, w http.ResponseWriter, writer secretstore.BrokerWriter, id, name, operator string, kind policy.ContainerKind, tier string, held secretstore.HeldTags, left string) bool {
	if policy.ActsAsGitHubApp(policy.TypeFromTags(held.Tags)) {
		for tag := range kind.Tags(operator, tier, held.Tags[policy.TagRequesters]) {
			if policyfile.IsGitHubAppPolicyTag(tag) {
				writeError(w, http.StatusConflict, "POLICY_STORE_OWNS_TAG",
					fmt.Sprintf("%s is a GitHub App credential, and its %s is in Cipher's policy store: change it with agent-secrets policy propose", name, tag))
				return false
			}
		}
	}
	if held.Tags[policy.TagOwner] != operator || policy.TypeFromTags(held.Tags) != kind.Type {
		writeError(w, http.StatusConflict, "CONTAINER_HELD", fmt.Sprintf("%s changed while the broker wrote it, and the broker takes no secret over", name))
		return false
	}
	if err := writer.SetTags(ctx, id, held, kind.Tags(operator, tier, held.Tags[policy.TagRequesters]), secretstore.TagCheck{}); err != nil {
		writeStoreFailure(w, "tag "+name, err, left)
		return false
	}
	return true
}

// tagsHold reports whether held carries each of want's tags with its value.
func tagsHold(held, want map[string]string) bool {
	for key, value := range want {
		if current, present := held[key]; !present || current != value {
			return false
		}
	}
	return true
}

// writeStoreFailure answers 502 STORE_WRITE_FAILED for a store call what that failed with err,
// saying whether it may have landed (secretstore.Landed, secretstore.Unknown) and what may be left
// in the store (left, "" for nothing), and logs it. A store's error names the call and the
// permission it lacked, never a value (secretstore.Failure).
func writeStoreFailure(w http.ResponseWriter, what string, err error, left string) {
	outcome := "nothing was written"
	switch {
	case secretstore.Landed(err):
		outcome = "the write landed and was then found raced by another write"
	case secretstore.Unknown(err):
		outcome = "whether the write landed is unknown"
	}
	message := fmt.Sprintf("the broker could not %s: %v; %s", what, err, outcome)
	if left != "" {
		message += "; " + left
	}
	slog.Warn("broker: person container write failed", "call", what, "error", err)
	writeError(w, http.StatusBadGateway, "STORE_WRITE_FAILED", message)
}
