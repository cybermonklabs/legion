//go:build testhooks

package apitest

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type FailingCIEvidence struct{}

var errNoCIEvidence = errors.New("the database did not answer")

func (FailingCIEvidence) Read(context.Context, string, string) (cievents.Head, error) {
	return cievents.Head{}, errNoCIEvidence
}

func (FailingCIEvidence) ReadHeads(context.Context, []cievents.HeadRef) ([]cievents.Head, error) {
	return nil, errNoCIEvidence
}
