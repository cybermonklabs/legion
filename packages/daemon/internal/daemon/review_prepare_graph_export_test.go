package daemon

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// TestExportReviewPrepareHistory writes the review-prepare proof's history, with the seed and the two
// case heads the proof writes, and exports its commit graph and each planned side branch to
// LEGION_GO_JOB_ARTIFACTS, so the reviewer walk can be replayed on it off the cluster.
func TestExportReviewPrepareHistory(t *testing.T) {
	out := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if out == "" {
		t.Skip("LEGION_GO_JOB_ARTIFACTS names no directory")
	}
	work := t.TempDir()
	home := filepath.Join(work, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	git, env := fixturegit.CompiledGit(t), fixtureenv.Isolated(home)
	history, err := newReviewHistory(productionReviewHistory, 1_856_310)
	if err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(work, "history.git")
	heads := []string{"refs/heads/case-1", "refs/heads/case-2"}
	if err := history.importInto(git, env, bare, filepath.Join(work, "marks"), heads); err != nil {
		t.Fatal(err)
	}
	tip, err := reviewHistoryGit(git, env, "--git-dir="+bare, "rev-parse", "main", heads[0], heads[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "tips.txt"), []byte(tip+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sides, err := os.Create(filepath.Join(out, "sides.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(sides, "order\tlength\tmerges\tage")
	for i, s := range history.sides {
		fmt.Fprintf(sides, "%d\t%d\t%d\t%d\n", i, s.length, s.merges, s.age)
	}
	if err := sides.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(out, "graph.txt.gz"))
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	cmd := exec.Command(git, "--git-dir="+bare, "rev-list", "--parents", "--all")
	cmd.Env = env
	cmd.Stdout = bufio.NewWriterSize(z, 1<<20)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Stdout.(*bufio.Writer).Flush(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("tips (main, case-1, case-2):\n%s", tip)
}
