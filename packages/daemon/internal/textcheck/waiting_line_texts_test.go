package textcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// quotedBody is a one-section copy: everything under the run of `#` lines the file opens with.
func quotedBody(t *testing.T, file string) string {
	t.Helper()
	body := readExtract(t, file)
	for strings.HasPrefix(body, "#") {
		_, body, _ = strings.Cut(body, "\n")
	}
	return strings.TrimRight(strings.TrimLeft(body, "\n"), "\n")
}

// readExtract reads a committed copy, which stands beside the package whose test is held to it.
func readExtract(t *testing.T, file string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.FromSlash(file))
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return string(body)
}

// shippedText reads a text of the repository, four directories above this package.
func shippedText(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(body)
}

// onOneLine collapses prose and comment markers for the text readers in this package.
// every removes all leading markers, including both columns of a commented YAML example.
func onOneLine(text string, every bool) string {
	var words []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimLeft(line, " \t")
		for cut := true; cut; {
			cut = false
			for _, marker := range []string{"//", "*", "#"} {
				if rest, found := strings.CutPrefix(line, marker); found {
					line, cut = strings.TrimLeft(rest, " \t"), every
					break
				}
			}
		}
		words = append(words, strings.Fields(line)...)
	}
	return strings.Join(words, " ")
}
