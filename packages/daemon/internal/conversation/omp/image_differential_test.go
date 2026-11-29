//go:build ompimagediff && linux

package omp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

type imageDiffCase struct {
	Name, Format, MIME, Data string
	URI                      *string
	Damaged, Large           bool
}

// TestPinnedOMPImageDifferential is not part of CI. Set OMP_IMAGE_ARCHIVE to
// the .omp-pin Linux x64 release archive, OMP_IMAGE_SOURCE to that tag's
// checkout and OMP_IMAGE_RESULTS to a private output TSV. It needs uv to run
// the fixture generator with pinned Pillow codecs. It never uses a provider.
// OMP_IMAGE_SMALL=1 leaves out every case whose generation or decode allocates
// more than about 64 MiB. OMP_IMAGE_PIN_NO_PIXEL_LIMIT=1 makes the pin side
// skip Bun's pixel limit, a negative control.
func TestPinnedOMPImageDifferential(t *testing.T) {
	archive, source, results := os.Getenv("OMP_IMAGE_ARCHIVE"), os.Getenv("OMP_IMAGE_SOURCE"), os.Getenv("OMP_IMAGE_RESULTS")
	if archive == "" || source == "" || results == "" {
		t.Fatal("set OMP_IMAGE_ARCHIVE, OMP_IMAGE_SOURCE and OMP_IMAGE_RESULTS")
	}
	dir := t.TempDir()
	binary := differentialBinary(t, archive, source, dir)
	casesPath := filepath.Join(dir, "cases.json")
	generate := []string{"run", "--no-project", "--with", "pillow==12.0.0", "--with", "pillow-heif==1.1.1", "python", "testdata/image-differential/cases.py", casesPath}
	if os.Getenv("OMP_IMAGE_SMALL") == "1" {
		generate = append(generate, "--small")
	}
	imageDiffCommand(t, "uv", generate...)
	var cases []imageDiffCase
	readImageDiffJSON(t, casesPath, &cases)
	large := 0
	for _, row := range cases {
		if row.Large {
			large++
		}
	}
	t.Logf("%d cases, %d of them large; small: %t; pin side skips its pixel limit: %t", len(cases), large,
		os.Getenv("OMP_IMAGE_SMALL") == "1", os.Getenv("OMP_IMAGE_PIN_NO_PIXEL_LIMIT") == "1")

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
	distinct := imageDiffDistinctInputs(cases)
	pathFilter := os.Getenv("OMP_IMAGE_CASE_PREFIX") // For isolated negative controls.
	if pathFilter == "" {
		for _, format := range []string{"jpeg", "png", "gif", "webp", "bmp", "tiff", "heic", "avif"} {
			if n := distinct[format]; n < 500 {
				t.Fatalf("%s cases with distinct bytes = %d, want at least 500", format, n)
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
	if err := tsv.Write([]string{"case", "format", "class", "pinned Bun", "Go reader", "reader bytes allocated", "header bound"}); err != nil {
		t.Fatal(err)
	}
	var selected, unexpected int
	var largest uint64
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
		var refusal error
		input := len(row.Data)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if row.URI != nil {
			input = len(*row.URI)
			got, refusal = imageURIOmission(*row.URI)
		} else {
			var reason string
			if reason, refusal = inlineImageFailure(row.MIME, row.Data); reason != "" {
				got = imageOmission(row.MIME, reason)
			}
		}
		runtime.ReadMemStats(&after)
		// The memory reading less the decoded bytes of the input, which the check allocates first.
		allocated := (after.TotalAlloc - before.TotalAlloc) - min(after.TotalAlloc-before.TotalAlloc, uint64(base64.StdEncoding.DecodedLen(input)))
		largest = max(largest, allocated)
		bound := imageDiffBound(row)
		class := imageDiffClass(row, want, got, refusal)
		switch {
		case allocated > maxImageDecodeBytes:
			class = "decode-over-budget"
		case bound != 0 && allocated > bound:
			class = "allocation-over-bound"
		}
		if counts[row.Format] == nil {
			counts[row.Format] = make(map[string]int)
		}
		counts[row.Format][class]++
		switch class {
		case "both-keep", "same-note":
		default:
			t.Logf("difference: %s %s %s", row.Format, class, row.Name)
		}
		if class == "unexpected" || class == "decode-over-budget" || class == "allocation-over-bound" {
			unexpected++
		}
		verdict := imageDiffVerdict(got)
		if refusal != nil {
			verdict = "refused: " + refusal.Error()
		}
		if err := tsv.Write([]string{row.Name, row.Format, class, imageDiffVerdict(want), verdict,
			strconv.FormatUint(allocated, 10), strconv.FormatUint(bound, 10)}); err != nil {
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
		noted, differences := 0, 0
		for class, n := range counts[format] {
			if class != "both-keep" && class != "same-note" {
				differences += n
			}
			if class == "same-note" || class == "damaged-decoder-reason" {
				noted += n
			}
		}
		t.Logf("%s distinct=%d both-keep=%d both-note=%d budget-refusals=%d differences=%d %v", format, distinct[format],
			counts[format]["both-keep"], noted, counts[format]["budget-refusal"], differences, counts[format])
	}
	t.Logf("%d cases, %d unexpected differences, largest reader allocation %d bytes; see %s", selected, unexpected, largest, results)
	if selected == 0 || unexpected != 0 {
		t.Fail()
	}
}

// imageDiffClass classes a case by the pin's verdict, want, and the reader's, got or refusal.
// The pin has no decode budget: the reader's budget refusal stands only for a header bound over
// it, named in a conversation.ErrUnknownFormat refusal, and never where the pin gives its
// pixel-limit note. A disagreement on the pixel limit is never a decoder difference.
func imageDiffClass(row imageDiffCase, want, got string, refusal error) string {
	var budget *imageBudgetError
	if errors.As(refusal, &budget) {
		if errors.Is(refusal, conversation.ErrUnknownFormat) && budget.bound > maxImageDecodeBytes &&
			strings.Contains(refusal.Error(), strconv.FormatUint(budget.bound, 10)) && !strings.Contains(want, "exceeds maxPixels") {
			return "budget-refusal"
		}
		return "unexpected"
	}
	if refusal != nil {
		return "unexpected"
	}
	switch {
	case want == got && want == "":
		return "both-keep"
	case want == got:
		return "same-note"
	case strings.Contains(want, "exceeds maxPixels") || strings.Contains(got, "exceeds maxPixels"):
		return "unexpected"
	case row.Damaged && strings.Contains(got, " data (Image: ") &&
		(row.Format == "jpeg" || row.Format == "png" || row.Format == "gif"):
		if want == "" {
			return "damaged-bun-keeps"
		}
		return "damaged-decoder-reason"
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

// imageDiffDistinctInputs counts, for each format, the inline cases with distinct bytes: copies
// of the same bytes, which the pin's verdict cache keys alike, count once.
func imageDiffDistinctInputs(cases []imageDiffCase) map[string]int {
	seen := make(map[[2]string]bool)
	counts := make(map[string]int)
	for _, row := range cases {
		if key := [2]string{row.Format, row.Data}; row.URI == nil && !seen[key] {
			seen[key] = true
			counts[row.Format]++
		}
	}
	return counts
}

func TestImageDiffDistinctInputsCountsBytesOnce(t *testing.T) {
	uri := "data:image/png;base64,AAAA"
	cases := []imageDiffCase{
		{Format: "png", MIME: "image/png", Data: "AAAA"}, {Format: "png", MIME: "image/gif", Data: "AAAA"},
		{Format: "png", MIME: "image/png", Data: "AAAB"}, {Format: "gif", MIME: "image/gif", Data: "AAAA"},
		{Format: "uri", URI: &uri},
	}
	if got, want := imageDiffDistinctInputs(cases), map[string]int{"png": 2, "gif": 1}; !reflect.DeepEqual(got, want) {
		t.Errorf("distinct inputs = %v, want %v", got, want)
	}
}

// imageDiffBound is the header bound of the bytes Go's decoder allocates for an inline PNG,
// JPEG or GIF the reader may decode, or 0 for any other case.
func imageDiffBound(row imageDiffCase) uint64 {
	if row.URI != nil {
		return 0
	}
	body, err := base64.StdEncoding.DecodeString(row.Data)
	if err != nil {
		return 0
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		return 0
	}
	width, height := uint64(cfg.Width), uint64(cfg.Height)
	switch format {
	case "png":
		return pngDecodeBound(body, width, height)
	case "jpeg":
		return jpegDecodeBound(body, width, height)
	case "gif":
		return gifDecodeBound(width, height)
	}
	return 0
}

// The classifier never passes a disagreement on the pixel limit or the budget as a decoder
// difference: not for a damaged image the pin keeps, nor one both note.
func TestImageDiffClass(t *testing.T) {
	png := func(damaged bool) imageDiffCase {
		return imageDiffCase{Name: "case", Format: "png", MIME: "image/png", Damaged: damaged}
	}
	tooLarge, failed := imageOmission("image/png", imageOverMaxPixels), imageOmission("image/png", imageDecodeFailed)
	decoder := imageOmission("image/png", "Image: png: invalid format: not enough pixel data")
	over := &imageBudgetError{mime: "image/png", bound: maxImageDecodeBytes + 1}
	for _, tc := range []struct {
		name      string
		row       imageDiffCase
		want, got string
		refusal   error
		class     string
	}{
		{"both keep", png(false), "", "", nil, "both-keep"},
		{"same note", png(false), tooLarge, tooLarge, nil, "same-note"},
		{"damaged, the pin keeps", png(true), "", decoder, nil, "damaged-bun-keeps"},
		{"damaged, both note", png(true), failed, decoder, nil, "damaged-decoder-reason"},
		{"damaged, the pin keeps, the reader at the pixel limit", png(true), "", tooLarge, nil, "unexpected"},
		{"damaged, the pin at the pixel limit", png(true), tooLarge, decoder, nil, "unexpected"},
		{"intact, the reader notes", png(false), "", decoder, nil, "unexpected"},
		{"budget refusal", png(false), "", "", over, "budget-refusal"},
		{"budget refusal where the pin is at the pixel limit", png(false), tooLarge, "", over, "unexpected"},
		{"budget refusal within the budget", png(false), "", "", &imageBudgetError{mime: "image/png", bound: maxImageDecodeBytes}, "unexpected"},
		{"another error", png(false), "", "", errors.New("plum"), "unexpected"},
	} {
		if class := imageDiffClass(tc.row, tc.want, tc.got, tc.refusal); class != tc.class {
			t.Errorf("%s: class = %q, want %q", tc.name, class, tc.class)
		}
	}
}

func imageDiffVerdict(note string) string {
	if note == "" {
		return "keep"
	}
	return note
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
