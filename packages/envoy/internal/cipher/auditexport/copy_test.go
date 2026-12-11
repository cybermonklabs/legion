package auditexport_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"testing/iotest"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// The ids and digests of the copy's fixture rows, each in the form its evidence member requires.
const (
	copyGrant       = "00000000-0000-4000-8000-000000000002"
	copyRequest     = "00000000-0000-4000-8000-000000000003"
	copyIncarnation = "00000000-0000-4000-8000-000000000004"
	copyHex         = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	copyDigest      = "sha256:" + copyHex
)

// copyGrantEvidence is a judged grant's judge_evidence: one name the judge decided, of a target
// kind, and one the session got at once, of none.
func copyGrantEvidence() audit.GrantEvidence {
	return audit.GrantEvidence{Version: 1, GrantID: copyGrant, RequestID: copyRequest,
		Policy: audit.PolicyIdentity{Revision: "42", SnapshotDigest: copyDigest, ProfileGeneration: "3", ProfileFileDigest: copyHex,
			ConfigurationDigest: copyDigest, DescriptorVersion: 1},
		ScopeDigest: copyHex, IssueKey: "ACME-1", Model: "acme-model-1", PromptDigest: copyDigest, Names: []audit.NameEvidence{
			{Name: "ACME_GITHUB_READ", DecidedBy: audit.DecidedByJudge, Delivery: audit.DeliveryAirlock, Fingerprint: copyHex,
				TargetKind: "github-repository", TargetResources: audit.TargetResources{"acme/app"}},
			{Name: "DATADOG_DISPATCH_RUM_READ", DecidedBy: audit.DecidedByAutomatic, Delivery: audit.DeliveryReleased},
		}}
}

// jsonValue is v as encoding/json writes it, as a fixture value: an object, an array, a number, a
// string, a bool or nil.
func jsonValue(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	return fixtureValue(decoded)
}

func fixtureValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		members := object{}
		for key, value := range v {
			members = append(members, member{key, fixtureValue(value)})
		}
		return members
	case []any:
		items := array{}
		for _, item := range v {
			items = append(items, fixtureValue(item))
		}
		return items
	case json.Number:
		return number(v)
	default:
		return v
	}
}

// copyExport is a real archive the batch writer exported to the package's GCS stand, and a copy
// of it: each object's bytes alone at its key, as `gcloud storage cp` writes them under a
// directory, with no content type and no metadata.
type copyExport struct {
	bucket  *gcstest.GCS
	archive *auditexport.Archive
	// inline holds four inline rows: a judged grant's request.granted, its request.judged and its
	// release's grant.used, and a row of no evidence kind. fragmented holds a request.granted row
	// whose record is a manifest, with three fragments, and an inline grant.used. formless holds a
	// grant.used row of no request, outside its form, and a row of no evidence kind.
	inline, fragmented, formless auditexport.IndexSummary
	large                        audit.Cursor
	// files is the copy, and keys each object's key in the order a flat listing names them.
	files fstest.MapFS
	keys  []string
	// want is the evidence of each evidence row of inline and fragmented, as the producer wrote it.
	want map[audit.Cursor]audit.RowEvidence
}

