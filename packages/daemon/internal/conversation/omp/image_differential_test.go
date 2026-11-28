//go:build ompimagediff && linux

package omp

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type imageDiffCase struct {
	Name, Format, MIME, Data string
	URI                      *string
	Damaged                  bool
}

// TestPinnedOMPImageDifferential is not part of CI. Set OMP_IMAGE_ARCHIVE to
// the .omp-pin Linux x64 release archive, OMP_IMAGE_SOURCE to that tag's
// checkout and OMP_IMAGE_RESULTS to a private output TSV. It needs uv to run
// the fixture generator with pinned Pillow codecs. It never uses a provider.
func TestPinnedOMPImageDifferential(t *testing.T) {
	archive, source, results := os.Getenv("OMP_IMAGE_ARCHIVE"), os.Getenv("OMP_IMAGE_SOURCE"), os.Getenv("OMP_IMAGE_RESULTS")
	if archive == "" || source == "" || results == "" {
		t.Fatal("set OMP_IMAGE_ARCHIVE, OMP_IMAGE_SOURCE and OMP_IMAGE_RESULTS")
	}
	dir := t.TempDir()
	binary := differentialBinary(t, archive, source, dir)
	casesPath := filepath.Join(dir, "cases.json")
	imageDiffCommand(t, "uv", "run", "--no-project", "--with", "pillow==12.0.0", "--with", "pillow-heif==1.1.1", "python", "testdata/image-differential/cases.py", casesPath)
	var cases []imageDiffCase
	readImageDiffJSON(t, casesPath, &cases)

	pinPath := filepath.Join(dir, "pin.json")
	cmd := exec.CommandContext(t.Context(), binary, "testdata/image-differential/pin.ts", source, casesPath, pinPath)
	cmd.Env = append(cmd.Environ(), "BUN_BE_BUN=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run pinned Bun image check: %v\n%s", err, output)
	}
	var pin map[string]string
	readImageDiffJSON(t, pinPath, &pin)
	if len(pin) != len(cases) {
		t.Fatalf("pinned Bun reported %d cases, want %d", len(pin), len(cases))
	}
	pathFilter := os.Getenv("OMP_IMAGE_CASE_PREFIX") // For isolated negative controls.
	if pathFilter == "" {
		formatCount := make(map[string]int)
		for _, row := range cases {
			formatCount[row.Format]++
		}
		for _, format := range []string{"jpeg", "png", "gif", "webp", "bmp", "tiff", "heic", "avif"} {
			if formatCount[format] < 500 {
				t.Fatalf("%s cases = %d, want at least 500", format, formatCount[format])
			}
		}
	}
	out, err := os.OpenFile(results, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	tsv := csv.NewWriter(out)
	tsv.Comma = '\t'
	if err := tsv.Write([]string{"case", "format", "class", "pinned Bun", "Go reader"}); err != nil {
		t.Fatal(err)
	}
	var selected, unexpected int
	counts := make(map[string]map[string]int)
	for _, row := range cases {
		if !strings.HasPrefix(row.Name, pathFilter) {
			continue
		}
		selected++
		want, ok := pin[row.Name]
		if !ok {
			t.Fatalf("pinned Bun did not report case %q", row.Name)
		}
		var got string
		if row.Name == "png-pixel-memory" {
			got = imageDiffCheckMemory(t, row)
		} else if row.URI != nil {
			got = imageURIOmission(*row.URI)
		} else if reason := inlineImageFailure(row.MIME, row.Data); reason != "" {
			got = imageOmission(row.MIME, reason)
		}
		class := imageDiffClass(row, want, got)
		if counts[row.Format] == nil {
			counts[row.Format] = make(map[string]int)
		}
		counts[row.Format][class]++
		if class == "unexpected" {
			unexpected++
		}
		if err := tsv.Write([]string{row.Name, row.Format, class, imageDiffVerdict(want), imageDiffVerdict(got)}); err != nil {
			t.Fatal(err)
		}
	}
	tsv.Flush()
	if err := tsv.Error(); err != nil {
		t.Fatal(err)
	}
	formats := make([]string, 0, len(counts))
	for format := range counts {
		formats = append(formats, format)
	}
	slices.Sort(formats)
	for _, format := range formats {
		noted, mismatches := 0, 0
		for class, n := range counts[format] {
			if class != "both-keep" && class != "same-note" {
				mismatches += n
			}
			if class == "same-note" || class == "damaged-decoder-reason" {
				noted += n
			}
		}
		t.Logf("%s both note=%d differences=%d %v", format, noted, mismatches, counts[format])
	}
	t.Logf("%d cases, %d unexpected differences; see %s", selected, unexpected, results)
	if selected == 0 || unexpected != 0 {
		t.Fail()
	}
}

