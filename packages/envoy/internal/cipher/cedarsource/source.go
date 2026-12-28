package cedarsource

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarconvert"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// ConversionName is the name of the one conversion, the row policy_conversions holds once it has
// committed and the name every later load reads to know that it has.
const ConversionName = policyrev.AppConversionName

// GateBound is how long the in-process gate at activation may run, its controls included. It is
// inside the broker's startup budget of 300 seconds, so a gate that cannot finish fails the start
// rather than leaving a pod half-way through its first load. Nothing is committed then, and the
// pods that serve go on serving.
const GateBound = 120 * time.Second

// ErrGateDifference is a conversion whose in-process gate found a difference or a source it could
// not read, missed one of its own controls, or did not finish: the conversion commits nothing and
// the load fails, so the pods that serve the old head go on serving it.
var ErrGateDifference = errors.New("the conversion's gate did not pass; no policy was converted")

// GroupReader is the broker's group reader as the conversion asks it: the groups the converted
// policies name are wanted and read before the gate decides, so a group only a converted policy
// names decides on its real members and not on none.
type GroupReader interface {
	record.Directory
	Want(names []string)
	ReadAll(ctx context.Context)
	WaitReads(ctx context.Context)
}

// Evidence is what the database records of the decisions the conversion must not change: every
// principal a request or a live grant names, every person they name, the counts of each, and every
// secret a waiting request or a live grant is of.
type Evidence struct {
	Principals        []policy.Requester
	Persons           []string
	Decisions, Grants int
	Apps              []AppReference
}

// Source is the policy store of one process. cmd/cipherd builds it once at boot and gives it to
// the policy loader (policy.Loader.Policies).
type Source struct {
	// DB reads the policy rows and the conversion's own record. It is the broker's pool, which
	// every read takes a connection of and holds none past its return.
	DB store.PolicyQueryer
	// Secrets reads the stored value of each App credential the legacy evaluator serves, once,
	// at the conversion, for its validated App id alone. No raw value reaches the converter.
	Secrets secretstore.Reader
	// Configuration and Profiles are the policy configuration and profiles file of this process,
	// the inputs the conversion reads the legacy policy through.
	Configuration policy.Configuration
	Profiles      policy.Profiles
	// Owners reads the approved owner table (config.LoadOwnerTable, BROKER_POLICY_GATE_OWNERS) at
	// the moment the conversion runs, so a table that cannot be read, or no reader at all, fails the
	// load closed rather than converting with none. A deployment with no App gives a table naming nobody.
	Owners func() (map[string]string, error)
	// Legacy and APIAccounts are the settings inputs of the conversion.
	Legacy      config.LegacyGitHubInputs
	APIAccounts map[string][]string
	// KMSApps is the GitHub Apps BROKER_KMS_APP_SECRETS binds to a signing key, by name. Each must
	// be one the conversion moves.
	KMSApps []string
	// Groups is the broker's group reader, nil for a deployment with no directory, which admits
	// nobody to any group on both sides of the gate.
	Groups GroupReader
	// RosterGroups are the person roster groups this process reads (policy.Loader.Rosters), which
	// the gate reads a person's own sessions through.
	RosterGroups []string
	// Repositories samples the repositories an installation of a credential holds on one account,
	// which the gate asks for each profile whose GitHub scope names no repository of its own
	// (policygate.Inputs.Repositories). A nil reader makes every such profile an unknown
	// population, so a deployment with a live grant cannot convert; cmd/cipherd gives it the same
	// reader the gate command uses.
	Repositories func(ctx context.Context, credential, owner string) (policygate.RepositorySample, error)
	// Projects answers the project facts of one principal, the states Dispatch holds of the
	// projects the moved credentials name (policygate.Inputs.Projects). A nil reader leaves each
	// principal's facts as the evidence recorded them, which is what a deployment with no project
	// source has.
	Projects func(context.Context, policy.Requester, []string) (policy.Requester, error)
	// Persons and PersonGroup are the gate's persons (BROKER_POLICY_GATE_PERSONS): a group's members
	// with its bare address, or the persons the records name.
	Persons     []string
	PersonGroup string
	// JudgeEnabled is whether this broker runs the model judge, which decides which kind the gate
	// compares each case at.
	JudgeEnabled bool
	// RequestHost is the GitHub API host the gate builds its request cases for, "" for
	// api.github.com (policygate.Inputs.RequestHost). Only a local stack or a test sets one.
	RequestHost string
	// Evidence reads the database's recorded decisions and live grants (cmd/cipherd). A nil
	// Evidence fails the conversion closed: a build that cannot read what it must preserve
	// converts nothing.
	Evidence func(ctx context.Context) (Evidence, error)
	// Gate is the comparison the conversion must pass before it commits, policygate.Run. A nil
	// Gate fails the conversion closed, for the same reason.
	Gate func(ctx context.Context, in policygate.Inputs, controls bool) (policygate.Report, error)
}

