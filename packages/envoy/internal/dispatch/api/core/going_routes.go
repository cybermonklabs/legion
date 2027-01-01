package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/going"
)

type Answerer interface {
	Run(ctx context.Context, request going.Request, emit func(going.Event) error) error
}
