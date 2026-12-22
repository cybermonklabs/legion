package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// testStreamPoint is the stream position a runtime or an outbox this package's tests build by hand,
// with no intake consumers, reads before a read of GitHub that can record a pull request
// (streamPointForTests): the first message of a stream made at the Unix epoch, before every stream
// position a test's kept facts carry, so every kept fact is newer than a recording at it.
var testStreamPoint = intake.StreamPoint{Created: time.Unix(0, 0).UTC(), Seq: 1}

func init() {
	streamPointForTests = func(context.Context) (intake.StreamPoint, error) { return testStreamPoint, nil }
}
