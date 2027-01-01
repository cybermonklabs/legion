package fixturegit

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	recoveryOriginal = "the original file\n"
	recoveryReplayed = "the replayed edit\n"
	recoveryLate     = "the old editor finished writing through its open descriptor\n"
)

// DisplacedFile keeps an editor's original descriptor open while a worker starts.
// The journal starts at the state left by a completed compatible replay.
type DisplacedFile struct {
	Exchange string
	t        *testing.T
	live     string
	archive  string
	writer   *os.File
}

// NewDisplacedFile places the original inode in a replay journal with a matching preimage.
func NewDisplacedFile(t *testing.T, dir string) *DisplacedFile {
	t.Helper()
	const nonce = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	suffix := nonce + "-" + strings.Repeat("a", 40) + "-" + strings.Repeat("b", 40)
	journal := "legion-stale-replay-" + suffix
	jj := filepath.Join(dir, ".jj")
	archive := filepath.Join(jj, journal, "removed")
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	exchange, err := os.MkdirTemp(jj, "prompt-reader-")
	if err != nil {
		t.Fatal(err)
	}

	const name = "replay-fixture.txt"
	live := filepath.Join(dir, name)
	writeRecoveryFixture(t, live, recoveryOriginal)
	writer, err := os.OpenFile(live, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	archived := filepath.Join(archive, "0")
	if err := os.Rename(live, archived); err != nil {
		t.Fatal(err)
	}
	writeRecoveryFixture(t, live, recoveryReplayed)
	var stat unix.Stat_t
	if err := unix.Fstat(int(writer.Fd()), &stat); err != nil {
		t.Fatal(err)
	}
	moved := fmt.Sprintf("%d %d %d %d %d %d", stat.Dev, stat.Ino, stat.Mode, stat.Size, stat.Mtim.Sec, stat.Mtim.Nsec)
	manifest := fmt.Sprintf(`{"Atomic":true,"Files":[{"Path":%q,"MovedPreimage":%q,"Digest":"%x"}]}`,
		base64.StdEncoding.EncodeToString([]byte(name)), moved, sha256.Sum256([]byte(recoveryOriginal)))
	writeRecoveryFixture(t, filepath.Join(jj, journal, "replay.json"), manifest)
	writeRecoveryFixture(t, filepath.Join(jj, "legion-stale-archive-"+suffix), journal+"\n")
	return &DisplacedFile{Exchange: exchange, t: t, live: live, archive: archive, writer: writer}
}

// ObserveRecoveryPrompt is a shell function for worker stand-ins. It opens the
// prompt from the normal argument and finds the displaced bytes through that prompt.
const ObserveRecoveryPrompt = `
observe_recovery_prompt() {
    reader=$2
    exchange=$1
    shift 2
    pwd -P > "$exchange/cwd"
    : > "$exchange/ready"
    while [ ! -f "$exchange/release" ]; do sleep 0.01; done
    while [ "$#" -gt 0 ] && [ "$1" != --append-system-prompt ]; do shift; done
    [ "$#" -ge 2 ] || return 1
    "$reader" --observe-workspace-recovery "$exchange" "$2"
}
`

// RunRecoveryObserver lets the worker read Go-quoted paths without interpreting them as shell input.
func RunRecoveryObserver() {
	if len(os.Args) < 2 || os.Args[1] != "--observe-workspace-recovery" {
		return
	}
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "the recovery observer needs the exchange directory and prompt file")
		os.Exit(1)
	}
	if err := observeRecoveryArchive(os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func observeRecoveryArchive(exchange, prompt string) error {
	body, err := os.ReadFile(prompt)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(exchange, "prompt"), body, 0o600); err != nil {
		return err
	}
	findArchive := func() string {
		for line := range strings.SplitSeq(string(body), "\n") {
			for {
				at := strings.IndexByte(line, '"')
				if at < 0 {
					break
				}
				quoted, err := strconv.QuotedPrefix(line[at:])
				if err != nil {
					line = line[at+1:]
					continue
				}
				path, err := strconv.Unquote(quoted)
				line = line[at+len(quoted):]
				parent := filepath.Dir(path)
				if err == nil && filepath.IsAbs(path) && filepath.Base(path) == "removed" &&
					strings.HasPrefix(filepath.Base(parent), "legion-stale-replay-") &&
					filepath.Base(filepath.Dir(parent)) == ".jj" {
					return path
				}
			}
		}
		return ""
	}
	if archive := findArchive(); archive != "" {
		contents, err := os.ReadFile(filepath.Join(archive, "0"))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(exchange, "archive"), []byte(archive+"\n"), 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(exchange, "bytes"), contents, 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(exchange, "done"), nil, 0o600)
}

// WriteBeforePrompt waits until the worker starts, then writes through the old
// descriptor before allowing the worker to read its prompt.
func (f *DisplacedFile) WriteBeforePrompt() {
	f.t.Helper()
	f.awaitWorker("ready")
	archived := filepath.Join(f.archive, "0")
	if got := readRecoveryFixture(f.t, archived); got != recoveryOriginal {
		f.t.Fatalf("the archive just before the editor writes contains %q, want %q", got, recoveryOriginal)
	}
	if _, err := f.writer.WriteAt([]byte(recoveryLate), 0); err != nil {
		f.t.Fatal(err)
	}
	if err := f.writer.Sync(); err != nil {
		f.t.Fatal(err)
	}
	for path, want := range map[string]string{archived: recoveryLate, f.live: recoveryReplayed} {
		if got := readRecoveryFixture(f.t, path); got != want {
			f.t.Fatalf("%s just before the worker reads its prompt contains %q, want %q", path, got, want)
		}
	}
	writeRecoveryFixture(f.t, filepath.Join(f.Exchange, "release"), "")
}

// CheckPrompt checks the prompt and file observations from that worker process.
func (f *DisplacedFile) CheckPrompt(original string) string {
	f.t.Helper()
	f.awaitWorker("done")
	if got := strings.TrimSuffix(readRecoveryFixture(f.t, filepath.Join(f.Exchange, "cwd")), "\n"); got != filepath.Dir(f.live) {
		f.t.Fatalf("the worker started in %q, want %s", got, filepath.Dir(f.live))
	}
	prompt := readRecoveryFixture(f.t, filepath.Join(f.Exchange, "prompt"))
	if !strings.HasPrefix(prompt, original) {
		f.t.Fatalf("the prompt begins %q, want the original prompt %q", prompt, original)
	}
	path, err := os.ReadFile(filepath.Join(f.Exchange, "archive"))
	if os.IsNotExist(err) {
		f.t.Fatalf("the worker's prompt gave it no path to the only copy of the late write in %s. Prompt: %q", f.archive, prompt)
	}
	if err != nil || string(path) != f.archive+"\n" {
		f.t.Fatalf("the worker found archive %q (%v), want %s", path, err, f.archive)
	}
	if got := readRecoveryFixture(f.t, filepath.Join(f.Exchange, "bytes")); got != recoveryLate {
		f.t.Fatalf("the worker opened the archive and read %q, want %q", got, recoveryLate)
	}
	return prompt
}

func (f *DisplacedFile) awaitWorker(step string) {
	f.t.Helper()
	path := filepath.Join(f.Exchange, step)
	testwait.WithinPolling(f.t, 10*time.Second, testwait.Poll, "the worker to mark "+path, func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

func writeRecoveryFixture(t testing.TB, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readRecoveryFixture(t testing.TB, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
