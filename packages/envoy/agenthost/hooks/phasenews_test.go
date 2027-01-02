package hooks

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
)

const phaseThread = "01a2c32f-41ea-7930-af61-c1b043981a73"

func phaseParent(t *testing.T) *managedParent {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &managedParent{Home: home, SessionID: phaseThread, ClaimToken: "claim-1", Generation: 1, UpdateDirectory: filepath.Join(home, "marker.update")}
}

func phaseDirectory(t *testing.T, parent *managedParent) string {
	t.Helper()
	directory, err := codexPhaseNewsDirectory(parent.Home, parent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func writePrivate(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func journalRows(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out strings.Builder
	tables, err := db.Query(`SELECT name, sql FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	type table struct{ name, sql string }
	var all []table
	for tables.Next() {
		var entry table
		if err := tables.Scan(&entry.name, &entry.sql); err != nil {
			t.Fatal(err)
		}
		all = append(all, entry)
	}
	tables.Close()
	for _, entry := range all {
		out.WriteString(entry.sql + "\n")
		columns, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, entry.name)
		if err != nil {
			t.Fatal(err)
		}
		var quoted []string
		for columns.Next() {
			var column string
			if err := columns.Scan(&column); err != nil {
				t.Fatal(err)
			}
			quoted = append(quoted, `quote("`+column+`")`)
		}
		columns.Close()
		rows, err := db.Query(`SELECT ` + strings.Join(quoted, ` || ', ' || `) + ` FROM "` + entry.name + `" ORDER BY rowid`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			out.WriteString("  " + line + "\n")
		}
		rows.Close()
	}
	return out.String()
}

func TestCodexHookMeetsALockedJournalAfterItsBusyTimeout(t *testing.T) {
	parent := phaseParent(t)
	run := &Invocation{}
	inbox := filepath.Join(parent.Home, "inbox")
	if _, err := run.prepareCodexHookNews(parent, inbox, "first.json", "m-1", "turn-1", "r-1"); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite")
	before := journalRows(t, journal)
	lock, err := sql.Open("sqlite", journal)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	lock.SetMaxOpenConns(1)
	if _, err := lock.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	reserved, err := run.prepareCodexHookNews(parent, inbox, "second.json", "m-2", "turn-1", "r-2")
	waited := time.Since(began)
	if err == nil || err.Error() != "database is locked" || reserved {
		t.Fatalf("prepare on a locked journal: reserved %v, error %v; want the error database is locked", reserved, err)
	}
	if waited < 400*time.Millisecond || waited > 5*time.Second {
		t.Errorf("prepare waited %s for the lock, want SQLite's busy handler to give up near its 500 ms timeout", waited)
	}
	err = run.completeCodexHookOutput(parent, inbox, []string{"first.json"}, "digest", "r-1", nil)
	if err == nil || err.Error() != "database is locked" {
		t.Fatalf("completion on a locked journal: %v, want database is locked", err)
	}
	if _, err := lock.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if after := journalRows(t, journal); after != before {
		t.Errorf("the locked journal changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestCodexHookOutputReceiptIsMissingWithoutAReservation(t *testing.T) {
	parent := phaseParent(t)
	run := &Invocation{}
	inbox := filepath.Join(parent.Home, "inbox")
	if err := run.completeCodexHookOutput(parent, inbox, nil, "digest", "r-1", nil); err != nil {
		t.Fatalf("no entries: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent.Home, ".legion-phase-news")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no entries opened the journal: %v", err)
	}
	if _, err := run.prepareCodexHookNews(parent, inbox, "first.json", "m-1", "turn-1", "r-1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		entries     []string
		reservation string
	}{
		{[]string{"other.json"}, "r-1"},
		{[]string{"first.json"}, "r-2"},
		{[]string{"first.json", "other.json"}, "r-1"},
	} {
		err := run.completeCodexHookOutput(parent, inbox, c.entries, "digest", c.reservation, nil)
		if err == nil || err.Error() != "The Codex hook output receipt is missing" {
			t.Errorf("complete %v with %s: %v, want The Codex hook output receipt is missing", c.entries, c.reservation, err)
		}
	}
	rows := journalRows(t, filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite"))
	if strings.Contains(rows, "'digest'") {
		t.Errorf("a failed completion kept its digest:\n%s", rows)
	}
	mark := "2027-01-01T00:00:00.000Z\n"
	if err := run.completeCodexHookOutput(parent, inbox, []string{"first.json"}, "digest", "r-1", &mark); err != nil {
		t.Fatal(err)
	}
	rows = journalRows(t, filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite"))
	if !strings.Contains(rows, "'digest', '2027-01-01T00:00:00.000Z\n'") {
		t.Errorf("the completion did not keep its digest and mark:\n%s", rows)
	}
}

func TestReturnedCodexHookTakeLeavesALaterTakeAlone(t *testing.T) {
	parent := phaseParent(t)
	run := &Invocation{}
	inbox := filepath.Join(parent.Home, "inbox")
	journal := func() string {
		return journalRows(t, filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite"))
	}
	if reserved, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-1", "r-1"); err != nil || !reserved {
		t.Fatalf("first prepare: %v, %v", reserved, err)
	}
	if reserved, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-2", "r-2"); err != nil || reserved {
		t.Fatalf("a second reservation of a reserved entry: %v, %v", reserved, err)
	}
	for range 2 {
		if err := run.returnCodexHookTake(parent, inbox, "entry.json", "r-1"); err != nil {
			t.Fatal(err)
		}
	}
	returned := journal()
	if !strings.Contains(returned, "  1, NULL, NULL, 1\n") || !strings.Contains(returned, "'turn-1', NULL, 0, 0\n") {
		t.Errorf("the returned take:\n%s", returned)
	}
	if reserved, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-3", "r-3"); err != nil || !reserved {
		t.Fatalf("a later prepare: %v, %v", reserved, err)
	}
	if err := run.returnCodexHookTake(parent, inbox, "entry.json", "r-1"); err != nil {
		t.Fatal(err)
	}
	if err := run.releaseCodexHookTake(parent, inbox, "entry.json", "r-1"); err != nil {
		t.Fatal(err)
	}
	if later := journal(); !strings.Contains(later, "'turn-3', 'r-3', 0, 0\n") {
		t.Errorf("an old reservation's return or release moved the later take:\n%s", later)
	}
}

func TestPublishedCodexWaitReads(t *testing.T) {
	parent := phaseParent(t)
	run := &Invocation{}
	inbox := filepath.Join(parent.Home, "inbox")
	if _, err := run.prepareCodexHookNews(parent, inbox, "seed.json", "m-0", "turn-1", "r-0"); err != nil {
		t.Fatal(err)
	}
	directory := phaseDirectory(t, parent)
	fence := filepath.Join(directory, "wait-declaration-sequence")
	for _, c := range []struct {
		text string
		mode os.FileMode
		want string
	}{
		{"01", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"1\n", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"0", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"-1", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"1e0", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"9007199254740992", 0o600, "The Codex wait declaration fence is not a positive sequence"},
		{"12345678901234567", 0o600, "The Codex wait mark must be a small private worker file"},
		{"1", 0o644, "The Codex wait mark must be a small private worker file"},
		{"7", 0o600, "The published Codex wait has no matching declaration"},
	} {
		writePrivate(t, fence, c.text, c.mode)
		_, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-1", "r-1")
		if err == nil || err.Error() != c.want {
			t.Errorf("fence %q mode %o: %v, want %s", c.text, c.mode, err, c.want)
		}
	}
	if err := os.Remove(fence); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(directory, "elsewhere"), fence); err != nil {
		t.Fatal(err)
	}
	_, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-1", "r-1")
	if want := "ELOOP: too many symbolic links encountered, open '" + fence + "'"; err == nil || err.Error() != want {
		t.Errorf("a fence that is a link: %v, want %s", err, want)
	}
	if err := os.Remove(fence); err != nil {
		t.Fatal(err)
	}
	observed := filepath.Join(directory, "observed-wait-1")
	writePrivate(t, observed, strings.Repeat("w", 129), 0o600)
	if _, err := run.prepareCodexHookNews(parent, inbox, "entry.json", "m-1", "turn-1", "r-1"); err == nil || err.Error() != "The Codex wait mark must be a small private worker file" {
		t.Errorf("an observed wait of 129 bytes: %v", err)
	}
	if err := os.Remove(observed); err != nil {
		t.Fatal(err)
	}

	journal, err := openPhaseNews(parent.Home, parent.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO phase_input (sequence, claim_token, generation, waiting_on, wake_at, wait_id) VALUES (10, 'claim-1', 1, 'a', 'x', 'w-10')`,
		`INSERT INTO phase_input (sequence, claim_token, generation, waiting_on, wake_at, settled) VALUES (11, 'claim-1', 1, 'b', 'x', 1)`,
		`INSERT INTO phase_input (sequence, claim_token, generation, waiting_on, wake_at, settled) VALUES (12, 'claim-1', 1, 'c', 'x', 1)`,
		`INSERT INTO phase_input (sequence, claim_token, generation, waiting_on, wake_at, wait_id) VALUES (13, 'claim-1', 1, 'd', 'x', 'w-13')`,
		`INSERT INTO phase_input (sequence, claim_token, generation, waiting_on, wake_at) VALUES (14, 'claim-1', 2, 'e', 'x')`,
		`INSERT INTO retired_wait VALUES ('claim-1', 'w-13')`,
		`INSERT INTO wait_publication VALUES (10, NULL), (11, 10), (12, NULL)`,
	} {
		if _, err := journal.run(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		published any
		want      any
		err       string
	}{
		{nil, nil, ""},
		{int64(10), int64(10), ""},
		{int64(11), int64(10), ""},
		{int64(12), nil, ""},
		{int64(13), nil, ""},
		{int64(14), nil, "The published Codex wait has no matching declaration"},
		{int64(99), nil, "The published Codex wait has no matching declaration"},
	} {
		wait, err := journal.readPublishedWait(parent, c.published)
		var got any
		if wait != nil {
			got = wait.sequence
		}
		if (err == nil) != (c.err == "") || (err != nil && err.Error() != c.err) || got != c.want {
			t.Errorf("published %v: wait %v, error %v; want %v, %q", c.published, got, err, c.want, c.err)
		}
	}
	journal.close()
}

func TestCodexManagedGenerationReadsAsJavaScriptNumber(t *testing.T) {
	for text, want := range map[string]int64{
		"1": 1, " 2\n": 2, "+3": 3, "4.0": 4, "5e0": 5, "0x6": 6, "0o7": 7, "0b1000": 8, "\u00a09\u2028": 9,
		"9007199254740991": 9007199254740991,
	} {
		if got, ok := safeGeneration(text); !ok || got != want {
			t.Errorf("safeGeneration(%q) = %d, %v; want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "0", "-1", "1.5", "9007199254740992", "0x", "-0x1", "1_0", "Infinity", "NaN", "0b2", "1e400", "abc", "\u00851"} {
		if got, ok := safeGeneration(text); ok {
			t.Errorf("safeGeneration(%q) = %d, want no generation", text, got)
		}
	}
}

func TestCodexHookContextDigestTrimsUnicodeWhiteSpace(t *testing.T) {
	sum := func(text string) string {
		digest := sha256.Sum256([]byte(text))
		return hex.EncodeToString(digest[:])
	}
	for context, trimmed := range map[string]string{
		"x":                                "x",
		" \t\n\u0085\u00a0x y\u3000\u2029": "x y",
		"\ufeffx":                          "\ufeffx",
	} {
		if got := codexHookContextDigest(context); got != sum(trimmed) {
			t.Errorf("codexHookContextDigest(%q) = %s, want the digest of %q", context, got, trimmed)
		}
	}
}

const phaseNewsBunScript = `
import {
  completeCodexHookOutput,
  prepareCodexHookNews,
  releaseCodexHookTake,
} from %s
const [home, inbox, generation] = %s
const source = { home, sessionID: %s, claimToken: "claim-1", generation, retryLockedUntil: AbortSignal.abort() }
const said = []
said.push(await prepareCodexHookNews(source, inbox, "a.json", { messageId: "m-1", turnId: "turn-1", reservation: "r-1" }))
said.push(await prepareCodexHookNews(source, inbox, "a.json", { messageId: "m-1", turnId: "turn-1", reservation: "r-2" }))
await completeCodexHookOutput(source, inbox, ["a.json"], "digest-a", "r-1", "mark\n")
said.push(await prepareCodexHookNews(source, inbox, "b.json", { messageId: "m-2", turnId: "turn-1", reservation: "r-1" }))
await releaseCodexHookTake(source, inbox, "b.json", "r-1")
said.push(await prepareCodexHookNews(source, inbox, "b.json", { messageId: "m-2", turnId: "turn-2", reservation: "r-3" }))
await completeCodexHookOutput(source, inbox, ["b.json"], "digest-b", "r-3")
console.log(JSON.stringify(said))
`

func TestPhaseNewsJournalMatchesTheBunJournal(t *testing.T) {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("comparing with the TypeScript journal needs bun on PATH")
	}
	repo := testcheckout.RepositoryRoot(t)
	module := filepath.Join(repo, "packages", "claude-envoy", "src", "legion", "codex-phase-news.ts")
	if _, err := os.Stat(filepath.Join(repo, "packages", "claude-envoy", "node_modules")); err != nil {
		t.Skip("comparing with the TypeScript journal needs bun install in the checkout")
	}
	for _, generation := range []int64{1, 1 << 40} {
		bunParent, goParent := phaseParent(t), phaseParent(t)
		bunParent.Generation, goParent.Generation = generation, generation
		inbox := "/inbox/of/the/session"
		quote := func(value any) string {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		script := strings.NewReplacer("%s", "\x00").Replace(phaseNewsBunScript)
		for _, value := range []string{quote(module), quote([]any{bunParent.Home, inbox, generation}), quote(phaseThread)} {
			script = strings.Replace(script, "\x00", value, 1)
		}
		cmd := exec.Command(bun, "--no-env-file", "--config=/dev/null", "-e", script)
		cmd.Dir = filepath.Join(repo, "packages", "claude-envoy")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bun: %v\n%s", err, output)
		}
		run := &Invocation{}
		var said []bool
		step := func(reserved bool, err error) {
			if err != nil {
				t.Fatal(err)
			}
			said = append(said, reserved)
		}
		must := func(err error) {
			if err != nil {
				t.Fatal(err)
			}
		}
		mark := "mark\n"
		step(run.prepareCodexHookNews(goParent, inbox, "a.json", "m-1", "turn-1", "r-1"))
		step(run.prepareCodexHookNews(goParent, inbox, "a.json", "m-1", "turn-1", "r-2"))
		must(run.completeCodexHookOutput(goParent, inbox, []string{"a.json"}, "digest-a", "r-1", &mark))
		step(run.prepareCodexHookNews(goParent, inbox, "b.json", "m-2", "turn-1", "r-1"))
		must(run.releaseCodexHookTake(goParent, inbox, "b.json", "r-1"))
		step(run.prepareCodexHookNews(goParent, inbox, "b.json", "m-2", "turn-2", "r-3"))
		must(run.completeCodexHookOutput(goParent, inbox, []string{"b.json"}, "digest-b", "r-3", nil))
		if got, want := quote(said)+"\n", string(output); got != want {
			t.Errorf("generation %d: prepare results: Go %s, Bun %s", generation, got, want)
		}
		journal := func(parent *managedParent) string {
			return journalRows(t, filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite"))
		}
		if got, want := journal(goParent), journal(bunParent); got != want {
			t.Errorf("generation %d: the journals differ:\nGo:\n%s\nBun:\n%s", generation, got, want)
		}
		for _, parent := range []*managedParent{bunParent, goParent} {
			for _, path := range []string{filepath.Dir(phaseDirectory(t, parent)), phaseDirectory(t, parent), filepath.Join(phaseDirectory(t, parent), "phase-inputs.sqlite")} {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				want := os.FileMode(0o600)
				if info.IsDir() {
					want = 0o700
				}
				if info.Mode().Perm() != want {
					t.Errorf("%s has mode %o, want %o", path, info.Mode().Perm(), want)
				}
			}
		}
	}
}
