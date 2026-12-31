//go:build cgo

package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// A record's audit read some previous releases. A record carries to another previous commit only
// when names alone show that the daemon of that commit cannot write a table that the record's
// findings touch. Each finding must be a CREATE TRIGGER on a table that an earlier statement of the
// same migration creates, so the table and its triggers are new. The names are every relation and
// object named by each statement of the new migrations that mentions one of the names already found,
// starting from those tables: a table's foreign-key parents and a view that reads it join that way.
// The previous commit's whole tree must name none of them, as a whole word in any case, and the
// search must read every file of that tree.

// carryLevels is how deep the search opens archives inside archives.
const carryLevels = 8

// carryUnpacked is the most bytes the search unpacks from one archive or archive member.
const carryUnpacked = 1 << 30

// carries reports whether record, whose migration at the candidate is sql, carries to previous, a
// commit its audit did not read, and why.
func carries(record *acceptedMigration, sql []byte, previous, candidate string) (string, bool) {
	tables, why := triggerTables(sql, record.findings)
	if why != "" {
		return why, false
	}
	names, err := reachingNames(tables, previous, candidate)
	if err != nil {
		return err.Error(), false
	}
	search, err := searchTree(previous, names)
	if err != nil {
		return fmt.Sprintf("the search of %s for %s failed: %v", previous, strings.Join(names, ", "), err), false
	}
	why, carried := search.verdict(previous)
	if !carried {
		return why, false
	}
	return fmt.Sprintf("each of its %d findings is a CREATE TRIGGER on a table that an earlier statement of its migration creates; %s", len(record.findings), why), true
}

type relationKey struct {
	catalog string
	schema  string
	table   string
}

func relationKeyOf(node *pgquery.RangeVar) relationKey {
	return relationKey{catalog: node.GetCatalogname(), schema: node.GetSchemaname(), table: node.GetRelname()}
}

// triggerTables returns the table of each finding, or why a finding is not of the kind that carries.
func triggerTables(sql []byte, findings []string) ([]string, string) {
	if len(findings) == 0 {
		return nil, "it lists no finding"
	}
	parsed, err := pgquery.Parse(string(sql))
	if err != nil {
		return nil, fmt.Sprintf("its migration does not parse: %v", err)
	}
	created := map[relationKey]bool{}
	tables := map[string]string{}
	other := map[string]bool{}
	for _, statement := range parsed.GetStmts() {
		stmt := statement.GetStmt()
		if create := stmt.GetCreateStmt(); create != nil {
			table := create.GetRelation()
			if !create.GetIfNotExists() && table.GetRelpersistence() != "t" && table.GetSchemaname() != "pg_temp" &&
				create.GetPartbound() == nil && len(create.GetInhRelations()) == 0 {
				created[relationKeyOf(table)] = true
			}
		}
		trigger := stmt.GetCreateTrigStmt()
		if trigger == nil {
			continue
		}
		// statementFinding names a trigger by its name and table, not by its text.
		finding := statementFinding(stmt, "")
		if created[relationKeyOf(trigger.GetRelation())] {
			tables[finding] = strings.ToLower(trigger.GetRelation().GetRelname())
		} else {
			other[finding] = true
		}
	}
	var out []string
	for _, finding := range findings {
		table, ok := tables[finding]
		if !ok || other[finding] {
			return nil, fmt.Sprintf("its finding %q is not a CREATE TRIGGER on a table that an earlier statement of its migration creates, the one kind of finding that carries", finding)
		}
		out = append(out, table)
	}
	return out, ""
}

// statementNames holds what one statement of a new migration mentions and the names it gives.
type statementNames struct {
	mentions []string
	names    []string
}