func exportForCopy(t *testing.T) copyExport {
	t.Helper()
	archive, bucket := newArchive(t)
	grant := copyGrantEvidence()
	granted := object{{"policy_revision", "42"}, {"scope_digest", copyHex}, {"judge_evidence", jsonValue(t, grant)}}
	judged := object{{"applied", true}, {"model", "acme-model-1"}, {"reason", "within ACME-1"},
		{"calls", array{object{{"key", "ACME_GITHUB_READ"}, {"verdict", "granted"}, {"reason", "within ACME-1"}}}}}
	used := object{{"airlock", true}, {"incarnation", copyIncarnation}, {"names", array{"ACME_GITHUB_READ"}}, {"reason", "routine release"},
		{"values", array{object{{"name", "DATADOG_DISPATCH_RUM_READ"}, {"value_version", "2"}}}}}
	row := func(c audit.Cursor, kind string, detail object) fixture {
		return fixture{cursor: c, at: testAt, kind: kind, detail: detail, facts: absent{}, request: copyRequest, grant: copyGrant}
	}
	plain := func(c audit.Cursor) fixture {
		return fixture{cursor: c, at: testAt, kind: "legacy.kind", detail: object{{"note", "no evidence"}}, facts: absent{}}
	}
	// The grant's reason makes its row longer than an inline record can hold.
	large := row(xactRow(12, 1), "request.granted", append(slices.Clone(granted), member{"reason", bigText{pattern: "a", repeat: 8 << 20}}))

	e := copyExport{bucket: bucket, archive: archive, large: large.cursor}
	start := audit.GenerationStart(testGeneration)
	batch := newBatch(t, archive, start)
	mustAdd(t, batch, row(xactRow(10, 1), "request.granted", granted), row(xactRow(10, 2), "request.judged", judged),
		row(xactRow(10, 3), "grant.used", used), plain(xactRow(11, 1)))
	e.inline = mustPublish(t, batch)
	batch = newBatch(t, archive, e.inline.End)
	mustAdd(t, batch, large, row(xactRow(12, 2), "grant.used", used))
	e.fragmented = mustPublish(t, batch)
	batch = newBatch(t, archive, e.fragmented.End)
	mustAdd(t, batch, small(xactRow(13, 1)), plain(xactRow(13, 2)))
	e.formless = mustPublish(t, batch)
	if e.inline.Fragmented != 0 || e.fragmented.Fragmented != 1 || e.formless.Fragmented != 0 {
		t.Fatalf("the export's indexes hold %d, %d and %d manifest records; want 0, 1 and 0", e.inline.Fragmented, e.fragmented.Fragmented, e.formless.Fragmented)
	}
	if _, held := bucket.Inspect(partKey(e.large, 3)); held {
		t.Fatal("the fragmented row has more than three fragments")
	}

	e.keys = []string{e.inline.Key, e.fragmented.Key, e.formless.Key, manifestKey(e.large), partKey(e.large, 0), partKey(e.large, 1), partKey(e.large, 2)}
	e.files = fstest.MapFS{}
	for _, key := range e.keys {
		object, held := bucket.Inspect(key)
		if !held {
			t.Fatalf("the export made no object %s", key)
		}
		e.files[key] = &fstest.MapFile{Data: object.Body}
	}
	grantedEvidence := audit.RowEvidence{Kind: audit.KindRequestGranted, RequestID: copyRequest, GrantID: copyGrant,
		Granted: &audit.GrantedEvidence{PolicyRevision: "42", Evidence: &grant}}
	usedEvidence := audit.RowEvidence{Kind: audit.KindGrantUsed, RequestID: copyRequest, GrantID: copyGrant,
		Release: &audit.ReleaseEvidence{Airlock: true, Incarnation: copyIncarnation, Values: []audit.ReleasedValue{{Name: "DATADOG_DISPATCH_RUM_READ", ValueVersion: "2"}}}}
	e.want = map[audit.Cursor]audit.RowEvidence{
		xactRow(10, 1): grantedEvidence,
		xactRow(10, 2): {Kind: audit.KindRequestJudged, RequestID: copyRequest, GrantID: copyGrant,
			Judged: &audit.JudgedProvenance{Applied: audit.AppliedTrue, Calls: []audit.JudgedCallVerdict{{Key: "ACME_GITHUB_READ", Verdict: audit.CallGranted}}}},
		xactRow(10, 3): usedEvidence,
		e.large:        grantedEvidence,
		xactRow(12, 2): usedEvidence,
	}
	return e
}

