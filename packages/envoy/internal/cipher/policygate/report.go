package policygate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

type Inputs struct {
	cedarconvert.Inputs
	Revision          int64
	Served            func(credential string) bool
	OtherSources      map[string]string // The type of each listed secret that is no GitHub App.
	NotCompared       map[string]string
	Persons           []string
	PersonGroup       string // Bare address, if the persons source is a group.
	RosterGroups      []string
	Principals        []policy.Requester
	SourcesCount      map[string]Count
	Unknown           []string
	Groups            record.Groups
	GitHubAppFieldOff bool
	JudgeEnabled      bool
	// RequestHost is the GitHub API host the request cases are built for. Empty is
	// githubname.APIHost, which is what a production start uses: the broker's local stack names
	// its stand-in with BROKER_AIRLOCK_TEST_GITHUB_API_HOST, and without it every case of a
	// proxied profile stops at that kind's host check before either side decides anything.
	RequestHost        string
	RegisteredServices []string
	Projects           func(context.Context, policy.Requester, []string) (policy.Requester, error)
	Repositories       func(ctx context.Context, credential, owner string) (RepositorySample, error)
	// NoApps says the caller has shown that this deployment holds no GitHub App and that nothing
	// of it names one, so a run with no GitHub profile compared the whole population rather than
	// read none. It is read only where Sources is empty.
	NoApps            bool
	Convert           func(cedarconvert.Inputs) (policyrev.PolicyChange, error)
	controlCredential string
	changeMint        func(mintAsk) mintAsk
	omitRequestCase   func(Case) bool
	skipLegacyRelease bool
}

type RepositorySample struct {
	Names []string
	Total int
}

type Count int

type Case struct {
	Principal  string            `json:"principal"`
	Credential string            `json:"credential,omitempty"`
	Profile    string            `json:"profile,omitempty"`
	Operation  string            `json:"operation,omitempty"`
	Repository string            `json:"repository,omitempty"`
	Request    ghrequest.Request `json:"request,omitempty,omitzero"`
	Before     string            `json:"before,omitempty"`
	After      string            `json:"after,omitempty"`
	Variant    string            `json:"variant,omitempty"`
}

