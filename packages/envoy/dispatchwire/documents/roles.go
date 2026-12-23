// Package documents is the wire family of Dispatch's documents: the slug Dispatch gives an
// artifact's name and the roles an issue's document plays by its slug, held here so that the API
// and the load test, which replays files under those names, read one spelling of each.
package documents

import "strings"

// ArtifactRoleVerification and ArtifactRolePlan are the parts model.Artifact.Role names that this
// build writes. A document that plays none of them holds "".
const (
	ArtifactRoleVerification = "verification"
	ArtifactRolePlan         = "plan"
)

// ArtifactRoles are the non-empty document roles this build writes.
var ArtifactRoles = []string{ArtifactRoleVerification, ArtifactRolePlan}

// ArtifactSlug is the slug Dispatch gives an artifact named name, the word its reference key and
// every `dispatch://.../artifact/<slug>` reference to it name: the name lower-cased, each run of
// other characters one dash, no dash at either end, and "artifact" for a name that leaves nothing.
// An upload's slug (api's nextArtifactSlug) and a priority's id taken from its title
// (priorityIDFromTitle) are spelled by it.
func ArtifactSlug(name string) string {
	var slug strings.Builder
	previousDash := false
	for _, r := range strings.ToLower(name) {
		// ASCII only: every grammar that reads a slug back - text.artifactSlugPattern, the
		// dashboard's own artifactSlugPattern, 0009's cleanup of malformed references - spells it
		// [a-z0-9]+(-[a-z0-9]+)*, so a slug holding another letter would be stored and then name
		// nothing, and the picture a `![name](dispatch://.../artifact/<slug>@vN)` line shows would
		// never load (LEGION-541).
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			slug.WriteRune(r)
			previousDash = false
			continue
		}
		if slug.Len() > 0 && !previousDash {
			slug.WriteByte('-')
			previousDash = true
		}
	}
	result := strings.Trim(slug.String(), "-")
	if result == "" {
		return "artifact"
	}
	return result
}

// RoleDocumentSlugs pairs each role a document plays (model.Artifact.Role) with the slug that
// names it: the one place the two spellings are written. Everything that asks what part a document
// plays is built from it — api's documentRole, which writes the role on a new row, the SQL
// predicates that hold a row to a role (inboxsql.DocumentRolePredicate), documentPlays, which asks the same
// of a row already read, and documentRoleOf, which names the part one row plays. Read it, never
// write it.
var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

// RoleOfDocumentSlug is the role of RoleDocumentSlugs whose document slug names, or "" for a slug
// that names none of them.
func RoleOfDocumentSlug(slug string) string {
	for role, named := range RoleDocumentSlugs {
		if named == slug {
			return role
		}
	}
	return ""
}
