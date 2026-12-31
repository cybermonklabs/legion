//go:build cgo

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/klauspost/compress/zstd"
)

// ownersSQL is a migration whose two triggers are on a table that it creates first, as
// 20261231153345_actor_owners does.
const ownersSQL = "create table probe_owners (owner text primary key);\n" +
	"create trigger probe_owners_fence after insert or update or delete on probe_owners for each row execute function legion_tree_fence('exclusive');\n" +
	"create trigger probe_owners_truncate_fence before truncate on probe_owners for each statement execute function legion_tree_fence();\n"

var ownersFindings = []string{"CREATE TRIGGER probe_owners_fence ON public.probe_owners", "CREATE TRIGGER probe_owners_truncate_fence ON public.probe_owners"}

const ownersNames = "probe_owners, probe_owners_fence, probe_owners_truncate_fence"

func gitIn(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "user.name=test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false"}, args...)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, output)
	}
}

func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// carryRepository commits, in order, an empty tree that stands for the release the record's audit
// read, the previous commit with the files previous lists and what plant adds, and the candidate,
// which adds the files candidate lists.
func carryRepository(t *testing.T, previous map[string]string, plant func(t *testing.T), candidate map[string]string) {
	t.Helper()
	gitRepository(t, nil)
	writeFiles(t, previous)
	gitIn(t, "add", "-A")
	if plant != nil {
		plant(t)
	}
	gitIn(t, "commit", "-q", "--allow-empty", "-m", "previous")
	writeFiles(t, candidate)
	gitIn(t, "add", "-A")
	gitIn(t, "commit", "-q", "--allow-empty", "-m", "candidate")
}

// recordAgainstPrevious looks up a record for the probe migration sql, whose audit read only the
// first commit, against the previous commit, and returns what recordFor printed and returned.
func recordAgainstPrevious(t *testing.T, sql string, findings []string) (string, *recordMatch) {
	t.Helper()
	useRecords(t, acceptedMigration{version: 20990101000000, path: recordedProbe, fileSHA256: fileSum(sql),
		previous: []string{commitAt(t, "HEAD~2")}, findings: findings, reason: "the probe's audit"})
	var out strings.Builder
	match := recordFor(&out, recordedProbe, []byte(sql), commitAt(t, "HEAD~1"), commitAt(t, "HEAD"))
	return out.String(), match
}

func notCarried(t *testing.T) string {
	t.Helper()
	return "record 20990101000000 does not accept " + recordedProbe + " against previous commit " + commitAt(t, "HEAD~1") +
		": its audit read only " + commitAt(t, "HEAD~2") + ", and the record does not carry to it: "
}

