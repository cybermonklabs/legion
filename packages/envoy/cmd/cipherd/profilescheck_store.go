// profilescheck_store.go is what `profiles check` reads of the secret store: the list
// --secrets-json names, and the refusals the policy load makes that the file and that list decide.
// profilescheck.go is the command and its report.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// secretIDPrefix opens the id of each agent secret in the list --secrets-json reads: the list
// `gcloud secrets list --filter='name~agent-secrets-'` prints, whose names end in
// .../secrets/agent-secrets-<slug>, the secret's name as policy.SlugToName reads its slug.
const secretIDPrefix = "agent-secrets-"

// storeTags is the agent secrets --secrets-json lists, by name, each with its annotations and its
// name in the store (its source, policy.Secret.Source): what the policy load reads of a secret's
// tags, without its value. A secret the list gives an expireTime, scheduled for deletion, is not
// held, as the load's list leaves it out. skipped counts the entries whose id is no agent secret's,
// which it does not read.
type storeTags struct {
	path    string
	secrets map[string]map[string]string
	sources map[string]string
	skipped int
}

// proxy is the kind the proxy tag of the secret name names, "" for none or a secret the list does
// not hold.
func (s *storeTags) proxy(name string) string {
	return s.secrets[name][policy.TagProxy]
}

// stored reports whether the list holds the secret name.
func (s *storeTags) stored(name string) bool {
	_, ok := s.secrets[name]
	return ok
}

// names is every secret's name, sorted.
func (s *storeTags) names() []string {
	return slices.Sorted(maps.Keys(s.secrets))
}