func imageDiffClass(row imageDiffCase, want, got string) string {
	switch {
	case want == got && want == "":
		return "both-keep"
	case want == got:
		return "same-note"
	case row.Damaged && strings.Contains(got, " data (Image: ") &&
		(row.Format == "jpeg" || row.Format == "png" || row.Format == "gif"):
		if want == "" {
			return "damaged-bun-keeps"
		}
		if !strings.Contains(want, "exceeds maxPixels") && !strings.Contains(got, "exceeds maxPixels") {
			return "damaged-decoder-reason"
		}
	case row.Damaged && want == imageOmission(row.MIME, imageDecodeFailed) && got == "" && row.Format == "webp":
		body, err := base64.StdEncoding.DecodeString(row.Data)
		if err == nil {
			width, height, _ := webpSize(body)
			if width != 0 && height != 0 && !overImagePixelLimit(width, height) {
				return "damaged-valid-header"
			}
		}
	}
	return "unexpected"
}

func imageDiffVerdict(note string) string {
	if note == "" {
		return "keep"
	}
	return note
}

func imageDiffCheckMemory(t *testing.T, row imageDiffCase) string {
	t.Helper()
	body, err := base64.StdEncoding.DecodeString(row.Data)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	reason := imageBytesFailure(row.MIME, body)
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("oversized PNG: %d bytes allocated, reason %q", allocated, reason)
	if allocated > 1<<20 || reason != imageOverMaxPixels {
		t.Errorf("oversized PNG should refuse from the header with at most 1 MiB allocated")
	}
	if reason != "" {
		return imageOmission(row.MIME, reason)
	}
	return ""
}

func imageDiffCommand(t *testing.T, program string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), program, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", program, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func readImageDiffJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, value); err != nil {
		t.Fatal(err)
	}
}

func differentialBinary(t *testing.T, archive, source, dir string) string {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..", "..")
	pin, err := os.ReadFile(filepath.Join(root, ".omp-pin"))
	if err != nil {
		t.Fatal(err)
	}
	_, version, ok := strings.Cut(strings.TrimSpace(string(pin)), "@")
	if !ok || version == "" {
		t.Fatal(".omp-pin has no version")
	}
	tag := "v" + version
	head := imageDiffCommand(t, "git", "-C", source, "rev-parse", "HEAD")
	if tagged := imageDiffCommand(t, "git", "-C", source, "rev-parse", tag+"^{commit}"); head != tagged {
		t.Fatalf("pin source is at %s, want %s (%s)", head, tagged, tag)
	}
	imageDiffCommand(t, "git", "-C", source, "diff", "--quiet", "HEAD", "--", "packages")
	dockerfile, err := os.ReadFile(filepath.Join(root, "packages/daemon/docker/worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(dockerfile), "\nARG OMP_SHA256=")
	expected, _, _ := strings.Cut(after, "\n")
	if !ok || len(expected) != 64 {
		t.Fatal("worker.Dockerfile has no pinned OMP archive digest")
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	if actual := fmt.Sprintf("%x", hash.Sum(nil)); actual != expected {
		t.Fatalf("OMP archive SHA-256 = %s, want %s", actual, expected)
	}
	t.Logf("pin %s source %s archive SHA-256 %s", tag, head, expected)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	entries := tar.NewReader(compressed)
	for {
		entry, err := entries.Next()
		if err != nil {
			t.Fatalf("find pinned omp binary in archive: %v", err)
		}
		if entry.Typeflag == tar.TypeReg && entry.Name == "omp-"+tag+"-linux-x64/bin/omp" {
			path := filepath.Join(dir, "omp")
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
			if err != nil {
				t.Fatal(err)
			}
			_, copyErr := io.Copy(file, entries)
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			if copyErr != nil {
				t.Fatal(copyErr)
			}
			return path
		}
	}
}
