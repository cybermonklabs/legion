//go:build testhooks

package apitest

const (
	CommandDocumentBefore      = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	CommandDocumentQuote       = "North gate opens at eight. See the old ferry map."
	CommandDocumentReplacement = "See the current ferry map.\n\nNorth gate opens at nine."
	CommandDocumentRationale   = "Put the map before the opening time. Give the updated time and map."
	CommandDocumentSummary     = "Place the current map before the new opening time"
	CommandSuggestTool         = "dispatch_suggest"
)

type CommandDocumentState struct {
	Markdown              string
	Version, VersionCount int
}
