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

type GhFileArgument struct {
	Index int
	Path  string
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

func (g *Guard) GhCall(ctx context.Context, req GhRequest) (answer GhAnswer, err error) {
	g.step(StepCheck)
	check, err := g.sharedCheck(WhatGhCall)
	if err != nil {
		return answer, err
	}
	defer check.remove()
	call := readGhArgv(req.Args)
	sent := req.Sent
	if sent == nil && call.upload == "" {
		sent = &call.sent
	}
	var kept ghKept
	if check.path != "" || req.PrivateNames || req.PrivateNamesGraphQL || value(g.base(), RulesFileVar) != "" {
		if kept, err = g.keepGhFiles(sent); err != nil {
			return answer, err
		}
	}
	defer kept.remove()
	if answer.Args, answer.Files, err = kept.send(req); err != nil {
		return answer, err
	}
	defer func() {
		if err != nil {
			closeGhFiles(answer.Files)
			answer.Args, answer.Files = nil, nil
		}
	}()
	if check.path != "" {
		checkedOnly := req.WritesNothing && !req.PrivateNamesGraphQL && provenCheck(check, req.ProvenCheck)
		if answer.Stdin, err = g.ghGuard(ctx, check, kept.checked(req)); err != nil {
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
		return answer, rules.Check(ctx, WhatGhCall, records...)
	}
	return answer, nil
}

func (g *Guard) ghGuard(ctx context.Context, check sharedRun, req GhRequest) ([]byte, error) {
	argv := modeArgv(check.path, "gh-guard", req.Args...)
	status, printed, err := g.run(ctx, child{argv: argv, env: check.env()})
	if err != nil {
		return nil, sharedNotRun(WhatGhCall, err, printed)
	}
	var buffered []byte
	if status == checkWantsStdin {
		if buffered, status, printed, err = g.askAgain(ctx, argv, check, req); err != nil {
			return buffered, err
		}
	}
	return buffered, readStatus(WhatGhCall, status, printed)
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

func ghFileFailure(named GhFile, failed *boundedReadError, said string) error {
	why := failed.phrase
	if failed.longer {
		why += said
	}
	return &SetupFailure{
		What: WhatGhCall,
		Why:  "the file " + shownText(named.Option) + " names, " + shownText(named.Path) + ", " + why,
		Err:  failed.err,
	}
}

const maxGhKept = 64 << 20

const maxGhKeptSaid = ", the most the shared check reads of a file a call sends"

type ghKept struct {
	dir   string
	paths map[string]string
}

func (g *Guard) keepGhFiles(sent *GhSent) (ghKept, error) {
	if sent == nil || len(sent.Files) == 0 {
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
	for _, named := range sent.Files {
		if _, held := kept.paths[named.Path]; held {
			continue
		}
		path := filepath.Join(kept.dir, strconv.Itoa(len(kept.paths)))
		if err := keepGhFile(named, path); err != nil {
			kept.remove()
			return ghKept{}, err
		}
		kept.paths[named.Path] = path
	}
	return kept, nil
}

func keepGhFile(named GhFile, path string) error {
	source, err := os.Open(named.Path)
	if err != nil {
		return ghFileFailure(named, &boundedReadError{phrase: "could not be opened", err: withoutPath(err)}, maxGhKeptSaid)
	}
	defer source.Close()
	copied, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return &SetupFailure{What: WhatGhCall, Why: "the file " + shownText(named.Option) + " names could not be kept", Err: err}
	}
	n, err := io.Copy(copied, io.LimitReader(source, maxGhKept+1))
	if closed := copied.Close(); err == nil {
		err = closed
	}
	switch {
	case err != nil:
		return ghFileFailure(named, &boundedReadError{phrase: "could not be kept", err: withoutPath(err)}, maxGhKeptSaid)
	case n > maxGhKept:
		return ghFileFailure(named, &boundedReadError{phrase: fmt.Sprintf("is longer than %d bytes", maxGhKept), longer: true}, maxGhKeptSaid)
	}
	return os.Chmod(path, 0o400)
}

func (k ghKept) remove() {
	if k.dir != "" {
		_ = rolefile.RemoveTree(k.dir)
	}
}

func (k ghKept) checked(req GhRequest) GhRequest {
	if len(req.FileArguments) == 0 {
		return req
	}
	args := slices.Clone(req.Args)
	for _, operand := range req.FileArguments {
		if path, ok := k.paths[operand.Path]; ok && operand.Index < len(args) {
			if prefix, cut := strings.CutSuffix(args[operand.Index], operand.Path); cut {
				args[operand.Index] = prefix + path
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
		prefix, cut := "", false
		if operand.Index < len(args) {
			prefix, cut = strings.CutSuffix(args[operand.Index], operand.Path)
		}
		if !kept || !cut {
			return nil, files, &SetupFailure{What: WhatGhCall, Why: "a file the call sends has no kept copy", Err: fmt.Errorf("argument %d names %s", operand.Index, shownText(operand.Path))}
		}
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
		args[operand.Index] = prefix + fd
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
