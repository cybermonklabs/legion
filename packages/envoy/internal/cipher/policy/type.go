package policy

import (
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// LegacyTypeTag is read for one release when TagType is absent. Writers use TagType.
const LegacyTypeTag = "kind"

// TypeFromTags reads the classifier, with an explicitly empty type taking precedence too.
func TypeFromTags(tags map[string]string) string {
	if value, present := tags[TagType]; present {
		return value
	}
	return tags[LegacyTypeTag]
}

// ListedSecret is one secret of a store's listing as a conversion counts it, read from its id and
// its tags alone.
type ListedSecret struct {
	// Name is its agent-secret name, or its id in the store where the id is no such name.
	Name string
	// Source is where the store keeps it, as Secret.Source holds it after the type.
	Source string
	// App is whether it is a GitHub App credential (ActsAsGitHubApp).
	App bool
	// Unread is whether its type cannot be read: the listing gives it no tag at all, or a type
	// this broker does not know. Such a secret may be a GitHub App, so nothing may count it as
	// none: a listing that gives names without tags would otherwise show a store with no App.
	Unread bool
}

// Is reports whether the broker takes name for this secret's name (sameName), which two spellings
// of one name are.
func (l ListedSecret) Is(name string) bool { return sameName(name, l.Name) }

// ReadListed reads one listed secret under prefix. It is the one reader of that, so the conversion
// (Set.Listed) and a command that prints a deployment's GitHub Apps count the same ones.
func ReadListed(prefix string, ls secretstore.Listing) ListedSecret {
	name := ls.ID
	if slug, within := strings.CutPrefix(ls.ID, prefix); within {
		if named, ok := NameOfSlug(slug); ok {
			name = named
		}
	}
	kind := TypeFromTags(ls.Tags)
	return ListedSecret{Name: name, Source: ls.Source, App: ActsAsGitHubApp(kind),
		Unread: len(ls.Tags) == 0 || kind != "" && !ValidType(kind)}
}

// Listed is every secret the listing of this load held, sorted by name, each one the load refused
// or waits for among them.
func (s *Set) Listed(prefix string) []ListedSecret {
	listed := make([]ListedSecret, 0, len(s.observed))
	for _, observed := range s.observed {
		listed = append(listed, ReadListed(prefix, observed.listing()))
	}
	slices.SortFunc(listed, func(a, b ListedSecret) int { return strings.Compare(a.Name, b.Name) })
	return listed
}

// LegacyTypeTagMessage is the line Load and LoadOne write, at WARN, the first time a broker
// process reads a secret's type from LegacyTypeTag because it carries no TagType: name (the
// secret's id in the store), old_tag and tag. The operate guide documents its text, so the text
// changes only with that guide.
const LegacyTypeTagMessage = "agent secret uses legacy classifier tag; retag it with --type"

// legacyTypesLogged is every secret id this broker process has written LegacyTypeTagMessage for,
// across loads and rereads, so each secret is reported once per process.
var legacyTypesLogged sync.Map

func listingType(ls secretstore.Listing) string {
	if _, present := ls.Tags[TagType]; !present {
		if _, legacy := ls.Tags[LegacyTypeTag]; legacy {
			if _, logged := legacyTypesLogged.LoadOrStore(ls.ID, struct{}{}); !logged {
				slog.Warn(LegacyTypeTagMessage, "name", ls.ID, "old_tag", LegacyTypeTag, "tag", TagType)
			}
		}
	}
	return TypeFromTags(ls.Tags)
}
