package compact

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type shake struct{ options reqctx.ShakeOptions }

func NewShake(options reqctx.ShakeOptions) Method { return shake{options: options} }

func (shake) Name() Name { return Name(event.MethodShake) }

func (shake) Available(Input) (bool, string) { return true, "" }

func (m shake) Run(_ context.Context, in Input) (Result, error) {
	options := m.options
	if in.ShakeOptions != nil {
		options = *in.ShakeOptions
	}
	items, err := reqctx.Shake(in.Source, in.CoversTo, options)
	if err != nil {
		return Result{}, err
	}
	frames, err := in.Source.Frames()
	if err != nil {
		return Result{}, err
	}
	res := Result{WindowItems: items, Frames: frames}
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}