// reachingNames returns the names to search for: the tables, then the relations and objects named by
// each statement of a new migration that mentions a name already found, until no statement adds one.
func reachingNames(tables []string, previous, candidate string) ([]string, error) {
	paths, err := git("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", previous, candidate, "--", migrationFiles)
	if err != nil {
		return nil, err
	}
	var statements []statementNames
	for filename := range strings.SplitSeq(string(bytes.TrimSuffix(paths, []byte{0})), "\x00") {
		if filename == "" {
			continue
		}
		sql, err := git("show", candidate+":"+filename)
		if err != nil {
			return nil, err
		}
		parsed, err := pgquery.Parse(string(sql))
		if err != nil {
			return nil, fmt.Errorf("new migration %s does not parse, so the names that reach the tables are not known: %v", filename, err)
		}
		for _, statement := range parsed.GetStmts() {
			statements = append(statements, namesOf(statement.GetStmt()))
		}
	}
	found := map[string]bool{}
	for _, table := range tables {
		found[table] = true
	}
	joined := make([]bool, len(statements))
	for grew := true; grew; {
		grew = false
		pattern := namePattern(slices.Sorted(func(yield func(string) bool) {
			for name := range found {
				if !yield(name) {
					return
				}
			}
		}))
		for i, statement := range statements {
			if joined[i] || !slices.ContainsFunc(statement.mentions, pattern.MatchString) {
				continue
			}
			joined[i] = true
			for _, name := range statement.names {
				if name != "" && !found[name] {
					found[name] = true
					grew = true
				}
			}
		}
	}
	names := make([]string, 0, len(found))
	for name := range found {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// namesOf returns every string a statement holds and the names of the relations and objects it names.
func namesOf(stmt *pgquery.Node) statementNames {
	var result statementNames
	sqlStrings(stmt.ProtoReflect(), func(text string) {
		if text != "" {
			result.mentions = append(result.mentions, text)
		}
	})
	add := func(name string) { result.names = append(result.names, strings.ToLower(name)) }
	walkSQL(stmt.ProtoReflect(), func(node protoreflect.ProtoMessage) {
		switch item := node.(type) {
		case *pgquery.RangeVar:
			add(item.GetRelname())
		case *pgquery.CreateTrigStmt:
			add(item.GetTrigname())
		case *pgquery.IndexStmt:
			add(item.GetIdxname())
		case *pgquery.Constraint:
			add(item.GetConname())
		case *pgquery.CreateSchemaStmt:
			add(item.GetSchemaname())
		case *pgquery.CreateEnumStmt:
			if names := item.GetTypeName(); len(names) > 0 {
				add(names[len(names)-1].GetString_().GetSval())
			}
		}
	})
	return result
}

// sqlStrings calls visit with each string field of message and of every message inside it.
func sqlStrings(message protoreflect.Message, visit func(string)) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() == protoreflect.StringKind && field.IsList():
			for i := range value.List().Len() {
				visit(value.List().Get(i).String())
			}
		case field.Kind() == protoreflect.StringKind:
			visit(value.String())
		case field.Kind() == protoreflect.MessageKind && field.IsList():
			for i := range value.List().Len() {
				sqlStrings(value.List().Get(i).Message(), visit)
			}
		case field.Kind() == protoreflect.MessageKind:
			sqlStrings(value.Message(), visit)
		}
		return true
	})
}

// namePattern matches any of names, in any case, as a whole word: no letter, digit or underscore
// touches it on a side where the name itself starts or ends with one.
func namePattern(names []string) *regexp.Regexp {
	sorted := slices.Clone(names)
	slices.SortFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	parts := make([]string, 0, len(sorted))
	for _, name := range sorted {
		part := regexp.QuoteMeta(name)
		if isWordByte(name[0]) {
			part = `\b` + part
		}
		if isWordByte(name[len(name)-1]) {
			part += `\b`
		}
		parts = append(parts, part)
	}
	return regexp.MustCompile(`(?i)(?:` + strings.Join(parts, "|") + `)`)
}

func isWordByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// utf16Pattern matches each ASCII name in any case in UTF-16, little-endian or big-endian.
func utf16Pattern(names []string) *regexp.Regexp {
	var parts []string
	for _, name := range names {
		if !isASCII(name) {
			continue
		}
		var little, big strings.Builder
		for i := range len(name) {
			class := regexp.QuoteMeta(name[i : i+1])
			if lower, upper := strings.ToLower(name[i:i+1]), strings.ToUpper(name[i:i+1]); lower != upper {
				class = "[" + lower + upper + "]"
			}
			little.WriteString(class + `\x00`)
			big.WriteString(`\x00` + class)
		}
		parts = append(parts, little.String(), big.String())
	}
	if len(parts) == 0 {
		return nil
	}
	return regexp.MustCompile(`(?:` + strings.Join(parts, "|") + `)`)
}

func isASCII(text string) bool {
	for i := range len(text) {
		if text[i] >= 0x80 {
			return false
		}
	}
	return true
}

func asciiLower(text []byte) []byte {
	lower := make([]byte, len(text))
	for i, b := range text {
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		lower[i] = b
	}
	return lower
}

