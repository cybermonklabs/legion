package w3

import (
	"fmt"
	"os"
	"strings"
)

// SpecTest is one test name the spec's text names, as w2tests found it at the head: At is the
// repository file and line that declare it there, "-" when the head declares none.
type SpecTest struct{ Name, Status, At string }

// ReadSpecTests reads w2tests' listing: comment lines start with "#", and the first other line is
// the header.
func ReadSpecTests(name string) ([]SpecTest, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var header map[string]int
	var out []SpecTest
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if header == nil {
			header = map[string]int{}
			for i, f := range fields {
				header[f] = i
			}
			for _, column := range []string{"name", "status", "at"} {
				if _, ok := header[column]; !ok {
					return nil, fmt.Errorf("%s: no %s column", name, column)
				}
			}
			continue
		}
		if len(fields) != len(header) {
			return nil, fmt.Errorf("%s: %d fields, want %d: %q", name, len(fields), len(header), line)
		}
		out = append(out, SpecTest{Name: fields[header["name"]], Status: fields[header["status"]], At: fields[header["at"]]})
	}
	return out, nil
}

// specTestSection lists the tests the spec names: those the head declares on one line, by name,
// since w2tests' listing in the evidence gives each one's file and line; then, for each one the
// head lacks, what became of the carried pull request's declaration of it.
func specTestSection(tests []SpecTest, carried, manifest Table) string {
	var found []string
	var absent strings.Builder
	for _, t := range tests {
		if t.Status == "found" {
			found = append(found, "`"+t.Name+"`")
			continue
		}
		absent.WriteString(absentSpecTestLine(t, carried, manifest))
	}
	var b strings.Builder
	if len(found) > 0 {
		fmt.Fprintf(&b, "- At the head (W2's listing in the evidence gives each file and line): %s.\n", strings.Join(found, ", "))
	}
	b.WriteString(absent.String())
	return b.String()
}

// absentSpecTestLine says, for a test the spec names that the head lacks, what became of the
// carried pull request's declaration of it, by its item's end.
func absentSpecTestLine(t SpecTest, carried, manifest Table) string {
	for _, row := range carried.Rows {
		if row["declaration"] != t.Name || row["kind"] != "declaration" {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "- `%s`: absent at the head; #%s declares it in `%s` (#%s/%s), end %s", t.Name, row["pr"], shortPath(row["file"]), row["pr"], row["group"], row["end"])
		switch row["end"] {
		case "1":
			fmt.Fprintf(&b, ", carried as `%s`", shortPath(row["symbol"]))
			if c := Fields(row["adapt_commit"]); len(c) > 0 {
				fmt.Fprintf(&b, ", adapted in %s", codeList(c))
			}
		case "2", "3":
			if row["main_commit"] != "" {
				fmt.Fprintf(&b, " at `%s`", row["main_commit"])
			}
			if row["main_symbol"] != "" {
				fmt.Fprintf(&b, " (`%s`)", shortPath(row["main_symbol"]))
			}
		}
		if links := Fields(row["link"]); len(links) > 0 {
			fmt.Fprintf(&b, "; %s", strings.Join(links, ", "))
		}
		var controls []string
		for _, arm := range manifest.Rows {
			if arm["test"] == t.Name {
				controls = append(controls, arm["id"])
			}
		}
		if len(controls) > 0 {
			fmt.Fprintf(&b, "; control %s", codeList(controls))
		}
		if row["run"] != "" {
			fmt.Fprintf(&b, "; run `%s`", row["run"])
		}
		b.WriteString(".\n")
		return b.String()
	}
	return fmt.Sprintf("- `%s`: absent at the head, and no pull request of the table declares it.\n", t.Name)
}
