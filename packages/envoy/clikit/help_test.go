package clikit_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

type fullWriter struct{}

func (fullWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

var problemLine = regexp.MustCompile(`(?m)^[A-Z][A-Z_]*: `)

func problemCount(stderr string) int {
	if !strings.HasPrefix(stderr, "{") {
		return len(problemLine.FindAllString(stderr, -1))
	}
	count := 0
	for decoder := json.NewDecoder(strings.NewReader(stderr)); ; count++ {
		var problem struct {
			Code string `json:"code"`
		}
		if err := decoder.Decode(&problem); err != nil || problem.Code == "" {
			return count
		}
	}
}

// TestHelpToAWriterThatFailsExitsOne is parent R9 (parent spec line 196: exit 0 is done, 1 is
// failed): help that cannot be written, as text from --help on the root, a group and a leaf, from
// help with and without a path and from a help topic, or as the catalogue of help --json, exits 1
// with one problem on stderr, as envoy --help >/dev/full must.
func TestHelpToAWriterThatFailsExitsOne(t *testing.T) {
	for _, args := range [][]string{
		{"--help"}, {"item", "--help"}, {"item", "send", "--help"}, {"help"}, {"help", "item", "send"},
		{"help", "environment"}, {"help", "exit-codes"}, {"help", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			tl := newTool([]string{"item", "send"}, done, declaration())
			tl.root.SetOut(fullWriter{})
			exit := tl.run(args...)
			stderr := tl.stderr.String()
			if exit != clikit.Failed || problemCount(stderr) != 1 {
				t.Errorf("exit %d, stderr %q; want exit %d and one problem", exit, stderr, clikit.Failed)
			}
		})
	}
	tl := newTool([]string{"item", "send"}, done, declaration())
	if exit := tl.run("--help"); exit != clikit.Done || tl.stderr.Len() != 0 || !strings.Contains(tl.stdout.String(), "item send") {
		t.Errorf("help to a writer that works: exit %d, stdout %q, stderr %q", exit, tl.stdout.String(), tl.stderr.String())
	}
}
