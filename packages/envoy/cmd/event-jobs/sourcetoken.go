package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

var (
	proofSourceProject    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)
	proofSourceExperiment = regexp.MustCompile(`^[a-z][a-z0-9-]{0,28}[a-z0-9]$`)
)

type proofSourcePair struct {
	Project      string `json:"project"`
	ExperimentID string `json:"experiment_id"`
}

func (p proofSourcePair) valid() bool {
	return proofSourceProject.MatchString(p.Project) && proofSourceExperiment.MatchString(p.ExperimentID)
}

type proofSourceSelection struct {
	proofSourcePair
	WalkFromExclusive               string
	WalkFromExclusiveByRepositoryID map[string]string
}

func (s proofSourceSelection) anchorFor(id proofSourceID, bindings int) string {
	if s.WalkFromExclusiveByRepositoryID != nil {
		return s.WalkFromExclusiveByRepositoryID[strconv.FormatUint(uint64(id), 10)]
	}
	if bindings == 1 {
		return s.WalkFromExclusive
	}
	return ""
}

func (s proofSourceSelection) validAnchors() bool {
	if s.WalkFromExclusive != "" {
		return s.WalkFromExclusiveByRepositoryID == nil && commitid.Valid(s.WalkFromExclusive)
	}
	if len(s.WalkFromExclusiveByRepositoryID) == 0 {
		return false
	}
	for raw, anchor := range s.WalkFromExclusiveByRepositoryID {
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 || strconv.FormatUint(id, 10) != raw || !commitid.Valid(anchor) {
			return false
		}
	}
	return true
}

func readBoundProofSources(path string) ([]proofSourceSelection, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var inputs []struct {
		proofSourcePair
		Anchor  json.RawMessage `json:"walk_from_exclusive"`
		Anchors json.RawMessage `json:"walk_from_exclusive_by_repository_id"`
	}
	if err := json.Unmarshal(data, &inputs); err != nil || len(inputs) == 0 || len(inputs) > 100 {
		return nil, errors.New("the sources file must contain one to 100 experiment source selections")
	}
	seen := map[proofSourcePair]bool{}
	selections := make([]proofSourceSelection, 0, len(inputs))
	for i, input := range inputs {
		selection := proofSourceSelection{proofSourcePair: input.proofSourcePair}
		var err error
		switch {
		case input.Anchor != nil && input.Anchors == nil:
			err = json.Unmarshal(input.Anchor, &selection.WalkFromExclusive)
		case input.Anchor == nil && input.Anchors != nil:
			err = json.Unmarshal(input.Anchors, &selection.WalkFromExclusiveByRepositoryID)
		default:
			err = errors.New("expected exactly one walk anchor setting")
		}
		if err != nil || !selection.proofSourcePair.valid() || !selection.validAnchors() || seen[selection.proofSourcePair] {
			return nil, fmt.Errorf("invalid or duplicate experiment source selection at position %d", i+1)
		}
		seen[selection.proofSourcePair] = true
		selections = append(selections, selection)
	}
	return selections, nil
}

type proofSourceID uint64

