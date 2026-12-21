//go:build multiprocess

package main

//ci:reads packages/envoy/internal/cipher/store/audit_writer_test.go fieldsSourceCatalog reuses the independent complete producer inventory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// These fixtures use writerRig's real broker, stable public front, issuer and supplied CLI.
// No helper logs request bodies, authority bytes, release values or reconstructed rows.
type auditFieldsRun struct {
	in       auditInputs
	e        *auditEvidence
	selected map[string]bool
}

func (f auditFieldsRun) judge(property, name string, ok bool, expected, observed any) {
	if f.selected[property] {
		f.e.judge(auditProperty(property), name, ok, expected, observed)
	}
}

func (f auditFieldsRun) unknown(property, name, why string) {
	if f.selected[property] {
		f.e.unknown(auditProperty(property), name, "complete runtime observation", why)
	}
}

func (f auditFieldsRun) tools(previous bool) bool {
	paths := []string{f.in.broker, f.in.agentSecrets}
	if previous {
		paths = append(paths, f.in.previous)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			for property := range f.selected {
				f.unknown(property, "runtime-binary", "a required supplied executable is missing")
			}
			return false
		}
	}
	return true
}

func fieldsWriter(in auditInputs, e *auditEvidence) *writerRun {
	return &writerRun{in: in, evidence: e, covered: map[writerCatalogRow][]string{}, rules: map[string]string{}}
}

func fieldsMigrate(t *testing.T, in auditInputs, r *writerRig) bool {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), in.broker, "migrate")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "BROKER_DATABASE_URL=" + storetest.MigrationURL(t, r.dbURL)}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	return cmd.Run() == nil
}

func fieldsJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic("test fixture cannot encode its JSON")
	}
	return data
}

func fieldsEqualJSON(a, b []byte) bool {
	decode := func(raw []byte) (any, error) {
		var value any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		err := d.Decode(&value)
		return value, err
	}
	x, err := decode(a)
	if err != nil {
		return false
	}
	y, err := decode(b)
	return err == nil && reflect.DeepEqual(x, y)
}

func fieldsMatches(text []byte, values []string) int {
	matches := 0
	for _, value := range values {
		if bytes.Contains(text, []byte(value)) {
			matches++
		}
	}
	return matches
}

// fieldsAuthority holds the full authority observation privately, including record events.
// Comparisons report booleans only, never the bytes or their credential-bearing hashes.
type fieldsAuthority struct{ Reason, RecordID, Body, Events string }

func fieldsReadAuthority(r *writerRig, requestID string) fieldsAuthority {
	var a fieldsAuthority
	err := r.db.QueryRow(context.Background(), `select r.reason,c.id,c.body,
		coalesce((select jsonb_agg(to_jsonb(e) order by e.id)::text from credential_request_events e where e.record_id=c.id),'[]')
		from requests r join credential_requests c on c.id=r.record_id where r.id=$1`, requestID).Scan(&a.Reason, &a.RecordID, &a.Body, &a.Events)
	if err != nil {
		r.t.Fatal("read private authority observation")
	}
	return a
}

func fieldsGrantLog(r *writerRig, at time.Time, after int64, limit int) (int, []byte, []store.GrantLogEvent) {
	params := url.Values{"since": {at.Add(-time.Hour).Format(time.RFC3339)}, "until": {at.Add(time.Hour).Format(time.RFC3339)}, "after": {strconv.FormatInt(after, 10)}, "limit": {strconv.Itoa(limit)}}
	const reviewer = "system:serviceaccount:example:audit-review"
	token := accountToken(r.t, r.issuer, r.key, reviewer)
	status, body := writerHTTP(r.t, http.DefaultClient, http.MethodGet, r.front.URL+"/v1/grant-log?"+params.Encode(), "", map[string]string{"Authorization": "Bearer " + token}, nil)
	var page struct {
		Events []store.GrantLogEvent `json:"events"`
	}
	if status == http.StatusOK {
		writerDecode(r.t, body, &page)
	}
	return status, body, page.Events
}

const fieldsReviewEnv = "BROKER_API_ACCOUNTS=dispatch=" + apiAccount + " access-review=system:serviceaccount:example:audit-review"

func fieldsAppendSecrets(r *writerRig, additions []map[string]any) {
	data, err := os.ReadFile(r.secrets)
	if err != nil {
		r.t.Fatal("read synthetic memory fixture")
	}
	var doc struct {
		Secrets []map[string]any `json:"secrets"`
	}
	writerDecode(r.t, data, &doc)
	doc.Secrets = append(doc.Secrets, additions...)
	writeWhole(r.t, r.secrets, string(fieldsJSON(doc)))
}

