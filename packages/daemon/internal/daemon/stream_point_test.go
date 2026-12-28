package daemon

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

var testStreamPoint = intake.StreamPoint{Created: time.Unix(0, 0).UTC(), Seq: 1}

func init() {
	streamPointForTests = func(context.Context) (intake.StreamPoint, error) { return testStreamPoint, nil }
}
