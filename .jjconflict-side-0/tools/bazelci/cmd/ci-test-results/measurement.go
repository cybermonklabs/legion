package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"gopkg.in/yaml.v3"
)

// uploadAction is the composite action the authorized measurement overlay adds to a job.
const uploadAction = "./.github/actions/go-test-events-upload"

// measurementFile is one file a measurement commit changes against its base, with the class the
// provider gives it: external-tag, upload-overlay or other, and why a file is other.
type measurementFile struct {
	Path   string `json:"path"`
	Class  string `json:"class"`
	Reason string `json:"reason,omitempty"`
}

// otherPaths names, in diff order, the files classified other, each with its reason.
func otherPaths(files []measurementFile) []string {
	var paths []string
	for _, f := range files {
		if f.Class == "other" {
			paths = append(paths, f.Path+" ("+f.Reason+")")
		}
	}
	return paths
}

// measurementFiles reads every file the measurement commit changes against base, with no rename
// or copy detection, and classifies each from its parsed contents at both commits. Only a
// modification of a regular, non-executable file keeps its kind; any other status, type or mode
// change is other.
func (r *sourceRepo) measurementFiles(ctx context.Context, base, commit string) ([]measurementFile, error) {
	for _, sha := range []string{base, commit} {
		if err := r.have(ctx, sha); err != nil {
			return nil, err
		}
	}
	out, err := r.git(ctx, "--git-dir="+r.dir, "diff-tree", "-r", "-z", "--raw", "--no-renames", "--no-abbrev", base, commit)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, errors.New("unexpected diff-tree output")
	}
	var files []measurementFile
	var blobs [][2]string // each file's base and measured blob, where its kind is read
	for i := 0; i+1 < len(fields); i += 2 {
		// ":<old mode> <new mode> <old blob> <new blob> <status>", then the path.
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 {
			return nil, fmt.Errorf("unexpected diff-tree record %q", fields[i])
		}
		f := measurementFile{Path: fields[i+1], Class: "other"}
		switch oldMode, newMode, status := meta[0], meta[1], meta[4]; {
		case status != "M":
			f.Reason = "status " + status + ", not a modification"
		case oldMode != newMode:
			f.Reason = "mode " + oldMode + " becomes " + newMode
		case oldMode != "100644":
			f.Reason = "mode " + oldMode + ", not a regular file"
		case measuredKind(f.Path) == "":
			f.Reason = "neither a BUILD file nor a workflow"
		default:
			f.Class = ""
		}
		files = append(files, f)
		blobs = append(blobs, [2]string{meta[2], meta[3]})
	}
	var oids []string
	for i, f := range files {
		if f.Class == "" {
			oids = append(oids, blobs[i][0], blobs[i][1])
		}
	}
	if err := r.prefetch(ctx, oids); err != nil {
		return nil, err
	}
	var uploads []any
	for i := range files {
		f := &files[i]
		if f.Class != "" {
			continue
		}
		before, err := r.blob(ctx, blobs[i][0])
		if err != nil {
			return nil, err
		}
		after, err := r.blob(ctx, blobs[i][1])
		if err != nil {
			return nil, err
		}
		if measuredKind(f.Path) == "build" {
			f.Class, f.Reason = classifyBuild(f.Path, before, after)
			continue
		}
		if uploads == nil {
			if uploads, err = r.uploadSteps(ctx, base); err != nil {
				return nil, err
			}
		}
		f.Class, f.Reason = classifyWorkflow(before, after, uploads)
	}
	return files, nil
}

