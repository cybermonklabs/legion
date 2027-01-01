// Command requiredcases judges a Go test's test.xml against the cases a declaration requires of
// it, for bazel/go/required-cases-check.sh, which runs it as
//
//	requiredcases <name> <declaration> <label> <test.xml> <skipped tests, |-separated> <tagged tests, |-separated>
//
// The tagged tests are a tagged test's selection (GO_TEST_TAG_SELECTOR), empty for an untagged
// test: each required case must be among them, and a shard is judged on its tests the tag selects.
//
// It is a Bazel-built input of the check, so the check needs no interpreter on the machine that
// runs the test.
package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 6 {
		fmt.Fprintln(stderr, "usage: requiredcases <name> <declaration> <label> <test.xml> <skipped tests, |-separated> <tagged tests, |-separated>")
		return 2
	}
	name, declared, label, report := args[0], args[1], args[2], args[3]
	skipped := lineSet(strings.Split(args[4], "|"))
	tagged := lineSet(strings.Split(args[5], "|"))
	refuse := func(message string, status int) int {
		fmt.Fprintf(stderr, "%s: %s: %s\n", name, label, message)
		return status
	}

	// A test with shards = 1 has one part, which runs without a shard's lists.
	declarationLabel := strings.TrimSuffix(label, "_shard_1")
	shardList, declaredList := getenv("GO_TEST_SHARD_TESTS"), getenv("GO_TEST_DECLARED_TESTS")
	var shardTests, binaryTests map[string]bool
	sharded := shardList != "" || declaredList != ""
	if sharded {
		index, indexErr := strconv.Atoi(strings.TrimSpace(getenv("TEST_SHARD_INDEX")))
		count, countErr := strconv.Atoi(strings.TrimSpace(getenv("TEST_TOTAL_SHARDS")))
		if indexErr != nil || countErr != nil {
			return refuse("missing or invalid shard index or count", 2)
		}
		if shardList == "" || declaredList == "" || count < 2 || index < 0 || index >= count {
			return refuse("invalid shard or missing test inventory", 2)
		}
		declarationLabel = strings.TrimSuffix(label, fmt.Sprintf("_shard_%d", index+1))
		if declarationLabel == label {
			return refuse(fmt.Sprintf("target label does not name shard %d", index+1), 2)
		}
		var err error
		if shardTests, err = inventory(shardList); err == nil {
			binaryTests, err = inventory(declaredList)
		}
		if err != nil {
			return refuse(fmt.Sprintf("cannot read the binary's test inventories: %v", err), 2)
		}
		if len(shardTests) == 0 || !subset(shardTests, binaryTests) {
			return refuse("the shard's test list is empty or names tests absent from the binary", 2)
		}
	}

	required, err := requiredCases(declared, declarationLabel)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	if len(required) == 0 {
		fmt.Fprintf(stderr, "%s: %s names no required case of %s\n", name, declared, declarationLabel)
		return 2
	}
	if len(tagged) > 0 {
		tops := map[string]bool{}
		for _, c := range required {
			tops[topLevel(c)] = true
		}
		if untagged := sortedKeys(tops, func(t string) bool { return !tagged[t] }); len(untagged) > 0 {
			return refuse("required tests the tag does not select: "+strings.Join(untagged, ", "), 1)
		}
	}
	if len(skipped) > 0 && !sharded {
		return refuse("-test.skip needs the binary's test inventory, which only a shard's run lists", 2)
	}
	if sharded {
		tops := map[string]bool{}
		for _, c := range required {
			tops[topLevel(c)] = true
		}
		if absent := sortedKeys(tops, func(t string) bool { return !binaryTests[t] }); len(absent) > 0 {
			return refuse("required tests missing from the binary: "+strings.Join(absent, ", "), 1)
		}
		if held := sortedKeys(skipped, func(t string) bool { return tops[t] }); len(held) > 0 {
			return refuse("-test.skip names required tests: "+strings.Join(held, ", "), 1)
		}
		if unknown := sortedKeys(skipped, func(t string) bool { return !binaryTests[t] }); len(unknown) > 0 {
			return refuse("-test.skip names tests missing from the binary: "+strings.Join(unknown, ", "), 1)
		}
		for t := range skipped {
			delete(shardTests, t)
		}
		if len(tagged) > 0 {
			maps.DeleteFunc(shardTests, func(t string, _ bool) bool { return !tagged[t] })
		}
		required = slices.DeleteFunc(required, func(c string) bool { return !shardTests[topLevel(c)] })
	}

	cases, err := readReport(report)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	if sharded {
		observed := map[string]bool{}
		for c := range cases {
			if !strings.Contains(c, "/") {
				observed[c] = true
			}
		}
		missing := sortedKeys(shardTests, func(t string) bool { return !observed[t] })
		unexpected := sortedKeys(observed, func(t string) bool { return !shardTests[t] })
		if len(missing) > 0 || len(unexpected) > 0 {
			return refuse(fmt.Sprintf("test.xml does not match the shard's test list (missing: %s; unexpected: %s)", pyList(missing), pyList(unexpected)), 1)
		}
	}
	var failed, missing []string
	for _, c := range required {
		if passed, ok := cases[c]; !ok {
			missing = append(missing, c)
		} else if !passed {
			failed = append(failed, c)
		}
	}
	slices.Sort(failed)
	slices.Sort(missing)
	if len(failed) > 0 {
		fmt.Fprintf(stderr, "%s: %s: required assertions were skipped or failed: %s\n", name, label, strings.Join(failed, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "%s: %s: missing passing assertions: %s\n", name, label, strings.Join(missing, ", "))
	}
	if len(failed) > 0 || len(missing) > 0 {
		return 1
	}
	fmt.Fprintf(stdout, "%s: %s: all %d required cases passed\n", name, label, len(required))
	return 0
}

