package dependency_test

import (
	"os"
	"strings"
	"testing"

	"example.com/dependency"
)

func TestTags(t *testing.T) {
	want, ok := os.LookupEnv("WANT_TAGS")
	if !ok {
		t.Fatal("WANT_TAGS is not set")
	}
	if got := strings.Join(dependency.Tags, ","); got != want {
		t.Fatalf("the third-party package was compiled with the tags %q, want %q", got, want)
	}
}
