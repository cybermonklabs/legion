package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const leanExperimentPrefix = "linux-exp-"

const (
	completeProofs   = "complete"
	incompleteProofs = "incomplete"
	noProofPath      = "no_proof_path"
)

const (
	matchedPull     = "matched"
	noPull          = "none"
	conflictingPull = "conflict"
)

type gitMergeProofRow struct {
	Repo         string      `json:"repo"`
	SHA          string      `json:"sha"`
	FirstParent  string      `json:"first_parent"`
	RepositoryID *uint64     `json:"repository_id"`
	PRState      string      `json:"pr_state"`
	PR           *uint64     `json:"pr"`
	MergedAt     *string     `json:"merged_at"`
	Evidence     string      `json:"evidence"`
	Files        []proofFile `json:"files"`
	RunAt        string      `json:"run_at"`
}

type proofFile struct {
	OldPath  string  `json:"old_path"`
	NewPath  string  `json:"new_path"`
	Status   string  `json:"status"`
	Before   *uint32 `json:"before_count"`
	After    *uint32 `json:"after_count"`
	Complete uint8   `json:"complete"`
}

type mergedClose struct {
	Number       uint64 `json:"number"`
	RepositoryID uint64 `json:"repository_id"`
	SHA          string `json:"merge_commit_sha"`
	MergedMillis int64  `json:"merged_ms"`
}

type storedJoin struct {
	mergedClose
	State string `json:"pr_state"`
}

type mergedPull struct {
	state        string
	number       uint64
	mergedMillis int64
}

