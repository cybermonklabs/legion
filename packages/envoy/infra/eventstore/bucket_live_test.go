//go:build clickhouselive

package eventstore_test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// bucket stands in for one Cloud Storage bucket as the store reaches it: the S3 calls ClickHouse's
// BACKUP and RESTORE make of the XML API, path-style (/<bucket>/<key>), with any signature; the two
// calls the backup script makes of the JSON API, a listing of a prefix, a page at a time, and the
// delete of an object, each with the token the stand-in's metadata server gives; and that metadata
// server. A call it does not serve fails the test.
type bucket struct {
	URL string
	t   *testing.T

	mu      sync.Mutex
	objects map[string][]byte
	uploads map[string]map[int][]byte
	deleted int
	// laterPage, when set, is the body every page of a listing but the first answers, with 200.
	laterPage *string
}

// setLaterPage has every later page of a listing answer page, with 200, until clearLaterPage.
func (b *bucket) setLaterPage(page string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.laterPage = &page
}

func (b *bucket) clearLaterPage() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.laterPage = nil
}

// bucketToken is the token the stand-in's metadata server gives and its JSON API requires.
const bucketToken = "stand-in-token"

// bucketPage is how many names one page of a listing holds, few, so the script reads more than one.
const bucketPage = 2

func newBucket(t *testing.T) *bucket {
	b := &bucket{t: t, objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	server := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(server.Close)
	b.URL = server.URL
	return b
}

// names are the objects' names, sorted.
func (b *bucket) names() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	names := make([]string, 0, len(b.objects))
	for name := range b.objects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// deletes counts the JSON API's deletes.
func (b *bucket) deletes() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deleted
}

func (b *bucket) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/token":
		b.token(w, r)
	case strings.HasPrefix(r.URL.Path, "/storage/v1/b/"+backupBucket+"/o"):
		if r.Header.Get("Authorization") != "Bearer "+bucketToken {
			b.refuse(w, r, http.StatusUnauthorized, "no token")
			return
		}
		b.jsonAPI(w, r, strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+backupBucket+"/o"))
	case strings.HasPrefix(r.URL.Path, "/"+backupBucket+"/"):
		b.s3(w, r, strings.TrimPrefix(r.URL.Path, "/"+backupBucket+"/"))
	case r.URL.Path == "/"+backupBucket && r.Method == http.MethodGet:
		b.list(w, r)
	default:
		b.refuse(w, r, http.StatusNotImplemented, "the stand-in serves no such call")
	}
}

func (b *bucket) refuse(w http.ResponseWriter, r *http.Request, status int, why string) {
	if status == http.StatusNotImplemented {
		b.t.Errorf("the stand-in bucket: %s %s: %s", r.Method, r.URL, why)
	}
	http.Error(w, why, status)
}

func (b *bucket) token(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Metadata-Flavor") != "Google" {
		b.refuse(w, r, http.StatusForbidden, "no Metadata-Flavor: Google")
		return
	}
	writeJSON(w, map[string]any{"access_token": bucketToken, "expires_in": 3599, "token_type": "Bearer"})
}

// jsonAPI serves a listing (rest empty) and a delete (rest /<escaped name>).
func (b *bucket) jsonAPI(w http.ResponseWriter, r *http.Request, rest string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case rest == "" && r.Method == http.MethodGet:
		prefix := r.URL.Query().Get("prefix")
		var names []string
		for name := range b.objects {
			if strings.HasPrefix(name, prefix) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		if start > 0 && b.laterPage != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, *b.laterPage)
			return
		}
		end := min(start+bucketPage, len(names))
		items := []map[string]string{}
		for _, name := range names[min(start, end):end] {
			items = append(items, map[string]string{"name": name})
		}
		body := map[string]any{"items": items}
		if end < len(names) {
			body["nextPageToken"] = strconv.Itoa(end)
		}
		writeJSON(w, body)
	case strings.HasPrefix(rest, "/") && r.Method == http.MethodDelete:
		name, err := url.PathUnescape(strings.TrimPrefix(rest, "/"))
		if err != nil || b.objects[name] == nil {
			http.Error(w, "no such object", http.StatusNotFound)
			return
		}
		delete(b.objects, name)
		b.deleted++
		w.WriteHeader(http.StatusNoContent)
	default:
		b.refuse(w, r, http.StatusNotImplemented, "the stand-in's JSON API serves a listing and a delete")
	}
}