// treeSearch looks for names in every file of a tree and in every member of the archives it opens.
type treeSearch struct {
	names   []string
	pattern *regexp.Regexp
	utf16   *regexp.Regexp
	// lowered and lowered16 hold the names in lower case, in UTF-8 and in both UTF-16 orders, to skip
	// files that hold none of them. They are nil when a name is not ASCII.
	lowered   [][]byte
	lowered16 [][]byte
	files     int
	members   int
	found     map[string]int
	where     map[string][]string
	unseen    []string
}

func newTreeSearch(names []string) *treeSearch {
	s := &treeSearch{names: names, pattern: namePattern(names), utf16: utf16Pattern(names), found: map[string]int{}, where: map[string][]string{}}
	for _, name := range names {
		if !isASCII(name) {
			s.lowered, s.lowered16 = nil, nil
			return s
		}
		lower := asciiLower([]byte(name))
		s.lowered = append(s.lowered, lower)
		little, big := make([]byte, 0, 2*len(lower)), make([]byte, 0, 2*len(lower))
		for _, b := range lower {
			little = append(little, b, 0)
			big = append(big, 0, b)
		}
		s.lowered16 = append(s.lowered16, little, big)
	}
	return s
}

func holdsAny(text []byte, names [][]byte) bool {
	return names == nil || slices.ContainsFunc(names, func(name []byte) bool { return bytes.Contains(text, name) })
}

func (s *treeSearch) hit(name, where string) {
	name = strings.ToLower(name)
	s.found[name]++
	if len(s.where[name]) < 3 {
		s.where[name] = append(s.where[name], where)
	}
}

func (s *treeSearch) unsee(label, why string) {
	s.unseen = append(s.unseen, label+" ("+why+")")
}

// match records each name that content holds, with its line or, in UTF-16, its byte offset.
func (s *treeSearch) match(label string, content []byte) {
	lower := asciiLower(content)
	if holdsAny(lower, s.lowered) {
		for _, at := range s.pattern.FindAllIndex(content, -1) {
			s.hit(string(content[at[0]:at[1]]), label+":"+strconv.Itoa(bytes.Count(content[:at[0]], []byte{'\n'})+1))
		}
	}
	if s.utf16 != nil && holdsAny(lower, s.lowered16) {
		for _, at := range s.utf16.FindAllIndex(content, -1) {
			first := at[0]
			if content[first] == 0 {
				first++
			}
			s.hit(strings.ReplaceAll(string(content[at[0]:at[1]]), "\x00", ""), fmt.Sprintf("%s at byte %d, in UTF-16", label, first))
		}
	}
}

// matchName records each name that a file's path holds.
func (s *treeSearch) matchName(label, name string) {
	for _, at := range s.pattern.FindAllStringIndex(name, -1) {
		s.hit(name[at[0]:at[1]], label+" (its path)")
	}
}

const lfsPointer = "version https://git-lfs.github.com/spec/"

func (s *treeSearch) searchFile(label string, content []byte, level int) {
	if level == 0 {
		s.files++
	} else {
		s.members++
	}
	if bytes.HasPrefix(content, []byte(lfsPointer)) {
		s.unsee(label, "a Git LFS pointer, whose file is not in this repository")
	}
	s.match(label, content)
	kind, opens := archiveKind(content)
	switch {
	case kind == "":
	case !opens:
		s.unsee(label, kind+" data, which the search does not unpack")
	case level >= carryLevels:
		s.unsee(label, fmt.Sprintf("%s data inside %d archives, deeper than the search unpacks", kind, level))
	default:
		if err := s.open(label, kind, content, level+1); err != nil {
			s.unsee(label, fmt.Sprintf("%s data that the search cannot unpack: %v", kind, err))
		}
	}
}

// link searches a symbolic link's target, which must stay inside the tree or archive that holds it.
func (s *treeSearch) link(label, name string, target []byte, member bool) {
	if member {
		s.members++
	} else {
		s.files++
	}
	s.match(label, target)
	resolved := path.Join(path.Dir(name), string(target))
	if path.IsAbs(string(target)) || resolved == ".." || strings.HasPrefix(resolved, "../") {
		s.unsee(label, fmt.Sprintf("a link to %s, outside the tree", target))
	}
}

