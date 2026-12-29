package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestEnrollPodRefusesABrokerAtASpellingOfLocalhostBeforeItReadsAToken(t *testing.T) {
	missing := t.TempDir() + "/no-token"
	for url, want := range map[string]struct {
		exit int
		says string
	}{
		"http://LOCALHOST:8443": {exitUsageError, "HTTP_PROXY"},
		"http://localhost:8443": {1, missing},
	} {
		var stderr strings.Builder
		args := []string{"enroll-pod", "--url", url, "--token-file", missing, "--pod-token-file", missing, "--pod-uid", "uid", "--thumbprint", "thumbprint"}
		if code := run(context.Background(), args, io.Discard, &stderr); code != want.exit || !strings.Contains(stderr.String(), want.says) {
			t.Errorf("enroll-pod --url %s exited %d, saying %q; want %d saying %q", url, code, stderr.String(), want.exit, want.says)
		}
	}
}
