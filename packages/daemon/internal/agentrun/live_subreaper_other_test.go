//go:build !linux

package agentrun_test

import "errors"

func subreaper() error { return errors.New("a child subreaper needs Linux") }
