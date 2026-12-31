package atefake

import (
	"context"

	"github.com/sjawhar/legion/atefake/internal/fork/apierror"
	"github.com/sjawhar/legion/atefake/internal/fork/ateinterceptors"
	"github.com/sjawhar/legion/atefake/internal/fork/preview"
	"github.com/sjawhar/legion/atefake/internal/fork/resources"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

type validator[T any] func(context.Context, operation.Operation, *field.Path, *T, *T) field.ErrorList

var gatesOff = func() map[string]bool {
	off := map[string]bool{}
	for _, g := range preview.KnownGates() {
		off[string(g.Name)] = false
	}
	return off
}()

var refuseUnknownFields = ateinterceptors.NewRejectUnknownFieldsUnaryInterceptor(skipUnknownStatusField)

func checkRequest[T any](ctx context.Context, validate validator[T], req *T, prepare func()) error {
	method, _ := grpc.Method(ctx)
	accept := func(context.Context, any) (any, error) { return nil, nil }
	if _, err := refuseUnknownFields(ctx, req, &grpc.UnaryServerInfo{FullMethod: method}, accept); err != nil {
		st, _ := apierror.FromError(err)
		return st.Err()
	}
	if prepare != nil {
		prepare()
	}
	return toStatus(validate(ctx, operation.Operation{Type: operation.Create, Options: gatesOff}, nil, req, nil))
}

func checkUpdate[T any](ctx context.Context, validate validator[T], path string, newVal, oldVal *T) error {
	return toStatus(validate(ctx, operation.Operation{Type: operation.Update, Options: gatesOff}, field.NewPath(path), newVal, oldVal))
}

func toStatus(errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	st, _ := apierror.FromError(resources.ToAPIError(errs))
	return st.Err()
}
