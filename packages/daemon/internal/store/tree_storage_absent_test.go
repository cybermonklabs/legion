package store

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var treeAbsentWords = map[string]string{
	"parent": "parent", "parents": "parent", "ancestor": "ancestry", "ancestors": "ancestry", "ancestry": "ancestry",
	"lineage": "lineage", "mirror": "mirror", "mirrors": "mirror", "mirrored": "mirror", "tree": "tree", "trees": "tree",
	"handover": "handover", "handovers": "handover", "child": "child wait", "children": "child wait",
}

type treeAbsentNote struct {
	kind      string
	migration int
	reason    string
}

var treeAbsentFixed = map[string]treeAbsentNote{
	"issues.view_of":                           {"ancestry", 20261114064234, "the ancestor whose requirement blocks the issue's spec is a view on"},
	"design_gates.basis_issue":                 {"ancestry", 20261114064234, "the ancestor whose approval opens the root's design-gate step, or whose open approval request the step waits on"},
	"design_gates.basis_artifact_id":           {"ancestry", 20261114064234, "the ancestor's primary document, through which its document events reach the steps that name it"},
	"design_gates.basis_pending_ask":           {"ancestry", 20261114064234, "the ancestor's open approval request a pending step waits on"},
	"design_gates.rests_on":                    {"ancestry", 20261114064234, "every ancestor a basis has opened the step on in this generation"},
	"issue_stops_seen.by_key":                  {"ancestry", 20261228153519, "the issue above whose stop reached the issue"},
	"dispatch_issues":                          {"mirror", 52, "the daemon's mirror of what Dispatch says about every issue of its project"},
	"dispatch_claims":                          {"mirror", 56, "the daemon's mirror of who Dispatch shows holding each issue's claim"},
	"root_asks":                                {"mirror", 56, "the daemon's mirror of Dispatch's state of each ask of a root"},
	"dispatch_issue_refills":                   {"mirror", 20261120055717, "the mark of each project whose mirror rows its first boot on that release refills"},
	"dispatch_recovery_generations":            {"mirror", 20261229130633, "a Dispatch listing that repository recovery stages; only a published generation joins the mirror reads"},
	"dispatch_recovery_rows":                   {"mirror", 20261229130633, "the rows of a staged Dispatch listing; only a published generation joins the mirror reads"},
	"published_dispatch_recovery_rows":         {"mirror", 20261229130633, "the rows of the published staged listing, which join the mirror reads"},
	"issues.memory_carried":                    {"handover", 20261104153554, "the hand-over's mark"},
	"experiment_assignments.carried":           {"handover", 20261111045636, "the hand-over's own mark, as issues.memory_carried is"},
	"design_gates.carried":                     {"handover", 20261127204213, "the mark of a gate row that the re-admission's carry copied from an old root's gate"},
	"outbox.first_reading":                     {"handover", 20270101045242, "the Dispatch reading of the issue at which a person's handover was first attempted"},
	"task_branch_rows_removed.first_reading":   {"handover", 20270101045300, "the kept outbox rows' copy of outbox.first_reading"},
	"daemon_task_writes_removed.first_reading": {"handover", 20270101045300, "the kept outbox rows' copy of outbox.first_reading"},
	"issues.taken_back":                        {"tree", 53, "whether the issue has stood in a phase of its own as part of the tree it now roots or belongs to"},
	"issues.members_owed":                      {"tree", 20261123224717, "the mark that a re-admitted tree's members have still to come back"},
	"architect_stalled_notices":                {"tree", 20261113181500, "the mark that the controller was told a root's own architect stalled, keyed by the tree and its run's generation"},
	"architect_stalled_notices.generation":     {"tree", 20261113181500, "the generation of the run of the tree the issue stands in"},
	"architect_stalled_notices.arm":            {"tree", 20261113181500, "the arm of the admission pass that read the root, in the key of the tree run's mark"},
	"architect_stalled_notices.told_at":        {"tree", 20261113181500, "when the controller was told; the mark of the tree run stays told"},
	"issues.released_for_wait_at":              {"child wait", 20261111214351, "when the daemon took the slot of an issue that waits on a blocker or on an open child"},
}

