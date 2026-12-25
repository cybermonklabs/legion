package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

// pagePlaceholder is what a scrubbed capture's page tokens look like: Cloud Monitoring's
// nextPageToken holds the project's number, and the reader only sends each one back for the next
// page, so page-2, page-3, … in page order stand in for them.
var pagePlaceholder = regexp.MustCompile(`^page-[0-9]+$`)

// scrubbedInstance is what of the Admin API's instance names this instance alone, beyond its
// project, region and instance names, which --replace covers.
type scrubbedInstance struct {
	ServiceAccountEmailAddress string `json:"serviceAccountEmailAddress"`
	IPAddresses                []struct {
		IPAddress string `json:"ipAddress"`
	} `json:"ipAddresses"`
	ServerCaCert struct {
		Cert            string `json:"cert"`
		SHA1Fingerprint string `json:"sha1Fingerprint"`
		CommonName      string `json:"commonName"`
	} `json:"serverCaCert"`
}

// scrub copies the capture at raw into output with each private value replaced by its
// placeholder, the same placeholder in every file, and no other byte changed: each --replace
// value; the instance's service account, addresses and server CA certificate; and each page token,
// by page-2, page-3, … in its series' page order. It refuses a page token the next page's request
// did not send back, and writes nothing while a replaced value, in its JSON-escaped form or not, is
// still in any file.
func scrub(raw, output string, replace replacements) error {
	entries, err := os.ReadDir(raw)
	if err != nil {
		return err
	}
	files := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return fmt.Errorf("the capture holds %s, which is not a regular file", entry.Name())
		}
		if files[entry.Name()], err = os.ReadFile(filepath.Join(raw, entry.Name())); err != nil {
			return err
		}
	}
	var record dbgauge.CaptureRecord
	if err := json.Unmarshal(files[dbgauge.CaptureRecordFile], &record); err != nil {
		return fmt.Errorf("the capture's %s: %w", dbgauge.CaptureRecordFile, err)
	}
	placeholders := map[string]string{}
	for _, pair := range replace {
		placeholders[pair[0]] = pair[1]
	}
	if data, ok := files["instance.json"]; ok {
		var instance scrubbedInstance
		if err := json.Unmarshal(data, &instance); err != nil {
			return fmt.Errorf("the capture's instance.json: %w", err)
		}
		for value, placeholder := range map[string]string{
			instance.ServiceAccountEmailAddress:   "example-account@gcp-sa-cloud-sql.iam.gserviceaccount.com",
			instance.ServerCaCert.Cert:            "example-certificate",
			instance.ServerCaCert.SHA1Fingerprint: "example-fingerprint",
			instance.ServerCaCert.CommonName:      "example-common-name",
		} {
			if value != "" {
				placeholders[value] = placeholder
			}
		}
		for i, address := range instance.IPAddresses {
			if address.IPAddress != "" {
				placeholders[address.IPAddress] = fmt.Sprintf("192.0.2.%d", i+1)
			}
		}
	}
	if err := pageTokens(record, files, placeholders); err != nil {
		return err
	}
	olds := make([]string, 0, len(placeholders))
	for old := range placeholders {
		olds = append(olds, old)
	}
	// The longest first, so a value holding a shorter one is replaced whole.
	slices.SortFunc(olds, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	for name, data := range files {
		for _, old := range olds {
			data = bytes.ReplaceAll(data, []byte(jsonEscape(old)), []byte(jsonEscape(placeholders[old])))
			data = bytes.ReplaceAll(data, []byte(old), []byte(placeholders[old]))
		}
		for _, old := range olds {
			if bytes.Contains(data, []byte(old)) || bytes.Contains(data, []byte(jsonEscape(old))) {
				return fmt.Errorf("after the scrub %s still holds the value replaced by %q", name, placeholders[old])
			}
		}
		files[name] = data
	}
	for name, data := range files {
		var answer struct {
			NextPageToken string `json:"nextPageToken"`
		}
		if strings.Contains(name, "-page-") && json.Unmarshal(data, &answer) == nil && answer.NextPageToken != "" && !pagePlaceholder.MatchString(answer.NextPageToken) {
			return fmt.Errorf("after the scrub %s still holds a page token that is not page-N", name)
		}
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	if existing, err := os.ReadDir(output); err != nil || len(existing) != 0 {
		return fmt.Errorf("the output %s must be empty or absent (%v)", output, err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(output, name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// pageTokens gives each page token of record's series its placeholder, page-<n> for the token
// that asks for page n, after checking that the series' next request sent that token back.
func pageTokens(record dbgauge.CaptureRecord, files map[string][]byte, placeholders map[string]string) error {
	pending := map[string]string{} // series → the token its last page answered
	pages := map[string]int{}      // series → the pages read
	for _, request := range record.Requests {
		series, _, paged := strings.Cut(request.File, "-page-")
		if !paged {
			continue
		}
		pages[series]++
		sent := request.Query.Get("pageToken")
		if want := pending[series]; sent != want {
			return fmt.Errorf("page %d of %s sent a page token that is not the one page %d answered", pages[series], series, pages[series]-1)
		}
		var answer struct {
			NextPageToken string `json:"nextPageToken"`
		}
		if request.Status == 200 {
			if err := json.Unmarshal(files[request.File], &answer); err != nil {
				return fmt.Errorf("the capture's %s: %w", request.File, err)
			}
		}
		pending[series] = answer.NextPageToken
		if answer.NextPageToken != "" {
			placeholders[answer.NextPageToken] = fmt.Sprintf("page-%d", pages[series]+1)
		}
	}
	return nil
}

// jsonEscape is s as it reads inside a JSON string, without the quotes.
func jsonEscape(s string) string {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s)
	return strings.TrimSuffix(strings.TrimSuffix(data.String(), "\n"), `"`)[1:]
}