var _ policy.PolicySource = (*Source)(nil)

// At is the snapshot of the committed revision: its rows read in one statement, compiled. Revision
// 0 is the empty rows every database holds before its first revision; a positive revision the
// store does not hold is an error wrapping pgx.ErrNoRows, never empty rows. A read that failed is
// policy.ErrHeadUnread, and rows that do not compile are the compiler's own error.
func (s *Source) At(ctx context.Context, revision int64) (policy.CredentialPolicies, error) {
	rows, err := store.ReadPolicyRows(ctx, s.DB, revision)
	if err != nil {
		return nil, fmt.Errorf("%w: its policy rows: %w", policy.ErrHeadUnread, err)
	}
	return s.Of(revision, rows)
}

// Of is the snapshot of rows at revision, read from no store: the rows a load's own conversion
// will leave, and the rows it already holds under the revision its commit assigned them.
func (s *Source) Of(revision int64, rows policyrev.Rows) (policy.CredentialPolicies, error) {
	snapshot, err := cedarpolicy.NewSnapshot(revision, rows)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

// Convert is the one conversion of the GitHub App credentials, their profiles, their access words
// and the App-operation settings into policy rows, which the full load whose profiles file asks for
// it (policy.Profiles.ConvertsPolicy) commits with its revision. It answers nil once the store
// records it, so every load after it converts nothing and reads no value.
//
// It converts only what it has shown, for a deployment that states no App as for any other:
//
//   - the store holds exactly the Apps policy_store names, each served, and every profile, setting,
//     waiting request and live grant that names an App names one of them (population.faults), with a
//     planted App caught by that same check;
//   - the persons to compare for and the approved owner table are set, and the table names each App's
//     owner. These faults and the ones above are refused together (ErrConversionRefused), and before
//     any App's private key is read;
//   - each App's stored value can be read and is a GitHub App credential;
//   - the comparison finds no difference and no unknown source, with every one of its controls caught
//     (gate).
//
// Where one fails, the load fails, nothing commits, and what serves goes on serving. The database's
// own records are read once, here, and not again under the head's lock: a request an older pod takes
// in meanwhile names an App that has moved, or one with no row, which every decision refuses.
//
// raw is the load's set before its profiles were applied and before any value refusal, so the rows a
// broker that holds a credential's value writes are the rows a broker that refuses it writes, and
// both in-process gates give one verdict.
func (s *Source) Convert(ctx context.Context, raw *policy.Set) (*policyrev.PolicyChange, error) {
	converted, err := s.Converted(ctx)
	if err != nil || converted {
		return nil, err
	}
	switch {
	case s.Evidence == nil:
		return nil, fmt.Errorf("%w: this process reads no recorded decisions", ErrGateDifference)
	case s.Gate == nil:
		return nil, fmt.Errorf("%w: this process runs no gate", ErrGateDifference)
	case s.Owners == nil:
		return nil, fmt.Errorf("%w: this process reads no approved owner table", ErrGateDifference)
	}
	evidence, err := s.Evidence(ctx)
	if err != nil {
		return nil, err
	}
	loader := policy.Loader{Configuration: s.Configuration, Profiles: s.Profiles}
	applied := loader.ApplyProfiles(raw)
	sources, unserved := raw.GitHubAppConversionSources(s.Configuration.Prefix, applied)
	inputs := cedarconvert.Inputs{
		Set: applied, Profiles: s.Profiles, Sources: sources, Unserved: unserved,
		Legacy: s.Legacy, APIAccounts: s.APIAccounts,
	}
	shown := s.population(raw, unserved, evidence.Apps)
	if !shown.catchesPlant(s.Configuration.Prefix) {
		return nil, ErrPopulationControl
	}
	faults := shown.faults()
	if inputs.Owners, err = s.Owners(); err != nil {
		faults = append(faults, err)
	} else if err := cedarconvert.CheckOwners(inputs); err != nil {
		faults = append(faults, err)
	}
	if len(faults) != 0 {
		return nil, refusal(faults)
	}
	if inputs.AppIDs, faults = s.appIDs(ctx, sources); len(faults) != 0 {
		return nil, refusal(faults)
	}
	change, err := cedarconvert.Convert(inputs)
	if err != nil {
		return nil, err
	}
	snapshot, err := cedarpolicy.NewSnapshot(0, change.Put)
	if err != nil {
		return nil, err
	}
	s.readGroups(ctx, snapshot.Groups())
	if err := s.gate(ctx, raw, inputs, evidence, &change); err != nil {
		return nil, err
	}
	return &change, nil
}

// Converted reports whether the policy store records this deployment's conversion. A database
// still at the last migration before the Cedar one holds no table at all, which is a deployment
// that has not converted.
//
// The boot gives it to policy.Loader.Converted, which is how a load tells a conversion that moved
// nothing — one a deployment with no GitHub App commits where its profiles file states that — from
// no conversion at all. Neither leaves a credential row behind, so a count of those cannot tell them
// apart, and a load that reads them alike serves a GitHub App secret created afterwards from the tag
// rules rather than refusing it.
//
// A store that records any other conversion is policy.ErrConversionUnknown. Another release made it,
// and moved rules into the store that this build would go on reading from its own settings.
func (s *Source) Converted(ctx context.Context) (bool, error) {
	var table *string
	if err := s.DB.QueryRow(ctx, `select to_regclass('policy_conversions')::text`).Scan(&table); err != nil {
		return false, err
	}
	if table == nil {
		return false, nil
	}
	var recorded []string
	if err := s.DB.QueryRow(ctx, `select coalesce(array_agg(name order by name), '{}') from policy_conversions`).Scan(&recorded); err != nil {
		return false, err
	}
	unknown := slices.DeleteFunc(slices.Clone(recorded), func(name string) bool { return name == ConversionName })
	if len(unknown) != 0 {
		return false, fmt.Errorf("%w: %s; run a release that knows it", policy.ErrConversionUnknown, strings.Join(unknown, ", "))
	}
	return len(recorded) != 0, nil
}

// appIDs is the validated GitHub App id of each credential, read from its stored value at this one
// boundary: the converter reads no value. A value this process refuses for its own reasons still
// parses, so it keeps its App id and converts to the same rows as on a process that serves it. One
// that cannot be read, or that is no GitHub App's, is a fault, by name.
func (s *Source) appIDs(ctx context.Context, sources map[string]policy.Secret) (map[string]string, []error) {
	ids := make(map[string]string, len(sources))
	var faults []error
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		kind, source, _, err := policy.ParseTypeSource(sources[name].Source)
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: %w", name, err))
			continue
		}
		value, err := s.Secrets.Read(ctx, source, secretstore.ReadOptions{})
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: its value cannot be read: %w", name, err))
			continue
		}
		value, _ = policy.TrimLineEnding(value)
		if ids[name] = secrets.GitHubAppID(kind, value); ids[name] == "" {
			faults = append(faults, fmt.Errorf("%s: its value is not a GitHub App credential's", name))
		}
	}
	return ids, faults
}

