// packages/envoy/internal/cipher/requests/redact.go
// The values a release hands to the one redactor (audit.NewRedactor), which redacts each of them,
// of eight bytes or more, wherever it occurs in what the release records of a session's text: the
// reason of the grant's request, the reason its own call gave and the command it starts, in its
// grant.used row and its ReleasedMessage line. They are each value this release handed out
// (handedOut): each value whole, each string of a stored JSON value, each token of a minted
// document and each airlock placeholder. They are read here and by the redactor alone; no row and
// no line holds them. The redactor names a credential of a well-known shape too, whatever its
// source, which covers a token an earlier release minted; a secret of neither kind is logged as
// the session typed it, and ReleasedMessage says so to its reader.
package requests

import "github.com/sjawhar/envoy/internal/cipher/audit"

// handedOut is every value a session's release handed out or read, for the release's redactor:
// each released name's secret parts (secretParts), and, for the names the airlock holds back,
// what the session holds in their place — each name's filled value and each slot's placeholder,
// the proxy password among them — since a placeholder is what opens the proxy.
func handedOut(read []releasedName, held *AirlockRelease) []string {
	var values []string
	for _, released := range read {
		values = append(values, released.secretParts()...)
	}
	if held != nil {
		for _, name := range held.Names {
			values = append(values, name.Value)
			for _, placeholder := range name.Slots {
				values = append(values, placeholder)
			}
		}
	}
	return values
}

// secretParts are the strings of this name's value that a text holding any of them holds a
// secret by: the whole value; what each slot of it holds as the airlock takes the value apart
// (airlockSplitOf), which for a minted document is each token inside it rather than the fields
// around it; and, for a stored value, every string inside it when it is a JSON document
// (audit.JSONStrings), since a command takes a stored login or key pair apart and holds its
// fields. A name the airlock holds back has its split already; any other is taken apart as its
// type says. A value its type cannot take apart is its whole self and its JSON strings alone.
func (r releasedName) secretParts() []string {
	parts := []string{r.value}
	split := r.split
	if !r.behindAirlock() {
		split, _ = airlockSplitOf("", r.secretType, r.gitHubValue, r.value)
	}
	for _, value := range split.values {
		parts = append(parts, value)
	}
	if r.secretType == "" {
		parts = append(parts, audit.JSONStrings(r.value)...)
	}
	return parts
}