// listingOf is listing.txt naming keys of the stand's bucket, one gs:// URL a line, parsed.
func listingOf(t *testing.T, keys []string) auditexport.Listing {
	t.Helper()
	var text strings.Builder
	for _, key := range keys {
		text.WriteString("gs://" + testBucket + "/" + key + "\n")
	}
	listing, err := auditexport.ParseListing(strings.NewReader(text.String()))
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

// openedFS is a copy's directory that records the path of each Open.
type openedFS struct {
	fs.FS
	mu     sync.Mutex
	opened map[string]bool
}

func newOpenedFS(files fs.FS) *openedFS { return &openedFS{FS: files, opened: map[string]bool{}} }

func (o *openedFS) Open(name string) (fs.File, error) {
	o.mu.Lock()
	o.opened[name] = true
	o.mu.Unlock()
	return o.FS.Open(name)
}

// flipped is a copy of data whose byte at is changed, from the byte from, to the next one, which
// leaves a JSON string a JSON string.
func flipped(t *testing.T, data []byte, at int, from byte) *fstest.MapFile {
	t.Helper()
	if at < 0 || data[at] != from {
		t.Fatalf("the byte to flip is not %q", from)
	}
	changed := bytes.Clone(data)
	changed[at]++
	return &fstest.MapFile{Data: changed}
}

func evidenceText(rows []auditexport.EvidenceRow) string {
	text, _ := json.Marshal(rows)
	return string(text)
}

// TestACopyReadsTheEvidenceOfEachVerifiedRow exports a real archive through the batch writer,
// copies its objects' bytes alone into a directory beside listing.txt, and reads the copy's
// indexes back: the all-inline index and the index of a fragmented row each give the summary the
// writer published, and for each row of an evidence kind the witness the archive's own verifier
// gives it and its evidence as the producer wrote it, the fragmented row's whole, read from its
// fragments. A row of no evidence kind gives none. The reader opens each object it reads, and
// none listing.txt does not name, though the directory holds it.
func TestACopyReadsTheEvidenceOfEachVerifiedRow(t *testing.T) {
	t.Parallel()
	e := exportForCopy(t)
	dir := newOpenedFS(e.files)
	listed := slices.DeleteFunc(slices.Clone(e.keys), func(key string) bool { return key == e.formless.Key })
	copied := auditexport.OpenCopy(dir, listingOf(t, listed))
	for _, index := range []struct {
		summary  auditexport.IndexSummary
		evidence int
	}{{e.inline, 3}, {e.fragmented, 2}} {
		got, err := copied.ReadIndex(t.Context(), index.summary.Start)
		if err != nil {
			t.Fatalf("%s: %v", index.summary.Key, err)
		}
		// A copy holds no Cloud Storage generation.
		want := index.summary
		want.Generation = 0
		if got.Summary != want {
			t.Fatalf("%s: the copy's summary is %+v; want the published %+v", index.summary.Key, got.Summary, want)
		}
		witnesses, err := verifyAll(t, e.archive, index.summary.Key)
		if err != nil {
			t.Fatal(err)
		}
		var rows []auditexport.EvidenceRow
		for _, witness := range witnesses {
			if evidence, held := e.want[witness.Cursor()]; held {
				rows = append(rows, auditexport.EvidenceRow{Witness: witness, Evidence: evidence})
			}
		}
		if len(rows) != index.evidence || !reflect.DeepEqual(got.Rows, rows) {
			t.Fatalf("%s: the copy read %s\nwant %s", index.summary.Key, evidenceText(got.Rows), evidenceText(rows))
		}
	}
	got, err := copied.ReadIndex(t.Context(), e.fragmented.Start)
	if err != nil || got.Rows[0].Witness.Cursor() != e.large || got.Rows[0].Witness.Form != auditexport.FormFragmented {
		t.Fatalf("the fragmented row was not read back from its fragments: %s, error=%v", evidenceText(got.Rows), err)
	}
	for _, key := range e.keys {
		if dir.opened[key] != (key != e.formless.Key) {
			t.Fatalf("%s: opened=%v; want each listed object opened and no other", key, dir.opened[key])
		}
	}
	if len(dir.opened) != len(listed) {
		t.Fatalf("the reader opened %d paths; want the %d listed objects", len(dir.opened), len(listed))
	}
}

// TestAFailedObjectOfACopyDeliversNothingFromItsIndex: a copied index, manifest or fragment that
// fails a check of its bytes, is missing, or is one listing.txt does not name gives nothing of its
// index, the rows that verified before it included, and fails with the ArchiveError of its kind
// and its key. An object listing.txt does not name is never opened, whatever the directory holds.
// A row outside its form is the evidence's failure, answered once its whole index verified: beside
// a row that fails its check, the archive's failure is the answer.
func TestAFailedObjectOfACopyDeliversNothingFromItsIndex(t *testing.T) {
	t.Parallel()
	e := exportForCopy(t)
	part, manifest := partKey(e.large, 1), manifestKey(e.large)
	another := "1f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0"
	for _, fault := range []struct {
		name     string
		index    auditexport.IndexSummary
		change   func(t *testing.T, files fstest.MapFS)
		unlisted []string
		kind     error
		key      string
	}{
		{"a fragment with one byte flipped", e.fragmented, func(t *testing.T, files fstest.MapFS) {
			files[part] = flipped(t, files[part].Data, 1000, 'a')
		}, nil, auditexport.ErrCorrupt, manifest},
		{"an inline row with one byte flipped", e.inline, func(t *testing.T, files fstest.MapFS) {
			body := files[e.inline.Key].Data
			files[e.inline.Key] = flipped(t, body, bytes.Index(body, []byte("routine release")), 'r')
		}, nil, auditexport.ErrCorrupt, e.inline.Key},
		{"a missing fragment", e.fragmented, func(_ *testing.T, files fstest.MapFS) { delete(files, part) }, nil, auditexport.ErrIncomplete, part},
		{"a missing manifest", e.fragmented, func(_ *testing.T, files fstest.MapFS) { delete(files, manifest) }, nil, auditexport.ErrIncomplete, manifest},
		{"a missing index", e.inline, func(_ *testing.T, files fstest.MapFS) { delete(files, e.inline.Key) }, nil, auditexport.ErrIncomplete, e.inline.Key},
		{"a foreign manifest", e.fragmented, func(_ *testing.T, files fstest.MapFS) {
			files[manifest] = &fstest.MapFile{Data: bytes.Replace(files[manifest].Data, []byte(testGenerationText), []byte(another), 1)}
		}, nil, auditexport.ErrForeign, manifest},
		{"a manifest listing.txt does not name", e.fragmented, nil, []string{manifest}, auditexport.ErrIncomplete, manifest},
		{"an index listing.txt does not name", e.inline, nil, []string{e.inline.Key}, auditexport.ErrIncomplete, e.inline.Key},
		{"a row outside its form beside a row with one byte flipped", e.formless, func(t *testing.T, files fstest.MapFS) {
			body := files[e.formless.Key].Data
			files[e.formless.Key] = flipped(t, body, bytes.Index(body, []byte("no evidence")), 'n')
		}, nil, auditexport.ErrCorrupt, e.formless.Key},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(e.files)
			if fault.change != nil {
				fault.change(t, files)
			}
			dir := newOpenedFS(files)
			listed := slices.DeleteFunc(slices.Clone(e.keys), func(key string) bool { return slices.Contains(fault.unlisted, key) })
			got, err := auditexport.OpenCopy(dir, listingOf(t, listed)).ReadIndex(t.Context(), fault.index.Start)
			if !reflect.DeepEqual(got, auditexport.CopiedIndex{}) {
				t.Fatalf("the reader delivered %+v and %s from a failed index", got.Summary, evidenceText(got.Rows))
			}
			requireKind(t, err, fault.kind)
			var archiveErr *auditexport.ArchiveError
			if errors.As(err, &archiveErr); archiveErr.Key != fault.key {
				t.Fatalf("error = %v; want it to name %s", err, fault.key)
			}
			for _, key := range fault.unlisted {
				if dir.opened[key] {
					t.Fatalf("the reader opened %s, which listing.txt does not name", key)
				}
			}
		})
	}

	t.Run("a row outside its form", func(t *testing.T) {
		t.Parallel()
		got, err := auditexport.OpenCopy(e.files, listingOf(t, e.keys)).ReadIndex(t.Context(), e.formless.Start)
		var form *audit.EvidenceFormError
		var archiveErr *auditexport.ArchiveError
		if !errors.As(err, &form) || form.Record != string(audit.KindGrantUsed) || form.Path != "request_id" || errors.As(err, &archiveErr) {
			t.Fatalf("error = %v; want the grant.used row's form error, and no archive error", err)
		}
		if !reflect.DeepEqual(got, auditexport.CopiedIndex{}) {
			t.Fatalf("the reader delivered %s from an index with a row outside its form", evidenceText(got.Rows))
		}
	})
}

