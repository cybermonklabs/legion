package collect

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The project's log export holds a directory a day, an hour of that day a gzipped file of lines
// under it, and beside the days a manifest a day, whose line of each hour is the hour's sha256,
// its path from the export's root and the rows it holds. A collection of such an export reads
// every hour of every day and holds each file to the digest its own day's manifest gives it: the
// first hour of every day bears one file name, so a check by file name alone would check
// nothing, and an hour no manifest names under a day the manifests cover did not arrive with the
// export. A manifest of sha256sum's own, beside the files it names, holds them just as well.
func TestTheCollectorHoldsEachGatheredFileToItsManifest(t *testing.T) {
	t.Parallel()
	const (
		day1 = "2001-03-05"
		day2 = "2001-03-06"
	)
	// slotTaken is one line of the daemon the export's hour holds, at the minute of the day,
	// and booted the `legion daemon started` line the window's part stands at, which every
	// window's record holds and its reader rests the part on.
	slotTaken := func(day, minute string) string {
		return fmt.Sprintf(`{"time":"%sT%sZ","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			day, minute) + "\n"
	}
	booted := func(day, minute string) string {
		return fmt.Sprintf(`{"time":"%sT%sZ","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
			day, minute) + "\n"
	}
	// gathered is the export both days arrived whole in: the first hour of each day, each with
	// a line of its own and the first with the boot line too, under the name every day's first
	// hour bears.
	gathered := func() []gatheredFile {
		return []gatheredFile{
			{day: day1, name: "00.jsonl.gz", lines: booted(day1, "00:10:00") + slotTaken(day1, "00:30:00")},
			{day: day2, name: "00.jsonl.gz", lines: slotTaken(day2, "00:30:00")},
		}
	}
	// beside is what an operator gathered with a manifest of sha256sum's own beside the files:
	// two files of the export's root, the second named with sha256sum's star.
	beside := func() []gatheredFile {
		return []gatheredFile{
			{name: "daemon-1.jsonl.gz", lines: booted(day1, "00:10:00") + slotTaken(day1, "00:40:00")},
			{name: "daemon-2.jsonl.gz", lines: slotTaken(day1, "00:50:00"), star: true},
		}
	}
	for _, row := range []struct {
		name string
		// files, where set, is what the operator gathered in place of the two days.
		files []gatheredFile
		// extra is each file the export holds beside those the manifests name.
		extra []gatheredFile
		// change, where set, rewrites a file of the export after its manifests were written.
		change func(t *testing.T, export string)
		// lines is how many of the daemon's lines the window holds where the export is read, and
		// refuses what the collection's refusal of it names.
		lines   int
		refuses []string
	}{
		{
			name:  "every hour of every day the manifests name is read",
			lines: 3,
		},
		{
			name: "an hour whose bytes are not the ones its day's manifest gives",
			change: func(t *testing.T, export string) {
				t.Helper()
				writeGathered(t, filepath.Join(export, day2, "00.jsonl.gz"), slotTaken(day2, "00:31:00"))
			},
			refuses: []string{filepath.Join(day2, "00.jsonl.gz"), "did not arrive whole"},
		},
		{
			name:    "an hour no manifest names under a day the manifests cover",
			extra:   []gatheredFile{{day: day1, name: "01.jsonl.gz", lines: slotTaken(day1, "01:30:00"), unnamed: true}},
			refuses: []string{filepath.Join(day1, "01.jsonl.gz"), "no manifest names"},
		},
		{
			name:  "the files of a manifest sha256sum wrote beside them",
			files: beside(),
			lines: 3,
		},
		{
			name:  "a file of such a manifest whose bytes are not the ones it gives",
			files: beside(),
			change: func(t *testing.T, export string) {
				t.Helper()
				writeGathered(t, filepath.Join(export, "daemon-2.jsonl.gz"), slotTaken(day1, "00:51:00"))
			},
			refuses: []string{"daemon-2.jsonl.gz", "did not arrive whole"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			fixture := newFixture(t, out)
			files := row.files
			if files == nil {
				files = gathered()
			}
			export, manifests := writeExport(t, append(files, row.extra...))
			if row.change != nil {
				row.change(t, export)
			}
			fixture.cfg.From, fixture.cfg.To = at(t, day1+"T00:00:00Z"), at(t, day2+"T01:00:00Z")
			fixture.cfg.Parts = []raw.RawPart{{Start: fixture.cfg.From, Release: "legion-v20.42.5",
				Commit: strings.Repeat("a", 40), Rule: "legion-v20.42.5"}}
			fixture.cfg.Logs, fixture.cfg.Manifests = []string{export}, manifests
			// What this test reads is the export; the repository of the window's issue is not it.
			fixture.cfg.SkipRepositories = []string{"acme/repo-1"}
			collected, err := Collect(context.Background(), fixture.cfg)
			if len(row.refuses) > 0 {
				if err == nil {
					t.Fatalf("Collect read the export whole, want a refusal naming %s", strings.Join(row.refuses, " and "))
				}
				for _, want := range row.refuses {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("Collect refused the export with %q, want its refusal to name %s", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if collected.LogLines != row.lines {
				t.Errorf("the window holds %d of the daemon's lines, want the %d the export's hours hold",
					collected.LogLines, row.lines)
			}
		})
	}
}

// gatheredFile is one file an operator gathered: the day directory of a log export it lies under
// (none for a file beside its manifest, as sha256sum's own lines name them), its file name, the
// lines it holds, whether its manifest leaves it out, and whether that manifest names it with
// sha256sum's star for a file read as bytes.
type gatheredFile struct {
	day, name, lines string
	unnamed, star    bool
}

// writeExport writes the files as a log export lays them out under a new directory: a directory
// each day, each hour a gzipped file under its day, and beside the days a manifest a day, whose
// line of each hour is the hour's sha256, its path from the export's root and the rows it holds.
// A file of no day lies in the export's root, and the one manifest of those is sha256sum's own
// lines, the digest and the name. It answers the export's directory and each manifest it wrote.
func writeExport(t *testing.T, files []gatheredFile) (string, []string) {
	t.Helper()
	export := filepath.Join(t.TempDir(), "logs")
	var days []string
	named := map[string][]string{}
	for _, file := range files {
		digest := writeGathered(t, filepath.Join(export, file.day, file.name), file.lines)
		if !slices.Contains(days, file.day) {
			days = append(days, file.day)
		}
		if file.unnamed {
			continue
		}
		line := fmt.Sprintf("%s  %s/%s  rows=%d", digest, file.day, file.name, strings.Count(file.lines, "\n"))
		if file.day == "" {
			line = fmt.Sprintf("%s  %s", digest, file.name)
			if file.star {
				line = fmt.Sprintf("%s *%s", digest, file.name)
			}
		}
		named[file.day] = append(named[file.day], line)
	}
	manifests := make([]string, 0, len(days))
	for _, day := range days {
		manifest := filepath.Join(export, "SHA256SUMS")
		if day != "" {
			manifest = filepath.Join(export, "manifest-"+day+".sha256")
		}
		if err := os.WriteFile(manifest, []byte(strings.Join(named[day], "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write the manifest %s: %v", manifest, err)
		}
		manifests = append(manifests, manifest)
	}
	return export, manifests
}

// writeGathered writes one file an operator gathered: its lines, gzipped, as a log export holds
// them. It answers the file's sha256, which its manifest gives.
func writeGathered(t *testing.T, file, lines string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("make the directory of %s: %v", file, err)
	}
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	if _, err := writer.Write([]byte(lines)); err != nil {
		t.Fatalf("compress %s: %v", file, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("compress %s: %v", file, err)
	}
	if err := os.WriteFile(file, zipped.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
	digest := sha256.Sum256(zipped.Bytes())
	return hex.EncodeToString(digest[:])
}
