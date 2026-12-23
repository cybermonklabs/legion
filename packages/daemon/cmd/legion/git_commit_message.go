package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type commitCleanupMode int

const (
	cleanupSpace commitCleanupMode = iota
	cleanupNone
	cleanupScissors
	cleanupAll
)

func commitCleanup(arg commitString, useEditor bool) (commitCleanupMode, bool) {
	switch {
	case !arg.set || arg.value == "default":
		if useEditor {
			return cleanupAll, true
		}
		return cleanupSpace, true
	case arg.value == "verbatim":
		return cleanupNone, true
	case arg.value == "whitespace":
		return cleanupSpace, true
	case arg.value == "strip":
		return cleanupAll, true
	case arg.value == "scissors":
		if useEditor {
			return cleanupScissors, true
		}
		return cleanupSpace, true
	}
	return 0, false
}

const cutLine = "------------------------ >8 ------------------------"

type commitBuild struct {
	git   gitReader
	route stashRoute
	opts  commitRead
	plan  commitPlan
}

func (b commitBuild) lines(want []gitTrailer) (lines []gitTrailer, stash *commitStash, err error) {
	cfg, ok := b.git.commitConfig()
	if !ok || cfg.trailerCommand {
		return nil, nil, nil
	}
	cleanup := b.opts.cleanup
	if !b.opts.cleanupWritten {
		cleanup = cfg.cleanup
	}
	mode, ok := commitCleanup(cleanup, b.plan.useEditor)
	if !ok || cfg.autoComment && (b.plan.useEditor || mode == cleanupAll) {
		return nil, nil, nil
	}
	draft, ok, err := b.prepare(cfg, mode)
	if err != nil || !ok {
		return nil, draft.stash, err
	}
	message, ok := b.accepts(draft, mode)
	if !ok {
		return nil, draft.stash, nil
	}
	return b.onlyAdds(draft.text, message, want, mode), draft.stash, nil
}

type commitDraft struct {
	text         string
	template     string
	templateRead bool
	stash        *commitStash
}

func (b commitBuild) prepare(cfg commitConfig, mode commitCleanupMode) (commitDraft, bool, error) {
	o, p := b.opts, b.plan
	var d commitDraft
	verbatim := mode == cleanupNone
	includeStatus := cfg.includeStatus
	if o.statusWritten {
		includeStatus = o.includeStatus
	}
	readSource := func(f commitFile, path string, stdin, mayStash bool) (string, commitReadStatus, error) {
		read, status, stash, err := b.readFile(f, path, stdin, mayStash && d.stash == nil)
		if stash != nil {
			d.stash = stash
		}
		return read, status, err
	}

	template, templateWritten := commitFile{}, true
	if p.templateOn {
		if o.templateWritten {
			template = o.template
		} else {
			value, found, err := b.git.config("commit.template", "--type=path")
			if err != nil {
				return d, false, nil
			}
			template, templateWritten = commitFile{set: found, value: value}, false
		}
	}

	mergeOn := !o.haveMessage && !o.file.set && !p.use.set && !o.fixup.set
	var paths gitPaths
	if mergeOn || o.file.set && o.file.value != "-" && !filepath.IsAbs(o.file.value) || template.set && !filepath.IsAbs(template.value) {
		var err error
		if paths, err = b.git.paths(); err != nil {
			return d, false, nil
		}
	}
	templatePath := paths.configPath(template.value)
	if templateWritten {
		templatePath = paths.cliPath(template.value)
	}

	squashIsUse := o.squash.set && p.use.set && p.use.value == o.squash.value
	var use, squash, fixup commitText
	for _, read := range []struct {
		on   bool
		name string
		text *commitText
	}{
		{p.use.set, p.use.value, &use},
		{o.squash.set && !squashIsUse, o.squash.value, &squash},
		{o.fixup.set, p.fixupCommit, &fixup},
	} {
		if read.on {
			var err error
			if *read.text, err = b.git.commitMessage(read.name); err != nil {
				return d, false, nil
			}
		}
	}

	text := ""
	switch {
	case squashIsUse:
		text = "squash! "
	case o.squash.set:
		text = "squash! " + squash.subject + "\n\n"
	}
	fromTemplate := false
	switch {
	case o.haveMessage && !o.fixup.set:
		text += o.message
	case o.file.set:
		path := "-"
		if o.file.value != "-" {
			path = paths.cliPath(o.file.value)
		}
		read, status, err := readSource(o.file, path, o.file.value == "-", true)
		if status != readDone {
			return d, false, err
		}
		text += read
	case p.use.set:
		text += skipBlankLines(use.message)
	case o.fixup.set:
		text += p.fixupPrefix + "! " + fixup.subject + "\n\n"
		switch {
		case p.fixupPrefix == "fixup":
			if o.haveMessage {
				text += o.message
			}
		case strings.HasPrefix(fixup.subject, "amend!"):
			text += fixup.body
		default:
			text += fixup.message
		}
	case fileExists(paths.merge) || fileExists(paths.squash):
		for _, name := range []string{paths.squash, paths.merge} {
			if !fileExists(name) {
				continue
			}
			read, err := os.ReadFile(name)
			if err != nil {
				return d, false, nil
			}
			text += string(read)
		}
	case template.set:
		read, status, err := readSource(template, templatePath, false, false)
		if status != readDone {
			return d, false, err
		}
		text += read
		fromTemplate, d.template, d.templateRead = true, read, true
	}
	if template.set && !d.templateRead && !verbatim {
		read, status, err := readSource(template, templatePath, false, templateWritten)
		switch status {
		case readDeclined:
			return d, false, err
		case readDone:
			d.template, d.templateRead = read, true
		}
	}
	if !verbatim && !fromTemplate {
		text = stripSpace(text)
	}
	if o.signoff {
		var ok bool
		if text, ok = b.withSignoff(text, cfg.comment); !ok {
			return d, false, nil
		}
	}
	if p.useEditor && includeStatus {
		text += "\n"
	}
	d.text = text
	return d, true, nil
}