type Difference struct {
	Gate     string `json:"gate"`
	Case     Case   `json:"case"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Expected string `json:"expected,omitempty"`
	// Kind is which approved kind an expected difference is, and "" for every other difference.
	Kind string `json:"kind,omitempty"`
}

// The two changes of access a conversion may make, each of which makes access stricter. Every other
// gain or loss of access is a difference that stops it.
const (
	// SharedApprovalByOwner is an approval on a shared App that anybody could give and that now
	// waits for the App's owner in the approved owner table.
	SharedApprovalByOwner = "shared-approval-by-owner"
	// InvalidRecordedRequest is a request that is no valid GitHub request and is now refused.
	InvalidRecordedRequest = "invalid-recorded-request"
)

// approved reports whether d is a difference of one of those kinds in the direction the kind
// allows. It reads the two decisions' text, so it is the second of two checks and not enough by
// itself: each producer of an expected difference has compared the whole decisions first and found
// that nothing else moved (compareProfileDecisions, Report.compare). A new producer must do the same.
func (d Difference) approved() bool {
	switch d.Kind {
	case SharedApprovalByOwner:
		before, was, asked := strings.Cut(d.Before, " by ")
		after, is, asks := strings.Cut(d.After, " by ")
		return asked && asks && before == after && approverWord(was) == record.AnyoneApprover && approverWord(is) != record.AnyoneApprover
	case InvalidRecordedRequest:
		return strings.HasPrefix(d.Before, "allow ") && strings.HasPrefix(d.After, "403 ")
	}
	return false
}

// approverWord is the first word of a decision's text after " by ", which tells the approver
// anybody can be from every person and group.
func approverWord(text string) string {
	if end := strings.IndexAny(text, " :"); end >= 0 {
		return text[:end]
	}
	return text
}

// Unapproved is every expected difference that is of no approved kind, or that widens access, each
// of which stops the conversion as any other difference does.
func (r Report) Unapproved() []Difference {
	var unapproved []Difference
	for _, d := range r.ExpectedDifferences {
		if !d.approved() {
			unapproved = append(unapproved, d)
		}
	}
	return unapproved
}

// ExpectedOf is how many decisions of one approved kind this run found stricter than before.
func (r Report) ExpectedOf(kind string) int {
	n := 0
	for _, d := range r.ExpectedDifferences {
		if d.Kind == kind {
			n++
		}
	}
	return n
}

type ComparisonRefusal struct {
	Credential string `json:"credential"`
	Reason     string `json:"reason"`
}

// UnconvertedProfile is a GitHub profile of the file that the conversion leaves out, and why.
type UnconvertedProfile struct {
	Profile string `json:"profile"`
	Source  string `json:"source"`
	Reason  string `json:"reason"`
}

type ControlResult struct {
	Name        string       `json:"name"`
	Caught      bool         `json:"caught"`
	Fixture     bool         `json:"fixture,omitempty"`
	Unknown     []string     `json:"unknown,omitempty"`
	Differences []Difference `json:"differences"`
}

type OwnerControlResult struct {
	Name       string   `json:"name"`
	Credential string   `json:"credential"`
	Caught     bool     `json:"caught"`
	Fixture    bool     `json:"fixture,omitempty"`
	Unknown    []string `json:"unknown"`
}

type Owner struct {
	Owner  string `json:"owner"`
	Source string `json:"source"`
}

func CredentialOwner(owner, tag string) Owner {
	source := "table"
	if policy.ConversionOwnerProblem(policy.CanonicalConversionOwner(tag)) == "" {
		source = "tag"
	}
	return Owner{Owner: policy.CanonicalConversionOwner(owner), Source: source}
}

type Tokens struct {
	Minted   int      `json:"minted"`
	Revoked  int      `json:"revoked"`
	Failures []string `json:"failures,omitempty"`
}

type Report struct {
	Revision                 string               `json:"revision,omitempty"`
	Sources                  map[string]Count     `json:"sources"`
	Owners                   map[string]Owner     `json:"owners"`
	Differences              []Difference         `json:"differences"`
	ExpectedDifferences      []Difference         `json:"expected_differences"`
	Unserved                 []Case               `json:"unserved"`
	NotCompared              []ComparisonRefusal  `json:"not_compared"`
	NotConverted             []UnconvertedProfile `json:"not_converted,omitempty"`
	ProfileCases             map[string]Count     `json:"profile_cases"`
	ExpectedCases            map[string]Count     `json:"expected_cases"`
	Controls                 []ControlResult      `json:"controls"`
	OwnerControls            []OwnerControlResult `json:"owner_controls,omitempty"`
	Tokens                   Tokens               `json:"tokens"`
	Unknown                  []string             `json:"unknown"`
	ConfigurationDifferences []string             `json:"configuration_differences,omitempty"`
	Duration                 time.Duration        `json:"duration_ns"`
	// UnreadGroups names a group the gate could not read that no comparison consults, so it does
	// not block. It is recorded because the members it would have supplied are principals of this
	// comparison and are now absent from it: a census that enumerated fewer principals, saying so.
	UnreadGroups []string `json:"unread_groups,omitempty"`
	// AppOperationKindsNotCompared names each principal kind the App-operations route compares no
	// case of, because that route's admission refuses a caller of that kind before any policy is
	// asked (appOperationCallerKinds). It is not a comparison and not a pass: it is the gate
	// saying which kinds its own cases say nothing about, so that the per-kind counts beside it
	// are read as the counts of the kinds a caller can be.
	AppOperationKindsNotCompared []string `json:"app_operation_kinds_not_compared,omitempty"`
	// ComparedNothing says that this run compared no case at all, and why. It is set only where
	// there was no legacy side left to compare — a database whose conversion has already
	// committed, which is a migration that has run — and a comparison leaves it empty. An operator or
	// a script looking for evidence before a cutover must refuse a report that carries it: every
	// count beside it is the count of a comparison that did not happen, and exit 0 here means nothing
	// was found because nothing was asked.
	ComparedNothing string `json:"compared_nothing,omitempty"`
}

func (r *Report) RejectOwners(problems []policy.OwnerProblem) {
	for _, p := range problems {
		reason := p.DiagnosticName() + ": " + p.Reason
		if p.Value != "" {
			reason += " (value " + p.Value + ")"
		}
		r.Unknown = append(r.Unknown, reason)
	}
}

func (r Report) ExitCode() int {
	if len(r.Differences) != 0 || len(r.Unapproved()) != 0 || len(r.Tokens.Failures) != 0 || r.Tokens.Revoked < r.Tokens.Minted ||
		slices.ContainsFunc(r.Controls, func(c ControlResult) bool { return !c.Caught }) ||
		slices.ContainsFunc(r.OwnerControls, func(c OwnerControlResult) bool { return !c.Caught }) {
		return 1
	}
	if len(r.Unknown) != 0 {
		return 3
	}
	return 0
}

func (r Report) controlsCaught() int {
	caught := 0
	for _, control := range r.Controls {
		if control.Caught {
			caught++
		}
	}
	return caught
}

// controlsMissed names each control that was not caught, those of the owner table among them.
func (r Report) controlsMissed() []string {
	missed := []string{}
	for _, control := range r.Controls {
		if !control.Caught {
			missed = append(missed, control.Name)
		}
	}
	for _, control := range r.OwnerControls {
		if !control.Caught {
			missed = append(missed, control.Name)
		}
	}
	return missed
}

// Receipt is the run's outcome as a fixed set of numbers, for a pod's termination message.
// Kubernetes truncates that message after 4096 bytes, and Summary names profiles, groups and
// unknown inputs, so its length grows with the deployment. Nothing here is a name or a list: every
// run has the same keys, and the length depends on no input. What each number counts, and why the
// exit code is what it is, stay in Summary and in the full report.
func (r Report) Receipt() ([]byte, error) {
	// Exit 0 of a run that compared nothing is no pass (ComparedNothing), so the receipt says which.
	nothing := 0
	if r.ComparedNothing != "" {
		nothing = 1
	}
	return policy.CanonicalJSON(map[string]int{
		"compared_nothing": nothing,
		"exit_code":        r.ExitCode(), "differences": len(r.Differences), "unknowns": len(r.Unknown),
		"controls": len(r.Controls), "controls_caught": r.controlsCaught(),
		"minted": r.Tokens.Minted, "revoked": r.Tokens.Revoked, "failed_revocations": len(r.Tokens.Failures),
	})
}

func (r Report) Summary() ([]byte, error) {
	return policy.CanonicalJSON(map[string]any{
		"revision": r.Revision, "sources": r.Sources, "differences": len(r.Differences),
		"expected_differences": len(r.ExpectedDifferences), "unserved": len(r.Unserved),
		"not_compared": len(r.NotCompared), "not_converted": len(r.NotConverted), "controls": len(r.Controls),
		"profile_cases": r.ProfileCases, "expected_cases": r.ExpectedCases,
		"controls_caught": r.controlsCaught(),
		"controls_missed": r.controlsMissed(),
		"owner_controls":  r.OwnerControls,
		"tokens":          r.Tokens,
		"unknown":         r.Unknown, "unread_groups": r.UnreadGroups,
		"app_operation_kinds_not_compared": r.AppOperationKindsNotCompared,
		"compared_nothing":                 r.ComparedNothing,
		"configuration_differences":        r.ConfigurationDifferences,
		"duration_ms":                      r.Duration.Milliseconds(), "exit_code": r.ExitCode(),
	})
}

func Run(ctx context.Context, in Inputs, controls bool) (report Report, err error) {
	started := time.Now()
	report = Report{
		Revision: strconv.FormatInt(in.Revision, 10), Sources: make(map[string]Count),
		Differences: []Difference{}, ExpectedDifferences: []Difference{}, Unserved: []Case{},
		NotCompared: make([]ComparisonRefusal, 0, len(in.NotCompared)),
		Controls:    []ControlResult{},
		Unknown:     append([]string{}, in.Unknown...),
	}
	defer func() {
		report.Duration = time.Since(started)
		slices.Sort(report.Unknown)
		report.Unknown = slices.Compact(report.Unknown)
	}()
	maps.Copy(report.Sources, in.SourcesCount)
	for _, name := range slices.Sorted(maps.Keys(in.NotCompared)) {
		report.NotCompared = append(report.NotCompared, ComparisonRefusal{Credential: name, Reason: in.NotCompared[name]})
		// A credential whose binding this process cannot verify is compared by no gate, so the
		// run holds no evidence that its decisions are unchanged: unavailable evidence, not an
		// expected refusal. Fail closed rather than report a comparison that never happened.
		report.missingPopulation("comparison for GitHub App " + name + ": " + in.NotCompared[name])
	}
	if in.Convert == nil {
		in.Convert = cedarconvert.Convert
	}
	change, err := in.Convert(in.Inputs)
	if err != nil {
		var owners *cedarconvert.InvalidOwnersError
		if errors.As(err, &owners) {
			report.RejectOwners(owners.Problems)
			return report, nil
		}
		return report, fmt.Errorf("convert GitHub Apps: %w", err)
	}
	report.Sources["judge_enabled"] = 0
	if in.JudgeEnabled {
		report.Sources["judge_enabled"] = 1
	}
	report.Sources["credentials"] = Count(len(change.Put.Credentials))
	report.Sources["profiles"] = Count(len(change.Put.Profiles))
	report.Sources["policies"] = Count(len(change.Put.Policies))
	report.Owners = make(map[string]Owner, len(change.Put.Credentials))
	for _, row := range change.Put.Credentials {
		report.Owners[row.Name] = CredentialOwner(row.Attributes.Owner, in.Sources[row.Name].Owner)
	}
	if in.Served == nil {
		served := make(map[string]bool, len(change.Put.Credentials))
		for name, secret := range in.Set.Secrets {
			if !policy.ActsAsGitHubApp(secret.Type()) {
				continue
			}
			// An App the applied set serves by its own name carries no profile, and the
			// conversion sources read it the same way (Set.GitHubAppConversionSources).
			if secret.Profile == nil {
				served[name] = true
			} else {
				served[secret.Profile.Source] = true
			}
		}
		in.Served = func(credential string) bool { return served[credential] }
	}
	if in.Groups == nil {
		in.Groups = in.Set.Groups()
	}
	snapshot, err := cedarpolicy.NewSnapshot(in.Revision, change.Put)
	if err != nil {
		return report, fmt.Errorf("compile converted GitHub Apps: %w", err)
	}
	nameUnconvertedProfiles(in, change.Put, &report)
	in.Persons = append(slices.Clone(in.Persons), readGroups(ctx, in, snapshot.Groups(), &report)...)
	principals := gatePrincipals(ctx, in, change.Put, &report)
	for _, gate := range []comparison{compareCredentialRows, compareFloors, compareRequests, compareAppOperations, compareDecisions} {
		if err := gate(ctx, in, snapshot, principals, &report); err != nil {
			return report, err
		}
		if err := ctx.Err(); err != nil {
			return report, err
		}
	}
	report.Sources["decisions"] = report.Sources["by-name cases"] + report.Sources["authority cases"]
	report.checkCounts()
	if len(in.Unserved) != 0 {
		blocking := make(map[string]bool)
		credentialOnly := make(map[string]policyrev.CredentialRow, len(in.Unserved))
		for _, row := range change.Put.Credentials {
			if isCredentialOnly(in, row) {
				credentialOnly[row.Name] = row
			}
		}
		for _, row := range change.Put.Profiles {
			if reason, unserved := in.Unserved[row.Credential]; unserved {
				blocking[row.Credential] = true
				report.Differences = append(report.Differences, Difference{Gate: "unserved", Case: Case{
					Credential: row.Credential, Profile: row.Name,
				}, Before: reason, After: "profile present for an unserved App"})
			}
		}
		for _, d := range report.Differences {
			if _, unserved := in.Unserved[d.Case.Credential]; unserved && d.Case.Operation != "administer" {
				blocking[d.Case.Credential] = true
			}
		}
		compiled := snapshot.Compiled()
		for _, name := range slices.Sorted(maps.Keys(in.Unserved)) {
			if blocking[name] {
				continue
			}
			reason := in.Unserved[name]
			app, ok := credentialOnly[name]
			if !ok {
				report.Differences = append(report.Differences, Difference{Gate: "unserved", Case: Case{Credential: name},
					Before: reason, After: "unserved credential-only row missing or invalid"})
				continue
			}
			differences, err := unservedApprovals(ctx, compiled, in.Groups, principals, app, reason)
			if err != nil {
				return report, err
			}
			if len(differences) != 0 {
				report.Differences = append(report.Differences, differences...)
				continue
			}
			switch reason {
			case policy.ReasonPendingValue, policy.ReasonValueMalformed:
				report.Unknown = append(report.Unknown, fmt.Sprintf("GitHub App %s: %s", name, reason))
			default:
				report.Unserved = append(report.Unserved, Case{Credential: name, Before: reason, After: reason})
			}
		}
	}
	if controls {
		if err := runControls(ctx, in, change.Put, snapshot, principals, &report); err != nil {
			return report, err
		}
	}
	return report, nil
}

// isCredentialOnly reports whether row is what the conversion writes for an App it was told is
// unserved: a credential with no App ID and, by the same promise, no profile.
func isCredentialOnly(in Inputs, row policyrev.CredentialRow) bool {
	_, unserved := in.Unserved[row.Name]
	return unserved && row.Attributes.Kind == policy.TypeGitHubApp && row.Attributes.AppID == "" && !in.Served(row.Name)
}

func unservedApprovals(ctx context.Context, compiled *cedarpolicy.Compiled, groups record.Groups, principals []policy.Requester, app policyrev.CredentialRow, reason string) ([]Difference, error) {
	var differences []Difference
	for _, principal := range principals {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if principal.Restricted {
			continue
		}
		// The App's project stands open, so that it hides no permit the App should not have.
		principal.Named, principal.ProjectStates = nil, map[string]policy.ProjectState{app.Attributes.Project: policy.ProjectPublic}
		for _, kind := range []string{"automatic", "person", "judge"} {
			for _, life := range []policy.Lifetime{{Seconds: 1}, {Session: true}} {
				answer := compiled.Authorize(cedarpolicy.Request{Action: policy.ActionUse, Name: app.Name, ResourceType: "Credential",
					Requester: principal, Groups: groups, Lifetime: life, Decision: kind})
				if err := cedarAnswerError(answer); err != nil {
					return nil, fmt.Errorf("unserved App %s: %w", app.Name, err)
				}
				if answer.Kind == kind {
					differences = append(differences, Difference{Gate: "unserved", Case: Case{
						Credential: app.Name, Principal: principalLabel(principal), Operation: string(policy.ActionUse),
					}, Before: reason, After: kind})
					break
				}
			}
		}
	}
	return differences, nil
}

type comparison func(context.Context, Inputs, *cedarpolicy.Snapshot, []policy.Requester, *Report) error

func (r *Report) missingPopulation(reason string) {
	r.Unknown = append(r.Unknown, reason)
}

// unreadGroup records a group the gate could not read. A group the comparison consults is
// unavailable evidence about a membership some comparison asks, so it blocks. A group only a
// secret of another kind names is asked about by no comparison and does not block, but its
// members would have been principals here, so the shortfall is named rather than dropped.
func (r *Report) unreadGroup(name string, consulted bool) {
	if consulted {
		r.Unknown = append(r.Unknown, "group:"+name)
		return
	}
	r.UnreadGroups = append(r.UnreadGroups, "group:"+name)
}

func (r *Report) expect(route, profile string, n int) {
	if r.ExpectedCases == nil {
		r.ExpectedCases = make(map[string]Count)
	}
	r.ExpectedCases[route] += Count(n)
	if profile != "" {
		r.ExpectedCases[route+"/"+profile] += Count(n)
	}
}

func (r *Report) count(route, profile string) {
	r.Sources[route]++
	if profile != "" {
		if r.ProfileCases == nil {
			r.ProfileCases = make(map[string]Count)
		}
		r.ProfileCases[route+"/"+profile]++
	}
}

func (r *Report) checkCounts() {
	for _, key := range slices.Sorted(maps.Keys(r.ExpectedCases)) {
		want := r.ExpectedCases[key]
		got := r.Sources[key] + r.ProfileCases[key]
		if got != want {
			r.Differences = append(r.Differences, Difference{
				Gate: "case-census", Case: Case{Profile: key},
				Before: fmt.Sprint(want), After: fmt.Sprint(got),
			})
		}
	}
}

// nameUnconvertedProfiles accounts for every GitHub profile of the file that has no converted row,
// since no comparison reaches one. A profile of an App today's broker does not serve is out of this
// conversion for that reason, and is listed. So is one of a github-installations secret, the one
// other type a github block fits, and one the load refuses by its name alone, which serves nothing.
// Any other profile of a served App must have a row, so one without is a difference. Any other names a
// source that is not listed, or whose type tag is wrong or missing: it may be an App, so what becomes
// of it is unknown and the run cannot pass.
func nameUnconvertedProfiles(in Inputs, rows policyrev.Rows, report *Report) {
	converted := make(map[string]bool, len(rows.Profiles))
	for _, row := range rows.Profiles {
		converted[row.Name] = true
	}
	for _, name := range in.Profiles.Names() {
		entry := in.Profiles.Lookup(name)
		if entry.GitHub == nil || converted[name] {
			continue
		}
		_, app := in.Sources[entry.Source]
		reason, unserved := in.Unserved[entry.Source]
		kind, other := in.OtherSources[entry.Source]
		switch {
		case unserved:
		case app && in.RefusedByName(entry):
			reason = policy.ProfileNameFault(name, in.Sources).Reason
		case app:
			addDecisionDifference(report, Case{Credential: entry.Source, Profile: name, Variant: "profile row"}, "a profile of a served App", "no converted row")
			continue
		case kind == policy.TypeGitHubInstallations:
			reason = "its source is a secret of type " + kind + ", not a GitHub App"
		case other:
			report.missingPopulation("GitHub profile " + name + ": its source " + entry.Source + " is a listed secret of type " + kind + ", which no GitHub profile fits")
			continue
		default:
			report.missingPopulation("GitHub profile " + name + ": its source " + entry.Source + " is not in the secret listing")
			continue
		}
		report.NotConverted = append(report.NotConverted, UnconvertedProfile{Profile: name, Source: entry.Source, Reason: reason})
	}
}
