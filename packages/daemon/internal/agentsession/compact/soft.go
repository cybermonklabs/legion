package compact

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type soft struct{}

func NewSoft() Method { return soft{} }

func (soft) Name() Name { return Name(event.MethodSoft) }

func (soft) Available(in Input) (bool, string) { return in.SoftUnavailable == "", in.SoftUnavailable }

func (m soft) Run(ctx context.Context, in Input) (Result, error) {
	var spent event.Usage
	res := Result{Usage: &spent}
	opts := in.SoftOptions
	opts.MaxInputTokens = in.SummaryInputTokens
	items, err := reqctx.Soft(ctx, in.Source, in.CoversTo, opts, func(ctx context.Context, req modelcall.Request) (string, error) {
		req.OutputTokens = in.SummaryOutputTokens
		req.MaxOutputTokens = in.SummaryOutputTokens
		summary, usage, err := in.Summarize(ctx, req)
		spent = spent.Add(usage)
		return summary, err
	})
	if err != nil {
		return res, err
	}
	res.WindowItems = items
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}