func requiredCases(declared, label string) ([]string, error) {
	data, err := os.ReadFile(declared)
	if err != nil {
		return nil, fmt.Errorf("cannot read the declaration: %v", err)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s is not UTF-8", declared)
	}
	var declaration map[string]any
	if err := json.Unmarshal(data, &declaration); err != nil {
		return nil, fmt.Errorf("%s is no JSON object of labels: %v", declared, err)
	}
	if declaration == nil {
		return nil, fmt.Errorf("%s is no JSON object of labels: it is null", declared)
	}
	if escape := unpairedSurrogate(data); escape != "" {
		return nil, fmt.Errorf("%s escapes the unpaired surrogate %s", declared, escape)
	}
	switch v := declaration[label].(type) {
	case nil:
		return nil, nil
	case bool:
		if !v {
			return nil, nil
		}
	case float64:
		if v == 0 {
			return nil, nil
		}
	case string:
		if v == "" {
			return nil, nil
		}
	case map[string]any:
		if len(v) == 0 {
			return nil, nil
		}
	case []any:
		cases := make([]string, 0, len(v))
		for _, c := range v {
			name, ok := c.(string)
			if !ok {
				return nil, fmt.Errorf("%s: the cases of %s are no list of names", declared, label)
			}
			if topLevel(name) == "" {
				return nil, fmt.Errorf("%s: %s requires %s, which names no top-level test", declared, label, pyRepr(name))
			}
			cases = append(cases, name)
		}
		return cases, nil
	}
	return nil, fmt.Errorf("%s: the cases of %s are no list of names", declared, label)
}

