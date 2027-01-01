package going

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// AnswerText is the text of an answer read from its frames: the pieces after the last replacement,
// joined. testdata/answer-text.json holds it and the web app's withFrame to one reading.
type AnswerText struct{ text strings.Builder }

// Add reads the answer's next frame: its name, and the piece that a text frame carries.
func (a *AnswerText) Add(event, piece string) {
	switch event {
	case contracts.GoingEventText:
		a.text.WriteString(piece)
	case contracts.GoingEventReplace:
		a.text.Reset()
	}
}

// String is the text of the frames read so far.
func (a *AnswerText) String() string { return a.text.String() }
