package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestStallNoticeReadmeNamesEveryClaim checks the associations a reader relies on: each
// phase/cause has its own row, each row names checked properties and reached witnesses,
// and even a wildcard must name at least one property of this model, not another model.
func TestStallNoticeReadmeNamesEveryClaim(t *testing.T) {
	t.Parallel()
	checkStallModelReadme(t, "stall-notice")
}

func TestStallR4ReadmeNamesEveryClaim(t *testing.T) {
	t.Parallel()
	checkStallModelReadme(t, "stall-notice-stalls")
}

func checkStallModelReadme(t *testing.T, modelID string) {
	t.Helper()
	root := filepath.Join("..", "..", "..", "..")
	readme, err := os.ReadFile(filepath.Join(root, "tests", "models", modelID, "README.md"))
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
		if model.ID == modelID {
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
	for _, control := range []string{"row-removed", "missing-property", "unmatched-wildcard", "underscored-property", "unquoted-property"} {
		t.Run(control, func(t *testing.T) {
			mutated, err := stallReadmeControl(text, control)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkStallReadme(mutated, properties); err == nil {
				t.Fatalf("README control %s was accepted", control)
			} else {
				t.Logf("README control %s refused: %v", control, err)
			}
		})
	}
	if err := checkStallReadme(text, properties); err != nil {
		t.Fatal(err)
	}
	if modelID == "stall-notice-stalls" {
		return
	}
	t.Run("rates", func(t *testing.T) {
		directory := filepath.Join(root, "tests", "models", "stall-notice", "rates")
		mutated, err := stallReadmeControl(text, "rate-cell")
		if err != nil {
			t.Fatal(err)
		}
		if output, err := checkStallReadmeRateCells(directory, mutated); err == nil || !strings.Contains(output, "README rate cell") {
			t.Fatalf("changed-rate-cell control did not fail on the measured value: %v\n%s", err, output)
		} else {
			t.Logf("changed-rate-cell control refused: %s", output)
		}
		for _, args := range [][]string{{"-B", "-m", "unittest", "-v", "test_rates.py", "test_readme_rates.py"}, {"-B", "measure.py", "check"}} {
			cmd := exec.Command("python3", args...)
			cmd.Dir = directory
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("rates check %v: %v\n%s", args, err, output)
			}
			t.Logf("%s", output)
		}
		output, err := checkStallReadmeRateCells(directory, text)
		if err != nil {
			t.Fatalf("README's printed rate cells differ from the measurements: %v\n%s", err, output)
		}
		t.Log(output)
	})
}

func checkStallReadmeRateCells(directory, text string) (string, error) {
	cmd := exec.Command("python3", "-B", "readme_rates.py", "--stdin")
	cmd.Dir = directory
	cmd.Stdin = strings.NewReader(text)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func checkStallReadme(text string, properties map[string]string) error {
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
	if properties["r4Told"] != "" {
		required = nil
		for _, cause := range r4Causes {
			for _, at := range append(append([]string{}, r4Phases...), "held at a standing phase") {
				required = append(required, at+"/"+cause)
			}
		}
	} else {
		for i := range required {
			required[i] += "/confirmed conflict"
		}
		required = append(required, "phase change/undelivered conflict")
	}
	rows, named := map[string]bool{}, map[string]bool{}
	section := ""
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "| Phase | Cause |"):
			section = "claims"
			continue
		case strings.HasPrefix(line, "| Property |"):
			section = "properties"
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
		if section == "claims" {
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
		} else {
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
	for _, identity := range required {
		if !rows[identity] {
			return fmt.Errorf("claims table has no row for %s", identity)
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
	if control == "rate-cell" {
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
	}
	index := slices.IndexFunc(lines, func(line string) bool {
		return strings.HasPrefix(line, "| reviewing, after the technical review |") ||
			strings.HasPrefix(line, "| admitted | checks-failed |")
	})
	if index == -1 {
		return "", fmt.Errorf("control cannot find a policy claim row")
	}
	baseProperty := "told"
	if strings.Contains(text, "| `r4Told` |") {
		baseProperty = "r4Told"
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
			cells[8] = " `" + baseProperty + "`, `missing_property` "
		}
		if control == "unquoted-property" {
			cells[8] = " `" + baseProperty + "`, missingProperty "
		}
		lines[index] = strings.Join(cells, "|")
	default:
		return "", fmt.Errorf("unknown README control %q", control)
	}
	return strings.Join(lines, "\n"), nil
}
