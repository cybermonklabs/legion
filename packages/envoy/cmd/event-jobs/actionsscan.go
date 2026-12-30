package main

import (
	"encoding/json"
	"io"
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/joblogrefusals"
)

var (
	actionsCredential = regexp.MustCompile(`^(?:(?:installation|user)(?::[1-9][0-9]{0,19})?|actions-job-token|github-read-spend-loaders)$`)
	actionsRequestID  = regexp.MustCompile(`(?i)^[0-9a-f]{2,16}(?::[0-9a-f]{1,16}){3,7}$`)
)

func scanActionsLog(input io.Reader, output io.Writer) error {
	records, err := joblogrefusals.Scan(input)
	if records == nil {
		records = []joblogrefusals.Record{}
	}
	for i := range records {
		record := &records[i]
		if !actionsCredential.MatchString(record.Credential) {
			record.Credential = joblogrefusals.UnknownCredential
		}
		if record.Request != "" && !actionsRequestID.MatchString(record.Request) {
			record.Request = ""
			if record.Identity == joblogrefusals.IdentityRequest {
				record.Identity = joblogrefusals.IdentityNone
			}
		}
	}
	return json.NewEncoder(output).Encode(struct {
		Records  []joblogrefusals.Record `json:"records"`
		Complete bool                    `json:"complete"`
	}{records, err == nil})
}