func gzipped(t *testing.T, text string) string {
	t.Helper()
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func tarred(t *testing.T, name, text string) string {
	t.Helper()
	var out bytes.Buffer
	writer := tar.NewWriter(&out)
	if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func zipped(t *testing.T, name, text string) string {
	t.Helper()
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	file, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func zstdCompressed(t *testing.T, text string) string {
	t.Helper()
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	return string(encoder.EncodeAll([]byte(text), nil))
}

// utf16Text encodes text in UTF-16 with a byte-order mark, little-endian or big-endian.
func utf16Text(text string, bigEndian bool) string {
	var out []byte
	for _, unit := range utf16.Encode([]rune("\ufeff" + text)) {
		if bigEndian {
			out = append(out, byte(unit>>8), byte(unit))
		} else {
			out = append(out, byte(unit), byte(unit>>8))
		}
	}
	return string(out)
}

// filler is a line of 4096 letters from a to d in a fixed pseudo-random order. Go's flate at levels 5
// and 6 (gzip and zip) and zstd at its default level store a block raw when they find no match in it,
// as they do in random letters from a to z. The four letters repeat often enough that they find
// matches, so they code the block, and a name after the filler, in Huffman codes.
var filler = func() string {
	var text strings.Builder
	x := uint32(1)
	for range 4096 {
		x = x*1664525 + 1013904223
		text.WriteByte('a' + byte(x>>24)%4)
	}
	return text.String() + "\n"
}()

// hidden returns packed test data after it checks that the data does not show probe_owners in its
// bytes, so that only a search that unpacks it can find the name.
func hidden(t *testing.T, packed string) string {
	t.Helper()
	if strings.Contains(strings.ToLower(packed), "probe_owners") {
		t.Fatalf("packed test data %q shows probe_owners in its bytes", packed)
	}
	return packed
}

const bzip2Owners = "\x42\x5a\x68\x39\x31\x41\x59\x26\x53\x59\xc9\x56\x93\x57\x00\x00\x03\x5b\x80\x00\x10\x40\x00\x00\x08\x00\x00\x97\x07\xdc\x80\x20" +
	"\x00\x31\x43\x4d\x30\x00\x51\xa3\xd4\xc4\x62\x7a\x89\xb7\xa4\x81\xe7\xe4\xcf\x59\x89\xb5\x02\x54\x61\x7e\x2e\xe4\x8a\x70\xa1\x21\x92\xad\x26\xae"

// TestARecordWhoseTriggersAreOnATableItsMigrationCreatesCarriesToAPreviousCommitThatNamesNone looks up
// a record against a previous commit its audit did not read. Each of its findings is a trigger on a
// table that an earlier statement of its migration creates, and the previous commit's tree names
// neither the table nor a trigger, even in a gzip member: it holds the table's name only inside a
// longer word. The record carries, the check prints the commit, the names and how much it read, and
// the record accepts both trigger refusals.
func TestARecordWhoseTriggersAreOnATableItsMigrationCreatesCarriesToAPreviousCommitThatNamesNone(t *testing.T) {
	carryRepository(t, map[string]string{
		daemon + "/store/claims.go": claimsReader[daemon+"/store/claims.go"],
		"docs/owners.md":            "probe_owners_archive is another table, and probe is a word.\n",
		"testdata/notes.txt.gz":     gzipped(t, "select 1 from probe_ownership;\n"),
	}, nil, map[string]string{recordedProbe: ownersSQL})
	out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
	previous := commitAt(t, "HEAD~1")
	want := "record 20990101000000 carries to previous commit " + previous + ", which its audit did not read (it read only " + commitAt(t, "HEAD~2") +
		"): each of its 2 findings is a CREATE TRIGGER on a table that an earlier statement of its migration creates; the check searched " + previous +
		" for " + ownersNames + ", in 3 files and 1 archive members, and none names any of them\n"
	if match == nil || out != want {
		t.Fatalf("recordFor = %v, output %q, want a record and the output %q", match, out, want)
	}
	part, err := classifyMigration(ownersSQL, "")
	part.path = recordedProbe
	part.record = match
	var accepted strings.Builder
	if err := part.refuseStatements(&accepted, err); err != nil {
		t.Errorf("refuseStatements = %v, want the carried record to accept both triggers", err)
	}
	for _, trigger := range []string{"probe_owners_fence", "probe_owners_truncate_fence"} {
		if want := "cannot classify migration statement: create trigger " + trigger + " "; !strings.Contains(accepted.String(), want) {
			t.Errorf("output = %q, want the accepted refusal %q", accepted.String(), want)
		}
	}
}

// TestARecordDoesNotCarryToAPreviousCommitThatNamesATrigger looks up the record against a previous
// commit that names one of the triggers, and no table: the record does not carry, and the check says
// where the previous commit names it.
func TestARecordDoesNotCarryToAPreviousCommitThatNamesATrigger(t *testing.T) {
	carryRepository(t, map[string]string{daemon + "/store/fence.go": "package store\n\nconst fence = \"probe_owners_fence\"\n"}, nil,
		map[string]string{recordedProbe: ownersSQL})
	out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
	want := notCarried(t) + "the check searched " + commitAt(t, "HEAD~1") + " for " + ownersNames + ", in 1 files and 0 archive members; " +
		commitAt(t, "HEAD~1") + " names probe_owners_fence at " + daemon + "/store/fence.go:3\n"
	if match != nil || out != want {
		t.Errorf("recordFor = %v, output %q, want no record and the output %q", match, out, want)
	}
}

// TestARecordDoesNotCarryToAPreviousCommitThatNamesOnlyTheTriggersTable looks up the record against
// previous commits that name the triggers' table and neither trigger, each in another form or place.
// The record does not carry, and the check says where each previous commit names the table.
func TestARecordDoesNotCarryToAPreviousCommitThatNamesOnlyTheTriggersTable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		plant func(t *testing.T)
		where string
	}{
		{"in Go", map[string]string{"daemon/owners.go": "package daemon\n\nconst read = `select owner from probe_owners`\n"}, nil, "daemon/owners.go:3"},
		{"in capitals", map[string]string{"daemon/owners.go": "package daemon\n\nconst read = `SELECT OWNER FROM PROBE_OWNERS`\n"}, nil, "daemon/owners.go:3"},
		{"as a quoted identifier", map[string]string{"daemon/owners.go": "package daemon\n\nconst read = `select owner from \"probe_owners\"`\n"}, nil, "daemon/owners.go:3"},
		{"with its schema", map[string]string{"daemon/owners.go": "package daemon\n\nconst read = `select owner from public.probe_owners`\n"}, nil, "daemon/owners.go:3"},
		{"in SQL outside the daemon", map[string]string{"scripts/cleanup.sql": "delete from probe_owners;\n"}, nil, "scripts/cleanup.sql:1"},
		{"in a file's path", map[string]string{"docs/probe_owners/README.md": "nothing here\n"}, nil, "docs/probe_owners/README.md (its path)"},
		{"in a gzip file", map[string]string{"testdata/dump.sql.gz": hidden(t, gzipped(t, filler+"delete from probe_owners;\n"))}, nil, "testdata/dump.sql.gz!gunzip:2"},
		// A tar stream holds its members' bytes as they are, so the name shows in the unpacked gzip data too.
		{"in a gzipped tar member", map[string]string{"testdata/dump.tgz": hidden(t, gzipped(t, tarred(t, "dump/owners.sql", filler+"delete from probe_owners;\n")))}, nil,
			"testdata/dump.tgz!gunzip:2, testdata/dump.tgz!gunzip!dump/owners.sql:2"},
		{"in a zip member", map[string]string{"testdata/dump.zip": hidden(t, zipped(t, "dump/owners.sql", filler+"delete from probe_owners;\n"))}, nil,
			"testdata/dump.zip!dump/owners.sql:2"},
		{"in a zstd file", map[string]string{"testdata/dump.sql.zst": hidden(t, zstdCompressed(t, filler+"delete from probe_owners;\n"))}, nil, "testdata/dump.sql.zst!unzstd:2"},
		{"in a bzip2 file", map[string]string{"testdata/dump.sql.bz2": hidden(t, bzip2Owners)}, nil, "testdata/dump.sql.bz2!bunzip2:1"},
		{"in little-endian UTF-16", map[string]string{"scripts/owners.ps1": utf16Text("delete from probe_owners", false)}, nil, "scripts/owners.ps1 at byte 26, in UTF-16"},
		{"in big-endian UTF-16", map[string]string{"scripts/owners.ps1": utf16Text("delete from probe_owners", true)}, nil, "scripts/owners.ps1 at byte 27, in UTF-16"},
		{"in a symbolic link's target", nil, func(t *testing.T) {
			if err := os.Symlink("probe_owners.sql", "owners.sql"); err != nil {
				t.Fatal(err)
			}
			gitIn(t, "add", "owners.sql")
		}, "owners.sql:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			carryRepository(t, tc.files, tc.plant, map[string]string{recordedProbe: ownersSQL})
			out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
			want := notCarried(t) + "the check searched " + commitAt(t, "HEAD~1") + " for " + ownersNames
			found := "; " + commitAt(t, "HEAD~1") + " names probe_owners at " + tc.where + "\n"
			if match != nil || !strings.HasPrefix(out, want) || !strings.HasSuffix(out, found) {
				t.Errorf("recordFor = %v, output %q, want no record and an output that starts %q and ends %q", match, out, want, found)
			}
		})
	}
}