var treeAbsentWriteOnly = map[string]string{
	"dispatch_issue_refills.marked_at": "no product writer: migration default, 20261120055717",
}

var treeAbsentNoRollback = map[string]struct {
	migration int
	releases  string
}{
	"step_starts_rollback.tree": {20261117064152, "legion-v45.1.0, legion-v61.0.0, legion-v61.0.1 and ac7fa22f"},
}

type treeAbsentKeep struct {
	items                     []string
	release, role, file, blob string
}

func treeAbsentWith(table string, columns ...string) []string {
	items := []string{table}
	for _, column := range columns {
		items = append(items, table+"."+column)
	}
	return items
}

var treeAbsentKept = []treeAbsentKeep{
	{treeAbsentWith("child_release_retries", "issue", "dispatch_seq", "attempts", "next_at", "exhausted"),
		"ac7fa22f", "reader", "packages/daemon/internal/record/release_retries.go", "4dac99f69858479465d5227d0f50cc977e12efcc"},
	{treeAbsentWith("architect_stalled_notices", "issue", "tree", "generation", "arm", "told_at"),
		"ac7fa22f", "reader", "packages/daemon/internal/record/store.go", "e6747ca385ec92ad28a37008d18212531aece9ed"},
	{[]string{"children_first_notices.told_at"}, "ac7fa22f", "writer", "packages/daemon/internal/record/store.go", "e6747ca385ec92ad28a37008d18212531aece9ed"},
	{[]string{"tree_lifecycles.updated_at"}, "ac7fa22f", "writer", "packages/daemon/internal/treelifecycle/lifecycle.go", "531e962862bc4f1da8f18ef2db20b26deadad572"},
	{[]string{"claims.tree_epoch"}, "legion-v61.0.1", "writer", "packages/daemon/internal/store/tree_lifecycle.go", "59fae01814a5a6f6dd147a94d28742cb57cddba4"},
}

type treeAbsentRules struct {
	writeOnly map[string]string
	kept      []treeAbsentKeep
	snapshots string
}

func TestTheListedTreeStorageIsAbsentOnceItsLastReaderIsGone(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the daemon's migrations: %v", err)
	}
	names := func(version int, word string) bool {
		i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
		return i >= 0 && regexp.MustCompile(`\b`+word+`\b`).MatchString(all[i].SQL)
	}
	for name, fixed := range treeAbsentFixed {
		if !names(fixed.migration, name[strings.LastIndex(name, ".")+1:]) {
			t.Errorf("treeAbsentFixed names %s as made by migration %d, which does not name it: correct the entry", name, fixed.migration)
		}
	}
	for name, unkept := range treeAbsentNoRollback {
		if !names(unkept.migration, name[:strings.Index(name, ".")]) {
			t.Errorf("treeAbsentNoRollback names migration %d for %s, which does not name its table: correct the entry", unkept.migration, name)
		}
	}
	items := treeAbsentItems(t, migratedStore(t))
	files := treeAbsentCode(t, filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon"))
	t.Logf("%d listed tables and columns; %d product files", len(items), len(files))
	for _, keep := range treeAbsentKept {
		for _, name := range keep.items {
			if !slices.ContainsFunc(items, func(item treeAbsentItem) bool { return item.name == name }) {
				t.Errorf("treeAbsentKept keeps %s for the rollback to %s, but the schema no longer lists it: remove the entry", name, keep.release)
			}
		}
	}
	rules := treeAbsentRules{treeAbsentWriteOnly, treeAbsentKept, "testdata/rollback-readers"}
	for _, item := range items {
		t.Run(item.name, func(t *testing.T) {
			if fault, by := treeAbsentFault(files, item, rules); fault != "" {
				if unkept, ok := treeAbsentNoRollback[item.name]; ok {
					fault += fmt.Sprintf("; no rollback keeps it: %s all contain migration %d, so none of them writes it", unkept.releases, unkept.migration)
				}
				t.Error(fault)
			} else {
				t.Logf("%s (%s) is %s", item.name, item.kind, by)
			}
		})
	}
	t.Run("control: planted storage", treeAbsentControls)
}

