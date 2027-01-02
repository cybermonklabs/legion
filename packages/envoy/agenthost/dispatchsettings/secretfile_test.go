package dispatchsettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSecretFileMatchesTheBunRecording(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "secretfile_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name  string     `json:"name"`
		Path  string     `json:"path"`
		Files []testFile `json:"files"`
		Want  any        `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if c.Name == "secret-noperm" && os.Getuid() == 0 {
				t.Skip("root reads a file of mode 000")
			}
			root := testRoot(t)
			writeTestFiles(t, root, c.Files)
			got := valueResult(readSecretFile("DISPATCH_TOKEN_FILE", strings.ReplaceAll(c.Path, "${ROOT}", root)))
			if got, want := normalJSON(t, got, root), normalJSON(t, c.Want, root); got != want {
				t.Errorf("readSecretFile:\n got %s\nwant %s", got, want)
			}
		})
	}
}