func (id *proofSourceID) UnmarshalJSON(data []byte) error {
	raw := string(data)
	if raw == "null" {
		*id = 0
		return nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || strconv.FormatUint(value, 10) != raw {
		return errors.New("repository ID is not a canonical unsigned integer")
	}
	*id = proofSourceID(value)
	return nil
}

type proofSourceBinding struct {
	proofSourcePair
	RegistrationVersion string        `json:"registration_version"`
	RepositoryID        proofSourceID `json:"repository_id"`
	Repository          string        `json:"repo"`
	DefaultRef          string        `json:"default_ref"`
}

func (b proofSourceBinding) valid() bool {
	return b.proofSourcePair.valid() && b.RepositoryID != 0 && strings.TrimSpace(b.RegistrationVersion) != "" &&
		proofRepositoryNameValid(b.Repository) && strings.HasPrefix(b.DefaultRef, "refs/heads/") && len(b.DefaultRef) > len("refs/heads/")
}

func proofRepositoryNameValid(repository string) bool {
	_, name, _ := strings.Cut(repository, "/")
	return mergeProofRepositoryName.MatchString(repository) && name != "." && name != ".."
}

type proofSourceDeferred struct {
	pair   proofSourcePair
	id     proofSourceID
	reason string
}

func (e proofSourceDeferred) Error() string {
	return fmt.Sprintf("%s for %s/%s (repository ID %d)", e.reason, e.pair.Project, e.pair.ExperimentID, e.id)
}

func (proofSourceDeferred) ExitCode() int { return 3 }

func (p proofSourcePair) deferSource(reason string) error {
	return proofSourceDeferred{pair: p, reason: reason}
}

func (b proofSourceBinding) deferSource(reason string) error {
	return proofSourceDeferred{pair: b.proofSourcePair, id: b.RepositoryID, reason: reason}
}

func readProofSourceBindings(ctx context.Context, store *eventstoreaccess.Client, pair proofSourcePair) ([]proofSourceBinding, error) {
	if !pair.valid() {
		return nil, pair.deferSource("source_binding_unknown")
	}
	rows, err := rowsOf[proofSourceBinding](ctx, store, `SELECT project, experiment_id, registration_version, repository_id, repo, default_ref
FROM events.experiment_source_bindings_scoped(project = `+quote(pair.Project)+`, experiment_id = `+quote(pair.ExperimentID)+`) LIMIT 101`+jsonRows)
	if err != nil {
		for _, code := range []int{46, 60, 497} {
			if eventstoreaccess.IsCode(err, code) {
				return nil, pair.deferSource("source_binding_unavailable")
			}
		}
		return nil, pair.deferSource("source_binding_read_failed")
	}
	if len(rows) == 0 || len(rows) > 100 {
		return nil, pair.deferSource("source_binding_unknown")
	}
	ids := map[proofSourceID]proofSourceBinding{}
	names := map[string]proofSourceID{}
	bindings := make([]proofSourceBinding, 0, len(rows))
	for _, row := range rows {
		if row.proofSourcePair != pair {
			return nil, pair.deferSource("source_binding_changed")
		}
		if !row.valid() {
			return nil, pair.deferSource("source_binding_unknown")
		}
		name := strings.ToLower(row.Repository)
		if previous, ok := ids[row.RepositoryID]; ok {
			if previous != row {
				return nil, pair.deferSource("source_binding_unknown")
			}
			continue
		}
		if names[name] != 0 && names[name] != row.RepositoryID {
			return nil, pair.deferSource("source_binding_unknown")
		}
		ids[row.RepositoryID], names[name] = row, row.RepositoryID
		bindings = append(bindings, row)
	}
	return bindings, nil
}

type proofSourceInventoryEntry struct {
	ID   proofSourceID `json:"id"`
	Name string        `json:"full_name"`
}

type proofSourceEnvelope struct {
	Schema              string                      `json:"schema"`
	MintID              string                      `json:"mint_id"`
	Outcome             string                      `json:"outcome"`
	ReadAt              time.Time                   `json:"read_at"`
	ExpiresAt           time.Time                   `json:"expires_at"`
	Token               string                      `json:"token"`
	RepositorySelection string                      `json:"repository_selection"`
	Permissions         map[string]string           `json:"permissions"`
	Repositories        []proofSourceInventoryEntry `json:"repositories"`
	Bindings            []proofSourceBinding        `json:"bindings"`
}

func (e proofSourceEnvelope) grants(binding proofSourceBinding) bool {
	if e.RepositorySelection != "selected" || e.Permissions["contents"] != "read" || len(e.Repositories) == 0 || len(e.Repositories) > 100 {
		return false
	}
	for name, level := range e.Permissions {
		if (name != "contents" && name != "metadata") || level != "read" {
			return false
		}
	}
	ids, names := map[proofSourceID]string{}, map[string]bool{}
	for _, repo := range e.Repositories {
		name := strings.ToLower(repo.Name)
		if repo.ID == 0 || !proofRepositoryNameValid(repo.Name) || ids[repo.ID] != "" || names[name] {
			return false
		}
		ids[repo.ID], names[name] = repo.Name, true
	}
	type pairRepository struct {
		proofSourcePair
		id proofSourceID
	}
	seen := map[pairRepository]bool{}
	boundIDs := map[proofSourceID]bool{}
	found := false
	for _, row := range e.Bindings {
		key := pairRepository{row.proofSourcePair, row.RepositoryID}
		if !row.valid() || ids[row.RepositoryID] != row.Repository || seen[key] {
			return false
		}
		seen[key] = true
		boundIDs[row.RepositoryID] = true
		found = found || row == binding
	}
	return found && len(boundIDs) == len(ids)
}

type boundProofToken struct {
	store    *eventstoreaccess.Client
	binding  proofSourceBinding
	selected []proofSourceSelection
	file     string
	now      func() time.Time
}

func (p boundProofToken) forPath(ctx context.Context, path string) (string, error) {
	repo := p.binding.Repository
	if path != "/repos/"+repo && path != "/"+repo+".git" {
		return "", p.binding.deferSource("source_token_scope")
	}
	return p.current(ctx)
}

func (p boundProofToken) current(ctx context.Context) (string, error) {
	b := p.binding
	current, err := readProofSourceBindings(ctx, p.store, b.proofSourcePair)
	if err != nil {
		var refused proofSourceDeferred
		if errors.As(err, &refused) {
			return "", b.deferSource(refused.reason)
		}
		return "", b.deferSource("source_binding_read_failed")
	}
	found := false
	for _, candidate := range current {
		found = found || candidate == b
	}
	if !found {
		return "", b.deferSource("source_binding_changed")
	}
	data, err := os.ReadFile(p.file)
	if err != nil {
		return "", b.deferSource("source_token_unreadable")
	}
	var envelope proofSourceEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Schema != "merge-proofs-github/v1" {
		return "", b.deferSource("source_token_schema")
	}
	if envelope.Outcome != "minted" {
		return "", b.deferSource("source_token_fenced")
	}
	if envelope.MintID == "" || envelope.Token == "" || strings.ContainsAny(envelope.Token, " \t\r\n") {
		return "", b.deferSource("source_token_schema")
	}
	now := p.now()
	if envelope.ReadAt.Before(now.Add(-45*time.Minute)) || envelope.ReadAt.After(now.Add(2*time.Minute)) {
		return "", b.deferSource("source_token_stale")
	}
	if !envelope.ExpiresAt.After(now.Add(2 * time.Minute)) {
		return "", b.deferSource("source_token_expired")
	}
	if !envelope.grants(b) || !p.hasCurrentEnvelopeBindings(ctx, current, envelope.Bindings) {
		return "", b.deferSource("source_token_scope")
	}
	slog.InfoContext(ctx, "merge proofs: source credential authorized", "project", b.Project,
		"experiment", b.ExperimentID, "repository_id", b.RepositoryID, "mint_id", envelope.MintID)
	return envelope.Token, nil
}

func (p boundProofToken) hasCurrentEnvelopeBindings(ctx context.Context, current, claimed []proofSourceBinding) bool {
	verified := map[proofSourcePair][]proofSourceBinding{p.binding.proofSourcePair: current}
	for _, binding := range claimed {
		pair := binding.proofSourcePair
		rows, ok := verified[pair]
		if !ok {
			if !slices.ContainsFunc(p.selected, func(selection proofSourceSelection) bool { return selection.proofSourcePair == pair }) {
				return false
			}
			var err error
			rows, err = readProofSourceBindings(ctx, p.store, pair)
			if err != nil {
				return false
			}
			verified[pair] = rows
		}
		if !slices.Contains(rows, binding) {
			return false
		}
	}
	return true
}
