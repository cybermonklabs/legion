package cedarsource

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// ErrConversionRefused is a conversion whose deployment is not what the profiles file's
// policy_store statement says it is. The error names every fault found, so an operator corrects the
// file and the settings once. Nothing is committed.
var ErrConversionRefused = errors.New("the deployment is not what the profiles file's policy_store states; no policy was converted")

// ErrPopulationControl is a conversion whose check of the App population did not report a GitHub App
// planted in the listing: the check cannot find an App that nobody named, so what it passed shows
// nothing. Nothing is committed.
var ErrPopulationControl = errors.New("the check of the GitHub App population did not report a planted App; no policy was converted")

// refusal is ErrConversionRefused with each fault found, on one line.
type refusal []error

func (r refusal) Error() string {
	text := make([]string, len(r))
	for i, fault := range r {
		text[i] = fault.Error()
	}
	return ErrConversionRefused.Error() + ": " + strings.Join(text, "; ")
}

func (r refusal) Unwrap() []error { return append([]error{ErrConversionRefused}, r...) }

// AppReference is one record of the database that names a secret: a waiting request or a live grant.
type AppReference struct {
	// Source is the source the record froze when it was made (policy.Secret.Source), so it names
	// the secret the record is of whatever today's profiles file says.
	Source string
	// Where says which record it is, for a refusal that names it.
	Where string
}

// population is what an opted-in load must show of the deployment's GitHub Apps before it converts:
// that the store holds exactly the ones policy_store names, each of them served, and that nothing
// else of the deployment names another.
//
// It is held to the list because a store that lists too little looks exactly like one that holds no
// App. So an absent App is a fault and never an answer, for an empty list as for any other.
type population struct {
	// named is the list of policy_store (policy.Profiles.ConvertedApps).
	named []string
	// listed is every secret the load's listing held, whatever its type.
	listed []policy.ListedSecret
	// unserved is why the deployment serves an App the store holds, by name, for each it does not.
	unserved map[string]string
	// references is every place of the deployment that names an App.
	references []reference
}

// reference is one place that names an App, or, with app "", a setting that names none and means
// nothing in a deployment without one.
type reference struct{ app, where string }

// faults is everything that keeps the population from being the one policy_store names, each by the
// name it is of.
func (p population) faults() []error {
	var faults []error
	add := func(format string, args ...any) { faults = append(faults, fmt.Errorf(format, args...)) }
	if len(p.listed) == 0 {
		add("the secret store lists no secret at all, which shows nothing about the GitHub Apps it holds")
	}
	var apps []policy.ListedSecret
	other, unread := map[string]bool{}, map[string]bool{}
	for _, secret := range p.listed {
		switch {
		case secret.Unread:
			unread[secret.Name] = true
			add("%s: the listing does not say what type it is, so it may be a GitHub App", secret.Name)
		case secret.App:
			apps = append(apps, secret)
		default:
			other[secret.Name] = true
		}
	}
	for _, name := range p.named {
		stored := slices.IndexFunc(apps, func(app policy.ListedSecret) bool { return app.Is(name) })
		switch {
		case stored >= 0 && apps[stored].Name != name:
			add("%s: policy_store names it, and the store spells it %s", name, apps[stored].Name)
		case stored >= 0:
			if reason := p.unserved[name]; reason != "" {
				add("%s: the store holds it, and this deployment does not serve it: %s", name, reason)
			}
		case other[name]:
			add("%s: policy_store names it, and it is no GitHub App", name)
		case !unread[name]:
			add("%s: policy_store names it, and the store lists no such secret", name)
		}
	}
	for _, app := range apps {
		if !slices.ContainsFunc(p.named, app.Is) {
			faults = append(faults, unnamed(app.Name))
		}
	}
	for _, ref := range p.references {
		switch {
		case ref.app == "" && len(p.named) == 0:
			add("%s, and policy_store names no GitHub App", ref.where)
		case ref.app != "" && !slices.ContainsFunc(p.named, policy.ListedSecret{Name: ref.app}.Is):
			add("%s: %s names it, and policy_store does not", ref.app, ref.where)
		}
	}
	return faults
}

