package goingkit

import (
	"context"

	"github.com/sjawhar/envoy/going"
)

type Answerer interface {
	Run(ctx context.Context, request going.Request, emit func(going.Event) error) error
}
