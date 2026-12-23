package leakguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// GhRequest is one gh call, as the caller is about to make it.
type GhRequest struct {
	Args                []string
	Stdin               io.Reader
	Repo                string
	PrivateNames        bool
	PrivateNamesGraphQL bool
	QueryPrivateNodes   func(context.Context, []byte) ([]byte, error)
	Sent                *GhSent
	WritesNothing       bool
	ProvenCheck         string
}

// StdinUse is what a gh call makes of its standard input, which says how the guard reads that
// input (stdinRecords). It is named by the use and not by the option that named the input,
// because one option means different things in different commands: `-F` is `--field` in `gh api`,
// where `-F <name>=@-` makes the input the value of a field, and `--body-file` in `gh pr create`,
// where `-F -` makes it the body.
type StdinUse int

const (
	// StdinUnknown is a use nothing knows: a caller that names none, over an argv that names
	// none, or names two that differ, only one of which can have the input. The input is read
	// both ways, the raw record and the strings of a JSON document beside it, which errs toward
	// reading more.
	StdinUnknown StdinUse = iota
	// StdinRequestBody is `gh api --input -`: the input is the request body, read as the call's
	// endpoint says (jsonBody). So is `gh workflow run --json`'s, the run's inputs as one JSON
	// object, each of which GitHub keeps as a value of its own.
	StdinRequestBody
	// StdinField is a `-F <name>=@-` or a `--field <name>=@-` of `gh api` or `gh workflow run`:
	// the input is the value of the fields that name it, and is read by their names.
	StdinField
	// StdinText is any other option's `-` — `--body-file -`, `--notes-file -`, `--from-file -`,
	// and the `-F -` that is one of them — whose input is text GitHub stores as it stands.
	StdinText
)

// GhAnswer is what GhCall cleared a call with.
type GhAnswer struct {
	Stdin []byte
	Files map[string]string
	Read  GhRead
}

// GhRead is how much of the guard GhCall ran over a call it cleared. A call has one of these and
// never two, so they are one value and not a flag for each.
type GhRead int