// TestARecordDoesNotCarryToAPreviousCommitThatNamesARelationThatReachesItsTable looks up the record
// against a previous commit that names neither the triggers nor their table, but names a relation
// that a new migration ties to the table: the table's foreign-key parent, or a view that reads the
// table under a name of the previous commit. The record does not carry.
func TestARecordDoesNotCarryToAPreviousCommitThatNamesARelationThatReachesItsTable(t *testing.T) {
	const withParent = "create table probe_owners (owner text primary key references claims (token) on delete cascade);\n" +
		"create trigger probe_owners_fence after insert or update or delete on probe_owners for each row execute function legion_tree_fence('exclusive');\n"
	const view = daemon + "/internal/store/migrations/20990101000001_probe_view.up.sql"
	for _, tc := range []struct {
		name       string
		sql        string
		findings   []string
		migrations map[string]string
		names      string
	}{
		{"the table's foreign-key parent", withParent, ownersFindings[:1], map[string]string{recordedProbe: withParent}, "claims, probe_owners, probe_owners_fence"},
		{"a view in a later migration that reads the table", ownersSQL, ownersFindings, map[string]string{recordedProbe: ownersSQL,
			view: "create schema shadow;\ncreate view shadow.claims as select owner as token from probe_owners;\n"}, "claims, " + ownersNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			carryRepository(t, claimsReader, nil, tc.migrations)
			out, match := recordAgainstPrevious(t, tc.sql, tc.findings)
			want := notCarried(t) + "the check searched " + commitAt(t, "HEAD~1") + " for " + tc.names + ", in 1 files and 0 archive members; " +
				commitAt(t, "HEAD~1") + " names claims at " + daemon + "/store/claims.go (its path), " + daemon + "/store/claims.go:3\n"
			if match != nil || out != want {
				t.Errorf("recordFor = %v, output %q, want no record and the output %q", match, out, want)
			}
		})
	}
}

