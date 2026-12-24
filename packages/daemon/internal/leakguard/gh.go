package leakguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

type GhRequest struct {
	Args                []string
	FileArguments       []GhFileArgument
	Stdin               io.Reader
	Repo                string
	PrivateNames        bool
	PrivateNamesGraphQL bool
	QueryPrivateNodes   func(context.Context, []byte) ([]byte, error)
	Sent                *GhSent
	WritesNothing       bool
	ProvenCheck         string
}

// GhFileArgument is a file a gh call reads by the path at Args[Index]: the value of Option
// (--body-file, --env-file, …), or, with Asset, a release asset gh uploads under the path's base
// name, its #label after it in the word.
type GhFileArgument struct {
	Index  int
	Path   string
	Option string
	Asset  bool
}

type StdinUse int

const (
	StdinUnknown StdinUse = iota
	StdinRequestBody
	StdinField
	StdinText
)

type GhAnswer struct {
	Stdin []byte
	Args  []string
	Files []*os.File
	Read  GhRead
	kept  ghKept
}

// Close closes Files and removes the kept copies Args names. Call it after gh has exited.
func (a GhAnswer) Close() {
	closeGhFiles(a.Files)
	a.kept.remove()
}

type GhRead int

const (
	GhReadWhole GhRead = iota
	GhReadCheckedOnly
	GhReadNoRules
)

const checkProgram = "public_leak_check.py"

func provenCheck(check sharedRun, proven string) bool {
	if proven == "" {
		return false
	}
	program := check.program
	if program == nil {
		dir, err := runningCheckDir(check.path)
		if err != nil {
			return false
		}
		if program, err = readManifestFile(dir, checkProgram); err != nil {
			return false
		}
	}
	sum := sha256.Sum256(program)
	return strings.EqualFold(hex.EncodeToString(sum[:]), proven)
}

type Step string

const (
	StepCheck      Step = "check"
	StepVisibility Step = "visibility"
	StepRules      Step = "rules"
)

func (g *Guard) step(step Step) {
	if g.opts.OnStep != nil {
		g.opts.OnStep(step)
	}
}

const WhatGhCall = "the gh call"

func (g *Guard) GhCall(ctx context.Context, req GhRequest) (GhAnswer, error) {
	g.step(StepCheck)
	check, err := g.sharedCheck(WhatGhCall)
	if err != nil {
		return GhAnswer{}, err
	}
	defer check.remove()
	call := readGhArgv(req.Args)
	sent := req.Sent
	if sent == nil && call.upload == "" {
		sent = &call.sent
	}
	var kept ghKept
	if check.path != "" || req.PrivateNames || req.PrivateNamesGraphQL || value(g.base(), RulesFileVar) != "" {
		if kept, err = g.keepGhFiles(sent, req.FileArguments); err != nil {
			return GhAnswer{}, err
		}
	}
	answer, err := g.ghChecks(ctx, check, &call, sent, kept, req)
	if err == nil {
		answer.Args, answer.Files, err = kept.send(req)
	}
	if err == nil && answer.Args != nil && slices.ContainsFunc(req.FileArguments, func(a GhFileArgument) bool { return a.Asset }) {
		answer.kept = kept
		return answer, nil
	}
	kept.remove()
	if err != nil {
		answer.Args, answer.Files = nil, nil
	}
	return answer, err
}

