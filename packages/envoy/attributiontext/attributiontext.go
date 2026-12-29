// Package attributiontext reads the issue keys, GitHub issue citations and Dispatch trailers
// that attribute a pull request to an issue. It shares the listener's parser, so a whole body
// and the inputs carried in a cut envelope have the same meaning at Version.
//
// A reading that finds nothing returns an empty list, never nil: Dispatch stores a nil input
// as one it never read.
package attributiontext

import "github.com/cybermonklabs/legion/packages/envoy/internal/prtext"

// Version names the parser's readings of keys, citations and trailers. A change to those
// readings raises it, so inputs read by another version are not combined with this build's.
const Version = prtext.Version

// BodyInputs is what a pull request body gives its attribution, read by Version: the issue
// keys it names, the GitHub issue URLs it cites and its whole Dispatch trailer lines.
// The trailer lines stand in for the body wherever attribution reads a trailer.
type BodyInputs struct {
	Version  int      `json:"version"`
	Keys     []string `json:"keys"`
	Cites    []string `json:"cites"`
	Trailers []string `json:"trailers"`
}

// Keys is the issue keys texts name, in the order they first appear.
func Keys(texts ...string) []string {
	return prtext.Keys(texts...)
}

// IsKey reports whether text is one issue key and nothing else.
func IsKey(text string) bool {
	return prtext.IsKey(text)
}

// TrailerLines is each whole Dispatch trailer line of text, in order: a line that starts,
// after spaces or tabs, with `dispatch:` in any case, then a space or a tab.
func TrailerLines(text string) []string {
	return prtext.TrailerLines(text)
}

// TrailerKeys is the issue keys the Dispatch trailer lines of texts name, in the order
// they first appear.
func TrailerKeys(texts ...string) []string {
	return prtext.TrailerKeys(texts...)
}

// TrailerNaming is the first Dispatch trailer line of text that names key, trimmed of
// spaces, tabs and carriage returns at its ends, and "" where none does.
func TrailerNaming(text, key string) string {
	return prtext.TrailerNaming(text, key)
}

// ReadBody reads the attribution inputs of body, the body of a pull request of repo.
func ReadBody(repo, body string) BodyInputs {
	return BodyInputs(prtext.ReadBody(repo, body))
}

// Encode is b as an envelope carries it: a JSON object with version, keys, cites and trailers
// present. Empty lists encode as [], and nil lists encode as null, marking unread inputs.
func (b BodyInputs) Encode() string {
	return prtext.BodyInputs(b).Encode()
}

// ParseBodyInputs is the BodyInputs text encodes, and false where text is not an object of
// this build's Version with all three lists present and nonnull. Refused inputs read as none,
// rather than partial inputs or ones another parser read.
func ParseBodyInputs(text string) (BodyInputs, bool) {
	b, ok := prtext.ParseBodyInputs(text)
	return BodyInputs(b), ok
}
