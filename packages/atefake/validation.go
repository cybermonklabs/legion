package atefake

import (
	"context"
	"slices"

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

func checkRequest[T any](ctx context.Context, validate validator[T], req *T) error {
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

var refuseUnknownFields = ateinterceptors.NewRejectUnknownFieldsUnaryInterceptor(skipUnknownStatusField)

func withUnknownFieldCheck(desc *grpc.ServiceDesc) *grpc.ServiceDesc {
	accept := func(context.Context, any) (any, error) { return nil, nil }
	out := *desc
	out.Methods = slices.Clone(desc.Methods)
	for i := range out.Methods {
		handler := out.Methods[i].Handler
		out.Methods[i].Handler = func(srv any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor) (any, error) {
			return handler(srv, ctx, dec, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
				check := func(ctx context.Context, req any) (any, error) {
					if _, err := refuseUnknownFields(ctx, req, info, accept); err != nil {
						st, _ := apierror.FromError(err)
						return nil, st.Err()
					}
					return h(ctx, req)
				}
				if outer == nil {
					return check(ctx, req)
				}
				return outer(ctx, req, info, check)
			})
		}
	}
	return &out
}