// TestTheCopyReaderDoesNotDetectAMetadataOnlyMutation: a copy holds the objects' bytes alone, so a
// mutation of nothing but what the bucket stores beside them, an index's content type or stored
// digest, a manifest's content type or a fragment's metadata, is one the copy reader cannot see,
// by design. The archive's own verifier refuses each such object, and the copy of the mutated
// bucket reads back what the copy of the intact one reads.
func TestTheCopyReaderDoesNotDetectAMetadataOnlyMutation(t *testing.T) {
	t.Parallel()
	e := exportForCopy(t)
	listing := listingOf(t, e.keys)
	intact := auditexport.OpenCopy(e.files, listing)
	for _, mutation := range []struct {
		name   string
		index  auditexport.IndexSummary
		key    string
		mutate func(object *gcstest.StoredObject)
	}{
		{"an index's content type", e.inline, e.inline.Key, func(o *gcstest.StoredObject) { o.ContentType = "text/plain" }},
		{"an index's stored digest", e.inline, e.inline.Key, func(o *gcstest.StoredObject) { o.Metadata["sha256"] = strings.Repeat("0", 64) }},
		{"a manifest's content type", e.fragmented, manifestKey(e.large), func(o *gcstest.StoredObject) { o.ContentType = "text/plain" }},
		{"a fragment's metadata", e.fragmented, partKey(e.large, 0), func(o *gcstest.StoredObject) { o.Metadata["part"] = "1" }},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			original, _ := e.bucket.Inspect(mutation.key)
			changed, _ := e.bucket.Inspect(mutation.key)
			mutation.mutate(&changed)
			e.bucket.SeedObject(mutation.key, gcstest.Seed{ContentType: changed.ContentType, Body: changed.Body, Metadata: changed.Metadata})
			defer e.bucket.SeedObject(mutation.key, gcstest.Seed{ContentType: original.ContentType, Body: original.Body, Metadata: original.Metadata})
			_, err := e.archive.VerifyIndex(t.Context(), mutation.index.Key, auditexport.AllRows(), nil)
			requireKind(t, err, auditexport.ErrCorrupt)

			mutated := fstest.MapFS{}
			for _, key := range e.keys {
				object, _ := e.bucket.Inspect(key)
				mutated[key] = &fstest.MapFile{Data: object.Body}
			}
			want, err := intact.ReadIndex(t.Context(), mutation.index.Start)
			if err != nil {
				t.Fatal(err)
			}
			got, err := auditexport.OpenCopy(mutated, listing).ReadIndex(t.Context(), mutation.index.Start)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("the copy of the mutated bucket read %s, error=%v; want what the intact copy reads", evidenceText(got.Rows), err)
			}
		})
	}
}

