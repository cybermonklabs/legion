package ompsessions

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var settingCaptures = []string{"postgresql-16.txt", "cloud-sql-postgresql-16.txt", "postgresql-18.txt"}

var storeTables = []string{"omp_session_files", "omp_session_files_parts", "omp_session_leases", "omp_session_files_blobs", "omp_session_files_refs", "omp_session_files_ids"}

func captureNames(t *testing.T) (names, files []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "settings", "*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, capture := range settingCaptures {
		if !slices.Contains(files, filepath.Join("testdata", "settings", capture)) {
			t.Fatalf("UNKNOWN: testdata/settings holds no %s, so the class is not known (it holds %v)", capture, files)
		}
	}
	seen := map[string]bool{}
	for _, file := range files {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(body), "\n") {
			name := strings.TrimSpace(line)
			if name == "" || strings.HasPrefix(name, "#") {
				continue
			}
			seen[name] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), files
}

func TestLeftSettingsHoldsEveryParameterOfTheClass(t *testing.T) {
	t.Parallel()
	names, files := captureNames(t)
	want := map[string]bool{"role": true}
	for _, name := range names {
		want[name] = true
	}
	for _, table := range storeTables {
		want[temporaryTable+table] = true
	}
	held := map[string]int{}
	for _, setting := range LeftSettings {
		held[setting.Name]++
	}
	var missing, extra, twice []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if held[name] == 0 {
			missing = append(missing, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		if !want[name] {
			extra = append(extra, name)
		}
		if held[name] > 1 {
			twice = append(twice, fmt.Sprintf("%s (%d entries)", name, held[name]))
		}
	}
	if len(missing) > 0 {
		t.Errorf("LeftSettings holds no entry for %d names of the class:\n\t%s", len(missing), strings.Join(missing, "\n\t"))
	}
	if len(extra) > 0 {
		t.Errorf("LeftSettings holds %d entries that are not of the class:\n\t%s", len(extra), strings.Join(extra, "\n\t"))
	}
	if len(twice) > 0 {
		t.Errorf("LeftSettings holds more than one entry for %d names:\n\t%s", len(twice), strings.Join(twice, "\n\t"))
	}
	t.Logf("the class: %d parameter names in %v, role and %d temporary tables, %d names in all; LeftSettings holds %d entries",
		len(names), files, len(storeTables), len(want), len(LeftSettings))
}

const resetPrefix = "SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ("

var openingHead = []string{
	"application_name", "exit_on_error", "statement_timeout", "lock_timeout", "idle_in_transaction_session_timeout",
	"search_path", "restrict_nonsystem_relation_kind", "row_security",
}

// openingBackslash: the server parses all of an opening before it runs any of it, so the opening's
// SET LOCAL of standard_conforming_strings and backslash_quote acts only on the statements of the
// work, and the opening's own text is read under the values another client left.
const openingBackslash = "the opening holds a backslash, which the server reads under the standard_conforming_strings " +
	"and backslash_quote another client left"

func openingFaults(opening string, read, capable bool) []string {
	var faults []string
	if strings.Contains(opening, `\`) {
		faults = append(faults, openingBackslash)
	}
	statements := strings.Split(opening, "\n")
	begin := 0
	if capable {
		if statements[0] != "SET LOCAL transaction_timeout = 0;" {
			faults = append(faults, "the capable opening does not stop transaction_timeout first")
		}
		begin = 1
	}
	if len(statements) <= begin || !strings.HasPrefix(statements[begin], "BEGIN ") {
		return append(faults, "the opening has no BEGIN in its required position")
	}
	local := map[string]string{}
	var localOrder, configOrder []string
	config := map[string]bool{}
	end := len(statements)
	if strings.HasPrefix(statements[end-1], "SAVEPOINT ") {
		end--
	}
	for i := begin + 1; i < end; i++ {
		statement := strings.TrimSuffix(statements[i], ";")
		switch {
		case strings.HasPrefix(statement, "SET LOCAL "):
			name, value, _ := strings.Cut(strings.TrimPrefix(statement, "SET LOCAL "), " ")
			if _, twice := local[name]; twice {
				faults = append(faults, fmt.Sprintf("%s: the opening sets it by SET LOCAL twice", name))
			}
			local[name] = value
			localOrder = append(localOrder, name)
		case i == end-1 && strings.HasPrefix(statement, resetPrefix) && strings.HasSuffix(statement, ")"):
			for quoted := range strings.SplitSeq(strings.TrimSuffix(strings.TrimPrefix(statement, resetPrefix), ")"), ", ") {
				name := strings.TrimSuffix(strings.TrimPrefix(quoted, "'"), "'")
				if quoted != "'"+name+"'" || name == "" {
					faults = append(faults, fmt.Sprintf("the set_config statement names %q, want each name quoted", quoted))
					continue
				}
				if config[name] {
					faults = append(faults, fmt.Sprintf("%s: the set_config statement names it twice", name))
				}
				config[name] = true
				configOrder = append(configOrder, name)
			}
		default:
			faults = append(faults, fmt.Sprintf("statement %d, %q, is no SET LOCAL and no last set_config statement", i+1, statements[i]))
		}
	}
	var wantLocal, wantConfig []string
	byName := map[string]LeftSetting{}
	for _, setting := range LeftSettings {
		byName[setting.Name] = setting
		if setting.Kind != SetInOpening {
			continue
		}
		value := setting.WriteValue
		if read {
			value = setting.ReadValue
		}
		switch setting.Form {
		case SetLocal:
			wantLocal = append(wantLocal, setting.Name)
			got, ok := local[setting.Name]
			switch {
			case !ok:
				faults = append(faults, fmt.Sprintf("%s: the list marks it set by SET LOCAL %s, and the opening does not set it", setting.Name, value))
			case got != value:
				faults = append(faults, fmt.Sprintf("%s: the opening sets it by SET LOCAL %s, and the list marks it %s", setting.Name, got, value))
			}
		case SetConfig:
			wantConfig = append(wantConfig, setting.Name)
			if !config[setting.Name] {
				faults = append(faults, fmt.Sprintf("%s: the list marks it set by the set_config statement, and the opening's set_config statement does not name it", setting.Name))
			}
		}
	}
	notMarked := func(name, how string) {
		setting, ok := byName[name]
		switch {
		case !ok:
			faults = append(faults, fmt.Sprintf("%s: the opening sets it by %s, and the list holds no entry for it", name, how))
		case setting.Kind != SetInOpening:
			faults = append(faults, fmt.Sprintf("%s: the opening sets it by %s, and the list does not mark it set in the opening (it is %s)", name, how, setting.Kind))
		default:
			faults = append(faults, fmt.Sprintf("%s: the opening sets it by %s, and the list does not mark it so (it marks it %s)", name, how, setting.Form))
		}
	}
	for _, name := range localOrder {
		if !slices.Contains(wantLocal, name) {
			notMarked(name, "SET LOCAL")
		}
	}
	for _, name := range configOrder {
		if !slices.Contains(wantConfig, name) {
			notMarked(name, "the set_config statement")
		}
	}
	ordered := slices.Concat(openingHead, slices.DeleteFunc(slices.Clone(wantLocal), func(name string) bool { return slices.Contains(openingHead, name) }))
	inBoth := func(names, other []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !slices.Contains(other, name) })
	}
	if got, want := inBoth(localOrder, ordered), inBoth(ordered, localOrder); !slices.Equal(got, want) {
		faults = append(faults, fmt.Sprintf("the SET LOCAL statements come in the order %v, want %v", got, want))
	}
	if got, want := inBoth(configOrder, wantConfig), inBoth(wantConfig, configOrder); !slices.Equal(got, want) {
		faults = append(faults, fmt.Sprintf("the set_config statement names %v in that order, want %v", got, want))
	}
	return faults
}

func TestTheOpeningsSetEachEntryTheListMarksAndNoOther(t *testing.T) {
	t.Parallel()
	for _, opening := range openingForms {
		t.Run(opening.name, func(t *testing.T) {
			for _, fault := range openingFaults(opening.text, opening.read, opening.capable) {
				t.Errorf("%s: %s", opening.name, fault)
			}
		})
	}
	planted := strings.Replace(OpenRead16, "'legion-session-client'", `'legion\session-client'`, 1)
	if faults := openingFaults(planted, true, false); planted == OpenRead16 || !slices.Contains(faults, openingBackslash) {
		t.Errorf("an opening with a planted backslash reads as faults %q, want %q among them", faults, openingBackslash)
	}
}
