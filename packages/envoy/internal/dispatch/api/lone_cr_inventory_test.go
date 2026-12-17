package api

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// identifierInventoryPath is the one list of every route, method, version, field and branch that
// reads an identifier, which the api tests and the process test each read.
const identifierInventoryPath = "testdata/identifier-inventory.json"

// identifierInventory is the part of identifierInventoryPath the api tests read. It is declared
// apart from the inventory guard, which builds without -race, because the keyed-state and
// refusal-row tests read it in the race build too.
type identifierInventory struct {
	Entries          []identifierEntry          `json:"entries"`
	Boundaries       map[string]json.RawMessage `json:"boundaries"`
	UnconsumedInputs []identifierRoute          `json:"unconsumedInputs"`
	UnchangedReaders []identifierReader         `json:"unchangedReaders"`
	NotInventoried   []identifierRoute          `json:"notInventoried"`
}

// identifierEntry is one entry of identifierInventoryPath.
type identifierEntry struct {
	ID           string   `json:"id"`
	Row          int      `json:"row"`
	Method       string   `json:"method"`
	Pattern      string   `json:"pattern"`
	Version      int      `json:"version"`
	Field        string   `json:"field"`
	Branch       string   `json:"branch"`
	Class        string   `json:"class"`
	Code         string   `json:"code"`
	Status       int      `json:"status"`
	Keyed        bool     `json:"keyed"`
	TestHook     bool     `json:"testHook"`
	WarningBuild string   `json:"warningBuild"`
	Effects      []string `json:"effects"`
	Control      *struct {
		Form          string   `json:"form"`
		Forms         []string `json:"forms"`
		WarningStatus int      `json:"warningStatus"`
		WarningCode   string   `json:"warningCode"`
		NeedsCapture  bool     `json:"needsCapture"`
	} `json:"control"`
	NoControl string `json:"noControl"`
	// AnsweredBy maps a lone-CR form to the entry on the same route whose refusal answers that form
	// first.
	AnsweredBy map[string]string `json:"answeredBy"`
	// Compat is each lone-CR form the route still answers with the refusal it gave before the
	// lone-CR refusals.
	Compat   []identifierCompat `json:"compat"`
	Ordinary struct {
		Status int `json:"status"`
	} `json:"ordinary"`
	Boundary string `json:"boundary"`
	// Unreachable is whether no credential of the entry's branch reaches its field's read on the
	// mounted route; NoControl names the evidence.
	Unreachable bool `json:"unreachable"`
	// Via is, for an entry of row 1 or 2, the shared boundary functions its request passes through
	// on its branch, in call order; nil where the inventory names none.
	Via []string `json:"via"`
}

// identifierCompat is a compatibility form of an entry and what its answer stores: the effects it
// names, and its key's row where the key keeps the answer (KeyStoresAnswer).
type identifierCompat struct {
	Form            string   `json:"form"`
	Effects         []string `json:"effects"`
	KeyStoresAnswer bool     `json:"keyStoresAnswer"`
}

type identifierRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Field   string `json:"field"`
	Branch  string `json:"branch"`
	Reason  string `json:"reason"`
}

type identifierReader struct {
	Kind    string `json:"kind"`
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
}

// named is how a failure names the entry: its route, field and branch.
func (entry identifierEntry) named() string {
	return fmt.Sprintf("%s %s field %s branch %s (%s)", entry.Method, entry.Pattern, entry.Field, entry.Branch, entry.ID)
}

func readIdentifierInventory(t *testing.T) identifierInventory {
	t.Helper()
	raw, err := os.ReadFile(identifierInventoryPath)
	if err != nil {
		t.Fatalf("read %s: %v", identifierInventoryPath, err)
	}
	var inventory identifierInventory
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatalf("parse %s: %v", identifierInventoryPath, err)
	}
	if len(inventory.Entries) == 0 {
		t.Fatalf("%s holds no entries", identifierInventoryPath)
	}
	return inventory
}