// TestARecordDoesNotCarryAFindingOfAnotherKind looks up records against a previous commit that names
// none of their names. Each record has a finding that is not a trigger on a table that an earlier
// statement of its migration creates, so it does not carry, and the check names that finding.
func TestARecordDoesNotCarryAFindingOfAnotherKind(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sql      string
		findings []string
		finding  string
	}{
		{"a foreign key", probeSQL, []string{probeTriggerFinding, probeForeignKeyFinding}, probeForeignKeyFinding},
		{"a trigger on a table the migration does not create",
			"create trigger probe_fence after insert on probe_elsewhere for each row execute function legion_tree_fence();\n",
			[]string{"CREATE TRIGGER probe_fence ON public.probe_elsewhere"}, "CREATE TRIGGER probe_fence ON public.probe_elsewhere"},
		{"a trigger on a table created only if it does not exist",
			"create table if not exists probe_owners (owner text);\ncreate trigger probe_owners_fence after insert on probe_owners for each row execute function legion_tree_fence();\n",
			ownersFindings[:1], ownersFindings[0]},
		{"a trigger before the statement that creates its table",
			"create trigger probe_owners_fence after insert on probe_owners for each row execute function legion_tree_fence();\ncreate table probe_owners (owner text);\n",
			ownersFindings[:1], ownersFindings[0]},
		{"a trigger on a temporary table",
			"create temporary table probe_owners (owner text);\ncreate trigger probe_owners_fence after insert on probe_owners for each row execute function legion_tree_fence();\n",
			ownersFindings[:1], ownersFindings[0]},
		{"a trigger whose table the migration creates under another written schema",
			"create table probe_owners (owner text);\ncreate trigger probe_owners_fence after insert on public.probe_owners for each row execute function legion_tree_fence();\n",
			ownersFindings[:1], ownersFindings[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			carryRepository(t, map[string]string{"README.md": "nothing here\n"}, nil, map[string]string{recordedProbe: tc.sql})
			out, match := recordAgainstPrevious(t, tc.sql, tc.findings)
			want := notCarried(t) + "its finding \"" + tc.finding + "\" is not a CREATE TRIGGER on a table that an earlier statement of its migration creates, " +
				"the one kind of finding that carries\n"
			if match != nil || out != want {
				t.Errorf("recordFor = %v, output %q, want no record and the output %q", match, out, want)
			}
		})
	}
}

