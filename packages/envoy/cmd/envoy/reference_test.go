package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cmd/envoy/internal/refpages"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/spf13/cobra/doc"
)

// TestReferencePagesOfEachLeaf is c-contract-output's reference pages (parent v6 (6)): envoy-refgen,
// this package built with the envoyrefgen tag, writes the pages that docs/site/generators/dispatch-
// envoy.sh installs. It must write a page for each leaf of testdata/tree's inventory, a list read
// apart from the command tree, and each page must be what cobra/doc writes for that command. The
// site's link check refuses a relative link, so each page must link its parent by its absolute
// path under the base.
func TestReferencePagesOfEachLeaf(t *testing.T) {
	manifest := branchManifest(t)
	dir := t.TempDir()
	const base = "/site/dispatch/reference/envoy/"
	out, err := exec.Command(cmdtest.Build(t, "envoy", "envoyrefgen"), dir, base).CombinedOutput()
	if err != nil {
		t.Fatalf("envoy-refgen %s %s: %v\n%s", dir, base, err, out)
	}
	root := newProgram(migration).Root
	for _, leaf := range manifest.Leaves {
		cmd, _, err := root.Find(strings.Fields(leaf))
		if err != nil || cmd.CommandPath() != root.Name()+" "+leaf {
			t.Errorf("the tree has no command %q: %v", leaf, err)
			continue
		}
		name := refpages.FileName(cmd)
		page, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("envoy-refgen wrote no page for the leaf %q: %v", leaf, err)
			continue
		}
		parent := "](" + base + strings.TrimSuffix(refpages.FileName(cmd.Parent()), ".md") + "/)"
		if !bytes.Contains(page, []byte(parent)) {
			t.Errorf("%s holds no absolute link %q to the page of %s", name, parent, cmd.Parent().CommandPath())
		}
		cmd.DisableAutoGenTag = true
		want := bytes.NewBufferString(refpages.Frontmatter(cmd))
		if err := doc.GenMarkdownCustom(cmd, want, refpages.Linker(base)); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(page, want.Bytes()) {
			t.Errorf("%s is not the page cobra/doc writes for %s:\n--- envoy-refgen\n%s\n--- cobra/doc\n%s", name, cmd.CommandPath(), page, want.Bytes())
		}
	}
	t.Logf("%d leaves of the inventory, each with its page", len(manifest.Leaves))
}
