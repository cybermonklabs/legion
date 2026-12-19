package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// broker0063FirstText is the checksum of 0063_oauth_refresh_tokens_redeemable.up.sql's first
// text, which its one replaces line names and every release of the version holds or names.
const broker0063FirstText = "a499b256c945f6414b8c4beb1d68945f1a515cb369639d45aa1aeed469296201"

// A broker database Migrate creates from empty records 0063's first text as applied, so a release
// before #7055's comment edit of it boots on that database, and 0001's own text.
func TestAFreshBrokerDatabaseRecordsTheFirstTextOf0063(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Pool.Close()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		version int
		applied string
	}{{63, broker0063FirstText}, {1, set[0].Checksum}} {
		var applied string
		if err := s.Pool.QueryRow(ctx, "select applied_checksum from broker_schema_migrations where version = $1", want.version).Scan(&applied); err != nil {
			t.Fatalf("read the row of version %d: %v", want.version, err)
		}
		if applied != want.applied {
			t.Errorf("version %d records the applied text %s, want %s", want.version, applied, want.applied)
		}
	}
}

// The broker's embedded set records, of 0063, whose #7055 edit changed comments alone, its first
// text, which every release of the version holds or names, and of every other file its own text,
// since the broker's pre-merge check lets an edit change a statement. It reads no database.
func TestTheBrokerRecordsTheFirstTextOf0063AndItsOwnOfTheRest(t *testing.T) {
	t.Parallel()
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded set: %v", err)
	}
	if err := pgmigrate.RecordEarlierTexts(set, earlierTexts); err != nil {
		t.Fatalf("pgmigrate.RecordEarlierTexts refused the embedded set: %v", err)
	}
	const first = broker0063FirstText
	seen := false
	for _, m := range set {
		if m.Version != 63 {
			if m.AppliedChecksum() != m.Checksum {
				t.Errorf("%s records %s, want its own text %s", m.Name, m.AppliedChecksum(), m.Checksum)
			}
			continue
		}
		seen = true
		if len(m.Replaces) == 0 || m.Replaces[0].Checksum != first || m.AppliedChecksum() != first || m.Checksum == first {
			t.Errorf("%s (own %s, replaces %v) records %s, want its first text %s", m.Name, m.Checksum, m.Replaces, m.AppliedChecksum(), first)
		}
	}
	if !seen {
		t.Error("the embedded set holds no version 63")
	}
}

// unlistedEdits names each file of set that declares replaces lines, a file edited after it
// shipped, whose version texts.Versions does not list.
func unlistedEdits(set []pgmigrate.Migration, texts pgmigrate.EarlierTexts) []string {
	var unlisted []string
	for _, m := range set {
		if _, ok := texts.Versions[m.Version]; len(m.Replaces) > 0 && !ok {
			unlisted = append(unlisted, m.Name)
		}
	}
	return unlisted
}

// Every broker file edited after it shipped is listed in earlierTexts with the text its runner
// records as applied. The broker's pre-merge check keeps the replaces rule alone, so its runner
// cannot take an edit to have kept its statements, and an unlisted file records its own text,
// which every release before the edit refuses on a database this runner creates from empty, as
// #7055's comment edit of 0063 did (INFRA-9318). A new replaces line in a broker file fails here
// until its version is listed: with the earliest text of its chain whose statements it holds, or
// with its own where its edit changed a statement. The control is a set holding such a file with
// no entry, which the check names, beside a file with no replaces line, which it does not.
func TestEveryEditedBrokerFileListsTheTextItRecords(t *testing.T) {
	t.Parallel()
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded set: %v", err)
	}
	if unlisted := unlistedEdits(set, earlierTexts); len(unlisted) > 0 {
		t.Errorf("broker files %v declare replaces lines and earlierTexts lists none of them: list each with the text its runner records as applied", unlisted)
	}
	first := "create table control (id integer);\n"
	control, err := pgmigrate.LoadBuilt(fstest.MapFS{
		"migrations/0001_plain.up.sql":   {Data: []byte("create table plain (id integer);\n")},
		"migrations/0002_control.up.sql": {Data: []byte("-- A comment edit.\n-- replaces: 0002_control.up.sql sha256:" + pgmigrate.Checksum([]byte(first)) + "\n" + first)},
	}, "migrations")
	if err != nil {
		t.Fatalf("load the control set: %v", err)
	}
	if got := unlistedEdits(control, earlierTexts); !slices.Equal(got, []string{"0002_control.up.sql"}) {
		t.Errorf("control: the check named %v, want the edited file with no entry, 0002_control.up.sql, alone", got)
	}
}

// The digest naming the broker's shared template includes both the files and the text Migrate
// records as applied for each version. A runner change that changes the recorded text while
// leaving the files untouched must select a different template. The old files-only digest is the
// control: it must differ from the digest the runner's recorded texts produce.
func TestMigrationsDigestNamesTheTextsTheRunnerRecords(t *testing.T) {
	t.Parallel()
	files := sha256.New()
	if err := fs.WalkDir(migrationFiles, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(migrationFiles, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(files, "%s\x00%d\x00", path, len(data))
		_, err = files.Write(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	filesOnly := hex.EncodeToString(files.Sum(nil))
	set, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.RecordEarlierTexts(set, earlierTexts); err != nil {
		t.Fatal(err)
	}
	var recorded strings.Builder
	for _, m := range set {
		fmt.Fprintf(&recorded, "%d %s\n", m.Version, m.AppliedChecksum())
	}
	expected := sha256.Sum256([]byte(filesOnly + "\x00" + recorded.String()))
	want := hex.EncodeToString(expected[:])
	if want == filesOnly {
		t.Fatal("control: the recorded-text digest equals the files-only digest")
	}
	got, err := MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("MigrationsDigest = %s, want %s, the digest of files and recorded texts, not files alone %s", got, want, filesOnly)
	}
}
