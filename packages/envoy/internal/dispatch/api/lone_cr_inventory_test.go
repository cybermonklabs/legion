package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

// identifierInventoryPath is the one list of every route, method, version, field and branch that
// reads an identifier, which the api tests and the process test each read.
const identifierInventoryPath = "testdata/identifier-inventory.json"

// identifierInventory is the part of identifierInventoryPath the api tests read.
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
		Status int    `json:"status"`
		Code   string `json:"code"`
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

// The classes of an entry, which the inventory's provenanceLegend defines.
const (
	classRefuses      = "refuses"
	classCompat       = "compat"
	classReads        = "reads"
	classUnreadAtBase = "unread-at-base"
)

// classRules is, for each class, what an entry of the class holds, as each rule an entry breaks.
// A class it does not name is one no api test knows how to read, so the inventory is refused.
var classRules = map[string]func(entry identifierEntry) []string{
	classRefuses: func(entry identifierEntry) []string {
		var broken []string
		if isReadMethod(entry.Method) {
			broken = append(broken, "a refusal of a "+entry.Method)
		}
		if entry.Status < 400 || entry.Status > 499 || entry.Code == "" {
			broken = append(broken, fmt.Sprintf("a refusal answered %d %q, no 4xx with a code", entry.Status, entry.Code))
		}
		if entry.Control == nil && entry.NoControl == "" {
			broken = append(broken, "no control and no noControl saying why")
		}
		return broken
	},
	classCompat: func(entry identifierEntry) []string {
		var broken []string
		if isReadMethod(entry.Method) {
			broken = append(broken, "compat forms of a "+entry.Method)
		}
		if entry.Control != nil || entry.NoControl == "" {
			broken = append(broken, "a control, or no noControl naming the refusal every form meets")
		}
		if len(entry.Compat) == 0 {
			broken = append(broken, "no compat form")
		}
		if entry.Status < 400 || entry.Status > 499 || entry.Code == "" {
			broken = append(broken, fmt.Sprintf("a refusal answered %d %q, no 4xx with a code", entry.Status, entry.Code))
		}
		return broken
	},
	classReads: func(entry identifierEntry) []string {
		var broken []string
		if !isReadMethod(entry.Method) {
			broken = append(broken, "a read of a "+entry.Method)
		}
		if entry.Control != nil || entry.Code != "" {
			broken = append(broken, "a control or a refusal code on a read no build refuses")
		}
		return broken
	},
	classUnreadAtBase: func(entry identifierEntry) []string {
		var broken []string
		if isReadMethod(entry.Method) {
			broken = append(broken, "an unread field of a "+entry.Method)
		}
		if entry.Control != nil || entry.NoControl == "" {
			broken = append(broken, "a control, or no noControl naming the change that stopped the base build's read")
		}
		if len(entry.Compat) > 0 || len(entry.AnsweredBy) > 0 {
			broken = append(broken, "a compat form or an answeredBy form, where every lone-CR form is answered as the ordinary form is")
		}
		if len(entry.Via) > 0 {
			broken = append(broken, "a via, where the base build passes the field through no boundary")
		}
		if entry.Unreachable {
			broken = append(broken, "unreachable, where every lone-CR form is a case")
		}
		if entry.Code != "" || entry.Status != entry.Ordinary.Status || entry.Ordinary.Status < 200 || entry.Ordinary.Status > 299 {
			broken = append(broken, fmt.Sprintf("status %d code %q, where every build answers each form with the ordinary status (%d), a 2xx", entry.Status, entry.Code, entry.Ordinary.Status))
		}
		return broken
	},
}

func isReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

// unknownClasses names each entry of entries whose class classRules does not name.
func unknownClasses(entries []identifierEntry) []string {
	var unknown []string
	for _, entry := range entries {
		if _, known := classRules[entry.Class]; !known {
			unknown = append(unknown, fmt.Sprintf("%s: class %q is none of %q", entry.named(), entry.Class, slices.Sorted(maps.Keys(classRules))))
		}
	}
	return unknown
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
	if unknown := unknownClasses(inventory.Entries); len(unknown) > 0 {
		t.Fatalf("%s holds entries of a class the api tests do not know:\n\t%s", identifierInventoryPath, strings.Join(unknown, "\n\t"))
	}
	return inventory
}

// TestEveryInventoryEntryHoldsToItsClass holds each entry of the inventory to the rules of its
// class (classRules), and names an entry of a class no api test knows.
func TestEveryInventoryEntryHoldsToItsClass(t *testing.T) {
	t.Parallel()
	for _, entry := range readIdentifierInventory(t).Entries {
		for _, broken := range classRules[entry.Class](entry) {
			t.Errorf("%s, class %s: %s", entry.named(), entry.Class, broken)
		}
	}

	t.Run("a broken rule or an unknown class is named", func(t *testing.T) {
		const unread = `"id":"unread","method":"DELETE","class":"unread-at-base","noControl":"the base build reads no actor","ordinary":{"status":204}`
		for _, row := range []struct {
			name, fields string
			breaks       bool
		}{
			{"the ordinary status", `"status":204`, false},
			{"a refusal status", `"status":400,"code":"ACTOR_KIND"`, true},
			{"a control", `"status":204,"control":{"form":"interior"}`, true},
			{"a compat form", `"status":204,"compat":[{"form":"only"}]`, true},
			{"a via", `"status":204,"via":["correctionActor"]`, true},
		} {
			var entry identifierEntry
			if err := json.Unmarshal([]byte("{"+unread+","+row.fields+"}"), &entry); err != nil {
				t.Fatal(err)
			}
			if broken := classRules[classUnreadAtBase](entry); (len(broken) > 0) != row.breaks {
				t.Errorf("an unread-at-base entry with %s breaks %q, want it to break a rule %t", row.name, broken, row.breaks)
			}
		}
		if got := unknownClasses([]identifierEntry{{ID: "x", Class: "refused-later"}}); len(got) != 1 || !strings.Contains(got[0], `"refused-later"`) {
			t.Errorf("an unknown class is named %q, want it named", got)
		}
	})
}
