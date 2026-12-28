package store

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const coldPathNewVersions = `
  (20261223231252), (20261224023049), (20261224031636), (20261224031758), (20261224034600),
  (20261224053600), (20261224055525), (20261224064840), (20261224080503), (20261224110445),
  (20261224115612), (20261224115613), (20261224115614), (20261224171038), (20261225235258),
  (20261225235259), (20261225235300), (20261225235301), (20261225235302), (20261225235303),
  (20261225235304), (20261225235305), (20261225235306), (20261225235355), (20261225235356),
  (20261226063429)`

const coldPathFirstSuspensionClass = 10

type coldPathClass struct {
	order int
	name  string
	stops bool
	named []int64
}

var coldPathRow = regexp.MustCompile(`\((\d+), '([^']+)', '([^']+)', '[^']*', (true|false)\)`)

func coldPathRows(t *testing.T) [][]string {
	t.Helper()
	table, err := os.ReadFile(filepath.Join("testdata", "cold-path-classes.txt"))
	if err != nil {
		t.Fatalf("read the cold path's class table: %v", err)
	}
	rows := coldPathRow.FindAllStringSubmatch(string(table), -1)
	if lines := strings.Count(strings.TrimSpace(string(table)), "\n") + 1; len(rows) != lines {
		t.Fatalf("read %d rows of the cold path's class table, which holds %d lines", len(rows), lines)
	}
	return rows
}

func coldPathUpgrade(t *testing.T) []int64 {
	t.Helper()
	var upgrade []int64
	for _, field := range regexp.MustCompile(`\d+`).FindAllString(coldPathNewVersions, -1) {
		version, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			t.Fatalf("read the cold path's version %q: %v", field, err)
		}
		upgrade = append(upgrade, version)
	}
	return upgrade
}

func coldPathSuspensionClasses(t *testing.T) []coldPathClass {
	t.Helper()
	upgrade := coldPathUpgrade(t)
	rows := coldPathRows(t)
	var classes []coldPathClass
	for _, row := range rows {
		order, err := strconv.Atoi(row[1])
		if err != nil {
			t.Fatalf("read the order of %s: %v", row[2], err)
		}
		if order < coldPathFirstSuspensionClass {
			continue
		}
		class := coldPathClass{order: order, name: row[2], stops: row[4] == "true"}
		for _, place := range strings.Fields(row[3]) {
			digits, _, _ := strings.Cut(place, ":")
			at := slices.IndexFunc(upgrade, func(version int64) bool { return strings.HasSuffix(strconv.FormatInt(version, 10), digits) })
			if at < 0 || slices.ContainsFunc(upgrade[at+1:], func(version int64) bool {
				return strings.HasSuffix(strconv.FormatInt(version, 10), digits)
			}) {
				t.Fatalf("the cold path names migration %q for %s, which is not one version of the upgrade", digits, class.name)
			}
			class.named = append(class.named, upgrade[at])
		}
		classes = append(classes, class)
	}
	return classes
}

func coldPathStops(t *testing.T) map[string]bool {
	t.Helper()
	stops := map[string]bool{}
	for _, class := range coldPathSuspensionClasses(t) {
		stops[class.name] = class.stops
	}
	return stops
}

var coldPathCitation = regexp.MustCompile(`^(\d+):(\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)$`)

func TestEachLineTheColdPathCitesIsAStatementOfItsMigration(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	upgrade := coldPathUpgrade(t)
	cited := 0
	for _, row := range coldPathRows(t) {
		for _, place := range strings.Fields(row[3]) {
			if !strings.Contains(place, ":") {
				continue
			}
			match := coldPathCitation.FindStringSubmatch(place)
			if match == nil {
				t.Errorf("%s cites %q, which is no migration followed by its lines", row[2], place)
				continue
			}
			at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
				version := int64(migration.Version)
				if len(match[1]) == 14 {
					return strconv.FormatInt(version, 10) == match[1]
				}
				return slices.Contains(upgrade, version) && strings.HasSuffix(strconv.FormatInt(version, 10), match[1])
			})
			if at < 0 {
				t.Errorf("%s cites %q, and no embedded migration of the upgrade ends in %s", row[2], place, match[1])
				continue
			}
			lines := strings.Split(all[at].SQL, "\n")
			for _, span := range strings.Split(match[2], ",") {
				from, to, ranged := strings.Cut(span, "-")
				first, _ := strconv.Atoi(from)
				last := first
				if ranged {
					last, _ = strconv.Atoi(to)
				}
				if last < first {
					t.Errorf("%s cites lines %s of %s, which run backwards", row[2], span, all[at].Name)
					continue
				}
				for _, line := range slices.Compact([]int{first, last}) {
					if line < 1 || line > len(lines) {
						t.Errorf("%s cites line %d of %s, which has %d lines", row[2], line, all[at].Name, len(lines))
						continue
					}
					if text := strings.TrimSpace(lines[line-1]); text == "" || strings.HasPrefix(text, "--") {
						t.Errorf("%s cites line %d of %s, %q, which is no statement", row[2], line, all[at].Name, text)
					}
				}
				cited++
			}
		}
	}
	if cited == 0 {
		t.Fatal("the cold path's class table cites no line of a migration")
	}
}