func (b commitBuild) accepts(draft commitDraft, mode commitCleanupMode) (string, bool) {
	o := b.opts
	verbatim := mode == cleanupNone
	first := draft.text
	if len(o.trailers) > 0 {
		var err error
		if first, err = b.git.interpretTrailers(draft.text, o.trailers); err != nil {
			return "", false
		}
	}
	if (mode == cleanupScissors || o.verbose != 0) && strings.Contains(first, cutLine) {
		return "", false
	}
	message, err := b.clean(mode, first)
	if err != nil {
		return "", false
	}
	if o.allowEmptyMessage {
		return message, true
	}
	if messageIsEmpty(message, verbatim) {
		return "", false
	}
	if draft.templateRead && draft.template != "" && !verbatim {
		cleanTemplate, err := b.clean(mode, draft.template)
		if err != nil {
			return "", false
		}
		rest := message
		if strings.HasPrefix(message, cleanTemplate) {
			rest = message[len(cleanTemplate):]
		}
		if restIsEmpty(rest) {
			return "", false
		}
	}
	if o.fixup.set && strings.HasPrefix(message, "amend! ") && messageIsEmpty(message[commitSubjectLength(message):], verbatim) {
		return "", false
	}
	return message, true
}

func (b commitBuild) onlyAdds(text, message string, want []gitTrailer, mode commitCleanupMode) []gitTrailer {
	held, err := b.git.trailers(message)
	if err != nil {
		return nil
	}
	var lacking []gitTrailer
	for _, line := range want {
		if !slices.ContainsFunc(held, line.sameAs) {
			lacking = append(lacking, line)
		}
	}
	if len(lacking) == 0 {
		return nil
	}
	values := slices.Clone(b.opts.trailers)
	block := ""
	for _, line := range lacking {
		values = append(values, line.String())
		block += line.String() + "\n"
	}
	second, err := b.git.interpretTrailers(text, values)
	if err != nil {
		return nil
	}
	withLines, err := b.clean(mode, second)
	if err != nil {
		return nil
	}
	newBlock := len(held) == 0 && (message == "" || strings.HasSuffix(message, "\n")) && withLines == message+"\n"+block
	if withLines != message+block && !newBlock {
		return nil
	}
	return lacking
}

func (b commitBuild) clean(mode commitCleanupMode, text string) (string, error) {
	switch mode {
	case cleanupNone:
		return text, nil
	case cleanupAll:
		return b.git.stripComments(text)
	}
	return stripSpace(text), nil
}

type commitReadStatus int

