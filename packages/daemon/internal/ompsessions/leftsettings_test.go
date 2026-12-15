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

// settingCaptures are the files testdata/settings must hold: the parameters of context user on
// PostgreSQL 16, on Cloud SQL for PostgreSQL 16 and on PostgreSQL 18, copied byte for byte from Oh
// My Pi's packages/coding-agent/test/session/fixtures/postgres-settings at
// v18.18.6-sami.20261122-091943, each headed by `#` lines that name the server, the date and the
// query it was read with.
var settingCaptures = []string{"postgresql-16.txt", "cloud-sql-postgresql-16.txt", "postgresql-18.txt"}

// storeTables are five of the six tables of Oh My Pi's session store at the pinned release
// (createTables' comment in ompsessions.go), all but its id table omp_session_files_ids, which no
// statement of the client names: a temporary table at each name is an entry of the class.
var storeTables = []string{"omp_session_files", "omp_session_files_parts", "omp_session_leases", "omp_session_files_blobs", "omp_session_files_refs"}

// captureNames is every parameter name of the captures in testdata/settings, each once, sorted, and
// the files it read: each line of a capture that is neither blank nor a `#` header line is one name.
// Each file of settingCaptures must be there; a capture added beside them is read too.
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

// The client's list of the class holds exactly the class: one entry for each parameter of context
// user that a capture of testdata/settings names (Oh My Pi's own captures of PostgreSQL 16, Cloud SQL
// for PostgreSQL 16 and PostgreSQL 18), one for role, and one for a temporary table at each of the
// five store tables' names, and nothing else. The test names each name of the class the list lacks,
// each entry that is not of the class, and each name more than one entry holds.
func TestLeftSettingsHoldsEveryParameterOfTheClass(t *testing.T) {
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

// resetPrefix starts the final, version-tolerant reset.
const resetPrefix = "SELECT pg_catalog.set_config(s.name, s.reset_val, true) FROM pg_catalog.pg_settings s WHERE s.name IN ("
const savepointLine = "SAVEPOINT work"

// openingHead are the SET LOCAL entries after BEGIN, in this order: application_name,
// so the server's log names every later statement; exit_on_error, so a later refusal in the opening
// ends no backend; the three timeouts; then the search_path, restrict_nonsystem_relation_kind and
// row_security pins. Every other SET LOCAL entry follows in the list's order.
var openingHead = []string{
	"application_name", "exit_on_error", "statement_timeout", "lock_timeout", "idle_in_transaction_session_timeout",
	"search_path", "restrict_nonsystem_relation_kind", "row_security",
}

// openingFaults is how one of the four whole opening messages differs from what
// LeftSettings marks as set in the opening message, nil for nothing. It reads each SET LOCAL
// statement's name and value, and the names of the set_config statement's IN list, each quoted. It names
// each entry the list marks set by SET LOCAL that the opening does not set, or sets to a value other
// than the list's for that opening, and each entry marked set by set_config that the IN list lacks;
// each name the opening sets that the list does not mark so; a SET LOCAL or a name of the IN list
// that comes twice or out of the order the openings keep (openingHead, then the list's order); and
// any other statement. Capable forms must put their literal timer stop before BEGIN.
func openingFaults(opening string, read, capable bool) []string {
	var faults []string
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
	saved := false
	for i := begin + 1; i < len(statements); i++ {
		statement := strings.TrimSuffix(statements[i], ";")
		switch {
		case strings.HasPrefix(statement, "SET LOCAL "):
			name, value, _ := strings.Cut(strings.TrimPrefix(statement, "SET LOCAL "), " ")
			if _, twice := local[name]; twice {
				faults = append(faults, fmt.Sprintf("%s: the opening sets it by SET LOCAL twice", name))
			}
			local[name] = value
			localOrder = append(localOrder, name)
		case i == len(statements)-2 && strings.HasPrefix(statement, resetPrefix) && strings.HasSuffix(statement, ")"):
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
		case i == len(statements)-1 && statement == savepointLine:
			saved = true
		default:
			faults = append(faults, fmt.Sprintf("statement %d, %q, is no SET LOCAL, no set_config "+
				"statement next to last and no savepoint last", i+1, statements[i]))
		}
	}
	if !saved {
		faults = append(faults, fmt.Sprintf("the opening does not end with %s, so an error in the work would set each value it set back", savepointLine))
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

// Each opening sets exactly the entries LeftSettings marks as set in the opening message, each in
// the form the list names and with the list's value for that opening, and no other name.
// Capable forms stop the inherited timer first (openingFaults).
func TestTheOpeningsSetEachEntryTheListMarksAndNoOther(t *testing.T) {
	const dropped = "SET LOCAL lock_timeout TO DEFAULT;\n"
	exemptIndex := slices.IndexFunc(LeftSettings, func(setting LeftSetting) bool { return setting.Kind == Exempt && setting.Servers == "" })
	if exemptIndex < 0 {
		t.Fatal("no entry every supported server has is exempt")
	}
	added := LeftSettings[exemptIndex].Name
	for _, opening := range openingForms {
		for _, control := range []struct{ name, text, want string }{
			{"missing lock_timeout", strings.Replace(opening.text, dropped, "", 1),
				"lock_timeout: the list marks it set by SET LOCAL TO DEFAULT, and the opening does not set it"},
			{"extra exempt setting", strings.Replace(opening.text, "SET LOCAL application_name = 'legion-session-client';\n",
				"SET LOCAL application_name = 'legion-session-client';\nSET LOCAL "+added+" TO DEFAULT;\n", 1),
				added + ": the opening sets it by SET LOCAL, and the list does not mark it set in the opening (it is exempt)"},
			{"missing savepoint", strings.TrimSuffix(opening.text, ";\n"+savepointLine),
				"the opening does not end with " + savepointLine + ", so an error in the work would set each value it set back"},
		} {
			t.Run(opening.name+"/control: "+control.name, func(t *testing.T) {
				if control.text == opening.text {
					t.Fatal("control did not change the opening")
				}
				if faults := openingFaults(control.text, opening.read, opening.capable); !slices.Contains(faults, control.want) {
					t.Errorf("faults = %v; want %q", faults, control.want)
				}
			})
		}
	}
	for _, opening := range openingForms {
		t.Run(opening.name, func(t *testing.T) {
			for _, fault := range openingFaults(opening.text, opening.read, opening.capable) {
				t.Errorf("%s: %s", opening.name, fault)
			}
		})
	}
}
