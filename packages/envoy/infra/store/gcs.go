package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2/google"
)

// DefaultStorageEndpoint is Cloud Storage's JSON API, which Storage calls when its Endpoint is
// empty.
const DefaultStorageEndpoint = "https://storage.googleapis.com"

// The OAuth scopes NewStorage asks Application Default Credentials for: a backup creates objects
// and a restore reads one.
const (
	WriteScope = "https://www.googleapis.com/auth/devstorage.read_write"
	ReadScope  = "https://www.googleapis.com/auth/devstorage.read_only"
)

// errorBodyLimit bounds how much of a refusal's body an error quotes: Cloud Storage's JSON error,
// which names the reason (conditionNotMet for a 412), fits well within it.
const errorBodyLimit = 64 << 10

// Storage is a client of Cloud Storage's JSON API over plain net/http, holding exactly the two
// calls the store commands make: Upload, one insert of a new object, and Download, one read of an
// exact object generation. It makes no compose, delete, list or metadata read: under the backup
// buckets' fence the backup writer may only create objects (decision 41 of dispatch://INFRA-7052),
// and a restore names the generation its receipt gives, never the newest object.
type Storage struct {
	// Endpoint is the API's base URL, DefaultStorageEndpoint when empty; a test points it at an
	// httptest server.
	Endpoint string
	// Client sends every request: an authorized client in production (NewStorage), a test
	// server's own in a test.
	Client *http.Client
}

// NewStorage is a Storage of Cloud Storage itself whose client presents a token of Application
// Default Credentials for scope: the workload identity of the backup Job, or the operator's own
// Google sign-in for a restore.
func NewStorage(ctx context.Context, scope string) (*Storage, error) {
	client, err := google.DefaultClient(ctx, scope)
	if err != nil {
		return nil, fmt.Errorf("read Google Application Default Credentials: %w", err)
	}
	return &Storage{Endpoint: DefaultStorageEndpoint, Client: client}, nil
}

// endpoint is the API's base URL without a trailing slash.
func (s *Storage) endpoint() string {
	if s.Endpoint == "" {
		return DefaultStorageEndpoint
	}
	return strings.TrimRight(s.Endpoint, "/")
}

// Inserted is what a successful insert answered: the bucket, the object's name and its generation,
// a decimal string kept as Cloud Storage wrote it, since a generation can exceed what a float64,
// and so a JSON number read as one, holds exactly.
type Inserted struct {
	Bucket, Object, Generation string
}

// Upload creates object in bucket with size bytes read from body, in one request: Cloud Storage's
// simple media upload (POST /upload/storage/v1/b/<bucket>/o?uploadType=media&name=<object>) with
// ifGenerationMatch=0, so the insert only creates and never replaces an object of that name. It
// returns the bucket, name and generation the insert's answer names, which must be the bucket and
// name asked for. Any answer but a 2xx, the 412 of an object that exists among them, is an error
// naming its status, the bucket, the object and the answer's body.
func (s *Storage) Upload(ctx context.Context, bucket, object string, body io.Reader, size int64) (Inserted, error) {
	query := url.Values{"uploadType": {"media"}, "name": {object}, "ifGenerationMatch": {"0"}}
	target := s.endpoint() + "/upload/storage/v1/b/" + url.PathEscape(bucket) + "/o?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, body)
	if err != nil {
		return Inserted{}, fmt.Errorf("upload of gs://%s/%s: %w", bucket, object, err)
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := s.Client.Do(req)
	if err != nil {
		return Inserted{}, fmt.Errorf("upload of gs://%s/%s: %w", bucket, object, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return Inserted{}, refusal("upload of", bucket, object, resp)
	}
	var answer struct {
		Bucket     string `json:"bucket"`
		Name       string `json:"name"`
		Generation string `json:"generation"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return Inserted{}, fmt.Errorf("upload of gs://%s/%s answered %s with a body that is not an object's JSON with a string generation: %w", bucket, object, resp.Status, err)
	}
	if answer.Bucket != bucket || answer.Name != object {
		return Inserted{}, fmt.Errorf("upload of gs://%s/%s answered %s naming gs://%s/%s, another object", bucket, object, resp.Status, answer.Bucket, answer.Name)
	}
	if !decimal(answer.Generation) {
		return Inserted{}, fmt.Errorf("upload of gs://%s/%s answered %s with generation %q, which is not a decimal number", bucket, object, resp.Status, answer.Generation)
	}
	return Inserted{Bucket: answer.Bucket, Object: answer.Name, Generation: answer.Generation}, nil
}

// Download writes the media of generation of object in bucket to w, in one request (GET
// /storage/v1/b/<bucket>/o/<object>?alt=media&generation=<generation>): exactly that generation,
// never the object's newest one. Any answer but a 2xx is an error naming its status, the bucket,
// the object and the answer's body.
func (s *Storage) Download(ctx context.Context, bucket, object, generation string, w io.Writer) error {
	if !decimal(generation) {
		return fmt.Errorf("download of gs://%s/%s: generation %q is not a decimal number", bucket, object, generation)
	}
	query := url.Values{"alt": {"media"}, "generation": {generation}}
	target := s.endpoint() + "/storage/v1/b/" + url.PathEscape(bucket) + "/o/" + url.PathEscape(object) + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("download of gs://%s/%s#%s: %w", bucket, object, generation, err)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return fmt.Errorf("download of gs://%s/%s#%s: %w", bucket, object, generation, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return refusal("download of", bucket, object+"#"+generation, resp)
	}
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("download of gs://%s/%s#%s: %w", bucket, object, generation, err)
	}
	return nil
}

// refusal is the error of an answer that is not a 2xx: what, the bucket, the object, the status and
// as much of the body as errorBodyLimit allows, its white space collapsed so the error is one line.
func refusal(what, bucket, object string, resp *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	if err != nil {
		return errors.Join(fmt.Errorf("%s gs://%s/%s answered %s", what, bucket, object, resp.Status), err)
	}
	return fmt.Errorf("%s gs://%s/%s answered %s: %s", what, bucket, object, resp.Status, strings.Join(strings.Fields(string(body)), " "))
}

// decimal reports whether s is a non-empty run of ASCII digits, the form of a generation.
func decimal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
