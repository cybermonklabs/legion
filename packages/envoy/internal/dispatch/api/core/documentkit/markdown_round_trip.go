package documentkit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// TextRefusalMark is the value of the header contracts.TextRefusalHeader.
const TextRefusalMark = "text"

// MarkdownRoundTrip is the markdown that an upload of content stores: of a new document, or else of
// the most permissive replacement. An error is a refusal of the text. file says that content is the
// bytes of a file part, and not the member of a JSON body.
func MarkdownRoundTrip[T string | []byte](content T, file, newDocument bool) (string, error) {
	if refusal := DocumentTextRefusal(content, file); refusal != nil {
		return "", refusal
	}
	text := string(content)
	rendering := docs.ReplacementRendering
	if newDocument {
		rendering = docs.SeedRendering
	}
	stored, err := rendering(text)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	return stored, nil
}