func (g *Guard) ghChecks(ctx context.Context, check sharedRun, call *ghArgv, sent *GhSent, kept ghKept, req GhRequest) (answer GhAnswer, err error) {
	if check.path != "" {
		checkedOnly := req.WritesNothing && !req.PrivateNamesGraphQL && provenCheck(check, req.ProvenCheck)
		if answer.Stdin, err = g.ghGuard(ctx, check, kept.checked(req), kept); err != nil {
			return answer, err
		}
		if checkedOnly {
			answer.Read = GhReadCheckedOnly
			return answer, nil
		}
	}
	var privateNames *RuleSet
	if req.PrivateNames && !req.PrivateNamesGraphQL {
		privateNames, err = privateNamesRules(g.base())
		if err != nil {
			return answer, err
		}
	}
	rules, err := g.rules(WhatGhCall)
	if err != nil {
		return answer, err
	}
	if rules == nil && privateNames == nil && !req.PrivateNamesGraphQL {
		answer.Read = GhReadNoRules
		return answer, nil
	}
	if rules != nil {
		g.step(StepVisibility)
		public, err := g.scanThrough(ctx, WhatGhCall, req.Repo)
		if err != nil {
			return answer, err
		}
		if !public {
			if privateNames == nil && !req.PrivateNamesGraphQL {
				return answer, nil
			}
			rules = nil
		}
	}
	g.step(StepRules)
	if call.endpoint.kind == ghEndpointStoredAsSent && call.fieldsAsBody {
		return answer, &SetupFailure{
			What: WhatGhCall,
			Why:  "GitHub stores the body of a call to " + shownText(call.endpoint.text) + " as gh sends it, and gh sends this call's fields as that body, one JSON document, which this guard reads one field at a time; send the asset's bytes with --input <file> or --input -",
		}
	}
	if sent == nil {
		return answer, &SetupFailure{
			What: WhatGhCall,
			Why:  call.upload + " uploads the file it names, which this guard does not read, so the call sends nothing; write the text in --body or --body-file, which it reads",
		}
	}
	endpointKind := call.endpoint.kind
	if sent.API != nil {
		endpointKind, _, _ = ghAPIEndpoint(sent.API.Endpoint)
	}
	if answer.Stdin == nil && sent.StdinSent() {
		if answer.Stdin, err = readStdin(req); err != nil {
			if req.PrivateNamesGraphQL {
				return answer, unreadablePrivateGraphQL()
			}
			return answer, err
		}
	}
	records := call.records
	stdinText := string(answer.Stdin)
	if stdinText != "" {
		stdin := Record{Label: "the gh call's standard input", Text: stdinText}
		records = append(records, stdinRecords(stdin, sent.stdinUse, sent.stdinFields, endpointKind)...)
	}
	texts := make(map[string]string, len(sent.Files))
	for _, named := range sent.Files {
		text, held := texts[named.Path]
		if !held {
			if text, err = readGhFile(named, kept.paths[named.Path]); err != nil {
				if req.PrivateNamesGraphQL {
					return answer, unreadablePrivateGraphQL()
				}
				return answer, err
			}
			texts[named.Path] = text
		}
		record := Record{Label: named.Path, Text: text}
		switch {
		case endpointKind == ghEndpointGraphQL && named.Field == graphQLQuery:
			records = append(records, queryRecords(record)...)
		case named.Option == inputOption:
			records = append(records, jsonBody(record, endpointKind)...)
		default:
			records = append(records, record)
		}
	}
	for _, file := range req.FileArguments {
		if _, held := texts[file.Path]; held || file.Asset {
			continue
		}
		text, err := readGhFile(GhFile{Option: file.Option, Path: file.Path}, kept.paths[file.Path])
		if err != nil {
			if req.PrivateNamesGraphQL {
				return answer, unreadablePrivateGraphQL()
			}
			return answer, err
		}
		texts[file.Path] = text
		record := Record{Label: file.Path, Text: text}
		if file.Option == recoverOption {
			records = append(records, rawAndJSON(record, false)...)
		} else {
			records = append(records, record)
		}
	}
	var buffered *string
	if answer.Stdin != nil {
		buffered = &stdinText
	}
	if req.PrivateNamesGraphQL {
		if err := g.checkPrivateGraphQL(ctx, req, sent, buffered, texts, records); err != nil {
			return answer, err
		}
	}
	if privateNames != nil {
		if err := privateNames.checkPrivateNames(ctx, records, sent.AttachedText); err != nil {
			return answer, err
		}
		if sent.API != nil && sent.API.Content != "" {
			decoded, err := privateNamesHistoryContent(sent.API, buffered, texts)
			if err != nil {
				return answer, err
			}
			if err := privateNames.checkPrivateNames(ctx, decoded, nil); err != nil {
				return answer, err
			}
		}
	}
	if rules != nil {
		masked := ghSecretCall(req.Args)
		pass := rules.newPass(ctx)
		for _, record := range records {
			record.Masked = masked
			if pass.add(record) != nil {
				break
			}
		}
		read := map[string]bool{}
		for _, file := range req.FileArguments {
			if !file.Asset || read[file.Path] || pass.err != nil {
				continue
			}
			read[file.Path] = true
			if err := g.scanGhAsset(pass, GhFile{Path: file.Path}, kept.paths[file.Path]); err != nil {
				return answer, err
			}
		}
		return answer, pass.end(WhatGhCall)
	}
	return answer, nil
}