// readStoreTags reads the --secrets-json file at path: a JSON list in which every entry is an
// object with a name, annotations that are an object of strings or absent, and an expireTime that
// is a string or absent, as `gcloud secrets list --format='json(name,annotations,expireTime)'`
// prints them. An entry whose id (the name's last path element) is agent-secrets- and a slug of an
// agent secret's name is that secret, named as the broker names it (policy.SlugToName); any other
// entry is skipped and counted. An agent secret with an expireTime is scheduled for deletion
// (`agent-secrets secret delete` sets one), which the load's list leaves out, so it is skipped too,
// and not counted, since it is an agent secret: the check holds each secret the load serves to the
// load's rules, and no other. It refuses a file it cannot read, one that is not such a list, an
// entry with no name, an annotation that is null, which gcloud never prints and which would read as
// an empty tag standing over the one it shadows (an empty type over the older kind tag), a secret
// listed twice, and a list of no agent secret, which shows nothing of the store's tags and so would
// read as a store in which no secret is behind the proxy. Each refusal names the file.
func readStoreTags(path string) (*storeTags, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name        *string            `json:"name"`
		Annotations map[string]*string `json:"annotations"`
		ExpireTime  string             `json:"expireTime"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s: is not the list of secrets gcloud secrets list prints, each with a name and its annotations: %v", path, err)
	}
	tags := &storeTags{path: path, secrets: map[string]map[string]string{}, sources: map[string]string{}}
	for i, entry := range entries {
		if entry.Name == nil || *entry.Name == "" {
			return nil, fmt.Errorf("%s: entry %d has no name, so it names no secret", path, i)
		}
		annotations := make(map[string]string, len(entry.Annotations))
		for _, key := range slices.Sorted(maps.Keys(entry.Annotations)) {
			value := entry.Annotations[key]
			if value == nil {
				return nil, fmt.Errorf("%s: entry %d's annotation %s is null, not a string", path, i, key)
			}
			annotations[key] = *value
		}
		id := (*entry.Name)[strings.LastIndexByte(*entry.Name, '/')+1:]
		slug, agent := strings.CutPrefix(id, secretIDPrefix)
		name, named := policy.NameOfSlug(slug)
		if !agent || !named {
			tags.skipped++
			continue
		}
		if entry.ExpireTime != "" {
			continue
		}
		if tags.stored(name) {
			return nil, fmt.Errorf("%s: lists the secret %s twice", path, *entry.Name)
		}
		tags.secrets[name], tags.sources[name] = annotations, *entry.Name
	}
	if len(tags.secrets) == 0 {
		return nil, fmt.Errorf("%s: lists no agent secret (no name ending in /secrets/%s<slug>), so it shows nothing of the store's tags", path, secretIDPrefix)
	}
	return tags, nil
}

// proxyFaults is every refusal the policy load makes, for a fault of the file's kinds and profiles
// or of the store's tags, of a name the file and the store put behind Cipher's proxy or hold to
// the name, namespace, word, github-owners and registered-service rules: one text per fault,
// `<subject>: <reason>: <detail>` in the load's words, the subject a stored secret (`secret
// "<name>"`) or a profile (`profile "<name>"`). It holds each listed secret's tags, and its name,
// to the load's rules for them as the load reads them (Profiles.SecretOfTags): a name of an access
// word's shape, the owner tag against services and then the namespace of a dotted name against
// that owner and the file's namespaces, the github-owners tag of a type that needs one, the
// requesters tag against services, and the file's kinds, to which the first label of its name is
// held too; each secret they tag proxy-narrowed to the narrowed rule (Profiles.NarrowedFaults), and
// then each profile, in the file's order. A profile is held first to its name alone, as the load
// holds it before it reads the profile's source (policy.ProfileNameFault): a name of an access
// word's shape, or the own name of a listed dotted github-app secret, is refused in the load's
// words and reported alone, whatever its source or kind, a dpop profile too. Any other profile is
// held to the load's rules for it under its source as those tags read it: a profile whose source
// the list does not hold, or holds and the load refuses, is refused in the load's words for that
// state (Profiles.SourceMissingFault): the source's refusal, a profile, which is never the source
// of another, or absent. A source waiting for its value is a state the list cannot show, since it
// names no version: such a source reads as a served one. Past that, a profile is held to the
// narrowed rule, which the load refuses it for first, and its fault is reported; then to the
// namespace rule (Profiles.NamespaceFault), and its fault is reported after the narrowed rule's,
// so a profile both rules refuse is reported with both, the narrowed rule's first, where the load
// names the narrowed rule alone; then, for a profile the namespace rule does not refuse, to the
// load's rules for its blocks, its source's github-owners among them, and its proxy
// (Profiles.ProxyFaults), each fault, so a profile the namespace rule refuses is reported with
// none of them. A dpop profile is the boot's to hold (config.MintedEntryRules): the load serves no
// secret through it, so this holds it to its name alone.
//
// services is the deployment's registered services where the run was given its configuration
// (--config), and else Registered.FormOnly: then the tags read each owner and requesters entry of a
// service's form by its form alone, and unchecked answers, for each listed secret and then each
// profile that names a service, in that order, one text naming the services it names, whose tie
// to the registered services was not checked. With the registered services, a profile's
// requesters are the boot's to hold to them (Profiles.CheckRequesters), before this.
//
// With no tags read (tags nil), it holds a profile with a proxy string to every fault the file
// decides of it, and answers, as unknown, one text for each profile with none in a file that
// declares a kind, whose kind only its source's tag gives, and which it therefore holds to nothing.
// In a file that declares no kind no tag can name one: a tag naming none refuses its secret, a
// fault of the store this reads only with the tags. With no tags no secret is listed, so a
// profile is refused for its name only where it has an access word's shape, and no service is
// unchecked: a run without the tags holds no name to the registered services.
func proxyFaults(now policy.Profiles, tags *storeTags, services policy.Registered) checkFaults {
	var refused, unknown, unchecked []string
	fault := func(subject, name string, f policy.ProfileFault) {
		text := fmt.Sprintf("%s %q: %s", subject, name, f.Reason)
		if f.Detail != "" {
			text += ": " + f.Detail
		}
		refused = append(refused, text)
	}
	notChecked := func(subject, name string, named []string) {
		if tags != nil && services.FormOnly && len(named) > 0 {
			unchecked = append(unchecked, fmt.Sprintf("%s %q names %s", subject, name, servicesWords(named)))
		}
	}
	// sources is each listed secret as the load reads its tags; refusedReason and refusedDetail
	// the refusal the load gives each listed secret it refuses; and narrowed each profile the
	// narrowed rule refuses.
	sources, narrowed := map[string]policy.Secret{}, map[string]policy.ProfileFault{}
	refusedReason, refusedDetail := map[string]string{}, map[string]string{}
	if tags != nil {
		for _, name := range slices.Sorted(maps.Keys(tags.secrets)) {
			secret, reason, detail := now.SecretOfTags(name, tags.sources[name], tags.secrets[name], services)
			if reason != "" {
				fault("secret", name, policy.ProfileFault{Reason: reason, Detail: detail})
				refusedReason[name], refusedDetail[name] = reason, detail
				continue
			}
			sources[name] = secret
			notChecked("secret", name, secret.ServicesNamed())
			if !secret.ProxyNarrowed {
				continue
			}
			own, ofProfiles := now.NarrowedFaults(name)
			if own.Reason != "" {
				fault("secret", name, own)
			}
			maps.Copy(narrowed, ofProfiles)
		}
	}
	for _, name := range now.Names() {
		_, named, _ := policy.SplitRequesters(strings.Join(now.Lookup(name).Requesters, " "))
		notChecked("profile", name, named)
	}
	for _, name := range now.Names() {
		if f := policy.ProfileNameFault(name, sources); f.Reason != "" {
			fault("profile", name, f)
			continue
		}
		p := now.Lookup(name)
		if p.Proxy != nil {
			continue
		}
		source, read := sources[p.Source]
		switch {
		case tags != nil && !read:
			fault("profile", name, now.SourceMissingFault(p, refusedReason[p.Source], refusedDetail[p.Source]))
			continue
		case tags == nil && p.ProxyKind == "" && len(now.Kinds()) > 0:
			unknown = append(unknown, fmt.Sprintf("profile %q: its kind is its source %s's %s tag, which was not read (no --secrets-json), so it was held to no kind", name, p.Source, policy.TagProxy))
			continue
		}
		if f, held := narrowed[name]; held {
			fault("profile", name, f)
		}
		var held *policy.Secret
		if read {
			held = &source
			// The load serves no profile whose dotted name its source's owner does not hold, and
			// reaches none of the rules of its blocks or its proxy for it.
			if f := now.NamespaceFault(p, source); f.Reason != "" {
				fault("profile", name, f)
				continue
			}
		}
		for _, f := range now.ProxyFaults(p, held) {
			fault("profile", name, f)
		}
	}
	return checkFaults{refused: refused, unknown: unknown, unchecked: unchecked}
}

// checkFaults is what proxyFaults finds: refused, each refusal in the load's words; unknown, each
// profile whose kind only an unread tag gives; and unchecked, each secret and profile that names a
// service the run did not hold to the registered services.
type checkFaults struct {
	refused, unknown, unchecked []string
}

// servicesWords names services, one or more service names, as a line names them: "the service
// a", "the services a, b".
func servicesWords(services []string) string {
	if len(services) == 1 {
		return "the service " + services[0]
	}
	return "the services " + strings.Join(services, ", ")
}
