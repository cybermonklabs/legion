package leakguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
)

type GhRequest struct {
	Args                []string
	Stdin               io.Reader
	Repo                string
	PrivateNames        bool
	PrivateNamesGraphQL bool
	QueryPrivateNodes   func(context.Context, []byte) ([]byte, error)
	Sent                *GhSent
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
	Files map[string]string
	Read  GhRead
}

type GhRead int

const (
	GhReadWhole GhRead = iota
	GhReadNoRules
)

type Step string

const (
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
	var answer GhAnswer
	var privateNames *RuleSet
	var err error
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