// readGroups wants and reads every group the converted policies name, with the gate's own persons
// group and the roster groups the gate reads, before any decision is made on them.
func (s *Source) readGroups(ctx context.Context, named []string) {
	if s.Groups == nil {
		return
	}
	names := make([]string, 0, len(named)+1)
	for _, name := range named {
		if address, ok := record.GroupOf(name); ok {
			names = append(names, address)
		}
	}
	if s.PersonGroup != "" {
		names = append(names, s.PersonGroup)
	}
	slices.Sort(names)
	s.Groups.Want(slices.Compact(names))
	s.Groups.ReadAll(ctx)
	s.Groups.WaitReads(ctx)
}

// namedDifferences is how many differences the refusal of a conversion names. One wrong permit moves
// a decision for each person, so all of them could fill the log; the gate command reports every one.
const namedDifferences = 12

// gate runs the in-process comparison of the conversion under GateBound, with its controls, and
// answers ErrGateDifference for any difference it found, any source it could not read and any
// control it did not catch. An unread source stops it on a database that records nothing too: that is
// no reason to convert past what nobody could read. It counts on change the decisions of the two
// approved kinds, which are stricter than before and stop nothing.
func (s *Source) gate(ctx context.Context, raw *policy.Set, inputs cedarconvert.Inputs, evidence Evidence, change *policyrev.PolicyChange) error {
	served := make(map[string]bool, len(change.Put.Credentials))
	for name := range inputs.Sources {
		if inputs.Unserved[name] == "" {
			served[name] = true
		}
	}
	var groups record.Groups
	if s.Groups != nil {
		groups = s.Groups
	}
	in := policygate.Inputs{
		Inputs:             inputs,
		Served:             func(credential string) bool { return served[credential] },
		Persons:            append(slices.Clone(s.Persons), evidence.Persons...),
		PersonGroup:        s.PersonGroup,
		RosterGroups:       s.RosterGroups,
		Principals:         evidence.Principals,
		Groups:             groups,
		JudgeEnabled:       s.JudgeEnabled,
		RequestHost:        s.RequestHost,
		RegisteredServices: s.Configuration.RegisteredServices,
		GitHubAppFieldOff:  s.Configuration.GitHubAppFieldOff,
		Projects:           s.Projects,
		Repositories:       s.Repositories,
		SourcesCount: map[string]policygate.Count{
			"request decisions": policygate.Count(evidence.Decisions),
			"live grants":       policygate.Count(evidence.Grants),
			"moved credentials": policygate.Count(len(inputs.Sources)),
		},
		// The population check has passed by here, so no source means that this deployment was
		// shown to have no App (population.faults).
		NoApps: len(inputs.Sources) == 0,
		// A GitHub profile cut from a secret that is no App gets no row. The comparison has to tell
		// that secret from one the listing lacks.
		OtherSources: raw.OtherSecretTypes(s.Configuration.Prefix),
	}
	bounded, cancel := context.WithTimeout(ctx, GateBound)
	defer cancel()
	report, err := s.Gate(bounded, in, true)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrGateDifference, err)
	}
	if code := report.ExitCode(); code != 0 {
		var missed, unapproved, differ []string
		decision := func(d policygate.Difference) string {
			return fmt.Sprintf("%s on %s for %s: %q became %q", d.Gate, cmp.Or(d.Case.Profile, d.Case.Credential), d.Case.Principal, d.Before, d.After)
		}
		for i, d := range report.Differences {
			if i == namedDifferences {
				differ = append(differ, fmt.Sprintf("and %d more, which envoy-broker policy gate github-apps reports", len(report.Differences)-i))
				break
			}
			differ = append(differ, decision(d))
		}
		for _, control := range report.Controls {
			if !control.Caught {
				missed = append(missed, control.Name)
			}
		}
		for _, control := range report.OwnerControls {
			if !control.Caught {
				missed = append(missed, control.Name)
			}
		}
		for _, d := range report.Unapproved() {
			unapproved = append(unapproved, decision(d))
		}
		detail := fmt.Sprintf("%d differences, %d unknown sources and %d controls not caught", len(report.Differences), len(report.Unknown), len(missed))
		if len(unapproved) != 0 {
			detail += fmt.Sprintf(", and %d expected differences of no approved kind, which are not approved", len(unapproved))
		}
		// The boot fails on this line alone, so it names the first differences, what it could not
		// read, which control was missed and what was not approved. Each is a source, a control, or
		// a decision by its names, and never a value.
		if named := slices.Concat(differ, report.Unknown, missed, unapproved); len(named) != 0 {
			detail += ": " + strings.Join(named, "; ")
		}
		return fmt.Errorf("%w: the gate exited %d with %s", ErrGateDifference, code, detail)
	}
	change.Expected = policyrev.ExpectedDifferences{
		SharedApprovalByOwner:  report.ExpectedOf(policygate.SharedApprovalByOwner),
		InvalidRecordedRequest: report.ExpectedOf(policygate.InvalidRecordedRequest),
	}
	return nil
}
