//go:build !bazel && testhooks

package main

import "errors"

func packagedDispatchBinary() (string, error) {
	return "", errors.New("this build does not include a Dispatch binary")
}