func (j *gitFactsJob) mergeProofs(ctx context.Context, r *gitRun, read *repoRead, commits []gitBaseCommitRow) ([]gitMergeProofRow, error) {
	if !strings.HasPrefix(path.Base(read.repo.name), leanExperimentPrefix) {
		return nil, nil
	}
	repositoryID, err := j.store.repositoryID(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the repository's ID: %w", err)
	}
	closes, err := j.store.mergedCloses(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the merged pull requests: %w", err)
	}
	stored, err := j.store.storedJoins(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the stored merge proofs: %w", err)
	}
	for _, was := range stored {
		closes = append(closes, was.mergedClose)
	}
	pulls := mergedPulls(repositoryID, closes)
	pullOf := func(sha string) mergedPull {
		if pull, claimed := pulls[sha]; claimed {
			return pull
		}
		return mergedPull{state: noPull}
	}
	shas := make(map[string]bool, len(commits))
	for _, commit := range commits {
		shas[commit.SHA] = true
	}
	for _, was := range stored {
		if was.State == conflictingPull {
			pulls[was.SHA] = mergedPull{state: conflictingPull}
			continue
		}
		otherRepository := was.Number != 0 && was.RepositoryID != repositoryID
		if repositoryID != 0 && (otherRepository || pullOf(was.SHA) != mergedPull{was.State, was.Number, was.MergedMillis}) {
			shas[was.SHA] = true
		}
	}
	rows := make([]gitMergeProofRow, 0, len(shas))
	for i, commit := range read.chain {
		if !shas[commit.SHA] {
			continue
		}
		row := gitMergeProofRow{Repo: read.repo.name, SHA: commit.SHA, RunAt: r.stamp}
		if i > 0 {
			row.FirstParent = read.chain[i-1].SHA
		}
		if repositoryID != 0 {
			row.RepositoryID = &repositoryID
		}
		pull := pullOf(commit.SHA)
		row.PRState = pull.state
		if pull.state == matchedPull {
			row.PR = &pull.number
			if pull.mergedMillis != 0 {
				mergedAt := time.UnixMilli(pull.mergedMillis).UTC().Format(millisLayout)
				row.MergedAt = &mergedAt
			}
		}
		if row.Evidence, row.Files, err = j.proofFiles(ctx, read, row.FirstParent, commit.SHA); err != nil {
			return nil, fmt.Errorf("read the proof files of %s: %w", commit.SHA, err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func mergedPulls(repositoryID uint64, closes []mergedClose) map[string]mergedPull {
	type claim struct {
		shas  map[string]bool
		times map[int64]bool
	}
	claims := map[uint64]claim{}
	for _, c := range closes {
		if c.RepositoryID == 0 || c.RepositoryID != repositoryID || c.Number == 0 || c.SHA == "" {
			continue
		}
		if _, ok := claims[c.Number]; !ok {
			claims[c.Number] = claim{shas: map[string]bool{}, times: map[int64]bool{}}
		}
		claims[c.Number].shas[c.SHA] = true
		if c.MergedMillis != 0 {
			claims[c.Number].times[c.MergedMillis] = true
		}
	}
	pulls := map[string]mergedPull{}
	for number, claimed := range claims {
		pull := mergedPull{state: conflictingPull}
		if len(claimed.shas) == 1 && len(claimed.times) <= 1 {
			pull = mergedPull{state: matchedPull, number: number}
			for at := range claimed.times {
				pull.mergedMillis = at
			}
		}
		for sha := range claimed.shas {
			if _, shared := pulls[sha]; shared {
				pull = mergedPull{state: conflictingPull}
			}
			pulls[sha] = pull
		}
	}
	return pulls
}

func isProofPath(name string) bool {
	return path.Base(name) == "Proof.lean" && !strings.HasPrefix(name, "LinuxProof/")
}

func (j *gitFactsJob) proofFiles(ctx context.Context, read *repoRead, firstParent, sha string) (string, []proofFile, error) {
	files := []proofFile{}
	if firstParent == "" {
		return incompleteProofs, files, nil
	}
	out, err := j.gitOutput(ctx, read.dir, "diff-tree", "-r", "-z", "--raw", "--no-abbrev", "-M", "-l0", firstParent, sha)
	if gitCannotRead(err) {
		slog.Warn("git facts: a commit's diff cannot be read; its proof evidence is incomplete",
			"repository", read.repo.name, "commit", sha, "error", err)
		return incompleteProofs, files, nil
	}
	if err != nil {
		return "", nil, err
	}
	changes, err := rawChanges(out)
	if err != nil {
		return "", nil, err
	}
	evidence := noProofPath
	for _, change := range changes {
		if !isProofPath(change.old.path) && !isProofPath(change.current.path) {
			continue
		}
		file := proofFile{OldPath: change.old.path, NewPath: change.current.path, Status: change.status, Complete: 1}
		for _, side := range []struct {
			fileSide
			count **uint32
		}{{change.old, &file.Before}, {change.current, &file.After}} {
			if side.path == "" {
				continue
			}
			if *side.count, err = j.placeholders(ctx, read, side.fileSide); err != nil {
				return "", nil, err
			}
			if *side.count == nil {
				file.Complete = 0
			}
		}
		files = append(files, file)
		if file.Complete == 0 {
			evidence = incompleteProofs
		} else if evidence == noProofPath {
			evidence = completeProofs
		}
	}
	return evidence, files, nil
}

type fileSide struct{ path, mode, blob string }

type rawChange struct {
	status       string
	old, current fileSide
}

func rawChanges(out []byte) ([]rawChange, error) {
	if len(out) == 0 {
		return nil, nil
	}
	var changes []rawChange
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i < len(fields); i += 2 {
		header := strings.Fields(fields[i])
		if len(header) != 5 || !strings.HasPrefix(header[0], ":") || i+1 >= len(fields) {
			return nil, fmt.Errorf("git diff-tree wrote %q, not a raw diff record", fields[i])
		}
		change := rawChange{
			old:     fileSide{path: fields[i+1], mode: header[0][1:], blob: header[2]},
			current: fileSide{path: fields[i+1], mode: header[1], blob: header[3]},
		}
		switch header[4][0] {
		case 'A':
			change.status, change.old = "added", fileSide{}
		case 'D':
			change.status, change.current = "deleted", fileSide{}
		case 'M', 'T':
			change.status = "modified"
		case 'R':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("git diff-tree wrote %q with one path", fields[i])
			}
			i++
			change.status, change.current.path = "renamed", fields[i+1]
		default:
			return nil, fmt.Errorf("git diff-tree wrote %q, a status it is not asked for", fields[i])
		}
		changes = append(changes, change)
	}
	return changes, nil
}

func (j *gitFactsJob) placeholders(ctx context.Context, read *repoRead, side fileSide) (*uint32, error) {
	if !strings.HasPrefix(side.mode, "100") {
		return nil, nil
	}
	text, err := j.gitOutput(ctx, read.dir, "cat-file", "blob", side.blob)
	if gitCannotRead(err) {
		slog.Warn("git facts: a proof file cannot be read; its evidence is incomplete",
			"repository", read.repo.name, "path", side.path, "blob", side.blob, "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	count, certain := leanPlaceholders(text)
	if !certain {
		slog.Warn("git facts: a proof file's placeholders cannot be counted with certainty; its evidence is incomplete",
			"repository", read.repo.name, "path", side.path, "blob", side.blob)
		return nil, nil
	}
	return &count, nil
}

const gitFatal = 128

func gitCannotRead(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == gitFatal
}

type leanKind int

const (
	leanOther leanKind = iota
	leanEnd
	leanBlank
	leanDot
	leanPipeDot
	leanBar
	leanMinus
	leanListStart
	leanModifier
	leanTacticStart
	leanCloseBracket
	leanString
	leanName
	leanAdmit
	leanPlaceholder
	leanPrefix
	leanForm
	leanUncertain
)

var leanNameKinds = map[string]leanKind{
	"sorry": leanPlaceholder, "admit": leanAdmit, "by": leanTacticStart, "s!": leanPrefix, "m!": leanPrefix, "f!": leanPrefix, "v!": leanPrefix,
	"private": leanModifier, "public": leanModifier, "protected": leanModifier, "meta": leanModifier,
	"noncomputable": leanModifier, "unsafe": leanModifier, "partial": leanModifier, "nonrec": leanModifier,
	"raw⟦": leanUncertain, "html%": leanUncertain,
}

var leanOperators = []struct {
	text string
	kind leanKind
}{
	{"|>.", leanPipeDot}, {"|||", leanOther}, {"||", leanOther}, {"<|", leanOther}, {"|", leanBar},
	{"<;>", leanTacticStart}, {"...", leanDot}, {"..", leanDot}, {".", leanDot}, {"-", leanMinus},
	{"@[", leanListStart}, {"[", leanListStart}, {",", leanListStart}, {"]", leanCloseBracket},
}

var leanFormArguments = map[string][]leanKind{
	"println!": nil, "throwError": nil, "dbg_trace": nil, "reportIssue!": nil, "reportDbgIssue!": nil, "reportEMatchIssue!": nil,
	"trace[": {leanName, leanCloseBracket}, "trace_goal[": {leanName, leanCloseBracket}, "Macro.trace[": {leanName, leanCloseBracket},
	"throwErrorAt": {leanName}, "throwNamedError": {leanName}, "throwNamedErrorAt": {leanName, leanName},
	"logNamedError": {leanName}, "logNamedErrorAt": {leanName, leanName},
	"logNamedWarning": {leanName}, "logNamedWarningAt": {leanName, leanName},
}

func leanPlaceholders(text []byte) (count uint32, certain bool) {
	lexer := leanLexer{rest: text}
	var arguments []leanKind
	awaiting, formLine, prefixed, unclear := false, 0, false, false
	for {
		line := lexer.line
		isMessage := awaiting && len(arguments) == 0 && line == formLine
		token := lexer.next(prefixed || isMessage)
		if token.kind == leanBlank {
			continue
		}
		switch {
		case !awaiting:
		case len(arguments) > 0 && token.kind == arguments[0]:
			arguments = arguments[1:]
		default:
			awaiting = false
			unclear = unclear || !isMessage || token.kind != leanString
		}
		switch token.kind {
		case leanEnd:
			return count, true
		case leanUncertain:
			return 0, false
		case leanPlaceholder:
			count++
		case leanForm:
			awaiting, formLine, arguments = true, line, leanFormArguments[string(token.text)]
		case leanString:
			if unclear && token.brace && !prefixed {
				return 0, false
			}
		}
		prefixed = token.kind == leanPrefix
	}
}

type leanToken struct {
	kind  leanKind
	text  []byte
	brace bool
}

type leanLexer struct {
	rest         []byte
	line         int
	last         leanKind
	beforeLast   leanKind
	termEnded    bool
	afterField   bool
	afterLoose   bool
	openBraces   []int
	inAttributes int
}

func (l *leanLexer) next(interpolated bool) leanToken {
	if len(l.rest) == 0 {
		return leanToken{kind: leanEnd}
	}
	token := l.read(interpolated)
	l.rest = l.rest[len(token.text):]
	l.line += bytes.Count(token.text, []byte("\n"))
	isDot := token.kind == leanDot && len(token.text) == 1
	l.afterField, l.afterLoose = isDot && l.termEnded || token.kind == leanPipeDot, isDot && !l.termEnded
	last, _ := utf8.DecodeLastRune(token.text)
	l.termEnded = leanNameRest(last) || strings.ContainsRune(`)]}⟩"`, last)
	if last == '[' && (l.inAttributes > 0 || token.text[0] == '@') {
		l.inAttributes++
	}
	if token.kind == leanCloseBracket && l.inAttributes > 0 {
		if l.inAttributes--; l.inAttributes == 0 {
			token.kind = leanModifier
		}
	}
	if token.kind != leanBlank {
		l.last, l.beforeLast = token.kind, l.last
	}
	return token
}

// mayBeRawName says whether the next name may stand where Lean's grammar takes a rawIdent, which
// reads a keyword such as sorry as a name. Lean's grammar takes one in these places:
//   - ctor, a constructor's name, after a | or after the constructor's modifiers and attributes.
//     A | also starts a match arm, a tactic's alternative and the text of a syntax quotation.
//   - eraseAttr, an attribute to remove, as in attribute [-sorry].
//   - proj, a field, as in (f x).sorry. l.afterField covers it.
//   - pipeProj, a field after a pipe, as in x |>.sorry. l.afterField covers it.
//   - dotIdent, a name after a dot, as in (.sorry : T). l.afterLoose covers it.
//   - role and ArgVal.ident, in the text of a documentation comment, which is blank here.
//
// A file's own syntax can take one too, so a name that ends in rawIdent leaves the file uncertain.
func (l *leanLexer) mayBeRawName() bool {
	return l.last == leanBar || l.last == leanModifier ||
		l.last == leanMinus && (l.beforeLast == leanListStart || l.beforeLast == leanBar)
}

func (l *leanLexer) read(interpolated bool) leanToken {
	text, level := l.rest, len(l.openBraces)-1
	of := func(kind leanKind, width int) leanToken { return leanToken{kind: kind, text: text[:width]} }
	switch text[0] {
	case ' ', '\t', '\r', '\n':
		return of(leanBlank, 1)
	case '"':
		return l.readString(leanString, 1, interpolated)
	case '{':
		if level >= 0 {
			l.openBraces[level]++
		}
		return of(leanOther, 1)
	case '}':
		if level >= 0 && l.openBraces[level] == 0 {
			l.openBraces = l.openBraces[:level]
			return l.readString(leanOther, 1, true)
		}
		if level >= 0 {
			l.openBraces[level]--
		}
		return of(leanOther, 1)
	case '\'':
		return of(leanOther, leanCharacter(text))
	case '`':
		ticks := len(text) - len(bytes.TrimLeft(text, "`"))
		width, closed := leanNameWidth(text[ticks:])
		if !closed {
			return of(leanUncertain, ticks+width)
		}
		return of(leanOther, ticks+width)
	}
	if bytes.HasPrefix(text, []byte("--")) {
		return of(leanBlank, until(text, "\n"))
	}
	if bytes.HasPrefix(text, []byte("/-")) {
		return of(leanBlank, leanBlockComment(text))
	}
	if bytes.HasPrefix(text, []byte(`b"`)) {
		return l.readString(leanOther, 2, false)
	}
	if width := leanRawString(text); width > 0 {
		return of(leanOther, width)
	}
	width, closed := leanNameWidth(text)
	if width == 0 {
		for _, operator := range leanOperators {
			if bytes.HasPrefix(text, []byte(operator.text)) {
				return of(operator.kind, len(operator.text))
			}
		}
		_, width = utf8.DecodeRune(text)
		return of(leanOther, width)
	}
	kind, width := leanNameKind(text, width)
	switch {
	case !closed:
		return of(leanUncertain, width)
	case l.afterField:
		return of(leanOther, width)
	case l.afterLoose:
		if kind == leanName || kind == leanModifier || kind == leanTacticStart {
			return of(leanOther, width)
		}
		return of(leanUncertain, width)
	case kind == leanPlaceholder && l.mayBeRawName():
		return of(leanUncertain, width)
	case kind == leanAdmit && l.last == leanTacticStart:
		return of(leanPlaceholder, width)
	case kind == leanAdmit:
		return of(leanUncertain, width)
	}
	return of(kind, width)
}

func leanNameKind(text []byte, width int) (leanKind, int) {
	if bytes.HasSuffix(text[:width], []byte("rawIdent")) {
		return leanUncertain, width
	}
	_, mark := utf8.DecodeRune(text[width:])
	for _, end := range []int{width, width + mark} {
		if kind, special := leanNameKinds[string(text[:end])]; special {
			return kind, end
		}
		if _, form := leanFormArguments[string(text[:end])]; form {
			return leanForm, end
		}
	}
	return leanName, width
}

func (l *leanLexer) readString(kind leanKind, from int, interpolated bool) leanToken {
	token := leanToken{kind: kind, text: l.rest}
	for i := from; i < len(l.rest); i++ {
		switch l.rest[i] {
		case '"':
			token.text = l.rest[:i+1]
			return token
		case '\\':
			i++
			token.brace = token.brace || bytes.HasPrefix(l.rest[i:], []byte("{"))
		case '{':
			token.brace = true
			if interpolated {
				l.openBraces = append(l.openBraces, 0)
				token.text = l.rest[:i+1]
				return token
			}
		}
	}
	return token
}

func until(text []byte, end string) int {
	if i := bytes.Index(text, []byte(end)); i >= 0 {
		return i + len(end)
	}
	return len(text)
}

func leanBlockComment(text []byte) int {
	depth := 0
	for i := 0; i+1 < len(text); {
		switch string(text[i : i+2]) {
		case "/-":
			depth++
			i += 2
		case "-/":
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(text)
}

func leanRawString(text []byte) int {
	if text[0] != 'r' {
		return 0
	}
	quote := len(text) - len(bytes.TrimLeft(text[1:], "#"))
	if quote == len(text) || text[quote] != '"' {
		return 0
	}
	return quote + 1 + until(text[quote+1:], `"`+strings.Repeat("#", quote-1))
}

const leanLongestEscape = len(`u03b1`)

func leanCharacter(text []byte) int {
	if bytes.HasPrefix(text, []byte("''")) {
		return 2
	}
	if bytes.HasPrefix(text, []byte(`'\`)) && len(text) > 3 {
		escape := text[3:min(len(text), len(`'\`)+leanLongestEscape+1)]
		if end := bytes.IndexByte(escape, '\''); end >= 0 {
			return 3 + end + 1
		}
		return 1
	}
	_, size := utf8.DecodeRune(text[1:])
	if 1+size < len(text) && text[1+size] == '\'' {
		return size + 2
	}
	return 1
}

func leanNameWidth(text []byte) (width int, closed bool) {
	width, closed = leanNamePart(text)
	for width > 0 && closed && width < len(text) && text[width] == '.' {
		part, partClosed := leanNamePart(text[width+1:])
		if part == 0 {
			break
		}
		width, closed = width+1+part, partClosed
	}
	return width, closed
}

func leanNamePart(text []byte) (width int, closed bool) {
	if bytes.HasPrefix(text, []byte("«")) {
		width = until(text, "»")
		return width, bytes.HasSuffix(text[:width], []byte("»"))
	}
	for width < len(text) {
		r, size := utf8.DecodeRune(text[width:])
		if !leanNameStart(r) && (width == 0 || !leanNameRest(r)) {
			break
		}
		width += size
	}
	return width, true
}

func leanNameStart(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || r == '_' || unicode.Is(leanLetterLike, r)
}

func leanNameRest(r rune) bool {
	return '0' <= r && r <= '9' || r == '\'' || r == '!' || r == '?' || unicode.Is(leanSubscript, r)
}

var leanLetterLike = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00c0, Hi: 0x00d6, Stride: 1},
		{Lo: 0x00d8, Hi: 0x00f6, Stride: 1},
		{Lo: 0x00f8, Hi: 0x017f, Stride: 1},
		{Lo: 0x0391, Hi: 0x039f, Stride: 1},
		{Lo: 0x03a1, Hi: 0x03a2, Stride: 1},
		{Lo: 0x03a4, Hi: 0x03a9, Stride: 1},
		{Lo: 0x03b1, Hi: 0x03ba, Stride: 1},
		{Lo: 0x03bc, Hi: 0x03fb, Stride: 1},
		{Lo: 0x1f00, Hi: 0x1ffe, Stride: 1},
		{Lo: 0x2100, Hi: 0x214f, Stride: 1},
	},
	R32: []unicode.Range32{{Lo: 0x1d49c, Hi: 0x1d59f, Stride: 1}},
}

var leanSubscript = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x1d62, Hi: 0x1d6a, Stride: 1},
		{Lo: 0x2080, Hi: 0x2089, Stride: 1},
		{Lo: 0x2090, Hi: 0x209c, Stride: 1},
		{Lo: 0x2c7c, Hi: 0x2c7c, Stride: 1},
	},
}
