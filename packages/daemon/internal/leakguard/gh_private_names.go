package leakguard

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/zricethezav/gitleaks/v8/detect"
)

// PrivateNamesConfigVar names the rules file for Legion's GitHub writes and git pre-push hook.
const PrivateNamesConfigVar = "PRIVATE_NAMES_GITLEAKS_CONFIG"

func privateNamesRules(env []string) (*RuleSet, error) {
	path := value(env, PrivateNamesConfigVar)
	if path == "" {
		config := value(env, "XDG_CONFIG_HOME")
		if config == "" {
			home := value(env, "HOME")
			if home == "" {
				return nil, &SetupFailure{What: WhatGhCall, Why: "cannot locate $HOME/.config/gitleaks/private-names.toml because HOME is unset. Set " + PrivateNamesConfigVar + " to the rules file path"}
			}
			config = filepath.Join(home, ".config")
		}
		path = filepath.Join(config, "gitleaks", "private-names.toml")
	}
	failure := func(reason string) (*RuleSet, error) {
		return nil, &SetupFailure{What: WhatGhCall, Why: "the Legion private-name rules file " + shownText(path) + " " + reason + ". Install a valid gitleaks rules file at that path or set " + PrivateNamesConfigVar + " to its location"}
	}
	content, err := ReadRulesContent(path)
	if errors.Is(err, fs.ErrNotExist) {
		return failure("is missing")
	}
	if err != nil {
		return failure("cannot be read")
	}
	rules, err := LoadRules(content)
	if err != nil {
		// A parser error can quote a rule's pattern, which may contain a private name.
		return failure("is invalid")
	}
	return rules, nil
}

func (g *Guard) checkPrivateGraphQL(ctx context.Context, req GhRequest, call ghArgv, sent *GhSent, stdin *string, files map[string]string, records []Record) error {
	if call.endpoint.kind != ghEndpointGraphQL {
		return unreadablePrivateGraphQL()
	}
	body, ok := privateGraphQLRequest(call, sent, stdin, files)
	if !ok {
		return unreadablePrivateGraphQL()
	}
	op, ok := selectedPrivateOperation(body.query, body.operation)
	if !ok {
		return unreadablePrivateGraphQL()
	}
	if op.kind != "mutation" {
		return nil
	}
	if body.unreadableVariables {
		return unreadablePrivateGraphQL()
	}
	rules, problem := privateNamesRules(g.base())
	if problem == nil {
		problem = rules.checkPrivateNames(ctx, records, sent.AttachedText)
		if problem == nil && len(body.extraRecords) != 0 {
			problem = rules.checkPrivateNames(ctx, body.extraRecords, nil)
		}
		if problem == nil && strings.Contains(body.query, ghCreateCommitOnBranch) {
			content, err := op.commitAdditions(body.variables)
			if err != nil {
				return err
			}
			problem = rules.checkPrivateNames(ctx, content, nil)
		}
		if problem == nil {
			return nil
		}
	}
	if body.unprovenVariables {
		return problem
	}
	targets, proved := op.destinations(body.variables)
	if !proved || (rules == nil && len(targets.repos) != 0) {
		return problem
	}
	// Do not put a matched ID or repository name in the verification request.
	if rules != nil && (rules.checkPrivateNames(ctx, nil, targets.ids) != nil ||
		rules.checkPrivateNames(ctx, nil, targets.repos) != nil) {
		return problem
	}
	if privateGraphQLResolvesOutsideLegion(ctx, req.QueryPrivateNodes, targets) {
		return nil
	}
	return problem
}

func (r *RuleSet) checkPrivateNames(ctx context.Context, records []Record, attached []string) error {
	check := func(text string) error {
		findings := r.detector.DetectContext(ctx, detect.Fragment{Raw: text})
		if err := ctx.Err(); err != nil {
			return &SetupFailure{What: WhatGhCall, Why: "the Legion private-name scan did not finish", Err: err}
		}
		if len(findings) != 0 {
			// Neither the record label nor the rule description is safe to print.
			return &Refusal{What: WhatGhCall, By: "the Legion private-name rules match the text (redacted). Remove private names before retrying"}
		}
		return nil
	}
	for _, record := range records {
		if err := check(record.Text); err != nil {
			return err
		}
	}
	for _, text := range attached {
		if err := check(text); err != nil {
			return err
		}
	}
	return nil
}