type treeAbsentItem struct {
	name, table, column, kind, why string
}

func treeAbsentKind(name string) string {
	words := strings.Split(name, "_")
	for i, word := range words {
		switch {
		case treeAbsentWords[word] != "":
			return treeAbsentWords[word]
		case strings.HasPrefix(word, "linger"):
			return "linger"
		case (word == "hand" || word == "handed") && i+1 < len(words) && words[i+1] == "over":
			return "handover"
		}
	}
	return ""
}

func treeAbsentItems(t *testing.T, store *Store) []treeAbsentItem {
	t.Helper()
	rows, err := store.Pool().Query(context.Background(), `select c.relname::text, c.relkind = 'v', coalesce(a.attname::text, '')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') order by 1, a.attnum`)
	if err != nil {
		t.Fatalf("read the daemon's schema: %v", err)
	}
	defer rows.Close()
	note := func(name, own string) (string, string) {
		if kind := treeAbsentKind(own); kind != "" {
			return kind, "its name"
		}
		return treeAbsentFixed[name].kind, treeAbsentFixed[name].reason
	}
	var items []treeAbsentItem
	var table, tableKind, tableWhy string
	for rows.Next() {
		var name, column string
		var plain bool
		if err := rows.Scan(&name, &plain, &column); err != nil {
			t.Fatalf("read the daemon's schema: %v", err)
		}
		if name != table {
			table = name
			if tableKind, tableWhy = note(name, name); tableKind != "" {
				items = append(items, treeAbsentItem{name, name, "", tableKind, tableWhy})
			}
		}
		kind, why := note(name+"."+column, column)
		if kind == "" {
			kind, why = tableKind, "its table"
		}
		if kind != "" && column != "" && !plain {
			items = append(items, treeAbsentItem{name + "." + column, name, column, kind, why})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the daemon's schema: %v", err)
	}
	return items
}

type treeAbsentFile struct {
	path  string
	words map[string]bool
}

var (
	treeAbsentWord  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	treeAbsentEmbed = regexp.MustCompile(`(?m)^//go:embed (.+)$`)
)

func treeAbsentOutside(dir string) bool {
	for _, element := range strings.Split(filepath.ToSlash(dir), "/") {
		if element == "testdata" || element == "e2e" || element == "migrations" || strings.HasPrefix(element, ".") && element != "." || strings.HasPrefix(element, "_") ||
			strings.HasPrefix(element, "test") || strings.HasSuffix(element, "test") || strings.HasPrefix(element, "fake") || strings.HasSuffix(element, "fake") ||
			strings.Contains(element, "fixture") || strings.Contains(element, "mock") || strings.Contains(element, "rollback") {
			return true
		}
	}
	return false
}

func treeAbsentCode(t *testing.T, root string) []treeAbsentFile {
	t.Helper()
	var files []treeAbsentFile
	add := func(name string) (string, error) {
		text, err := os.ReadFile(name)
		rel, _ := filepath.Rel(root, name)
		files = append(files, treeAbsentFile{filepath.ToSlash(rel), treeAbsentWordsOf(text)})
		return string(text), err
	}
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, name)
		if entry.IsDir() {
			if _, nested := os.Stat(filepath.Join(name, "go.mod")); rel != "." && (treeAbsentOutside(rel) || nested == nil) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		text, err := add(name)
		for _, directive := range treeAbsentEmbed.FindAllStringSubmatch(text, -1) {
			for _, pattern := range strings.Fields(directive[1]) {
				matches, _ := filepath.Glob(filepath.Join(filepath.Dir(name), strings.Trim(pattern, "\"`")))
				for _, match := range matches {
					dir, _ := filepath.Rel(root, filepath.Dir(match))
					if !seen[match] && strings.HasSuffix(match, ".sql") && !strings.HasSuffix(match, ".up.sql") &&
						!strings.HasSuffix(match, ".down.sql") && !treeAbsentOutside(dir) && err == nil {
						seen[match] = true
						_, err = add(match)
					}
				}
			}
		}
		return err
	})
	if err != nil {
		t.Fatalf("read the daemon's product code under %s: %v", root, err)
	}
	return files
}