func measuredKind(p string) string {
	switch name := path.Base(p); {
	case name == "BUILD.bazel" || name == "BUILD":
		return "build"
	case path.Dir(p) == ".github/workflows" && (strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")):
		return "workflow"
	}
	return ""
}

// classifyBuild compares a BUILD file's whole parsed content at both commits. It is external-tag
// when the head file, with each allowed addition taken out, prints exactly as the base file, and
// when every comment of the head, read from every node before anything is taken out, is the
// base's in order plus the trailing markers of the additions. An allowed addition is the string
// "external" added to the tags list of a test rule, or a new tags = ["external"] argument on a
// test rule, each with at most one Gazelle `# keep` marker at the end of the tag's line; any number
// of test rules may gain one. Both files print without buildifier's rewrite, which sorts lists
// and shortens labels and so would hide a reordered list or a changed label.
func classifyBuild(name string, before, after []byte) (class, reason string) {
	b, err := build.ParseBuild(name, before)
	if err != nil {
		return "other", "the base file does not parse: " + err.Error()
	}
	h, err := build.ParseBuild(name, after)
	if err != nil {
		return "other", "the measured file does not parse: " + err.Error()
	}
	if len(b.Stmt) != len(h.Stmt) {
		return "other", "a statement is added or removed"
	}
	// Every comment of both files, read before anything is taken out of the head.
	was, is := fileComments(b), fileComments(h)
	var markers []build.Comment
	added := 0
	for i := range h.Stmt {
		gained, keep, reason := takeOutExternal(b.Stmt[i], h.Stmt[i])
		if reason != "" {
			return "other", reason
		}
		if gained {
			added++
			markers = append(markers, keep...)
		}
	}
	if bytes.Equal(build.FormatWithoutRewriting(b), build.FormatWithoutRewriting(h)) {
		if added == 0 {
			return "other", "only the layout changes"
		}
		if !sameComments(was, is, markers) {
			return "other", "its comments are not the base's plus one trailing # keep at most for each added tag"
		}
		return "external-tag", ""
	}
	for i := range h.Stmt {
		if !bytes.Equal(formatStatement(b, b.Stmt[i]), formatStatement(h, h.Stmt[i])) {
			return "other", describeStatement(h.Stmt[i]) + " changes beyond an added external tag"
		}
	}
	return "other", "a comment outside the statements changes"
}

// takeOutExternal takes an "external" tag that the head statement adds out of it, with at most
// one Gazelle `# keep` marker at the end of the tag's line, and reports whether it took one out.
// The base statement at the same place is the one the head must then print as. The tag on a rule
// that is not a test is refused with a reason. An addition with another comment, a whole-line
// comment or a second marker stays in the head, where the whole-file comparison refuses it.
func takeOutExternal(base, head build.Expr) (bool, []build.Comment, string) {
	hc, ok := head.(*build.CallExpr)
	if !ok {
		return false, nil, ""
	}
	hi, ht, hl := tagsList(hc)
	if hl == nil {
		return false, nil, ""
	}
	at := slices.IndexFunc(hl.List, isExternal)
	if at < 0 {
		return false, nil, ""
	}
	bc, _ := base.(*build.CallExpr)
	var bt *build.AssignExpr
	var bl *build.ListExpr
	if bc != nil {
		_, bt, bl = tagsList(bc)
	}
	if bl != nil && slices.ContainsFunc(bl.List, isExternal) {
		return false, nil, ""
	}
	if kind := (&build.Rule{Call: hc}).Kind(); !strings.HasSuffix(kind, "_test") && !strings.Contains(kind, "_test_") {
		return false, nil, describeStatement(head) + " is not a test rule"
	}
	el := hl.List[at].Comment()
	if len(el.Before) != 0 || len(el.After) != 0 || !onlyKeep(el.Suffix) {
		return false, nil, ""
	}
	markers := len(el.Suffix)
	if len(hl.List) == 1 && bt == nil {
		// A new tags argument goes whole, so it may carry nothing but the marker at its line's end.
		whole := len(ht.Before) + len(ht.After) + len(hl.Before) + len(hl.After) + len(hl.End.Before) + len(hl.End.Suffix) + len(hl.End.After)
		if whole != 0 || !onlyKeep(ht.Suffix) || !onlyKeep(hl.Suffix) || markers+len(ht.Suffix)+len(hl.Suffix) > 1 {
			return false, nil, ""
		}
		hc.List = slices.Delete(hc.List, hi, hi+1)
		if bc != nil {
			hc.ForceCompact, hc.ForceMultiLine = bc.ForceCompact, bc.ForceMultiLine
		}
		return true, slices.Concat(el.Suffix, ht.Suffix, hl.Suffix), ""
	}
	// The tag's line may gain the marker at its end, on the argument or on the list, and the list
	// may change its layout: the base list's layout is the one the head must keep. Whole-line
	// comments stay for the whole-file comparison.
	var argWas, listWas []build.Comment
	if bt != nil {
		argWas = bt.Suffix
	}
	if bl != nil {
		listWas = bl.Suffix
	}
	argAdded, listAdded := max(countKeep(ht.Suffix)-countKeep(argWas), 0), max(countKeep(hl.Suffix)-countKeep(listWas), 0)
	if markers+argAdded+listAdded > 1 {
		return false, nil, ""
	}
	hl.List = slices.Delete(hl.List, at, at+1)
	keep := slices.Concat(el.Suffix, dropKeep(&ht.Suffix, argAdded), dropKeep(&hl.Suffix, listAdded))
	if bl != nil {
		hl.ForceMultiLine = bl.ForceMultiLine
	}
	return true, keep, ""
}

// tagsList returns the index of a call's tags argument, the argument, and its list, which is nil
// when the call has no tags or they are not a list.
func tagsList(c *build.CallExpr) (int, *build.AssignExpr, *build.ListExpr) {
	for i, a := range c.List {
		if x, ok := a.(*build.AssignExpr); ok {
			if id, ok := x.LHS.(*build.Ident); ok && id.Name == "tags" {
				l, _ := x.RHS.(*build.ListExpr)
				return i, x, l
			}
		}
	}
	return -1, nil, nil
}

func isExternal(e build.Expr) bool {
	s, ok := e.(*build.StringExpr)
	return ok && s.Value == "external"
}

func isKeep(c build.Comment) bool {
	return strings.TrimSpace(c.Token) == "# keep"
}

// onlyKeep reports whether every comment of a group is Gazelle's `# keep` marker.
func onlyKeep(group []build.Comment) bool {
	return !slices.ContainsFunc(group, func(c build.Comment) bool { return !isKeep(c) })
}

// dropKeep removes the last n `# keep` markers of a comment group and returns them.
func dropKeep(group *[]build.Comment, n int) []build.Comment {
	var dropped []build.Comment
	for j := len(*group) - 1; j >= 0 && n > 0; j-- {
		if isKeep((*group)[j]) {
			dropped = append(dropped, (*group)[j])
			*group = slices.Delete(*group, j, j+1)
			n--
		}
	}
	return dropped
}

var commentsType = reflect.TypeOf(build.Comments{})

// fileComments lists every comment of a parsed file in source order. It walks the whole tree by
// reflection, so it reaches the comments of every node, of each closing bracket and of the file
// itself; buildtools' Walk visits expressions only, not the closing brackets' comments.
func fileComments(f *build.File) []build.Comment {
	var all []build.Comment
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer, reflect.Interface:
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Slice, reflect.Array:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Struct:
			if v.Type() != commentsType {
				for i := range v.NumField() {
					walk(v.Field(i))
				}
				return
			}
			for _, name := range []string{"Before", "Suffix", "After"} {
				group := v.FieldByName(name)
				for i := range group.Len() {
					c := group.Index(i)
					all = append(all, build.Comment{Start: build.Position{Byte: int(c.FieldByName("Start").FieldByName("Byte").Int())}, Token: c.FieldByName("Token").String()})
				}
			}
		}
	}
	walk(reflect.ValueOf(f))
	slices.SortStableFunc(all, func(a, b build.Comment) int { return a.Start.Byte - b.Start.Byte })
	return all
}

