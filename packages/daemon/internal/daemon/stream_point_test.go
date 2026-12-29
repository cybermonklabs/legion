package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

var testStreamPoint = intake.StreamPoint{Created: time.Unix(0, 0).UTC(), Seq: 1}

func init() {
	streamPointForTests = func(context.Context) (intake.StreamPoint, error) { return testStreamPoint, nil }
}
