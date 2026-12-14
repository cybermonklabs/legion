package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testmodels/stallrates"
)

// TestStallNoticeReadmeNamesEveryClaim checks the associations a reader relies on: each
// phase/cause has its own row, each row names checked properties and reached witnesses,
// and even a wildcard must name at least one property of this model, not another model.
// The phases are phase.All's: each member has a claim row or names why it has none.
func TestStallNoticeReadmeNamesEveryClaim(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..", "..")
	readme, err := os.ReadFile(filepath.Join(root, "tests", "models", "stall-notice", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "tests", "models", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Models []struct {
			ID         string `json:"id"`
			Properties []struct {
				Name string `json:"name"`
				Kind string `json:"kind"`
			} `json:"properties"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	properties := map[string]string{}
	for _, model := range manifest.Models {
		if model.ID == "stall-notice" {
			for _, property := range model.Properties {
				properties[property.Name] = property.Kind
			}
		}
	}
	text := string(readme)
	if control := os.Getenv("STALL_NOTICE_README_CONTROL"); control != "" {
		text, err = stallReadmeControl(text, control)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := checkStallReadme(text, properties, phase.All); err != nil {
		t.Fatal(err)
	}
	for _, control := range []string{"row-removed", "missing-property", "unmatched-wildcard", "underscored-property", "unquoted-property",
		"step-row-removed", "reason-removed", "phase-unknown"} {
		t.Run(control, func(t *testing.T) {
			mutated, err := stallReadmeControl(text, control)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkStallReadme(mutated, properties, phase.All); err == nil {
				t.Fatalf("README control %s was accepted", control)
			} else {
				t.Logf("README control %s refused: %v", control, err)
			}
		})
	}
	t.Run("a phase.All member the census does not know", func(t *testing.T) {
		if err := checkStallReadme(text, properties, append(slices.Clone(phase.All), "drafting")); err == nil {
			t.Fatal("the census accepted a phase.All member with no claim row and no reason")
		} else {
			t.Logf("refused: %v", err)
		}
	})
	t.Run("rates", func(t *testing.T) {
		directory := filepath.Join(root, "tests", "models", "stall-notice", "rates")
		summary, err := stallrates.Check(directory, filepath.Join(directory, "expected.json"))
		if err != nil {
			t.Fatalf("the committed rates differ from expected.json: %v", err)
		}
		mutated, err := stallReadmeControl(text, "rate-cell")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stallrates.CheckReadme(mutated, summary); err == nil || !strings.Contains(err.Error(), "README rate cell") {
			t.Fatalf("changed-rate-cell control did not fail on the measured value: %v", err)
		} else {
			t.Logf("changed-rate-cell control refused: %v", err)
		}
		count, err := stallrates.CheckReadme(text, summary)
		if err != nil {
			t.Fatalf("README's printed rate cells differ from the measurements: %v", err)
		}
		t.Logf("README's %d rate cells match the measurements", count)
	})
}

// checkStallReadme holds the README's claim table to the manifest's properties and to members, the
// phases of phase.All: each member has a claim row, or a row of the table of phases left out that
// names its reason, and not both.
func checkStallReadme(text string, properties map[string]string, members []phase.Phase) error {
	if len(properties) == 0 {
		return fmt.Errorf("the manifest has no stall-notice properties: comparison is UNKNOWN")
	}
	// These are distinct policy cases, not just the tokens before a comma. In particular,
	// dropping the post-review row must not be hidden by the pre-review row remaining.
	required := []string{
		"admitted", "awaiting_children", "planning, before implementing", "planning, after implementing",
		"implementing", "testing", "reviewing, before the technical review", "reviewing, after the technical review",
		"accepting, final step", "accepting, before a planner", "retro", "merging", "held at a standing phase",
	}
	rows, named, omitted := map[string]bool{}, map[string]bool{}, map[string]string{}
	section := ""
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "| Phase | Cause |"):
			section = "claims"
			continue
		case strings.HasPrefix(line, "| Property |"):
			section = "properties"
			continue
		case strings.HasPrefix(line, "| Phase left out |"):
			section = "omitted"
			continue
		case !strings.HasPrefix(line, "|"):
			section = ""
			continue
		case strings.HasPrefix(line, "| ---"):
			continue
		}
		if section == "" {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for n := range cells {
			cells[n] = strings.TrimSpace(cells[n])
		}
		switch section {
		case "omitted":
			if len(cells) != 2 {
				return fmt.Errorf("phase left out has %d cells, want 2: %s", len(cells), line)
			}
			name := strings.Trim(cells[0], "`")
			if _, twice := omitted[name]; twice {
				return fmt.Errorf("phase %s is left out twice", name)
			}
			omitted[name] = cells[1]
		case "claims":
			if len(cells) != 9 {
				return fmt.Errorf("claim row has %d cells, want 9: %s", len(cells), line)
			}
			identity := cells[0] + "/" + cells[1]
			if rows[identity] {
				return fmt.Errorf("duplicate claim row %s", identity)
			}
			rows[identity] = true
			for n, cell := range cells {
				if cell == "" {
					return fmt.Errorf("claim row %s has an empty column %d", identity, n+1)
				}
			}
			if err := stallReadmeReferences(cells[7], properties, false, nil); err != nil {
				return fmt.Errorf("claim row %s: %w", identity, err)
			}
			if err := stallReadmeReferences(cells[8], properties, true, nil); err != nil {
				return fmt.Errorf("claim row %s witness: %w", identity, err)
			}
		default:
			if len(cells) != 4 {
				return fmt.Errorf("property row has %d cells, want 4: %s", len(cells), line)
			}
			if err := stallReadmeReferences(cells[0], properties, false, named); err != nil {
				return err
			}
			if err := stallReadmeReferences(cells[3], properties, false, nil); err != nil {
				return fmt.Errorf("property %s evidence: %w", cells[0], err)
			}
		}
	}
	for _, want := range required {
		if !rows[want+"/confirmed conflict"] {
			return fmt.Errorf("claims table has no row for %s / confirmed conflict", want)
		}
	}
	if !rows["phase change/undelivered conflict"] {
		return fmt.Errorf("claims table has no row for phase change / undelivered conflict")
	}
	for _, member := range members {
		name := string(member)
		covered := false
		for identity := range rows {
			cell, _, _ := strings.Cut(identity, "/")
			if cell == name || strings.HasPrefix(cell, name+",") || strings.HasPrefix(cell, name+" ") {
				covered = true
			}
		}
		reason, left := omitted[name]
		switch {
		case covered && left:
			return fmt.Errorf("phase %s has a claim row and is also left out", name)
		case !covered && !left:
			return fmt.Errorf("phase.All member %s has no claim row and names no reason it is left out", name)
		case left && reason == "":
			return fmt.Errorf("phase %s is left out with no reason", name)
		}
	}
	for name := range omitted {
		if !slices.Contains(members, phase.Phase(name)) {
			return fmt.Errorf("the README leaves out %s, which is no member of phase.All", name)
		}
	}
	for name, kind := range properties {
		if kind != "witness" && !named[name] {
			return fmt.Errorf("the manifest holds %s property %s, absent from the property table", kind, name)
		}
	}
	return nil
}

var stallReadmeReference = regexp.MustCompile("`([^`]+)`")

func stallReadmeReferences(cell string, properties map[string]string, witnesses bool, named map[string]bool) error {
	refs := stallReadmeReference.FindAllStringSubmatch(cell, -1)
	if len(refs) == 0 {
		return fmt.Errorf("no property reference in %q", cell)
	}
	if strings.Trim(stallReadmeReference.ReplaceAllString(cell, ""), " ,\t") != "" {
		return fmt.Errorf("unrecognized property reference in %q", cell)
	}
	for _, ref := range refs {
		matches := 0
		for name, kind := range properties {
			match, err := filepath.Match(ref[1], name)
			if err != nil {
				return err
			}
			if match {
				// A row's witness shows its case is reached: by a trace of a witness, or by the
				// counterexample an expected violation must produce (a never-receipt control).
				if witnesses && kind != "witness" && kind != "violate" {
					return fmt.Errorf("%s is neither a witness nor an expected violation", name)
				}
				matches++
				if named != nil {
					named[name] = true
				}
			}
		}
		if matches == 0 {
			return fmt.Errorf("property %s matches no property in the manifest's stall-notice entry", ref[1])
		}
	}
	return nil
}

// Mutations change only an in-memory copy, so controls never race another check or edit.
func stallReadmeControl(text, control string) (string, error) {
	lines := strings.Split(text, "\n")
	switch control {
	case "rate-cell":
		index := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "| Merged PRs |") })
		if index < 0 {
			return "", fmt.Errorf("control cannot find the merged-PR rate row")
		}
		cells := strings.Split(lines[index], "|")
		if len(cells) != 5 {
			return "", fmt.Errorf("control expected a three-column rates row")
		}
		cells[3] = " 0 "
		lines[index] = strings.Join(cells, "|")
		return strings.Join(lines, "\n"), nil
	case "step-row-removed":
		kept := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.HasPrefix(line, "| step") })
		if len(kept) == len(lines) {
			return "", fmt.Errorf("control cannot find a step claim row")
		}
		return strings.Join(kept, "\n"), nil
	case "reason-removed", "phase-unknown":
		index := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "| `verifying` |") })
		if index < 0 {
			return "", fmt.Errorf("control cannot find the verifying row of the phases left out")
		}
		if control == "reason-removed" {
			lines[index] = "| `verifying` |  |"
		} else {
			lines = slices.Insert(lines, index+1, "| `drafting` | no such phase |")
		}
		return strings.Join(lines, "\n"), nil
	}
	index := slices.IndexFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "| reviewing, after the technical review |")
	})
	if index == -1 {
		return "", fmt.Errorf("control cannot find the post-review claim row")
	}
	switch control {
	case "row-removed":
		lines = slices.Delete(lines, index, index+1)
	case "missing-property", "unmatched-wildcard", "underscored-property", "unquoted-property":
		cells := strings.Split(lines[index], "|")
		if len(cells) != 11 {
			return "", fmt.Errorf("control expected a nine-column claim row")
		}
		cells[8] = " `missingProperty` "
		if control == "unmatched-wildcard" {
			cells[8] = " `missingProperty*` "
		}
		if control == "underscored-property" {
			cells[8] = " `told`, `missing_property` "
		}
		if control == "unquoted-property" {
			cells[8] = " `told`, missingProperty "
		}
		lines[index] = strings.Join(cells, "|")
	default:
		return "", fmt.Errorf("unknown README control %q", control)
	}
	return strings.Join(lines, "\n"), nil
}