// sameComments reports whether the head's comments are the base's, in order, once the trailing
// markers the added tags brought are left out.
func sameComments(was, is, markers []build.Comment) bool {
	var base, rest []string
	for _, c := range was {
		base = append(base, strings.TrimSpace(c.Token))
	}
	for _, c := range is {
		if !slices.ContainsFunc(markers, func(m build.Comment) bool { return m.Start.Byte == c.Start.Byte }) {
			rest = append(rest, strings.TrimSpace(c.Token))
		}
	}
	return slices.Equal(base, rest)
}

func countKeep(group []build.Comment) int {
	n := 0
	for _, c := range group {
		if isKeep(c) {
			n++
		}
	}
	return n
}

// formatStatement prints one statement of a file as a file of its own, with all its comments.
func formatStatement(f *build.File, stmt build.Expr) []byte {
	return build.FormatWithoutRewriting(&build.File{Type: f.Type, Stmt: []build.Expr{stmt}})
}

// describeStatement names a head statement for a reason: a rule by its kind, name and line.
func describeStatement(stmt build.Expr) string {
	start, _ := stmt.Span()
	if c, ok := stmt.(*build.CallExpr); ok {
		r := &build.Rule{Call: c}
		return fmt.Sprintf("rule %s %q at line %d", r.Kind(), r.Name(), start.Line)
	}
	return fmt.Sprintf("the statement at line %d", start.Line)
}

