package auditexport

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// Listing is listing.txt: the archive's audit/v1/ objects the bucket held when its copy was
// taken, as the flat listing `gcloud storage ls 'gs://<bucket>/audit/v1/**'` writes them.
type Listing struct {
	// Bucket is the one bucket every line names, "" for a listing of no line.
	Bucket string
	// Indexes is the start cursor of each batch index the listing names, each once, in cursor
	// order: by generation, and within one generation in the order of its keys.
	Indexes []audit.Cursor
	// objects is each listed key a copy may open: the batch indexes, and the manifests and
	// fragments under audit/v1/rows/.
	objects map[string]bool
}

// rowsRoot is the prefix of every manifest's and fragment's key.
const rowsRoot = keyRoot + "rows/"

// ParseListing reads listing.txt: one gs://<bucket>/<object> URL a line (audit.ParseListingLine),
// each line ended by a newline but the last, all of one bucket. It keeps the keys of the batch
// indexes (ParseIndexKey) and of the audit/v1/rows/ objects, and no other key. A line that is no
// gs:// object URL, as a --recursive listing's header, a prefix, an empty line or a line with a
// carriage return, and a line of a second bucket, is an *audit.EvidenceFormError of listing.txt
// that names the line: an input outside its form. A failed read is that error, wrapped.
func ParseListing(input io.Reader) (Listing, error) {
	listing := Listing{objects: map[string]bool{}}
	scanner := bufio.NewScanner(input)
	scanner.Split(scanListingLine)
	line := 0
	for scanner.Scan() {
		line++
		object, err := audit.ParseListingLine(scanner.Text())
		if err != nil {
			var form *audit.EvidenceFormError
			if errors.As(err, &form) {
				return Listing{}, listingError(line, form.Code)
			}
			return Listing{}, err
		}
		switch {
		case listing.Bucket == "":
			listing.Bucket = object.Bucket
		case object.Bucket != listing.Bucket:
			return Listing{}, listingError(line, "another bucket")
		}
		if start, err := ParseIndexKey(object.Name); err == nil {
			listing.Indexes = append(listing.Indexes, start)
			listing.objects[object.Name] = true
		} else if strings.HasPrefix(object.Name, rowsRoot) {
			listing.objects[object.Name] = true
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return Listing{}, listingError(line+1, "no gs:// object URL")
		}
		return Listing{}, fmt.Errorf("audit archive copy: reading listing.txt: %w", err)
	}
	slices.SortFunc(listing.Indexes, audit.Cursor.Compare)
	listing.Indexes = slices.Compact(listing.Indexes)
	return listing, nil
}

// scanListingLine splits listing.txt at each newline alone, so a carriage return stays in its line
// and puts the line outside its form. The last line needs no newline.
func scanListingLine(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// listingError is listing.txt's form error at line n, which names no text of the line.
func listingError(n int, code string) error {
	return &audit.EvidenceFormError{Record: "listing.txt", Path: "line " + strconv.Itoa(n), Code: code}
}

// Copy is a copy of the archive's objects, each object's bytes alone at its key under one
// directory, as `gcloud storage cp` writes them, and the listing.txt taken with it. It reads them
// with the archive's one verifier, bodyOnly: a copy holds no object's metadata or content type, so
// it cannot see a change of those alone, and it makes every check of the bytes VerifyIndex makes.
type Copy struct {
	verifier verifier
}

// OpenCopy returns the copy in dir that listing names. It opens nothing until a read.
func OpenCopy(dir fs.FS, listing Listing) *Copy {
	return &Copy{verifier: verifier{open: copyFiles{dir: dir, listed: listing.objects}, bodyOnly: true, evidence: true}}
}

// CopiedIndex is one verified index of a copy: its summary, read from its key and its bytes, and
// each of its rows of an evidence kind with that row's evidence, in cursor order.
type CopiedIndex struct {
	Summary IndexSummary
	Rows    []EvidenceRow
}

// EvidenceRow is one verified row of a copy and its evidence (audit.RowEvidence), all of it in
// its form.
type EvidenceRow struct {
	Witness  Witness
	Evidence audit.RowEvidence
}

// ReadIndex reads the copy's index that starts after start, at the key IndexKey makes, and
// verifies it whole: each row from its first byte to its last, an inline row from the index and a
// fragmented one from its manifest and every fragment, at the keys the archive's forms make, with
// the evidence capture on its one JSON scan. It opens no object listing.txt does not name: such an
// object is missing. It returns the index's evidence only once the whole index verified. An object
// that fails is an *ArchiveError that names its key: ErrIncomplete for one missing or not listed,
// ErrCorrupt or ErrForeign for one whose bytes or identity fail a check, and no kind for one that
// cannot be read. Once every row verified, a row whose evidence is outside its form is that row's
// *audit.EvidenceFormError, wrapped with the index's key and the row's audit id. On any error it
// returns nothing of the index.
func (c *Copy) ReadIndex(ctx context.Context, start audit.Cursor) (CopiedIndex, error) {
	key, err := IndexKey(start)
	if err != nil {
		return CopiedIndex{}, fmt.Errorf("audit archive copy: %w", err)
	}
	stored, err := c.verifier.readIndex(ctx, key, nil)
	if err != nil {
		return CopiedIndex{}, err
	}
	var rows []EvidenceRow
	var form error
	err = c.verifier.verifyRows(ctx, stored, AllRows(), func(w Witness, evidence audit.RowEvidence) error {
		switch {
		case form != nil:
		case evidence.Err() != nil:
			form = fmt.Errorf("audit archive copy: row %d of %q: %w", w.AuditID, key, evidence.Err())
			rows = nil
		case evidence.Kind != "":
			rows = append(rows, EvidenceRow{Witness: w, Evidence: evidence})
		}
		return nil
	})
	if err != nil {
		return CopiedIndex{}, err
	}
	if form != nil {
		return CopiedIndex{}, form
	}
	return CopiedIndex{Summary: stored.summary, Rows: rows}, nil
}

// copyFiles opens a copy's objects: the file at each key listing.txt names, of the file's size,
// with no content type or metadata. It never opens a key listing.txt does not name.
type copyFiles struct {
	dir    fs.FS
	listed map[string]bool
}

func (c copyFiles) Open(_ context.Context, key string) (*Object, error) {
	if !c.listed[key] {
		return nil, fmt.Errorf("audit archive copy: listing.txt does not name %q: %w", key, fs.ErrNotExist)
	}
	file, err := c.dir.Open(key)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("audit archive copy: %q is no regular file", key)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &Object{ObjectInfo: ObjectInfo{Key: key, Size: info.Size()}, Body: file}, nil
}
