package main

import (
	"bytes"
	"context"
	"testing"
)

// legionRun runs `legion args…` in this process and answers what it exited with and printed.
func legionRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(context.Background(), append([]string{"legion"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}