// archiveKind names the archive format that content starts with, and whether the search opens it.
func archiveKind(content []byte) (string, bool) {
	has := func(prefix string) bool { return bytes.HasPrefix(content, []byte(prefix)) }
	switch {
	case has("\x1f\x8b"):
		return "gzip", true
	case has("PK\x03\x04"), has("PK\x05\x06"):
		return "zip", true
	case has("\x28\xb5\x2f\xfd"):
		return "zstd", true
	case has("BZh") && len(content) >= 10 && '1' <= content[3] && content[3] <= '9' &&
		(string(content[4:10]) == "\x31\x41\x59\x26\x53\x59" || string(content[4:10]) == "\x17\x72\x45\x38\x50\x90"):
		return "bzip2", true
	case len(content) >= 262 && string(content[257:262]) == "ustar":
		return "tar", true
	case has("\xfd7zXZ\x00"):
		return "xz", false
	case has("7z\xbc\xaf\x27\x1c"):
		return "7z", false
	case has("Rar!\x1a\x07"):
		return "RAR", false
	case has("\x04\x22\x4d\x18"):
		return "LZ4", false
	case has("LZIP"):
		return "lzip", false
	case has("\x1f\x9d"):
		return "compress", false
	}
	return "", false
}

func unpack(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, carryUnpacked+1))
	if err != nil {
		return nil, err
	}
	if len(data) > carryUnpacked {
		return nil, fmt.Errorf("it unpacks to more than %d bytes", carryUnpacked)
	}
	return data, nil
}

func (s *treeSearch) open(label, kind string, content []byte, level int) error {
	switch kind {
	case "gzip":
		reader, err := gzip.NewReader(bytes.NewReader(content))
		if err != nil {
			return err
		}
		data, err := unpack(reader)
		if err != nil {
			return err
		}
		s.searchFile(label+"!gunzip", data, level)
	case "bzip2":
		data, err := unpack(bzip2.NewReader(bytes.NewReader(content)))
		if err != nil {
			return err
		}
		s.searchFile(label+"!bunzip2", data, level)
	case "zstd":
		decoder, err := zstd.NewReader(bytes.NewReader(content), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(carryUnpacked))
		if err != nil {
			return err
		}
		defer decoder.Close()
		data, err := unpack(decoder)
		if err != nil {
			return err
		}
		s.searchFile(label+"!unzstd", data, level)
	case "zip":
		archive, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
		if err != nil {
			return err
		}
		for _, file := range archive.File {
			member := label + "!" + file.Name
			s.matchName(member, file.Name)
			if file.FileInfo().IsDir() {
				continue
			}
			reader, err := file.Open()
			if err != nil {
				return fmt.Errorf("%s: %w", file.Name, err)
			}
			data, err := unpack(reader)
			reader.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", file.Name, err)
			}
			if file.Mode()&fs.ModeSymlink != 0 {
				s.link(member, file.Name, data, true)
				continue
			}
			s.searchFile(member, data, level)
		}
	case "tar":
		archive := tar.NewReader(bytes.NewReader(content))
		for {
			header, err := archive.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			member := label + "!" + header.Name
			s.matchName(member, header.Name)
			switch header.Typeflag {
			case tar.TypeDir:
			case tar.TypeSymlink, tar.TypeLink:
				s.link(member, header.Name, []byte(header.Linkname), true)
			default:
				data, err := unpack(archive)
				if err != nil {
					return fmt.Errorf("%s: %w", header.Name, err)
				}
				s.searchFile(member, data, level)
			}
		}
	}
	return nil
}