func (g *Guard) ghGuard(ctx context.Context, check sharedRun, req GhRequest, kept ghKept) ([]byte, error) {
	argv := modeArgv(check.path, "gh-guard", req.Args...)
	status, printed, err := g.run(ctx, child{argv: argv, env: check.env()})
	if err != nil {
		return nil, sharedNotRun(WhatGhCall, err, kept.callers(printed))
	}
	var buffered []byte
	if status == checkWantsStdin {
		if buffered, status, printed, err = g.askAgain(ctx, argv, check, req); err != nil {
			return buffered, err
		}
	}
	return buffered, readStatus(WhatGhCall, status, kept.callers(printed))
}

func stdinRecords(record Record, use StdinUse, fields []string, endpoint ghEndpointKind) []Record {
	graphQL := endpoint == ghEndpointGraphQL
	if use == StdinUnknown && graphQL && len(fields) > 0 {
		use = StdinField
	}
	switch use {
	case StdinRequestBody:
		return jsonBody(record, endpoint)
	case StdinText:
		return []Record{record}
	case StdinField:
		if !graphQL || !slices.Contains(fields, graphQLQuery) {
			return []Record{record}
		}
		literals, lexed := graphQLRecords(record)
		switch {
		case !lexed:
			return []Record{record}
		case slices.ContainsFunc(fields, func(name string) bool { return name != graphQLQuery }):
			return append([]Record{record}, literals...)
		}
		return literals
	}
	return rawAndJSON(record, graphQL)
}

const maxGhFile = 1 << 20

const maxGhFileSaid = ", the most this guard reads of what a call sends"

func readGhFile(named GhFile, kept string) (string, error) {
	text, err := readBounded(kept, maxGhFile)
	var failed *boundedReadError
	if !errors.As(err, &failed) {
		return string(text), err
	}
	return "", ghFileFailure(named, failed, maxGhFileSaid)
}

const recoverOption = "--recover"

var ghAssetScanBound = 2 * time.Minute

func init() {
	programbound.Register(&ghAssetScanBound)
}

const maxGhAssetLines = 1 << 20

func (g *Guard) scanGhAsset(p *pass, named GhFile, kept string) error {
	text, err := readGhAsset(named, kept)
	if err != nil {
		return err
	}
	windows, ok := ghAssetWindows(text, p.rules.lineSpan, maxGhAssetLines)
	if !ok {
		return ghFileFailure(named, &boundedReadError{phrase: fmt.Sprintf("holds more than %d line feeds, the most one scan of the deployment's rules holds, and a rule of theirs can match across more than %d lines, so no cut between two scans is sure to keep its match whole", maxGhAssetLines, maxGhAssetLines/2)}, "")
	}
	bound := ownBound(g.ghAssetScanBound, &ghAssetScanBound)
	ctx, cancel := context.WithTimeout(p.ctx, bound)
	defer cancel()
	for _, w := range windows {
		err = p.rules.scanFrom(ctx, Record{Label: named.Path, Text: text[w.from:w.end], FirstLine: w.line}, &p.report, w.start-w.from)
		if err != nil {
			break
		}
	}
	if err != nil && p.ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return ghFileFailure(named, &boundedReadError{phrase: fmt.Sprintf("was not scanned to its end in %s, the longest the deployment's rules scan one release asset, as the shared check reads one", bound)}, "")
	}
	p.err = err
	return nil
}