func treeAbsentWordsOf(text []byte) map[string]bool {
	words := map[string]bool{}
	for _, word := range treeAbsentWord.FindAllString(string(text), -1) {
		words[word] = true
	}
	return words
}

func treeAbsentNamer(files []treeAbsentFile, item treeAbsentItem) string {
	for _, file := range files {
		if file.words[item.table] && (item.column == "" || file.words[item.column]) {
			return file.path
		}
	}
	return ""
}

func treeAbsentBlob(text []byte) string {
	sum := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(text))), text...))
	return hex.EncodeToString(sum[:])
}

func treeAbsentFault(files []treeAbsentFile, item treeAbsentItem, rules treeAbsentRules) (string, string) {
	stays := fmt.Sprintf("%s (%s) stays in the daemon's schema though", item.name, item.kind)
	if i := slices.IndexFunc(rules.kept, func(keep treeAbsentKeep) bool { return slices.Contains(keep.items, item.name) }); i >= 0 {
		keep := rules.kept[i]
		kept := fmt.Sprintf("kept for the rollback to %s, %s %s", keep.release, keep.role, keep.file)
		text, err := os.ReadFile(filepath.Join(rules.snapshots, keep.release, keep.file))
		switch {
		case keep.role == "" || keep.file == "":
			return fmt.Sprintf("%s its rollback entry to %s names no reader or writer", stays, keep.release), ""
		case err != nil:
			return fmt.Sprintf("%s its entry fails: %s, but the snapshot is missing: %v", stays, kept, err), ""
		case treeAbsentBlob(text) != keep.blob:
			return fmt.Sprintf("%s its entry fails: %s, but the snapshot's git blob is %s, not %s", stays, kept, treeAbsentBlob(text), keep.blob), ""
		case treeAbsentNamer([]treeAbsentFile{{keep.file, treeAbsentWordsOf(text)}}, item) == "":
			return fmt.Sprintf("%s its entry fails: %s, but the snapshot does not name it", stays, kept), ""
		}
		return "", kept
	}
	namer := treeAbsentNamer(files, item)
	if namer == "" {
		return fmt.Sprintf("%s no product code names it; listed by %s", stays, item.why), ""
	}
	if writer, ok := rules.writeOnly[item.name]; ok {
		return fmt.Sprintf("%s only %s writes it; listed by %s", stays, writer, item.why), ""
	}
	return "", "named by " + namer
}