func unnamed(app string) error {
	return fmt.Errorf("%s: the store holds this GitHub App, and policy_store does not name it", app)
}

// catchesPlant is the positive control of faults, made at each conversion: the same check of the
// same listing, with one GitHub App added that no list names, must report that App by name. The
// plant is read from an id and tags as every listed secret is (policy.ReadListed), so a listing
// whose Apps are not recognised fails here and not in silence. It shows that one direction alone,
// stored and not named.
func (p population) catchesPlant(prefix string) bool {
	name := "POLICY_STORE_CONTROL_APP"
	for slices.ContainsFunc(p.listed, func(l policy.ListedSecret) bool { return l.Is(name) }) || slices.Contains(p.named, name) {
		name += "_X"
	}
	slug, err := policy.NameToSlug(name)
	if err != nil {
		return false
	}
	planted := p
	planted.listed = append(slices.Clone(p.listed), policy.ReadListed(prefix, secretstore.Listing{
		ID: prefix + slug, Source: prefix + slug, Tags: map[string]string{policy.TagType: policy.TypeGitHubApp},
	}))
	want := unnamed(name).Error()
	return slices.ContainsFunc(planted.faults(), func(fault error) bool { return fault.Error() == want })
}

// population reads what faults weighs: raw is the load's set before its profiles were applied,
// unserved why an App it holds is not served, and recorded what the database names.
func (s *Source) population(raw *policy.Set, unserved map[string]string, recorded []AppReference) population {
	p := population{named: s.Profiles.ConvertedApps(), listed: raw.Listed(s.Configuration.Prefix), unserved: unserved}
	add := func(app, where string) { p.references = append(p.references, reference{app, where}) }
	for _, name := range s.Profiles.Names() {
		profile := s.Profiles.Lookup(name)
		if profile == nil || profile.GitHub == nil {
			continue
		}
		// A GitHub profile may be cut from a secret that is no App: a GitHub sign-in's tokens.
		if slices.ContainsFunc(p.listed, func(l policy.ListedSecret) bool { return l.Name == profile.Source && !l.App && !l.Unread }) {
			continue
		}
		add(profile.Source, "the profile "+name+" of the profiles file")
	}
	for _, caller := range slices.Sorted(maps.Keys(s.Legacy.AppOperations)) {
		add(s.Legacy.AppOperations[caller].Source, "BROKER_GITHUB_APP_OPERATIONS, for the caller "+caller+",")
	}
	for _, account := range slices.Sorted(maps.Keys(s.Legacy.Repositories)) {
		add("", "BROKER_GITHUB_APP_REPOSITORIES gives "+account+" repositories of an App")
	}
	for _, name := range s.Legacy.FieldSecrets {
		add(name, "BROKER_GITHUB_APP_FIELD_SECRETS")
	}
	for _, name := range s.KMSApps {
		add(name, "BROKER_KMS_APP_SECRETS")
	}
	for _, r := range recorded {
		if app, ok := s.appOf(r.Source, p.listed); ok {
			add(app, r.Where)
		}
	}
	return p
}

// appOf is the GitHub App a record's frozen source names, and false for a source of another type. A
// source this cannot read, or one of a secret the store no longer lists, is answered as it is
// written: it names no App of any list, so it is a fault.
func (s *Source) appOf(frozen string, listed []policy.ListedSecret) (string, bool) {
	kind, stored, _, err := policy.ParseTypeSource(frozen)
	if err != nil {
		return frozen, true
	}
	if !policy.ActsAsGitHubApp(kind) {
		return "", false
	}
	// A store moved to another prefix keeps the records made before the move live, and they name
	// the place the same secret had there (requests' sourceRule).
	moved := stored
	if second := s.Configuration.SecondSourcePrefix; second != "" {
		if rest, under := strings.CutPrefix(stored, second); under {
			moved = s.Configuration.SourcePrefix + rest
		}
	}
	for _, secret := range listed {
		if secret.Source == stored || secret.Source == moved {
			return secret.Name, true
		}
	}
	return stored, true
}