func unpairedSurrogate(data []byte) string {
	escaped := func(at int) (uint64, bool) {
		if at+6 > len(data) || data[at] != '\\' || data[at+1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(string(data[at+2:at+6]), 16, 16)
		return n, err == nil
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		n, ok := escaped(i)
		switch {
		case !ok:
			i++
		case n >= 0xd800 && n <= 0xdbff:
			if low, ok := escaped(i + 6); ok && low >= 0xdc00 && low <= 0xdfff {
				i += 11
				continue
			}
			return string(data[i : i+6])
		case n >= 0xdc00 && n <= 0xdfff:
			return string(data[i : i+6])
		default:
			i += 5
		}
	}
	return ""
}

const (
	xmlNamespace   = "http://www.w3.org/XML/1998/namespace"
	xmlnsNamespace = "http://www.w3.org/2000/xmlns/"
)

type element struct {
	raw      xml.Name
	bindings map[string]string
	testcase string
}

var (
	xmlDeclaration      = regexp.MustCompile(`^version[ \t\r\n]*=[ \t\r\n]*("1\.[0-9]+"|'1\.[0-9]+')([ \t\r\n]+encoding[ \t\r\n]*=[ \t\r\n]*("[A-Za-z][A-Za-z0-9._-]*"|'[A-Za-z][A-Za-z0-9._-]*'))?([ \t\r\n]+standalone[ \t\r\n]*=[ \t\r\n]*("(yes|no)"|'(yes|no)'))?[ \t\r\n]*$`)
	documentType        = regexp.MustCompile(`^<!DOCTYPE[ \t\r\n]+[A-Za-z_][A-Za-z0-9._-]*(:[A-Za-z_][A-Za-z0-9._-]*)?([ \t\r\n]+(SYSTEM[ \t\r\n]+("[^"]*"|'[^']*')|PUBLIC[ \t\r\n]+("[- \r\na-zA-Z0-9'()+,./:=?;!*#@$_%]*"|'[- \r\na-zA-Z0-9()+,./:=?;!*#@$_%]*')[ \t\r\n]+("[^"]*"|'[^']*')))?[ \t\r\n]*>$`)
	characterReference  = regexp.MustCompile(`&#(x[0-9A-Fa-f]+|[0-9]+);`)
	attributeWhitespace = regexp.MustCompile("\r\n|[\t\n\r]")
)

func readReport(report string) (map[string]bool, error) {
	data, err := os.ReadFile(report)
	if err != nil {
		return nil, fmt.Errorf("cannot read rules_go's test.xml %s: %v", report, err)
	}
	malformed := func(why string) error {
		return fmt.Errorf("cannot read rules_go's test.xml %s: %s", report, why)
	}
	text := bytes.TrimPrefix(data, []byte("\ufeff"))
	if err := characters(text); err != nil {
		return nil, malformed(err.Error())
	}
	decoder := xml.NewDecoder(bytes.NewReader(text))
	cases := map[string]bool{}
	var root *xml.Name
	var open []element
	var naming error
	doctype := false
	for {
		offset := decoder.InputOffset()
		token, err := decoder.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, malformed(err.Error())
		}
		raw := text[offset:decoder.InputOffset()]
		switch t := token.(type) {
		case xml.StartElement:
			if root != nil && len(open) == 0 {
				return nil, malformed(fmt.Sprintf("a second element <%s> after the document element", rawName(t.Name)))
			}
			if t.Attr, err = attributes(t, raw); err != nil {
				return nil, malformed(err.Error())
			}
			var parent map[string]string
			if n := len(open); n > 0 {
				parent = open[n-1].bindings
			}
			name, attrs, bindings, err := resolve(t, parent)
			if err != nil {
				return nil, malformed(err.Error())
			}
			if root == nil {
				root = &name
			}
			if n := len(open); n > 0 && open[n-1].testcase != "" && name.Space == "" && (name.Local == "failure" || name.Local == "error" || name.Local == "skipped") {
				cases[open[n-1].testcase] = false
			}
			opened := element{raw: t.Name, bindings: bindings}
			if name.Space == "" && name.Local == "testcase" {
				caseName, named := attrs["name"]
				if _, repeated := cases[caseName]; caseName == "" || repeated {
					if naming == nil {
						shown := "None"
						if named {
							shown = pyRepr(caseName)
						}
						naming = fmt.Errorf("%s has an unnamed or repeated testcase %s", report, shown)
					}
				} else {
					cases[caseName] = true
					opened.testcase = caseName
				}
			}
			open = append(open, opened)
		case xml.EndElement:
			n := len(open)
			if n == 0 || open[n-1].raw != t.Name {
				return nil, malformed(fmt.Sprintf("the end tag </%s> closes no element of that name", rawName(t.Name)))
			}
			open = open[:n-1]
		case xml.CharData:
			cdata := bytes.HasPrefix(raw, []byte("<![CDATA["))
			if len(open) == 0 && (cdata || len(bytes.Trim(raw, " \t\r\n")) > 0) {
				return nil, malformed("text outside the document element")
			}
			if !cdata {
				if err := references(raw); err != nil {
					return nil, malformed(err.Error())
				}
			}
		case xml.ProcInst:
			if rest := raw[2+len(t.Target):]; strings.Contains(t.Target, ":") || !bytes.HasPrefix(rest, []byte("?>")) && !strings.ContainsRune(" \t\r\n", rune(rest[0])) {
				return nil, malformed(fmt.Sprintf("a processing instruction whose target %s holds a colon or runs into its data", t.Target))
			}
			if strings.EqualFold(t.Target, "xml") && (t.Target != "xml" || offset != 0 || !xmlDeclaration.Match(t.Inst)) {
				return nil, malformed("an XML declaration that is malformed or not at the start of the file")
			}
			if t.Target == "xml" {
				if err := declaredVersionAndEncoding(t.Inst); err != nil {
					return nil, malformed(err.Error())
				}
			}
		case xml.Directive:
			if root != nil || doctype || !documentType.Match(raw) {
				return nil, malformed("a markup declaration other than one DOCTYPE, with no internal subset, before the document element")
			}
			doctype = true
		}
	}
	if n := len(open); n > 0 {
		return nil, malformed(fmt.Sprintf("the file ends inside <%s>", rawName(open[n-1].raw)))
	}
	if root == nil {
		return nil, malformed("no element found")
	}
	if root.Space != "" || root.Local != "testsuites" {
		return nil, fmt.Errorf("%s is not rules_go's testsuites report", report)
	}
	if naming != nil {
		return nil, naming
	}
	return cases, nil
}