// TestARecordDoesNotCarryWhenTheSearchCannotSeeAllOfThePreviousCommit looks up the record against
// previous commits that name none of its names but hold something the search cannot read, and with
// a new migration that does not parse. The record does not carry, and the check names what it could
// not read.
func TestARecordDoesNotCarryWhenTheSearchCannotSeeAllOfThePreviousCommit(t *testing.T) {
	cut := hidden(t, gzipped(t, filler+"delete from probe_owners;\n"))
	deep := "select 1;\n"
	// The search unpacks 8 archives deep, so a ninth gzip inside them is one it cannot see.
	for range 9 {
		deep = gzipped(t, deep)
	}
	const broken = daemon + "/internal/store/migrations/20990101000001_probe_broken.up.sql"
	for _, tc := range []struct {
		name       string
		files      map[string]string
		plant      func(t *testing.T)
		migrations map[string]string
		why        string
	}{
		{"a submodule", claimsReader, func(t *testing.T) {
			gitIn(t, "update-index", "--add", "--cacheinfo", "160000,"+commitAt(t, "HEAD")+",vendor/probe")
		}, nil, "the search cannot see the contents of vendor/probe (a submodule commit, whose files are not in this repository)"},
		{"a Git LFS pointer", map[string]string{"assets/owners.bin": "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 12\n"}, nil, nil,
			"the search cannot see the contents of assets/owners.bin (a Git LFS pointer, whose file is not in this repository)"},
		{"a gzip file cut short", map[string]string{"testdata/dump.sql.gz": cut[:len(cut)/2]}, nil, nil,
			"the search cannot see the contents of testdata/dump.sql.gz (gzip data that the search cannot unpack: unexpected EOF)"},
		{"an xz file", map[string]string{"testdata/dump.sql.xz": "\xfd7zXZ\x00\x00\x04"}, nil, nil,
			"the search cannot see the contents of testdata/dump.sql.xz (xz data, which the search does not unpack)"},
		{"archives nested too deep", map[string]string{"testdata/deep.gz": deep}, nil, nil,
			"the search cannot see the contents of testdata/deep.gz" + strings.Repeat("!gunzip", 8) + " (gzip data inside 8 archives, deeper than the search unpacks)"},
		{"a symbolic link out of the tree", nil, func(t *testing.T) {
			if err := os.Symlink("/etc/probe_schema.sql", "schema.sql"); err != nil {
				t.Fatal(err)
			}
			gitIn(t, "add", "schema.sql")
		}, nil, "the search cannot see the contents of schema.sql (a link to /etc/probe_schema.sql, outside the tree)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			carryRepository(t, tc.files, tc.plant, map[string]string{recordedProbe: ownersSQL})
			out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
			want := notCarried(t) + "the check searched " + commitAt(t, "HEAD~1") + " for " + ownersNames
			if match != nil || !strings.HasPrefix(out, want) || !strings.HasSuffix(out, "; "+tc.why+"\n") {
				t.Errorf("recordFor = %v, output %q, want no record and an output that starts %q and ends %q", match, out, want, "; "+tc.why)
			}
		})
	}
	t.Run("a new migration that does not parse", func(t *testing.T) {
		carryRepository(t, claimsReader, nil, map[string]string{recordedProbe: ownersSQL, broken: "create table (;\n"})
		out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
		want := notCarried(t) + "new migration " + broken + " does not parse, so the names that reach the tables are not known: "
		if match != nil || !strings.HasPrefix(out, want) {
			t.Errorf("recordFor = %v, output %q, want no record and an output that starts %q", match, out, want)
		}
	})
	t.Run("a previous commit whose tree lists no file", func(t *testing.T) {
		carryRepository(t, nil, nil, map[string]string{recordedProbe: ownersSQL})
		out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
		want := notCarried(t) + "the search of " + commitAt(t, "HEAD~1") + " for " + ownersNames + " failed: the tree of " + commitAt(t, "HEAD~1") + " lists no file\n"
		if match != nil || out != want {
			t.Errorf("recordFor = %v, output %q, want no record and the output %q", match, out, want)
		}
	})
}

// TestARecordCarriesFromAPartialCloneThatLacksThePreviousCommitsFiles looks up the record in a clone
// with no blobs but those of the candidate's checkout, as the release workflow checks out, so the
// clone lacks the previous commit's README.md, which the candidate changes. Lazy fetches are off, so
// the search reads that file only if it first fetches what the clone lacks, in one request of its
// own: the record carries. The control shows that the clone lacks the file before the search.
func TestARecordCarriesFromAPartialCloneThatLacksThePreviousCommitsFiles(t *testing.T) {
	carryRepository(t, map[string]string{"README.md": "nothing here\n"}, nil, map[string]string{recordedProbe: ownersSQL, "README.md": "the candidate's notes\n"})
	origin, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, "config", "uploadpack.allowFilter", "true")
	gitIn(t, "config", "uploadpack.allowAnySHA1InWant", "true")
	clone := t.TempDir()
	gitIn(t, "clone", "-q", "--filter=blob:none", "file://"+origin, clone)
	t.Chdir(clone)
	t.Setenv("GIT_NO_LAZY_FETCH", "1")
	listing, err := git("rev-list", "--objects", "--no-walk", "--missing=print", "HEAD~1")
	if err != nil || !strings.Contains("\n"+string(listing), "\n?") {
		t.Fatalf("control: the clone lacks no file of the previous commit (%v): %s", err, listing)
	}
	out, match := recordAgainstPrevious(t, ownersSQL, ownersFindings)
	if match == nil || !strings.Contains(out, " carries to previous commit "+commitAt(t, "HEAD~1")+",") {
		t.Fatalf("recordFor = %v, output %q, want the record to carry", match, out)
	}
}