// s3 serves the object calls of the XML API: a put, a multipart upload's start, parts, end and
// abort, a head, a get with or without a range, and a delete.
func (b *bucket) s3(w http.ResponseWriter, r *http.Request, key string) {
	query := r.URL.Query()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && query.Has("uploads"):
		id := fmt.Sprintf("upload-%d", len(b.uploads)+1)
		b.uploads[id] = map[int][]byte{}
		writeXML(w, struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			Bucket   string
			Key      string
			UploadID string `xml:"UploadId"`
		}{Bucket: backupBucket, Key: key, UploadID: id})
	case r.Method == http.MethodPut && query.Has("uploadId"):
		parts, ok := b.uploads[query.Get("uploadId")]
		number, err := strconv.Atoi(query.Get("partNumber"))
		if !ok || err != nil {
			http.Error(w, "no such upload", http.StatusNotFound)
			return
		}
		parts[number] = body
		w.Header().Set("ETag", etag(body))
	case r.Method == http.MethodPost && query.Has("uploadId"):
		parts, ok := b.uploads[query.Get("uploadId")]
		if !ok {
			http.Error(w, "no such upload", http.StatusNotFound)
			return
		}
		var complete struct {
			Parts []struct {
				PartNumber int
			} `xml:"Part"`
		}
		if err := xml.Unmarshal(body, &complete); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var object bytes.Buffer
		for _, part := range complete.Parts {
			object.Write(parts[part.PartNumber])
		}
		b.objects[key] = object.Bytes()
		delete(b.uploads, query.Get("uploadId"))
		writeXML(w, struct {
			XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
			Bucket  string
			Key     string
			ETag    string
		}{Bucket: backupBucket, Key: key, ETag: etag(object.Bytes())})
	case r.Method == http.MethodDelete && query.Has("uploadId"):
		delete(b.uploads, query.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		b.objects[key] = body
		w.Header().Set("ETag", etag(body))
	case r.Method == http.MethodHead || r.Method == http.MethodGet:
		object, ok := b.objects[key]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			if r.Method == http.MethodGet {
				fmt.Fprintf(w, "<Error><Code>NoSuchKey</Code><Key>%s</Key></Error>", key)
			}
			return
		}
		w.Header().Set("ETag", etag(object))
		http.ServeContent(w, r, key, time.Unix(0, 0), bytes.NewReader(object))
	case r.Method == http.MethodDelete:
		delete(b.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		b.refuse(w, r, http.StatusNotImplemented, "the stand-in's XML API serves no such object call")
	}
}

// list serves ListObjectsV2 of a prefix, whole.
func (b *bucket) list(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prefix := r.URL.Query().Get("prefix")
	type content struct {
		Key  string
		Size int
		ETag string
	}
	var contents []content
	for name, object := range b.objects {
		if strings.HasPrefix(name, prefix) {
			contents = append(contents, content{name, len(object), etag(object)})
		}
	}
	slices.SortFunc(contents, func(a, b content) int { return strings.Compare(a.Key, b.Key) })
	writeXML(w, struct {
		XMLName     xml.Name `xml:"ListBucketResult"`
		Name        string
		Prefix      string
		KeyCount    int
		IsTruncated bool
		Contents    []content
	}{Name: backupBucket, Prefix: prefix, KeyCount: len(contents), Contents: contents})
}

func etag(body []byte) string {
	sum := md5.Sum(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func writeXML(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(body)
}
