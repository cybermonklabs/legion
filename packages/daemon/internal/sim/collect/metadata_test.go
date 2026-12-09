package collect

import (
	"bytes"
	"context"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// A collection stopped as it wrote collect.json or raw.json, the collector's records of the
// directory, leaves the write under a part name beside the whole record the directory held. A
// resume removes these top-level parts of the collector's records, reuses every input the
// directory holds whole, and names the commits that wrote the directory, in order, in both
// records: each commit a collection of the directory ran from, and no commit between them in the
// collector's history. A second resume by the same commit names it no second time. A part under
// the collector's own records (collectRecordDirs), such as a cut git record's, is not this
// test's: the resume's scan passes over those directories, and the collection removes them when
// it finishes (dropRecords).
func TestAResumeRecoversCollectorMetadataPartFiles(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatalf("the collection: %v", err)
	}
	// Each collector is the commit one collection of the directory ran from.
	first, second, third := fixture.cfg.Collector, strings.Repeat("c", 40), strings.Repeat("d", 40)
	cfg := fixture.cfg
	cfg.Resume = true
	cfg.Collector = second
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the resume by the second collector: %v", err)
	}
	earlier := []string{first, second}
	requireMarkerCollectors(t, out, second, earlier)
	requireManifestCollectors(t, out, second, earlier)
	before := rawFiles(t, out)
	files := rawManifest(t, out).Files

	// The third collector's writes of both records, each stopped in the middle of a line: the
	// part holds the start of a record, and the whole record stands beside it.
	for i, name := range []string{collectMarkerFile, raw.RawManifestFile} {
		writeRaw(t, out, name+"."+strconv.Itoa(4242+i)+partSuffix, before[name][:len(before[name])/2])
	}

	mark := fixture.mark()
	cfg.Collector = third
	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("the resume of the directory holding the parts: %v", err)
	}
	if parts := partsIn(t, out); len(parts) > 0 {
		t.Errorf("the resume left the parts %v, which a stop cut", parts)
	}
	for _, sent := range fixture.since(mark) {
		if name := answeredFile(sent); name != "" {
			if _, held := before[name]; held {
				t.Errorf("the resume read %s?%s again, whose answer the directory held whole as %s", sent.path,
					sent.query, name)
			}
		}
	}
	if collected.Reused == 0 {
		t.Error("the resume reused no file of the directory")
	}
	after := rawFiles(t, out)
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if _, held := before[name]; !held {
			t.Errorf("the resume left %s, which the directory did not hold before the stops", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if name != collectMarkerFile && name != raw.RawManifestFile && !bytes.Equal(after[name], before[name]) {
			t.Errorf("the resume changed %s, which the directory held whole", name)
		}
	}
	if got := rawManifest(t, out).Files; !maps.Equal(got, files) {
		t.Errorf("the resume's %s names the files %v, want %v, the files the directory held", raw.RawManifestFile,
			slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(files)))
	}
	wrote := []string{first, second, third}
	requireMarkerCollectors(t, out, third, wrote)
	requireManifestCollectors(t, out, third, wrote)

	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatalf("the second resume by the third collector: %v", err)
	}
	requireMarkerCollectors(t, out, third, wrote)
	requireManifestCollectors(t, out, third, wrote)
	if !maps.EqualFunc(rawFiles(t, out), after, bytes.Equal) {
		t.Errorf("the second resume by %s changed the directory the first one left", third)
	}
}

// requireMarkerCollectors fails unless the directory's marker names last as the collector that
// wrote the directory last, and wrote as every collector that wrote it, in order: none where one
// collector alone wrote it.
func requireMarkerCollectors(t *testing.T, dir, last string, wrote []string) {
	t.Helper()
	held, marked, err := readMarker(dir)
	if err != nil || !marked {
		t.Fatalf("read %s (held: %t): %v", collectMarkerFile, marked, err)
	}
	if held.Collector != last || !slices.Equal(held.Collectors, wrote) {
		t.Errorf("%s names the collector %s and the collectors %v, want %s and %v", collectMarkerFile,
			held.Collector, held.Collectors, last, wrote)
	}
}

// requireManifestCollectors is requireMarkerCollectors of the directory's manifest.
func requireManifestCollectors(t *testing.T, dir, last string, wrote []string) {
	t.Helper()
	manifest := rawManifest(t, dir)
	if manifest.Collector != last || !slices.Equal(manifest.Collectors, wrote) {
		t.Errorf("%s names the collector %s and the collectors %v, want %s and %v", raw.RawManifestFile,
			manifest.Collector, manifest.Collectors, last, wrote)
	}
}

// partsIn is each file of the directory under a part name, by its slash-separated name from the
// directory, in the order of the walk. It reads no file's bytes.
func partsIn(t *testing.T, dir string) []string {
	t.Helper()
	var parts []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), partSuffix) {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		parts = append(parts, filepath.ToSlash(name))
		return nil
	})
	if err != nil {
		t.Fatalf("list the parts of %s: %v", dir, err)
	}
	return parts
}
