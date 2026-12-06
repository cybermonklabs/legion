package raw

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// CensusInventory records the actual unfiltered query and page chain. Complete
// means discovery exhausted the listing, not that historical base membership is known.
type CensusInventory struct {
	Query    string       `json:"query"`
	ReadAt   time.Time    `json:"read_at"`
	Complete bool         `json:"complete"`
	Pages    []CensusPage `json:"pages"`
}

type CensusPage struct {
	Path   string    `json:"path"`
	Link   string    `json:"link"`
	Next   string    `json:"next"`
	ReadAt time.Time `json:"read_at"`
}

// CensusPageRecord keeps each response with its actual request and pagination
// evidence. The whole listing is one atomically published raw JSONL file, so a
// resume cannot take the responses without their exhaustion evidence or vice versa.
type CensusPageRecord struct {
	CensusPage
	Pulls json.RawMessage `json:"pulls"`
}

func ParseCensusPageRecord(body []byte) (CensusPageRecord, []PullRequest, error) {
	var record CensusPageRecord
	if err := decodeStrict(body, &record); err != nil {
		return CensusPageRecord{}, nil, err
	}
	if !strings.HasPrefix(record.Path, "/") || record.ReadAt.IsZero() || record.Next != "" && !strings.HasPrefix(record.Next, "/") {
		return CensusPageRecord{}, nil, errors.New("an inventory page lacks its request path or read time, or has an invalid next path")
	}
	pulls, err := ParsePulls(record.Pulls)
	return record, pulls, err
}

func (i CensusInventory) Validate() error {
	if i.Query == "" || i.ReadAt.IsZero() || len(i.Pages) == 0 || i.Pages[0].Path != i.Query {
		return errors.New("inventory lacks its query, read time or first page")
	}
	for at, page := range i.Pages {
		if !strings.HasPrefix(page.Path, "/") || page.ReadAt.IsZero() {
			return errors.New("inventory page lacks its actual path or read time")
		}
		if at > 0 && i.Pages[at-1].Next != page.Path {
			return errors.New("inventory page chain has a missing or extra page")
		}
	}
	if i.Complete != (i.Pages[len(i.Pages)-1].Next == "") {
		return errors.New("inventory completeness contradicts its final page")
	}
	return nil
}

func (r *CapacityRepository) appendInventory(record CensusPageRecord, pulls []PullRequest) error {
	if r.Inventory == nil {
		r.Inventory = &CensusInventory{Query: record.Path}
	} else if r.Inventory.Complete || r.Inventory.Pages[len(r.Inventory.Pages)-1].Next != record.Path {
		return errors.New("inventory has an extra page or a gap in its recorded pagination")
	}
	r.Inventory.ReadAt = record.ReadAt
	r.Inventory.Complete = record.Next == ""
	r.Inventory.Pages = append(r.Inventory.Pages, record.CensusPage)
	r.Census = append(r.Census, pulls...)
	return nil
}