func declaredVersionAndEncoding(declaration []byte) error {
	m := xmlDeclaration.FindSubmatch(declaration)
	if version := string(m[1][1 : len(m[1])-1]); version != "1.0" {
		return fmt.Errorf("xml: unsupported version %q; only version 1.0 is supported", version)
	}
	if len(m[3]) == 0 {
		return nil
	}
	if encoding := string(m[3][1 : len(m[3])-1]); !strings.EqualFold(encoding, "utf-8") {
		return fmt.Errorf("xml: encoding %q declared but Decoder.CharsetReader is nil", encoding)
	}
	return nil
}

func attributes(t xml.StartElement, raw []byte) ([]xml.Attr, error) {
	if err := references(raw); err != nil {
		return nil, err
	}
	var normalized []byte
	start := 0
	for i := 0; i < len(raw); i++ {
		quote := raw[i]
		if quote != '"' && quote != '\'' {
			continue
		}
		end := i + 1 + bytes.IndexByte(raw[i+1:], quote)
		if value := raw[i+1 : end]; bytes.ContainsAny(value, "\t\n\r") {
			normalized = append(normalized, raw[start:i+1]...)
			normalized = append(normalized, attributeWhitespace.ReplaceAll(value, []byte(" "))...)
			start = end
		}
		if next := end + 1; next < len(raw) && !strings.ContainsRune(" \t\r\n/>", rune(raw[next])) {
			return nil, fmt.Errorf("no space between two attributes of <%s>", rawName(t.Name))
		}
		i = end
	}
	if normalized == nil {
		return t.Attr, nil
	}
	token, err := xml.NewDecoder(bytes.NewReader(append(normalized, raw[start:]...))).RawToken()
	if err != nil {
		return nil, err
	}
	return token.(xml.StartElement).Attr, nil
}

func characters(text []byte) error {
	if !utf8.Valid(text) {
		return errors.New("the file is not UTF-8")
	}
	for i, r := range string(text) {
		if r != '\t' && r != '\n' && r != '\r' && (r < 0x20 || r > 0xd7ff && r < 0xe000 || r > 0xfffd && r < 0x10000) {
			return fmt.Errorf("the character U+%04X at byte %d is not allowed in XML", r, i)
		}
	}
	return nil
}

func references(raw []byte) error {
	for _, match := range characterReference.FindAllSubmatch(raw, -1) {
		digits, base := match[1], 10
		if digits[0] == 'x' {
			digits, base = digits[1:], 16
		}
		if n, err := strconv.ParseUint(string(digits), base, 32); err == nil && n >= 0xd800 && n <= 0xdfff {
			return fmt.Errorf("a reference to the surrogate U+%04X", n)
		}
	}
	return nil
}