func readGhAsset(named GhFile, kept string) (string, error) {
	file, err := os.Open(kept)
	if err != nil {
		return "", ghFileFailure(named, &boundedReadError{phrase: "could not be opened", err: withoutPath(err)}, "")
	}
	defer file.Close()
	var text strings.Builder
	if info, err := file.Stat(); err == nil && info.Size() <= maxGhKept {
		text.Grow(int(info.Size()))
	}
	if _, err := io.Copy(&text, io.LimitReader(file, maxGhKept+1)); err != nil {
		return "", ghFileFailure(named, &boundedReadError{phrase: "could not be read", err: withoutPath(err)}, "")
	}
	if text.Len() > maxGhKept {
		return "", ghFileFailure(named, &boundedReadError{phrase: fmt.Sprintf("is longer than %d bytes", maxGhKept), longer: true}, maxGhKeptSaid)
	}
	return text.String(), nil
}

type ghAssetWindow struct {
	from, start, end, line int
}

func ghAssetWindows(text string, span, most int) ([]ghAssetWindow, bool) {
	if strings.Count(text, "\n") <= most {
		return []ghAssetWindow{{end: len(text), line: 1}}, true
	}
	if span < 0 || span > most/2 {
		return nil, false
	}
	var windows []ghAssetWindow
	for start, line := 0, 1; start < len(text); {
		end, fed := start, 0
		for fed < most-span && end < len(text) {
			at := strings.IndexByte(text[end:], '\n')
			if at < 0 {
				end = len(text)
				break
			}
			end += at + 1
			fed++
		}
		from, back := start, 0
		for back < span && from > 0 {
			from = strings.LastIndexByte(text[:from-1], '\n') + 1
			back++
		}
		windows = append(windows, ghAssetWindow{from: from, start: start, end: end, line: line - back})
		start, line = end, line+fed
	}
	return windows, true
}

func ghSecretCall(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-R" || arg == "--repo":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg == "secret"
		}
	}
	return false
}

func ghFileFailure(named GhFile, failed *boundedReadError, said string) error {
	why := failed.phrase
	if failed.longer {
		why += said
	}
	return &SetupFailure{
		What: WhatGhCall,
		Why:  ghFileNamed(named) + ", " + why,
		Err:  failed.err,
	}
}

func ghFileNamed(named GhFile) string {
	if named.Option == "" {
		return "the release asset " + shownText(named.Path)
	}
	return "the file " + shownText(named.Option) + " names, " + shownText(named.Path)
}

const maxGhKept = 64 << 20

const maxGhKeptSaid = ", the most the shared check reads of the files one call sends"

type ghKept struct {
	dir   string
	paths map[string]string
}

type ghKeptFile struct {
	GhFile
	asset bool
}

