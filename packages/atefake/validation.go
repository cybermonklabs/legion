package atefake

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apierror"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/ateinterceptors"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/preview"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/resources"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

type validator[T any] func(context.Context, *preview.Gates, *T) field.ErrorList

var refuseUnknownFields = ateinterceptors.NewRejectUnknownFieldsUnaryInterceptor(skipUnknownStatusField)

func checkRequest[T any](ctx context.Context, gates *preview.Gates, method string, validate validator[T], req *T, prepare func()) error {
	accept := func(context.Context, any) (any, error) { return nil, nil }
	if _, err := refuseUnknownFields(ctx, req, &grpc.UnaryServerInfo{FullMethod: method}, accept); err != nil {
		return grpcError(err)
	}
	if prepare != nil {
		prepare()
	}
	return toStatus(validate(previewContext(ctx, gates), gates, req))
}

func previewContext(ctx context.Context, gates *preview.Gates) context.Context {
	out := ctx
	_, _ = gates.UnaryServerInterceptor(nil)(ctx, nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, _ any) (any, error) {
		out = ctx
		return nil, nil
	})
	return out
}

func toStatus(errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return grpcError(resources.ToAPIError(errs))
}

func grpcError(err error) error {
	var apiErr *apierror.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	st, _ := apierror.FromError(err)
	return st.Err()
}
