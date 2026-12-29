package main

import (
	"bytes"
	"context"
	"testing"
)

func legionRun(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(context.Background(), append([]string{"legion"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}
