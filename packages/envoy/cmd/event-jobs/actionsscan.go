package main

import (
	"encoding/json"
	"io"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/joblogrefusals"
)

func scanActionsLog(input io.Reader, output io.Writer) error {
	records, err := joblogrefusals.Scan(input)
	if records == nil {
		records = []joblogrefusals.Record{}
	}
	return json.NewEncoder(output).Encode(struct {
		Records  []joblogrefusals.Record `json:"records"`
		Complete bool                    `json:"complete"`
	}{records, err == nil})
}