const (
	// GhReadWhole covers calls where a rule pass is configured and calls to private
	// destinations that skip the deployment's rule pass after reading visibility.
	GhReadWhole GhRead = iota
	// GhReadCheckedOnly is the shared check as the whole of the guard (GhRequest.WritesNothing
	// honoured): the call read no visibility and had no private-name step.
	GhReadCheckedOnly
	// GhReadNoRules is the shared check alone, where the deployment runs one, because no rule is
	// named: the call skipped the private-name step, and read no visibility, no file the call
	// sends and no standard input the shared check did not ask for.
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

// Step is a step of GhCall that Options.OnStep is told of as it starts.
type Step string

const (
	// StepCheck is the shared check, where the deployment runs one, and the read of the rule file
	// after it.
	StepCheck Step = "check"
	// StepVisibility is the read of the destination's visibility (Guard.scanThrough).
	StepVisibility Step = "visibility"
	// StepRules is the private-name pass over what the call sends, its files and standard input
	// read included.
	StepRules Step = "rules"
)

func (g *Guard) step(step Step) {
	if g.opts.OnStep != nil {
		g.opts.OnStep(step)
	}
}

// WhatGhCall is what a refusal and a setup failure of this shape call the write. Both halves of
// the check — the first call and the one that follows it with the buffer — report the one call,
// and a caller that refuses a gh call before it hands the guard any names the call by it too, so
// the two read alike.
const WhatGhCall = "the gh call"

// GhCall checks a gh call before it is made, in the shared check's gh-guard shape, and answers
// the standard input it read and how much of the guard the call had (GhRead): the shared check
// alone for a call that writes nothing under the check its caller's rule was proven against
// (GhRequest.WritesNothing, GhRequest.ProvenCheck) and for a call that requires no rules. Writes
// to the Legion repository also run the separate rule file when GhRequest.PrivateNames is set.
// For candidate GraphQL calls, the guard reads the operation and checks mutations. A match
// or a rules error clears only when a read proves every destination is outside Legion.
//
// The check reads a call that takes its body on standard input in two goes: the first call exits
// 4, meaning "this call reads standard input; buffer it and ask me again", and the second call is
// handed the buffer. The buffer is a regular file, never a pipe: the check reads it twice, and
// the check itself refuses a pipe for that reason. The bytes come back so the caller can hand
// them to gh, because by then this package has read the caller's standard input and the caller
// cannot read it again; a nil Stdin means standard input was never read and the caller's own is
// still whole. Where the check did not buffer the input, the guard reads it itself as
// GhRequest.Sent says.
//
// A `gh api` call whose body GitHub stores as gh sends it (ghEndpointStoredAsSent), a release
// asset's upload among them, has that body read whole and as its decoded JSON strings beside it
// (jsonBody), and such a call whose fields are its body is refused as a setup failure
// (ghArgv.fieldsAsBody).
func (g *Guard) GhCall(ctx context.Context, req GhRequest) (GhAnswer, error) {
	var answer GhAnswer
	g.step(StepCheck)
	check, err := g.sharedCheck(WhatGhCall)
	if err != nil {
		return answer, err
	}
	defer check.remove()
	if check.path != "" {
		checkedOnly := req.WritesNothing && !req.PrivateNamesGraphQL && provenCheck(check, req.ProvenCheck)
		if answer.Stdin, err = g.ghGuard(ctx, check, req); err != nil {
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
	call := readGhArgv(req.Args)
	if call.endpoint.kind == ghEndpointStoredAsSent && call.fieldsAsBody {
		return answer, &SetupFailure{
			What: WhatGhCall,
			Why:  "GitHub stores the body of a call to " + shownText(call.endpoint.text) + " as gh sends it, and gh sends this call's fields as that body, one JSON document, which this guard reads one field at a time; send the asset's bytes with --input <file> or --input -",
		}
	}
	sent := req.Sent
	if sent == nil {
		if call.upload != "" {
			return answer, &SetupFailure{
				What: WhatGhCall,
				Why:  call.upload + " uploads the file it names, which this guard does not read, so the call sends nothing; write the text in --body or --body-file, which it reads",
			}
		}
		sent = &call.sent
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
	if (privateNames != nil || req.PrivateNamesGraphQL) && len(sent.Files) != 0 {
		answer.Files = make(map[string]string, len(sent.Files))
	}
	for _, named := range sent.Files {
		text, held := answer.Files[named.Path]
		if !held {
			text, err = readGhFile(named)
			if err != nil {
				if req.PrivateNamesGraphQL {
					return answer, unreadablePrivateGraphQL()
				}
				return answer, err
			}
			if answer.Files != nil {
				answer.Files[named.Path] = text
			}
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
		if err := g.checkPrivateGraphQL(ctx, req, sent, buffered, answer.Files, records); err != nil {
			return answer, err
		}
	}
	if privateNames != nil {
		if err := privateNames.checkPrivateNames(ctx, records, sent.AttachedText); err != nil {
			return answer, err
		}
		if sent.API != nil && sent.API.Content != "" {
			decoded, err := privateNamesHistoryContent(sent.API, buffered, answer.Files)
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
	status, printed, err := g.run(ctx, child{argv: argv})
	if err != nil {
		return nil, sharedNotRun(WhatGhCall, err, printed)
	}
	var buffered []byte
	if status == checkWantsStdin {
		if buffered, status, printed, err = g.askAgain(ctx, argv, check.dir, req); err != nil {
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

func readGhFile(named GhFile) (string, error) {
	text, err := readBounded(named.Path, maxGhFile)
	var failed *boundedReadError
	if !errors.As(err, &failed) {
		return string(text), err
	}
	why := failed.phrase
	if failed.longer {
		why += maxGhFileSaid
	}
	return "", &SetupFailure{
		What: WhatGhCall,
		Why:  "the file " + shownText(named.Option) + " names, " + shownText(named.Path) + ", " + why,
		Err:  failed.err,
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

func (g *Guard) askAgain(ctx context.Context, argv []string, dir string, req GhRequest) ([]byte, int, string, error) {
	buffered, err := readStdin(req)
	if err != nil {
		return nil, 0, "", err
	}
	file, err := os.CreateTemp(dir, "leakguard-stdin-")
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
		env: []string{
			fmt.Sprintf("PUBLIC_LEAK_CHECK_STDIN=/dev/fd/%d", buffer),
			"PUBLIC_LEAK_CHECK_STDIN_BUFFERS=1",
		},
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