// TestAListingLineThatIsNoObjectURLIsRefused: ParseListing reads listing.txt, the flat listing
// `gcloud storage ls 'gs://<bucket>/audit/v1/**'` writes, and keeps the batch indexes it names in
// cursor order, each once. A line that is no gs:// object URL, as a --recursive listing's header, a
// prefix, a blank line or a carriage return, and a line of a second bucket, is an
// *audit.EvidenceFormError of listing.txt, an input outside its form; a read that fails is not.
func TestAListingLineThatIsNoObjectURLIsRefused(t *testing.T) {
	t.Parallel()
	first, second := audit.GenerationStart(testGeneration), xactRow(11, 1)
	line := func(key string) string { return "gs://" + testBucket + "/" + key + "\n" }
	listing, err := auditexport.ParseListing(strings.NewReader(line(indexKey(second)) + line(manifestKey(xactRow(12, 1))) +
		line(partKey(xactRow(12, 1), 0)) + line(indexKey(first)) + line("audit/v1/notes.txt") + line(indexKey(second))))
	if err != nil || listing.Bucket != testBucket || !slices.Equal(listing.Indexes, []audit.Cursor{first, second}) {
		t.Fatalf("listing = %+v, error=%v; want the bucket and its two indexes in cursor order", listing, err)
	}
	if empty, err := auditexport.ParseListing(strings.NewReader("")); err != nil || empty.Bucket != "" || len(empty.Indexes) != 0 {
		t.Fatalf("an empty listing = %+v, error=%v; want one that names nothing", empty, err)
	}
	for name, text := range map[string]string{
		"a --recursive listing's header":     "gs://" + testBucket + "/audit/v1/:\n" + line(indexKey(first)),
		"a prefix":                           line("audit/v1/"),
		"a blank line":                       line(indexKey(first)) + "\n" + line(indexKey(second)),
		"a line ending in a carriage return": "gs://" + testBucket + "/" + indexKey(first) + "\r\n",
		"a key with no gs:// URL":            indexKey(first) + "\n",
		"a line of another bucket":           line(indexKey(first)) + "gs://another-bucket/" + indexKey(second) + "\n",
		"a line longer than any URL":         line(strings.Repeat("a", 1<<17)),
	} {
		_, err := auditexport.ParseListing(strings.NewReader(text))
		var form *audit.EvidenceFormError
		if !errors.As(err, &form) || form.Record != "listing.txt" {
			t.Errorf("%s: error = %v; want listing.txt's form error", name, err)
		}
	}
	_, err = auditexport.ParseListing(iotest.ErrReader(errors.New("disk failure")))
	var form *audit.EvidenceFormError
	if err == nil || errors.As(err, &form) {
		t.Fatalf("a failed read: error = %v; want a read error, not a form error", err)
	}
}