// fieldsArchiveRows independently reads the actual index envelopes and reconstructs every
// manifest reference. It validates physical lengths and SHA-256 without using the exporter
// verifier or replacing the process's RowSource. The returned bytes stay private to assertions.
func fieldsArchiveRows(r *writerRig, bucket *gcstest.GCS) (map[int64][]byte, int, bool) {
	ctx := context.Background()
	rows, err := r.db.Query(ctx, `select source_generation::text,id,coalesce(xact_id::text,''),at from audit order by id`)
	if err != nil {
		r.t.Fatal("read archive source identities")
	}
	type identity struct {
		generation string
		id         int64
		xid        string
		at         time.Time
	}
	var ids []identity
	for rows.Next() {
		var id identity
		if rows.Scan(&id.generation, &id.id, &id.xid, &id.at) != nil {
			rows.Close()
			r.t.Fatal("read archive source identity")
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.t.Fatal("read archive source identities")
	}
	keys := map[string]bool{}
	byID := map[int64]identity{}
	for _, id := range ids {
		byID[id.id] = id
		generation, err := audit.ParseSourceGeneration(id.generation)
		if err != nil {
			r.t.Fatal("parse source generation")
		}
		phase := audit.CursorXact
		if id.xid == "" {
			phase = audit.CursorLegacy
		}
		for _, cursor := range []audit.Cursor{{Generation: generation, Phase: audit.CursorLegacy}, {Generation: generation, Phase: audit.CursorXact}, {Generation: generation, Phase: phase, AuditID: id.id}} {
			if cursor.AuditID != 0 && id.xid != "" {
				cursor.XactID, _ = strconv.ParseUint(id.xid, 10, 64)
			}
			key, err := auditexport.IndexKey(cursor)
			if err == nil {
				keys[key] = true
			}
		}
	}
	result := map[int64][]byte{}
	fragmented := 0
	valid := true
	for key := range keys {
		object, exists := bucket.Inspect(key)
		if !exists {
			continue
		}
		if len(object.Body) > auditexport.MaxObjectSize {
			valid = false
		}
		indexSum := sha256.Sum256(object.Body)
		if hex.EncodeToString(indexSum[:]) != object.Metadata["sha256"] {
			valid = false
		}
		decoder := json.NewDecoder(bytes.NewReader(object.Body))
		for decoder.More() {
			var envelope struct {
				Form   string          `json:"form"`
				Cursor string          `json:"cursor"`
				Bytes  string          `json:"bytes"`
				SHA256 string          `json:"sha256"`
				Row    json.RawMessage `json:"row"`
			}
			if decoder.Decode(&envelope) != nil {
				valid = false
				break
			}
			start, err := auditexport.ParseIndexKey(key)
			if err != nil {
				valid = false
				break
			}
			cursor, err := audit.ParseCursor(start.Generation, envelope.Cursor)
			if err != nil {
				valid = false
				continue
			}
			size, err := strconv.ParseInt(envelope.Bytes, 10, 64)
			if err != nil {
				valid = false
				continue
			}
			body := []byte(envelope.Row)
			if envelope.Form == "manifest" {
				fragmented++
				prefix := exportRowPrefix(cursor)
				manifest, ok := bucket.Inspect(prefix + "manifest.json")
				if !ok {
					valid = false
					continue
				}
				var m struct {
					Bytes         int64  `json:"bytes"`
					Fragments     int    `json:"fragments"`
					SHA256        string `json:"sha256"`
					FragmentBytes int    `json:"fragment_bytes"`
					Prefix        string `json:"prefix"`
				}
				if json.Unmarshal(manifest.Body, &m) != nil || m.Bytes != size || m.SHA256 != envelope.SHA256 || m.FragmentBytes != audit.ProjectionFragmentBytes || m.Prefix != prefix {
					valid = false
					continue
				}
				body = nil
				for part := range m.Fragments {
					fragment, ok := bucket.Inspect(prefix + "part-" + strconv.Itoa(part))
					if !ok {
						valid = false
						break
					}
					want := audit.ProjectionFragmentBytes
					if part == m.Fragments-1 {
						want = int(size) - part*audit.ProjectionFragmentBytes
					}
					if len(fragment.Body) != want {
						valid = false
					}
					body = append(body, fragment.Body...)
				}
			} else if envelope.Form != "inline" {
				valid = false
			}
			sum := sha256.Sum256(body)
			var root struct {
				ID         int64     `json:"audit_id"`
				Generation string    `json:"source_generation"`
				At         time.Time `json:"at"`
				XactID     *string   `json:"xact_id"`
			}
			if int64(len(body)) != size || hex.EncodeToString(sum[:]) != envelope.SHA256 || json.Unmarshal(body, &root) != nil || root.ID != cursor.AuditID || root.Generation != start.Generation.String() {
				valid = false
			}
			source, found := byID[root.ID]
			if !found || !root.At.Equal(source.at) || (root.XactID == nil) != (source.xid == "") || root.XactID != nil && *root.XactID != source.xid {
				valid = false
			}
			if _, duplicate := result[cursor.AuditID]; duplicate {
				valid = false
			}
			result[cursor.AuditID] = body
		}
	}
	return result, fragmented, valid
}

func fieldsWaitArchive(r *writerRig, bucket *gcstest.GCS) (map[int64][]byte, int, bool) {
	var rows map[int64][]byte
	var fragmented int
	var valid bool
	complete := auditWait(90*time.Second, func() bool {
		rows, fragmented, valid = fieldsArchiveRows(r, bucket)
		return len(rows) == r.count(`select count(*) from audit`)
	})
	return rows, fragmented, valid && complete
}

// fieldsSourceCatalog loads the producer catalog from AUDIT_WRITER_CATALOG, or else from the tested
// source's store/audit_writer_test.go. It only reads that file; nothing is rebuilt from it.
func fieldsSourceCatalog(t *testing.T, in auditInputs, w *writerRun) bool {
	path := os.Getenv("AUDIT_WRITER_CATALOG")
	if path == "" {
		path = filepath.Join(in.source, "packages/envoy/internal/cipher/store/audit_writer_test.go")
	}
	var err error
	if w.catalog, _, err = writerCatalog(path); err != nil {
		return false
	}
	w.needs, err = writerCatalogNeeds(path)
	return err == nil
}