func resolve(t xml.StartElement, parent map[string]string) (xml.Name, map[string]string, map[string]string, error) {
	bindings, copied := parent, false
	bind := func(prefix, uri string) {
		if !copied {
			bindings, copied = map[string]string{}, true
			maps.Copy(bindings, parent)
		}
		bindings[prefix] = uri
	}
	seen := map[xml.Name]bool{}
	for _, a := range t.Attr {
		if !qualified(a.Name) {
			return xml.Name{}, nil, nil, fmt.Errorf("the attribute name %s is no qualified name", rawName(a.Name))
		}
		if seen[a.Name] {
			return xml.Name{}, nil, nil, fmt.Errorf("duplicate attribute %s in <%s>", rawName(a.Name), rawName(t.Name))
		}
		seen[a.Name] = true
		if (a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns") && strings.Contains(a.Value, "}") {
			return xml.Name{}, nil, nil, fmt.Errorf("%s=%q binds a namespace that holds }, the separator of an expanded name", rawName(a.Name), a.Value)
		}
		switch {
		case a.Name.Space == "xmlns":
			prefix := a.Name.Local
			switch {
			case prefix == "xmlns" || a.Value == xmlnsNamespace:
				return xml.Name{}, nil, nil, fmt.Errorf("%s=%q binds the reserved prefix or namespace of xmlns", rawName(a.Name), a.Value)
			case a.Value == "":
				return xml.Name{}, nil, nil, fmt.Errorf("%s=\"\" undeclares a prefix", rawName(a.Name))
			case (prefix == "xml") != (a.Value == xmlNamespace):
				return xml.Name{}, nil, nil, fmt.Errorf("%s=%q binds the prefix xml to another namespace, or another prefix to its namespace", rawName(a.Name), a.Value)
			}
			bind(prefix, a.Value)
		case a.Name.Space == "" && a.Name.Local == "xmlns":
			if a.Value == xmlNamespace || a.Value == xmlnsNamespace {
				return xml.Name{}, nil, nil, fmt.Errorf("xmlns=%q makes a reserved namespace the default", a.Value)
			}
			bind("", a.Value)
		}
	}
	lookup := func(prefix string) (string, error) {
		if prefix == "xml" {
			return xmlNamespace, nil
		}
		if uri, ok := bindings[prefix]; ok {
			return uri, nil
		}
		return "", fmt.Errorf("unbound prefix %s in <%s>", prefix, rawName(t.Name))
	}
	if !qualified(t.Name) {
		return xml.Name{}, nil, nil, fmt.Errorf("the element name %s is no qualified name", rawName(t.Name))
	}
	name := xml.Name{Space: bindings[""], Local: t.Name.Local}
	if t.Name.Space != "" {
		uri, err := lookup(t.Name.Space)
		if err != nil {
			return xml.Name{}, nil, nil, err
		}
		name.Space = uri
	}
	attrs := map[string]string{}
	expanded := map[xml.Name]bool{}
	for _, a := range t.Attr {
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			continue
		}
		full := xml.Name{Local: a.Name.Local}
		if a.Name.Space != "" {
			uri, err := lookup(a.Name.Space)
			if err != nil {
				return xml.Name{}, nil, nil, err
			}
			full.Space = uri
		}
		if expanded[full] {
			return xml.Name{}, nil, nil, fmt.Errorf("duplicate attribute {%s}%s in <%s>", full.Space, full.Local, rawName(t.Name))
		}
		expanded[full] = true
		if full.Space == "" {
			attrs[full.Local] = a.Value
		}
	}
	return name, attrs, bindings, nil
}

func qualified(n xml.Name) bool {
	if strings.Contains(n.Local, ":") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(n.Local)
	return n.Space == "" || first == '_' || unicode.IsLetter(first)
}

func rawName(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

func topLevel(c string) string {
	top, _, _ := strings.Cut(c, "/")
	return top
}

func inventory(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s is not UTF-8", path)
	}
	set := map[string]bool{}
	for _, line := range splitLines(string(data)) {
		set[line] = true
	}
	return set, nil
}

func splitLines(text string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch r {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			lines = append(lines, text[start:i])
			i += size
			start = i
		case '\r':
			lines = append(lines, text[start:i])
			i += size
			if i < len(text) && text[i] == '\n' {
				i++
			}
			start = i
		default:
			i += size
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func lineSet(lines []string) map[string]bool {
	set := map[string]bool{}
	for _, line := range lines {
		if line != "" {
			set[line] = true
		}
	}
	return set
}

func subset(small, large map[string]bool) bool {
	for t := range small {
		if !large[t] {
			return false
		}
	}
	return true
}

func sortedKeys(set map[string]bool, keep func(string) bool) []string {
	var kept []string
	for t := range set {
		if keep(t) {
			kept = append(kept, t)
		}
	}
	slices.Sort(kept)
	return kept
}

func pyList(names []string) string {
	shown := make([]string, len(names))
	for i, n := range names {
		shown[i] = pyRepr(n)
	}
	return "[" + strings.Join(shown, ", ") + "]"
}

func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x100 && !unicode.IsPrint(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000 && !unicode.IsPrint(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		case !unicode.IsPrint(r):
			fmt.Fprintf(&b, `\U%08x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}
