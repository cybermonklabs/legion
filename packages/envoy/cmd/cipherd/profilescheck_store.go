package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
)

const secretIDPrefix = "agent-secrets-"

type storeTags struct {
	path    string
	secrets map[string]map[string]string
	sources map[string]string
	skipped int
}

func (s *storeTags) proxy(name string) string {
	return s.secrets[name][policy.TagProxy]
}

func (s *storeTags) stored(name string) bool {
	_, ok := s.secrets[name]
	return ok
}

func (s *storeTags) names() []string {
	return slices.Sorted(maps.Keys(s.secrets))
}

func readStoreTags(path string) (*storeTags, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name        *string           `json:"name"`
		Annotations map[string]string `json:"annotations"`
		ExpireTime  string            `json:"expireTime"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("%s: is not the list of secrets gcloud secrets list prints, each with a name and its annotations: %v", path, err)
	}
	tags := &storeTags{path: path, secrets: map[string]map[string]string{}, sources: map[string]string{}}
	for i, entry := range entries {
		if entry.Name == nil || *entry.Name == "" {
			return nil, fmt.Errorf("%s: entry %d has no name, so it names no secret", path, i)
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
		annotations := entry.Annotations
		if annotations == nil {
			annotations = map[string]string{}
		}
		tags.secrets[name], tags.sources[name] = annotations, *entry.Name
	}
	if len(tags.secrets) == 0 {
		return nil, fmt.Errorf("%s: lists no agent secret (no name ending in /secrets/%s<slug>), so it shows nothing of the store's tags", path, secretIDPrefix)
	}
	return tags, nil
}

// proxyFaults holds the profiles file now and the store's tags to the load's rules. configuration
// is the candidate policy configuration the --config descriptor gives, nil where none is given;
// the one-live-token account rules read its BROKER_SERVICE_ACCOUNT_SECRETS bindings
// (policy.OneLiveTokenAccountFaults), and the minting-source rule its
// BROKER_SERVICE_ACCOUNT_MINT_SOURCES (policy.OneLiveTokenMintSourceFaults), which a descriptor of
// a version before that member gives as none.
func proxyFaults(now policy.Profiles, tags *storeTags, configuration *policy.Configuration) (refused, unknown []string) {
	fault := func(subject, name string, f policy.ProfileFault) {
		text := fmt.Sprintf("%s %q: %s", subject, name, f.Reason)
		if f.Detail != "" {
			text += ": " + f.Detail
		}
		refused = append(refused, text)
	}
	sources, narrowed := map[string]policy.Secret{}, map[string]policy.ProfileFault{}
	refusedReason, refusedDetail := map[string]string{}, map[string]string{}
	if tags != nil {
		for _, name := range slices.Sorted(maps.Keys(tags.secrets)) {
			secret, reason, detail := now.SecretOfTags(name, tags.sources[name], tags.secrets[name])
			if reason != "" {
				fault("secret", name, policy.ProfileFault{Reason: reason, Detail: detail})
				refusedReason[name], refusedDetail[name] = reason, detail
				continue
			}
			sources[name] = secret
			if !secret.ProxyNarrowed {
				continue
			}
			own, ofProfiles := now.NarrowedFaults(name)
			if own.Reason != "" {
				fault("secret", name, own)
			}
			maps.Copy(narrowed, ofProfiles)
		}
		if configuration != nil {
			tagsOf := func(name string) map[string]string { return tags.secrets[name] }
			faults := policy.OneLiveTokenAccountFaults(*configuration, tagsOf, sources)
			for _, name := range slices.Sorted(maps.Keys(faults)) {
				f := faults[name]
				fault("secret", name, f)
				refusedReason[name], refusedDetail[name] = f.Reason, f.Detail
				delete(sources, name)
			}
			faults = policy.OneLiveTokenMintSourceFaults(*configuration, tagsOf)
			for _, name := range slices.Sorted(maps.Keys(faults)) {
				subject := "secret"
				if now.Lookup(name) != nil {
					subject = "profile"
				}
				fault(subject, name, faults[name])
			}
		}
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
		case tags == nil && policy.ProfileKind(p, "") == "" && len(now.Kinds()) > 0:
			unknown = append(unknown, fmt.Sprintf("profile %q: its kind is its source %s's %s tag, which was not read (no --secrets-json), so it was held to no kind", name, p.Source, policy.TagProxy))
			continue
		}
		if f, held := narrowed[name]; held {
			fault("profile", name, f)
		}
		var held *policy.Secret
		if read {
			held = &source
			if f := now.NamespaceFault(p, source); f.Reason != "" {
				fault("profile", name, f)
				continue
			}
		}
		for _, f := range now.ProxyFaults(p, held) {
			fault("profile", name, f)
		}
	}
	return refused, unknown
}
