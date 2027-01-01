package migrationtest

import (
	"archive/tar"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

// LoadBase reads the daemon migrations from CI's change-base snapshot in version order.
func LoadBase(t *testing.T) []migrations.Migration {
	t.Helper()
	rel := filepath.FromSlash(os.Getenv("DAEMON_MIGRATION_BASE_STATE"))
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case rel == "":
		missingBase(t, "DAEMON_MIGRATION_BASE_STATE is unset")
	case !filepath.IsLocal(rel) || root == "":
		t.Fatalf("DAEMON_MIGRATION_BASE_STATE must name a relative path in the test runfiles, got %q", rel)
	}
	stateFile := filepath.Join(root, rel)
	state, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read daemon migration base state: %v", err)
	}
	switch state := strings.TrimSpace(string(state)); state {
	case "base":
	case "none", "unset":
		missingBase(t, "daemon migration base state is "+state)
	default:
		t.Fatalf("unknown daemon migration base state %q", state)
	}
	archive, err := os.Open(filepath.Join(filepath.Dir(stateFile), "files.tar"))
	if err != nil {
		t.Fatalf("open daemon migration base archive: %v", err)
	}
	defer archive.Close()
	const prefix = "packages/daemon/internal/store/migrations/"
	r := tar.NewReader(archive)
	files := fstest.MapFS{}
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read daemon migration base archive: %v", err)
		}
		name, match := strings.CutPrefix(path.Clean(h.Name), prefix)
		if !match || h.Typeflag != tar.TypeReg || strings.Contains(name, "/") || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		if _, exists := files[name]; exists {
			t.Fatalf("daemon migration base repeats %s", name)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read daemon base migration %s: %v", name, err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	base, err := migrations.Load(files)
	if err != nil || len(base) == 0 {
		t.Fatalf("load daemon change base migrations: %d migrations, error %v", len(base), err)
	}
	return base
}

func missingBase(t *testing.T, reason string) {
	t.Helper()
	const hint = "Run Bazel with LEGION_BASE_SHA naming the comparison base."
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("%s. %s", reason, hint)
	}
	t.Skipf("%s. %s", reason, hint)
}

// AddedVersions lists the new migrations in head. They must follow base so that fresh databases
// apply them in the same order as databases that already applied the base's migrations.
func AddedVersions(base, head []migrations.Migration) ([]int, error) {
	baseMax := base[len(base)-1].Version
	known := make(map[int]bool, len(base))
	for _, migration := range base {
		known[migration.Version] = true
	}
	var added []int
	for _, migration := range head {
		if known[migration.Version] {
			continue
		}
		if migration.Version <= baseMax {
			return nil, fmt.Errorf("%s has migration stamp %d. It must sort above the base's highest stamp %d. Read the UTC clock again with date -u +%%Y%%m%%d%%H%%M%%S and rename the file", migration.Name, migration.Version, baseMax)
		}
		added = append(added, migration.Version)
	}
	return added, nil
}

// EditedMigrations names each migration of base that head lacks, holds under another name, or
// holds with other statements. A database that has run a migration does not run it again, so a
// changed statement reaches only databases that have not run it yet. A change to "--" comments
// alone, the header included, is not named: comments do not run, and headers are edited on
// purpose. The way back that migrations.WayBack reads from a header can change that way.
func EditedMigrations(base, head []migrations.Migration) []string {
	byVersion := make(map[int]migrations.Migration, len(head))
	for _, migration := range head {
		byVersion[migration.Version] = migration
	}
	var edits []string
	for _, was := range base {
		now, found := byVersion[was.Version]
		switch {
		case !found:
			edits = append(edits, fmt.Sprintf("%s is in the change base but not in this tree", was.Name))
		case now.Name != was.Name:
			edits = append(edits, fmt.Sprintf("%s is named %s in this tree", was.Name, now.Name))
		default:
			if edit := statementEdit(was.Name, statementLines(was.SQL), statementLines(now.SQL)); edit != "" {
				edits = append(edits, edit)
			}
		}
	}
	return edits
}

// statementLine is a line of a migration with its "--" comment and trailing blanks removed.
type statementLine struct {
	number int
	text   string
}

// statementLines returns the lines of sql that hold statement text. A "--" inside a string in
// single quotes is statement text. Blank lines and lines that hold only a comment are left out.
// Indentation is statement text.
func statementLines(sql string) []statementLine {
	var lines []statementLine
	quoted := false
	for index, line := range strings.Split(sql, "\n") {
		text := line
		for at := range len(line) {
			if line[at] == '\'' {
				quoted = !quoted
			} else if !quoted && strings.HasPrefix(line[at:], "--") {
				text = line[:at]
				break
			}
		}
		if text = strings.TrimRight(text, " \t\r"); text != "" {
			lines = append(lines, statementLine{number: index + 1, text: text})
		}
	}
	return lines
}

// statementEdit describes the first statement line where now differs from was, or returns "".
func statementEdit(name string, was, now []statementLine) string {
	for index := range max(len(was), len(now)) {
		switch {
		case index >= len(now):
			return fmt.Sprintf("%s lacks the change base's statement on the base's line %d", name, was[index].number)
		case index >= len(was) || was[index].text != now[index].text:
			return fmt.Sprintf("%s changes the change base's statements from its line %d", name, now[index].number)
		}
	}
	return ""
}