// searchTree searches every file of ref's tree for names.
func searchTree(ref string, names []string) (*treeSearch, error) {
	s := newTreeSearch(names)
	listing, err := git("ls-tree", "-r", "-z", "--full-tree", ref)
	if err != nil {
		return nil, err
	}
	type blob struct{ mode, id, path string }
	var blobs []blob
	for entry := range strings.SplitSeq(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		info, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(info)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("cannot read the tree entry %q", entry)
		}
		s.matchName(name, name)
		switch fields[1] {
		case "blob":
			blobs = append(blobs, blob{mode: fields[0], id: fields[2], path: name})
		case "commit":
			s.files++
			s.unsee(name, "a submodule commit, whose files are not in this repository")
		default:
			s.files++
			s.unsee(name, "a "+fields[1]+" entry")
		}
	}
	if len(blobs) == 0 {
		return nil, fmt.Errorf("the tree of %s lists no file", ref)
	}
	if err := fetchMissing(ref); err != nil {
		return nil, err
	}
	cmd := exec.Command("git", "cat-file", "--batch")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		writer := bufio.NewWriter(input)
		for _, b := range blobs {
			if _, err := writer.WriteString(b.id + "\n"); err != nil {
				break
			}
		}
		writer.Flush()
		input.Close()
	}()
	read := func() error {
		reader := bufio.NewReaderSize(output, 1<<20)
		for _, b := range blobs {
			header, err := reader.ReadString('\n')
			if err != nil {
				return fmt.Errorf("read %s: %w", b.path, err)
			}
			fields := strings.Fields(header)
			if len(fields) != 3 || fields[0] != b.id || fields[1] != "blob" {
				return fmt.Errorf("read %s: git cat-file answered %q", b.path, strings.TrimSpace(header))
			}
			size, err := strconv.Atoi(fields[2])
			if err != nil {
				return fmt.Errorf("read %s: %w", b.path, err)
			}
			content := make([]byte, size+1)
			if _, err := io.ReadFull(reader, content); err != nil {
				return fmt.Errorf("read %s: %w", b.path, err)
			}
			if content[size] != '\n' {
				return fmt.Errorf("read %s: git cat-file did not end the file with a newline", b.path)
			}
			if b.mode == "120000" {
				s.link(b.path, b.path, content[:size], false)
			} else {
				s.searchFile(b.path, content[:size], 0)
			}
		}
		return nil
	}
	if err := read(); err != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("git cat-file: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	return s, nil
}

// fetchMissing fetches, in one request to a promisor remote, the files of ref's tree that a partial
// clone lacks, as a checkout with no blobs, like the release workflow's, does. Without it, git
// cat-file fetches each such file alone, some thousands for a release. The command is the one git
// runs to fetch one missing object. git marks a promisor remote with remote.<name>.promisor, and an
// older clone also names it in extensions.partialClone; fetchMissing tries each in turn. With no
// file missing, or no promisor remote, it fetches nothing, and git cat-file reports what is missing.
func fetchMissing(ref string) error {
	listing, err := git("rev-list", "--objects", "--no-walk", "--missing=print", ref)
	if err != nil {
		return err
	}
	var missing strings.Builder
	for line := range strings.SplitSeq(string(listing), "\n") {
		if id, ok := strings.CutPrefix(line, "?"); ok {
			missing.WriteString(id + "\n")
		}
	}
	if missing.Len() == 0 {
		return nil
	}
	var remotes []string
	if named, err := git("config", "--get", "extensions.partialClone"); err == nil && strings.TrimSpace(string(named)) != "" {
		remotes = append(remotes, strings.TrimSpace(string(named)))
	}
	if marked, err := git("config", "--type=bool", "--get-regexp", `^remote\..+\.promisor$`); err == nil {
		for line := range strings.SplitSeq(strings.TrimSpace(string(marked)), "\n") {
			key, value, _ := strings.Cut(line, " ")
			name := strings.TrimSuffix(strings.TrimPrefix(key, "remote."), ".promisor")
			if value == "true" && !slices.Contains(remotes, name) {
				remotes = append(remotes, name)
			}
		}
	}
	var failures []string
	for _, remote := range remotes {
		cmd := exec.Command("git", "-c", "fetch.negotiationAlgorithm=noop", "fetch", remote,
			"--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", "--filter=blob:none", "--stdin")
		cmd.Stdin = strings.NewReader(missing.String())
		output, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		failures = append(failures, fmt.Sprintf("%s: %v: %s", remote, err, bytes.TrimSpace(output)))
	}
	if len(failures) > 0 {
		return fmt.Errorf("fetch the files of %s that this clone lacks: %s", ref, strings.Join(failures, "; "))
	}
	return nil
}

// verdict says what the search read and found, and whether nothing stops the record from carrying.
func (s *treeSearch) verdict(previous string) (string, bool) {
	searched := fmt.Sprintf("the check searched %s for %s, in %d files and %d archive members", previous, strings.Join(s.names, ", "), s.files, s.members)
	var problems []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range s.found {
			if !yield(name) {
				return
			}
		}
	}) {
		where := strings.Join(s.where[name], ", ")
		if more := s.found[name] - len(s.where[name]); more > 0 {
			where += fmt.Sprintf(" and %d more", more)
		}
		problems = append(problems, fmt.Sprintf("%s names %s at %s", previous, name, where))
	}
	if len(s.unseen) > 0 {
		problems = append(problems, "the search cannot see the contents of "+strings.Join(s.unseen, "; "))
	}
	if len(problems) > 0 {
		return searched + "; " + strings.Join(problems, "; "), false
	}
	return searched + ", and none names any of them", true
}
