package copyrules

import (
	"bytes"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
)

// Cut takes out of text's body what its Dispatch event holds that reader may not see.
//
// projected is the body after the cut, or nil where there is nothing to cut and the body passes as
// it is. An error is a body the cut cannot read: it is not to be shown, since it can hold what the
// reader may not see.
func Cut(text frameprojects.Text, reader frameprojects.Reader) (projected json.RawMessage, err error) {
	shown, err := text.Cut(reader)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(shown, text.Data) {
		return nil, nil
	}
	return json.RawMessage(shown), nil
}