const (
	readDone commitReadStatus = iota
	readFailed
	readDeclined
)

func (b commitBuild) readFile(f commitFile, path string, stdin, mayStash bool) (string, commitReadStatus, *commitStash, error) {
	onStandardInput := stdin
	if !stdin {
		info, err := os.Stat(path)
		if err != nil {
			return "", readFailed, nil, nil
		}
		descriptor, zero := namesADescriptor(path)
		if info.Mode().IsRegular() && !descriptor {
			read, err := os.ReadFile(path)
			if err != nil {
				return "", readFailed, nil, nil
			}
			return string(read), readDone, nil, nil
		}
		onStandardInput = zero
	}
	if !mayStash || !onStandardInput && b.route == stashNone || b.opts.interactive || b.opts.patch || b.opts.pathspecFromFile.set {
		return "", readDeclined, nil, nil
	}
	return stashSource(f, path, stdin, onStandardInput, b.route)
}

func (b commitBuild) withSignoff(text, comment string) (string, bool) {
	if strings.Contains(text, cutLine) {
		return "", false
	}
	committer, err := b.git.committer()
	if err != nil {
		return "", false
	}
	sob := "Signed-off-by: " + committer + "\n"
	ignore := ignoredLogMessageBytes(text, comment)
	if ignore == 0 && text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	at := len(text) - ignore
	body := text[:at]
	if body == sob {
		return text, true
	}
	for line := range strings.Lines(body) {
		if rest, ok := strings.CutPrefix(line, "---"); ok && rest != "" && gitIsSpace(rest[0]) {
			return "", false
		}
	}
	block, err := b.git.output(body, "interpret-trailers", "--only-trailers", "--only-input")
	if err != nil || block == "" && strings.Contains(body, "(cherry picked from commit ") {
		return "", false
	}
	gap := ""
	if block != "" {
		last := body[strings.LastIndexByte(strings.TrimSuffix(body, "\n"), '\n')+1:]
		if gitIsSpace(last[0]) {
			return "", false
		}
		if last == sob {
			return text, true
		}
	} else {
		switch {
		case at == 0:
			gap = "\n\n"
		case at == 1 || body[at-2] != '\n':
			gap = "\n"
		}
	}
	return body + gap + sob + text[at:], true
}

func ignoredLogMessageBytes(text, comment string) int {
	boc, bol := 0, 0
	conflicts := false
	for line := range strings.Lines(text) {
		switch {
		case strings.HasPrefix(line, comment) || line[0] == '\n':
			if boc == 0 {
				boc = bol
			}
		case strings.HasPrefix(line, "Conflicts:\n"):
			conflicts = true
			if boc == 0 {
				boc = bol
			}
		case conflicts && line[0] == '\t':
		case boc != 0:
			boc, conflicts = 0, false
		}
		bol += len(line)
	}
	if boc == 0 {
		return 0
	}
	return len(text) - boc
}

func stripSpace(text string) string {
	var out strings.Builder
	out.Grow(len(text) + 1)
	empties := 0
	for line := range strings.Lines(text) {
		line = trimGitSpace(line)
		if line == "" {
			empties++
			continue
		}
		if empties > 0 && out.Len() > 0 {
			out.WriteByte('\n')
		}
		empties = 0
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return path != "" && err == nil
}

func gitIsSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func oneLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i+1]
	}
	return s
}

func trimGitSpace(line string) string {
	for line != "" && gitIsSpace(line[len(line)-1]) {
		line = line[:len(line)-1]
	}
	return line
}

func skipBlankLines(s string) string {
	for {
		line := oneLine(s)
		if line == "" || trimGitSpace(line) != "" {
			return s
		}
		s = s[len(line):]
	}
}

func commitSubjectLength(body string) int {
	p := 0
	for p < len(body) && len(skipBlankLines(body[p:])) == len(body)-p {
		p += len(oneLine(body[p:]))
	}
	return p
}

func restIsEmpty(s string) bool {
	for s != "" {
		line := oneLine(s)
		s = s[len(line):]
		if strings.HasPrefix(line, "Signed-off-by: ") {
			continue
		}
		if trimGitSpace(line) != "" {
			return false
		}
	}
	return true
}

func messageIsEmpty(message string, verbatim bool) bool {
	if verbatim && message != "" {
		return false
	}
	return restIsEmpty(message)
}
