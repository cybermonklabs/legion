//go:build !linux

package agentrun_test

import "errors"

// subreaper fails: only Linux has a child subreaper, and the live tests end what a program left through it.
func subreaper() error { return errors.New("a child subreaper needs Linux") }
