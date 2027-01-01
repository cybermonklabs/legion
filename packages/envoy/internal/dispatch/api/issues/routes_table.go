package issues

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/redact/credentials"
)

var resultLineText = fmt.Sprintf("The line carries the reading's words as written, joined by single spaces, "+
	"but for each word that holds part of a credential the detector finds: gitleaks' default rules and the "+
	"rules Dispatch adds to them (internal/redact/credentials/credentials.toml). It marks each run of such "+
	"words with one … in its place. It reads the first %d bytes of the reading, leaving out the word that "+
	"limit runs through, and cuts what is left at a word boundary to %d runes with … at the cut. A "+
	"first word longer than that is cut inside it, before the letters, digits, - and _ that would end "+
	"the cut, so the cut shortens no issue key. If that leaves nothing of the reading, the line carries "+
	"none of it and no ….",
	credentials.ScanBytes, checkkit.CheckResultReadingRunes)
