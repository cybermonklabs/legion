package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rawCapture writes a capture as `envoy-dispatch database-gauge --capture` writes one, with a
// private project, instance, certificate, address and page token, and returns its directory.
func rawCapture(t *testing.T, sentToken string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"capture.json": `{"connection_name": "secret-proj:us-west1:secret-db", "captured_at": "2026-12-17T08:06:02Z", "page_size": 10, "requests": [
  {"method": "GET", "path": "/v1/projects/secret-proj/instances/secret-db", "status": 200, "file": "instance.json"},
  {"method": "GET", "path": "/v3/projects/secret-proj/timeSeries", "query": {"filter": ["database_id=\"secret-proj:secret-db\""]}, "status": 200, "file": "cpu-utilization-page-1.json"},
  {"method": "GET", "path": "/v3/projects/secret-proj/timeSeries", "query": {"filter": ["database_id=\"secret-proj:secret-db\""], "pageToken": ["` + sentToken + `"]}, "status": 200, "file": "cpu-utilization-page-2.json"}]}`,
		"instance.json": `{"name": "secret-db", "serviceAccountEmailAddress": "p123456789012-ab@gcp-sa-cloud-sql.iam.gserviceaccount.com",
  "ipAddresses": [{"type": "PRIVATE", "ipAddress": "10.1.2.3"}],
  "serverCaCert": {"cert": "-----BEGIN CERTIFICATE-----\nMIIsecret\n-----END CERTIFICATE-----\n", "sha1Fingerprint": "abc123", "commonName": "C=US,O=Google\\, Inc,dnQualifier=secret-qualifier"},
  "settings": {"tier": "db-custom-32-212992", "dataDiskSizeGb": "864"}}`,
		"cpu-utilization-page-1.json": `{"timeSeries": [{"resource": {"labels": {"project_id": "secret-proj"}}, "points": [{"interval": {"endTime": "2026-12-17T08:04:02Z"}, "value": {"doubleValue": 0.25}}]}], "nextPageToken": "Q3NlY3JldC10b2tlbi8rPQ=="}`,
		"cpu-utilization-page-2.json": `{"timeSeries": [{"points": [{"interval": {"endTime": "2026-12-17T08:03:02Z"}, "value": {"doubleValue": 0.5}}]}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestTheScrubLeavesNoPrivateValue: every --replace value, the instance's service account, address
// and certificate, and the page token are gone from every file, each replaced by its placeholder;
// the token reads page-2 both where page 1 answered it and where page 2's request sent it back; and
// the values the gauge decodes are untouched.
func TestTheScrubLeavesNoPrivateValue(t *testing.T) {
	t.Parallel()
	output := filepath.Join(t.TempDir(), "admit")
	err := scrub(rawCapture(t, "Q3NlY3JldC10b2tlbi8rPQ=="), output, replacements{{"secret-proj", "example-project"}, {"secret-db", "example-instance"}, {"us-west1", "us-central1"}})
	if err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, name := range []string{"capture.json", "instance.json", "cpu-utilization-page-1.json", "cpu-utilization-page-2.json"} {
		data, err := os.ReadFile(filepath.Join(output, name))
		if err != nil {
			t.Fatal(err)
		}
		all += string(data)
	}
	for _, private := range []string{"secret", "p123456789012", "10.1.2.3", "MIIsecret", "abc123", "us-west1", "Q3NlY3JldC10b2tlbi8rPQ"} {
		if strings.Contains(all, private) {
			t.Errorf("the scrubbed capture still holds %q", private)
		}
	}
	for _, placeholder := range []string{
		`"connection_name": "example-project:us-central1:example-instance"`, `"ipAddress": "192.0.2.1"`, `"cert": "example-certificate"`,
		`"sha1Fingerprint": "example-fingerprint"`, `"commonName": "example-common-name"`,
		`"serviceAccountEmailAddress": "example-account@gcp-sa-cloud-sql.iam.gserviceaccount.com"`,
		`"nextPageToken": "page-2"`, `"pageToken": ["page-2"]`, `"doubleValue": 0.25`, `"dataDiskSizeGb": "864"`,
	} {
		if !strings.Contains(all, placeholder) {
			t.Errorf("the scrubbed capture lacks %s", placeholder)
		}
	}
}

// TestTheScrubRefusesAPageTokenThatWasNotSentBack: a page 2 that asked with another token than
// page 1 answered is no paging the reader did, so nothing is written.
func TestTheScrubRefusesAPageTokenThatWasNotSentBack(t *testing.T) {
	t.Parallel()
	output := filepath.Join(t.TempDir(), "admit")
	err := scrub(rawCapture(t, "another-token"), output, replacements{{"secret-proj", "example-project"}, {"secret-db", "example-instance"}})
	if err == nil || !strings.Contains(err.Error(), "page 2 of cpu-utilization") {
		t.Fatalf("scrub = %v, want a refusal of page 2's token", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Errorf("the refused scrub wrote %s (%v)", output, err)
	}
}

// TestTheScrubRefusesToWriteAValueItCouldNotReplace: a replacement whose placeholder brings the
// private value back leaves it in the files, and the scrub refuses rather than writes them.
func TestTheScrubRefusesToWriteAValueItCouldNotReplace(t *testing.T) {
	t.Parallel()
	output := filepath.Join(t.TempDir(), "admit")
	err := scrub(rawCapture(t, "Q3NlY3JldC10b2tlbi8rPQ=="), output, replacements{{"secret-proj", "example-project"}, {"secret-db", "secret-db-copy"}})
	if err == nil || !strings.Contains(err.Error(), `still holds the value replaced by "secret-db-copy"`) {
		t.Fatalf("scrub = %v, want a refusal naming the placeholder of the value left behind", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Errorf("the refused scrub wrote %s (%v)", output, err)
	}
}