// classifyWorkflow compares a workflow's parsed YAML at both commits. It is upload-overlay only
// when one job's step list gains exactly one step, that step is a go-test-events-upload step as a
// workflow at the base declares one, and every other key and step is identical. Comments and
// layout are not keys.
func classifyWorkflow(before, after []byte, uploads []any) (class, reason string) {
	var b, h map[string]any
	if err := yaml.Unmarshal(before, &b); err != nil {
		return "other", "the base workflow does not parse: " + err.Error()
	}
	if err := yaml.Unmarshal(after, &h); err != nil {
		return "other", "the measured workflow does not parse: " + err.Error()
	}
	bj, ok := b["jobs"].(map[string]any)
	hj, ok2 := h["jobs"].(map[string]any)
	if !ok || !ok2 || !reflect.DeepEqual(without(b, "jobs"), without(h, "jobs")) || len(bj) != len(hj) {
		return "other", "a key outside one job's steps changes"
	}
	changed := ""
	for name, job := range bj {
		if !reflect.DeepEqual(job, hj[name]) {
			if changed != "" {
				return "other", "more than one job changes"
			}
			changed = name
		}
	}
	if changed == "" {
		return "other", "only comments or layout change"
	}
	bjob, ok := bj[changed].(map[string]any)
	hjob, ok2 := hj[changed].(map[string]any)
	if !ok || !ok2 || !reflect.DeepEqual(without(bjob, "steps"), without(hjob, "steps")) {
		return "other", "job " + changed + " changes outside its steps"
	}
	bs, ok := bjob["steps"].([]any)
	hs, ok2 := hjob["steps"].([]any)
	if !ok || !ok2 || len(hs) != len(bs)+1 {
		return "other", "job " + changed + " does not gain exactly one step"
	}
	for i := range hs {
		if reflect.DeepEqual(bs, slices.Delete(slices.Clone(hs), i, i+1)) {
			if !slices.ContainsFunc(uploads, func(u any) bool { return reflect.DeepEqual(u, hs[i]) }) {
				return "other", "job " + changed + " gains a step that is no go-test-events-upload step a base workflow declares"
			}
			return "upload-overlay", ""
		}
	}
	return "other", "job " + changed + " changes a step it had"
}

func without(m map[string]any, key string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// uploadSteps reads every go-test-events-upload step the workflows at the commit declare.
func (r *sourceRepo) uploadSteps(ctx context.Context, sha string) ([]any, error) {
	entries, err := r.entries(ctx, sha, ".github/workflows")
	if err != nil {
		return nil, err
	}
	entries = slices.DeleteFunc(entries, func(e treeEntry) bool { return e.Type != "blob" || measuredKind(e.Path) != "workflow" })
	var oids []string
	for _, e := range entries {
		oids = append(oids, e.OID)
	}
	if err := r.prefetch(ctx, oids); err != nil {
		return nil, err
	}
	var uploads []any
	for _, e := range entries {
		content, err := r.blob(ctx, e.OID)
		if err != nil {
			return nil, err
		}
		var w struct {
			Jobs map[string]struct {
				Steps []any `yaml:"steps"`
			} `yaml:"jobs"`
		}
		// A workflow that does not parse declares no step a measurement may copy.
		if yaml.Unmarshal(content, &w) != nil {
			continue
		}
		for _, job := range w.Jobs {
			for _, step := range job.Steps {
				if s, ok := step.(map[string]any); ok && s["uses"] == uploadAction {
					uploads = append(uploads, step)
				}
			}
		}
	}
	return uploads, nil
}