func treeAbsentControls(t *testing.T) {
	const noName = " stays in the daemon's schema though no product code names it"
	const probe, reader, readerBlob = "testdata/r1/internal/old/probe.go", "package old\n\nconst read = \"select issue from tree_rollback_probe\"\n", "c0027f93ac4fbb81e95c3afae0bbaf1ee695c4ba"
	const lost, lostBlob = "package old\n\nconst read = \"select 1\"\n", "f78a364375f284ae55ae22fcaa7c1413d77cb6f9"
	const broken = "tree_rollback_probe (tree) stays in the daemon's schema though its entry fails: kept for the rollback to r1, reader internal/old/probe.go, but "
	keep := func(blob string) treeAbsentRules {
		return treeAbsentRules{kept: []treeAbsentKeep{{[]string{"tree_rollback_probe"}, "r1", "reader", "internal/old/probe.go", blob}}}
	}
	for _, c := range []struct {
		name, ddl   string
		files, want map[string]string
		rules       treeAbsentRules
	}{
		{name: "(a) a listed column that only a test, a migration and other columns' code name", ddl: "alter table issues add column if not exists parent_mirror text",
			files: map[string]string{
				"internal/planted/issues.go":                  "package planted\n\nconst q = \"select key from issues\"\n",
				"internal/planted/mirror_test.go":             "package planted\n\nconst q = \"select parent_mirror from issues\"\n",
				"internal/planted/migrations/embed.go":        "package migrations\n\nimport \"embed\"\n\n//go:embed *.up.sql\nvar files embed.FS\n",
				"internal/planted/migrations/1_mirror.up.sql": "select parent_mirror from issues",
			},
			want: map[string]string{"issues.parent_mirror": "issues.parent_mirror (parent)" + noName}},
		{name: "(b) a renamed copy of a table a product file names", ddl: "create table linger_spared_kept as select * from linger_spared",
			files: map[string]string{"internal/planted/spared.go": "package planted\n\nconst q = \"select issue, root, generation from linger_spared\"\n"},
			want: map[string]string{"linger_spared_kept": "linger_spared_kept (linger)" + noName, "linger_spared_kept.root": "linger_spared_kept.root (linger)" + noName,
				"linger_spared": "", "linger_spared.root": ""}},
		{name: "(c) a listed table and its column that a planted product file and its embedded SQL name", ddl: "create table handover_probe (issue text, note text)",
			files: map[string]string{
				"internal/planted/probe.go":  "package planted\n\nimport _ \"embed\"\n\n//go:embed probe.sql\nvar probe string\n",
				"internal/planted/probe.sql": "select issue, note from handover_probe",
			},
			want: map[string]string{"handover_probe": "", "handover_probe.issue": "", "handover_probe.note": ""}},
		{name: "(d) a write-only listed column", ddl: "alter table issues add column tree_touched_at timestamptz",
			files: map[string]string{"internal/planted/touch.go": "package planted\n\nconst touch = \"update issues set tree_touched_at = now()\"\n"},
			rules: treeAbsentRules{writeOnly: map[string]string{"issues.tree_touched_at": "internal/planted/touch.go touch"}},
			want:  map[string]string{"issues.tree_touched_at": "issues.tree_touched_at (tree) stays in the daemon's schema though only internal/planted/touch.go touch writes it"}},
		{name: "(e) an entry whose snapshot names the item keeps it", ddl: "create table tree_rollback_probe (issue text)",
			files: map[string]string{probe: reader}, rules: keep(readerBlob),
			want: map[string]string{"tree_rollback_probe": "", "tree_rollback_probe.issue": "tree_rollback_probe.issue (tree)" + noName}},
		{name: "(e) the same entry once its snapshot loses the reader", ddl: "create table tree_rollback_probe (issue text)",
			files: map[string]string{probe: lost}, rules: keep(lostBlob), want: map[string]string{"tree_rollback_probe": broken + "the snapshot does not name it"}},
		{name: "(f) an entry with a wrong blob", ddl: "create table tree_rollback_probe (issue text)",
			files: map[string]string{probe: reader}, rules: keep(lostBlob),
			want: map[string]string{"tree_rollback_probe": broken + "the snapshot's git blob is " + readerBlob + ", not " + lostBlob}},
	} {
		t.Run(c.name, func(t *testing.T) {
			store, root := migratedStore(t), t.TempDir()
			if _, err := store.Pool().Exec(context.Background(), c.ddl); err != nil {
				t.Fatalf("plant the storage: %v", err)
			}
			for name, text := range c.files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			items, files := treeAbsentItems(t, store), treeAbsentCode(t, root)
			c.rules.snapshots = filepath.Join(root, "testdata")
			for name, want := range c.want {
				i := slices.IndexFunc(items, func(item treeAbsentItem) bool { return item.name == name })
				if i < 0 {
					t.Errorf("the inventory does not list %s", name)
					continue
				}
				if fault, _ := treeAbsentFault(files, items[i], c.rules); (want == "") != (fault == "") || !strings.HasPrefix(fault, want) {
					t.Errorf("the check says %q of %s, want %q", fault, name, want)
				}
			}
		})
	}
}
