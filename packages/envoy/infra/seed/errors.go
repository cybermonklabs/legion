package seed

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/aws/smithy-go"
	"google.golang.org/grpc/status"
)

func failed(call, resource string, err error) error {
	if s, ok := status.FromError(err); ok {
		return fmt.Errorf("%s %s failed: %s", call, resource, s.Code())
	}
	return fmt.Errorf("%s %s failed: %s", call, resource, errorClass(err))
}

var sdkWrappers = []string{"*smithy.OperationError", "*retry.MaxAttemptsError", "*http.ResponseError", "*fmt.wrapError"}

func errorClass(err error) string {
	if name, ok := errorName(err); ok {
		return name
	}
	for e := err; ; {
		name := reflect.TypeOf(e).String()
		next := errors.Unwrap(e)
		if next == nil || !slices.Contains(sdkWrappers, name) {
			return name[strings.LastIndex(name, ".")+1:]
		}
		e = next
	}
}

func errorName(err error) (string, bool) {
	var api smithy.APIError
	switch {
	case errors.As(err, &api) && api.ErrorCode() != "":
		return api.ErrorCode(), true
	case errors.Is(err, context.Canceled):
		return "canceled", true
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded", true
	}
	return "", false
}

func countVersions(call, name string, page func(token string) (n int, next string, err error)) (int, error) {
	handedOut := map[string]bool{}
	count, token := 0, ""
	for {
		n, next, err := page(token)
		if err != nil {
			return 0, err
		}
		count += n
		if next == "" {
			return count, nil
		}
		if handedOut[next] {
			return 0, fmt.Errorf("%s %s failed: the listing handed out page token %s twice", call, name, next)
		}
		handedOut[next] = true
		token = next
	}
}