func (g *Guard) keepGhFiles(sent *GhSent, arguments []GhFileArgument) (ghKept, error) {
	var named []ghKeptFile
	if sent != nil {
		for _, file := range sent.Files {
			named = append(named, ghKeptFile{GhFile: file})
		}
	}
	for _, argument := range arguments {
		named = append(named, ghKeptFile{GhFile{Option: argument.Option, Path: argument.Path}, argument.Asset})
	}
	if len(named) == 0 {
		return ghKept{}, nil
	}
	kept := ghKept{paths: map[string]string{}}
	unkept := func(err error) (ghKept, error) {
		kept.remove()
		return ghKept{}, &SetupFailure{What: WhatGhCall, Why: "the files the call sends could not be kept where only this role can reach them", Err: err}
	}
	under, err := copyBase(g.privateBase, g.privateFallback)
	if err != nil {
		return unkept(err)
	}
	if kept.dir, err = os.MkdirTemp(under, "gh-files-"); err != nil {
		return unkept(err)
	}
	if err := os.Chmod(kept.dir, 0o700); err != nil {
		return unkept(err)
	}
	left := int64(maxGhKept)
	for i, file := range named {
		if _, held := kept.paths[file.Path]; held {
			continue
		}
		dir := filepath.Join(kept.dir, strconv.Itoa(i))
		if err := os.Mkdir(dir, 0o700); err != nil {
			return unkept(err)
		}
		path := filepath.Join(dir, filepath.Base(file.Path))
		n, past, err := keepGhFile(file.GhFile, path, left)
		switch {
		case err != nil:
			kept.remove()
			return ghKept{}, err
		case past && file.asset:
			kept.remove()
			return ghKept{}, ghFileFailure(file.GhFile, &boundedReadError{phrase: fmt.Sprintf("is %d bytes, more than the %d bytes left of the %d bytes this guard keeps in the role's memory of the files one call sends, so it was not sent; send an asset of up to %d bytes in a gh release upload call of its own, and upload a larger one from outside the role, such as from a release workflow", n, left, maxGhKept, maxGhKept)}, "")
		case past:
			kept.remove()
			return ghKept{}, ghFileFailure(file.GhFile, &boundedReadError{phrase: fmt.Sprintf("takes the files the call sends past %d bytes", maxGhKept), longer: true}, maxGhKeptSaid)
		}
		left -= n
		kept.paths[file.Path] = path
	}
	return kept, nil
}

func keepGhFile(named GhFile, path string, bound int64) (n int64, past bool, err error) {
	source, err := os.OpenFile(named.Path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return 0, false, ghFileFailure(named, &boundedReadError{phrase: "could not be opened", err: withoutPath(err)}, "")
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return 0, false, ghFileFailure(named, &boundedReadError{phrase: "could not be read", err: withoutPath(err)}, "")
	}
	if !info.Mode().IsRegular() {
		return 0, false, ghFileFailure(named, &boundedReadError{
			phrase: "is no regular file but " + fileKind(info.Mode()) + ", which this guard cannot keep without taking its bytes from gh; put the text in a file",
		}, "")
	}
	if info.Size() > bound {
		return info.Size(), true, nil
	}
	copied, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, false, &SetupFailure{What: WhatGhCall, Why: ghFileNamed(named) + ", could not be kept", Err: err}
	}
	n, err = io.Copy(copied, io.LimitReader(source, bound+1))
	if closed := copied.Close(); err == nil {
		err = closed
	}
	switch {
	case err != nil:
		return n, false, ghFileFailure(named, &boundedReadError{phrase: "could not be kept", err: withoutPath(err)}, "")
	case n > bound:
		return n, true, nil
	}
	return n, false, os.Chmod(path, 0o400)
}

func fileKind(mode os.FileMode) string {
	switch {
	case mode&os.ModeNamedPipe != 0:
		return "a named pipe"
	case mode&os.ModeSocket != 0:
		return "a socket"
	case mode&os.ModeDevice != 0:
		return "a device"
	case mode.IsDir():
		return "a directory"
	}
	return "another kind of file"
}

func (k ghKept) remove() {
	if k.dir != "" {
		_ = rolefile.RemoveTree(k.dir)
	}
}

func (k ghKept) callers(printed string) string {
	if len(k.paths) == 0 {
		return printed
	}
	pairs := make([]string, 0, 2*len(k.paths))
	for caller, path := range k.paths {
		pairs = append(pairs, path, caller)
	}
	return strings.NewReplacer(pairs...).Replace(printed)
}

