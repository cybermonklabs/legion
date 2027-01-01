// Package refpages writes the reference pages of a command tree for the documentation site. Each
// page is the Markdown that cobra/doc writes for one command, with cobra/doc's two hooks: a file
// prepender that adds the page's frontmatter, and a link handler that turns the name of another
// page into its site path. The pages carry no "Auto generated" line, whose date would change them
// each day.
package refpages

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/cobra/doc"
)

// Write writes into dir one page for each command of root that cobra/doc documents.
func Write(root *cobra.Command, dir string) error {
	commands := map[string]*cobra.Command{}
	var visit func(*cobra.Command)
	visit = func(cmd *cobra.Command) {
		cmd.DisableAutoGenTag = true
		commands[FileName(cmd)] = cmd
		for _, child := range cmd.Commands() {
			visit(child)
		}
	}
	visit(root)
	return doc.GenMarkdownTreeCustom(root, dir, func(file string) string {
		if cmd, ok := commands[filepath.Base(file)]; ok {
			return Frontmatter(cmd)
		}
		return ""
	}, Link)
}

// FileName is the name cobra/doc gives the page of cmd: its command path with _ between the words.
func FileName(cmd *cobra.Command) string {
	return strings.ReplaceAll(cmd.CommandPath(), " ", "_") + ".md"
}

// Frontmatter is the frontmatter of the page of cmd: its command path as the title and its
// summary as the description.
func Frontmatter(cmd *cobra.Command) string {
	return fmt.Sprintf("---\ntitle: %q\ndescription: %q\n---\n\n", cmd.CommandPath(), cmd.Short)
}

// Link is the site path of the page that cobra/doc names name, from a sibling page: each page is
// a directory of its own on the site.
func Link(name string) string {
	return "../" + strings.TrimSuffix(name, ".md") + "/"
}
