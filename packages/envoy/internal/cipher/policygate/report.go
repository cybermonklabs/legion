package policygate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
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
	// Projects answers a requester with what the project directory says of the projects it is given. The
	// report prints its error, so that names no person.
	Projects     func(context.Context, policy.Requester, []string) (policy.Requester, error)
	Repositories func(ctx context.Context, credential, owner string) (RepositorySample, error)
	Convert      func(cedarconvert.Inputs) (policyrev.PolicyChange, error)
	HeldGrants   []HeldGrant // The live grants of GitHub Apps.
	// SourcePrefix and SecondSourcePrefix are requests.Machine's: which recorded source of a held grant is
	// still the one that is served.
	SourcePrefix, SecondSourcePrefix string

	recordedPersons   int // How many of Persons, from the first, only the records name.
	controlCredential string
	controlJudgeWays  bool // The control asks under each setting of the judge (judgeWays).
	changeMint        func(mintAsk) mintAsk
	omitRequestCase   func(Case) bool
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

	sort string // What Printed prints for Principal (principalSort, accountOfSettings). Without it, it prints none.
	// shown is what Printed prints for Variant, where that and Principal tell how one caller asked.
	shown *string
}

// askedBy is a case of the caller r, of which Printed prints neither who that is nor how it asked. shown is the
// part of its variant that is the same for every caller.
func askedBy(r policy.Requester, shown string) Case {
	return Case{Principal: principalLabel(r), shown: &shown}
}

type Difference struct {
	Gate     string `json:"gate"`
	Case     Case   `json:"case"`
	Before   string `json:"before"`
	After    string `json:"after"`
	Expected string `json:"expected,omitempty"`

	// answers is what Printed prints for Before, After and Expected, where those tell the lifetime that one
	// caller asked for.
	answers *[3]string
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

// Tokens counts the installation tokens the gate asked GitHub for. Attempted is every request.
// Minted is the ones GitHub said it granted, and Uncertain the ones it may have granted: the request
// went out and no answer says. GitHub granted none of the rest.
type Tokens struct {
	Attempted int      `json:"attempted"`
	Minted    int      `json:"minted"`
	Revoked   int      `json:"revoked"`
	Uncertain int      `json:"uncertain"`
	Failures  []string `json:"failures,omitempty"`
}

// Sampling counts the repository samples the gate asked for, at most one for each App and account, and
// those it read. A sample names at most two repositories, however many the
// installation holds: Repositories is how many the read samples named, and Held how many GitHub said
// those installations hold.
type Sampling struct {
	Asked        int `json:"asked"`
	Read         int `json:"read"`
	Repositories int `json:"repositories"`
	Held         int `json:"held"`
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
	UnreachableRows          []UnreachableRow     `json:"unreachable_rows,omitempty"`
	ProfileCases             map[string]Count     `json:"profile_cases"`
	ExpectedCases            map[string]Count     `json:"expected_cases"`
	Controls                 []ControlResult      `json:"controls"`
	OwnerControls            []OwnerControlResult `json:"owner_controls,omitempty"`
	Tokens                   Tokens               `json:"tokens"`
	Sampling                 Sampling             `json:"sampling"`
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

	withoutAnswer []string // The part of Unknown that unanswered wrote.
}

func (r *Report) RejectOwners(problems []policy.OwnerProblem) {
	for _, p := range problems {
		r.Unknown = append(r.Unknown, p.DiagnosticName()+": "+p.Reason)
	}
}

func (r Report) ExitCode() int {
	if len(r.Differences) != 0 || len(r.Tokens.Failures) != 0 || r.Tokens.Revoked < r.Tokens.Minted ||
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

// Receipt is the run's outcome as a fixed set of numbers, for a pod's termination message.
// Kubernetes truncates that message after 4096 bytes, and Summary names profiles, groups and
// unknown inputs, so its length grows with the deployment. Nothing here is a name or a list: every
// run has the same keys, and the length depends on no input. What each number counts, and why the
// exit code is what it is, stay in Summary and in the full report. Differences and unknowns are 1 or 0,
// since both can grow with the grants that the database holds (Printed).
func (r Report) Receipt() ([]byte, error) {
	return policy.CanonicalJSON(map[string]int{
		"exit_code": r.ExitCode(), "differences": min(len(r.Differences), 1), "unknowns": min(len(r.Unknown), 1),
		"controls": len(r.Controls), "controls_caught": r.controlsCaught(),
		"attempted": r.Tokens.Attempted, "minted": r.Tokens.Minted, "uncertain": r.Tokens.Uncertain,
		"revoked": r.Tokens.Revoked, "failed_revocations": len(r.Tokens.Failures),
		"samples": r.Sampling.Asked, "samples_read": r.Sampling.Read,
	})
}

// Summary is the one line that says what r found, as Printed has it.
func (r Report) Summary() ([]byte, error) {
	r = r.Printed()
	return policy.CanonicalJSON(map[string]any{
		"revision": r.Revision, "sources": r.Sources, "differences": min(len(r.Differences), 1),
		"expected_differences": min(len(r.ExpectedDifferences), 1), "unserved": len(r.Unserved),
		"not_compared": len(r.NotCompared), "not_converted": len(r.NotConverted), "unreachable_rows": len(r.UnreachableRows), "controls": len(r.Controls),
		"profile_cases": r.ProfileCases, "expected_cases": r.ExpectedCases,
		"controls_caught": r.controlsCaught(),
		"owner_controls":  r.OwnerControls,
		"tokens":          r.Tokens,
		"sampling":        r.Sampling,
		"unknown":         r.Unknown, "unread_groups": r.UnreadGroups,
		"app_operation_kinds_not_compared": r.AppOperationKindsNotCompared,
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
	if err := comparePermitHeads(change.Put, &report); err != nil {
		return report, err
	}
	if in.PersonGroup == "" {
		in.recordedPersons = len(in.Persons)
	}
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
			differences, err := unservedApprovals(ctx, compiled, in.Groups, principals, app, reason, &report)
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

func unservedApprovals(ctx context.Context, compiled *cedarpolicy.Compiled, groups record.Groups, principals []policy.Requester, app policyrev.CredentialRow, reason string, report *Report) ([]Difference, error) {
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
					report.unanswered("unserved App "+app.Name, err)
					continue
				}
				if answer.Kind == kind {
					c := askedBy(principal, "")
					c.Credential, c.Operation = app.Name, string(policy.ActionUse)
					differences = append(differences, Difference{Gate: "unserved", Case: c, Before: reason, After: kind})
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

// unanswered says that a question of what has no answer, once for each reason and never for whom. The run goes
// on, so that no caller's question hides what the others show.
func (r *Report) unanswered(what string, err error) {
	reasons := []string{err.Error()}
	if failed, ok := errors.AsType[failedPolicies](err); ok {
		reasons = reasons[:0]
		for _, id := range failed {
			reasons = append(reasons, failedPolicies{id}.Error()) // Each by itself: which ones fail together depends on the caller.
		}
	}
	for _, reason := range reasons {
		r.addUnanswered(what + ": " + reason)
	}
}

func (r *Report) addUnanswered(reason string) {
	if !slices.Contains(r.withoutAnswer, reason) {
		r.withoutAnswer = append(r.withoutAnswer, reason)
		r.missingPopulation(reason)
	}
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
				Before: "every case compared", After: "another number of cases compared",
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