func (a GhFileArgument) in(args []string, path string) (string, bool) {
	if a.Index >= len(args) {
		return "", false
	}
	if a.Asset {
		label, cut := strings.CutPrefix(args[a.Index], a.Path)
		return path + label, cut
	}
	prefix, cut := strings.CutSuffix(args[a.Index], a.Path)
	return prefix + path, cut
}

func (k ghKept) checked(req GhRequest) GhRequest {
	if len(req.FileArguments) == 0 {
		return req
	}
	args := slices.Clone(req.Args)
	for _, operand := range req.FileArguments {
		if path, ok := k.paths[operand.Path]; ok {
			if word, at := operand.in(args, path); at {
				args[operand.Index] = word
			}
		}
	}
	req.Args = args
	return req
}

func (k ghKept) send(req GhRequest) (_ []string, files []*os.File, err error) {
	if len(req.FileArguments) == 0 || k.paths == nil {
		return nil, nil, nil
	}
	defer func() {
		if err != nil {
			closeGhFiles(files)
		}
	}()
	args := slices.Clone(req.Args)
	fds := map[string]string{}
	for _, operand := range req.FileArguments {
		path, kept := k.paths[operand.Path]
		if _, at := operand.in(args, path); !kept || !at {
			return nil, files, &SetupFailure{What: WhatGhCall, Why: "a file the call sends has no kept copy", Err: fmt.Errorf("argument %d names %s", operand.Index, shownText(operand.Path))}
		}
		if !operand.Asset {
			fd, held := fds[operand.Path]
			if !held {
				file, err := os.Open(path)
				if err != nil {
					return nil, files, &SetupFailure{What: WhatGhCall, Why: "the kept copy of a file the call sends could not be opened", Err: err}
				}
				fd = "/dev/fd/" + strconv.Itoa(3+len(files))
				files = append(files, file)
				fds[operand.Path] = fd
			}
			path = fd
		}
		args[operand.Index], _ = operand.in(args, path)
	}
	return args, files, nil
}

func closeGhFiles(files []*os.File) {
	for _, file := range files {
		file.Close()
	}
}

func readStdin(req GhRequest) ([]byte, error) {
	if req.Stdin == nil {
		return []byte{}, nil
	}
	read, err := io.ReadAll(io.LimitReader(req.Stdin, maxGhFile+1))
	if err != nil {
		return nil, &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be read", Err: err}
	}
	if len(read) > maxGhFile {
		return nil, &SetupFailure{
			What: WhatGhCall,
			Why:  fmt.Sprintf("the call's standard input is longer than %d bytes%s", maxGhFile, maxGhFileSaid),
		}
	}
	return read, nil
}

func (g *Guard) askAgain(ctx context.Context, argv []string, check sharedRun, req GhRequest) ([]byte, int, string, error) {
	buffered, err := readStdin(req)
	if err != nil {
		return nil, 0, "", err
	}
	file, err := os.CreateTemp(check.dir, "leakguard-stdin-")
	if err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	defer func() {
		file.Close()
		os.Remove(file.Name())
	}()
	if _, err := file.Write(buffered); err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return buffered, 0, "", &SetupFailure{What: WhatGhCall, Why: "the call's standard input could not be buffered", Err: err}
	}
	const buffer = 3
	status, printed, err := g.run(ctx, child{
		argv:  argv,
		files: []*os.File{file},
		env: check.env(
			fmt.Sprintf("PUBLIC_LEAK_CHECK_STDIN=/dev/fd/%d", buffer),
			"PUBLIC_LEAK_CHECK_STDIN_BUFFERS=1",
		),
	})
	if err != nil {
		return buffered, 0, "", sharedNotRun(WhatGhCall, err, printed)
	}
	if status == checkWantsStdin {
		return buffered, 0, printed, &SetupFailure{
			What: WhatGhCall,
			Why:  "the shared public leak check asked for standard input again after it was given",
			Err:  printedError(printed),
		}
	}
	return buffered, status, printed, nil
}
