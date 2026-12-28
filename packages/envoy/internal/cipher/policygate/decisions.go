package policygate

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

type decisionLifetime struct {
	seconds int
	session bool
}

func (l decisionLifetime) effective(secret policy.Secret) policy.Lifetime {
	switch {
	case l.seconds != 0:
		return policy.Lifetime{Seconds: l.seconds}
	case l.session || secret.SessionDefault:
		return policy.Lifetime{Session: true}
	case secret.Tier == policy.TierHuman:
		return policy.Lifetime{Seconds: int(requests.DefaultHumanGrantLifetime / time.Second)}
	default:
		return policy.Lifetime{Seconds: int(requests.DefaultGrantLifetime / time.Second)}
	}
}

func (l decisionLifetime) String() string {
	switch {
	case l.seconds != 0:
		return strconv.Itoa(l.seconds) + "s"
	case l.session:
		return "session"
	default:
		return "unsigned"
	}
}

type decisionResult struct {
	Kind, Approver, Reason string
	Seconds, MaxSeconds    int
	Session                bool
}

func (d decisionResult) String() string {
	if d.MaxSeconds != 0 {
		return fmt.Sprintf("lifetime bound %ds", d.MaxSeconds)
	}
	if d.Kind == "" {
		return policy.Deny + ": " + d.Reason
	}
	answer := d.Kind
	if d.Approver != "" {
		answer += " by " + d.Approver
	}
	if d.Reason != "" {
		answer += ": " + d.Reason
	}
	if d.Session {
		return answer + " for session"
	}
	return fmt.Sprintf("%s for %ds", answer, d.Seconds)
}

func legacyDecision(set *policy.Set, secret policy.Secret, r policy.Requester, requested decisionLifetime, judgeEnabled bool) (decisionResult, error) {
	life := requested.effective(secret)
	maxSeconds := int(secret.MaxGrant / time.Second)
	judge := false
	if seconds, ok := set.JudgeSeconds(secret.Name); judgeEnabled && ok && !secret.PersonApprovesEveryRelease() {
		pre, err := set.Evaluate(secret.Name, r, policy.Lifetime{Seconds: 1})
		if err != nil {
			return decisionResult{}, err
		}
		if pre.Outcome == policy.Approval {
			judge = true
			if limited, refused := applyJudgeBound(life, requested, int(seconds), maxSeconds); refused != 0 {
				return decisionResult{MaxSeconds: refused}, nil
			} else {
				life = limited
			}
		}
	}
	var signed *int
	if !life.Session {
		signed = &life.Seconds
	}
	if _, over := requests.OverMaxGrant(set, secret.Name, signed); over {
		return decisionResult{MaxSeconds: maxSeconds}, nil
	}
	d, err := set.Evaluate(secret.Name, r, life)
	if err != nil {
		return decisionResult{}, err
	}
	return asDecisionResult(d, life, judge), nil
}

func convertedDecision(snapshot *cedarpolicy.Snapshot, groups record.Groups, secret policy.Secret, r policy.Requester, requested decisionLifetime, judgeEnabled bool) (decisionResult, error) {
	life := requested.effective(secret)
	maxSeconds := int(snapshot.MaxGrant(secret.Name) / time.Second)
	seconds, hasJudge := snapshot.JudgeSeconds(secret.Name)
	if judgeEnabled && hasJudge {
		// Pre-evaluation decides who may approve, independently of the requested lifetime.
		pre, err := snapshot.Decide(policy.ActionUse, secret.Name, r, policy.Lifetime{Seconds: 1}, policy.Target{}, true, groups)
		if err != nil {
			return decisionResult{}, err
		}
		if pre.Kind == "judge" {
			if limited, refused := applyJudgeBound(life, requested, int(seconds), maxSeconds); refused != 0 {
				return decisionResult{MaxSeconds: refused}, nil
			} else {
				life = limited
			}
		}
	}
	if maxSeconds != 0 && (life.Session || life.Seconds > maxSeconds) {
		return decisionResult{MaxSeconds: maxSeconds}, nil
	}
	d, err := snapshot.Decide(policy.ActionUse, secret.Name, r, life, policy.Target{}, judgeEnabled && hasJudge, groups)
	if err != nil {
		return decisionResult{}, err
	}
	return asDecisionResult(d, life, false), nil
}

func applyJudgeBound(life policy.Lifetime, requested decisionLifetime, judge, maxGrant int) (policy.Lifetime, int) {
	if requested.seconds > judge {
		return policy.Lifetime{}, min(judge, cmp.Or(maxGrant, judge))
	}
	if life.Session || life.Seconds > judge {
		return policy.Lifetime{Seconds: judge}, 0
	}
	return life, 0
}

func asDecisionResult(d policy.Decision, life policy.Lifetime, legacyJudge bool) decisionResult {
	if d.Outcome == policy.Deny {
		reason := d.Reason
		if reason == "" || reason == policy.ReasonRequesterNotListed {
			reason = policy.ReasonNoPolicyPermits
		}
		return decisionResult{Reason: reason}
	}
	kind := d.Kind
	if kind == "" {
		switch {
		case d.Outcome == policy.Automatic:
			kind = policy.Automatic
		case legacyJudge:
			kind = "judge"
		default:
			kind = "person"
		}
	}
	return decisionResult{Kind: kind, Approver: d.Approver, Reason: d.Reason, Seconds: life.Seconds, Session: life.Session}
}

func compareDecisions(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, report *Report) error {
	rows := snapshot.Rows()
	credentials := make(map[string]policyrev.CredentialAttributes, len(rows.Credentials))
	profiles := make(map[string]policyrev.ProfileRow, len(rows.Profiles))
	for _, row := range rows.Credentials {
		if row.Attributes.Kind == policy.TypeGitHubApp {
			credentials[row.Name] = row.Attributes
		}
	}
	for _, row := range rows.Profiles {
		profiles[row.Name] = row
	}
	if report.Sources == nil {
		report.Sources = make(map[string]Count)
	}
	report.Sources["by-name cases"] = 0
	report.Sources["authority cases"] = 0
	legacy := legacyAppProfiles(in)
	for _, name := range slices.Sorted(maps.Keys(legacy)) {
		secret := legacy[name]
		credential := secret.Profile.Source
		if (in.controlCredential != "" && credential != in.controlCredential) || !in.Served(credential) {
			continue
		}
		convertedProfile, hasProfile := profiles[name]
		convertedSource := convertedProfile.Credential
		convertedServed := hasProfile && in.Served(convertedSource)
		if convertedServed {
			if err := compareDecisionScope(in, secret, convertedProfile, credentials[convertedSource], report); err != nil {
				return err
			}
		}
		converted := secret
		attr := credentials[convertedSource]
		converted.SessionDefault = attr.Legacy[policy.TagDefaultGrant] == policy.DefaultGrantSession
		// An empty row tier inherits the converted credential's, as Profiles.serve does.
		converted.Tier = cmp.Or(convertedProfile.Tier, attr.Tier)
		lifetimes := decisionLifetimes(secret, snapshot)
		tableOwner := policy.CanonicalConversionOwner(in.Owners[credential])
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := Case{Principal: principalLabel(r), Credential: credential, Profile: name, Operation: string(policy.ActionUse)}
			if convertedServed && convertedSource != credential {
				addDecisionDifference(report, c, credential, convertedSource)
			}
			withheld := in.Set.Withholds(r, name)
			if err := compareProfileDecisions(in, snapshot, c, secret, converted, tableOwner, convertedServed, r, lifetimes, withheldVariant(withheld), report); err != nil {
				return err
			}
			if r.Restricted || withheld {
				continue
			}
			// The App's own name is withheld too: it can also be an entry of the profiles file, and then
			// each side must agree on which App it withholds.
			variants := []string{withheldVariant(true), "source withheld "}
			for i, own := range slices.Compact([]string{name, credential}) {
				r.Withheld = []string{own}
				if err := compareProfileDecisions(in, snapshot, c, secret, converted, tableOwner, convertedServed, r, lifetimes, variants[i], report); err != nil {
					return err
				}
			}
		}
	}
	// An App the applied set still serves by its own name (a refused login alias leaves it so)
	// carries no profile, so the loop above never compares it; the conversion grants it no use
	// permit, so today's by-name grant becomes a difference the gate must report. One pass is enough:
	// any use allowed today differs from no permit, whoever approves it.
	for _, name := range slices.Sorted(maps.Keys(in.Set.Secrets)) {
		secret := in.Set.Secrets[name]
		if secret.Profile != nil || !policy.ActsAsGitHubApp(secret.Type()) {
			continue
		}
		if _, known := legacy[name]; known || (in.controlCredential != "" && name != in.controlCredential) || !in.Served(name) {
			continue
		}
		converted := secret
		if attr, ok := credentials[name]; ok {
			converted.SessionDefault = attr.Legacy[policy.TagDefaultGrant] == policy.DefaultGrantSession
			converted.Tier = attr.Tier
		}
		_, convertedServed := profiles[name]
		lifetimes := decisionLifetimes(secret, snapshot)
		tableOwner := policy.CanonicalConversionOwner(in.Owners[name])
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := Case{Principal: principalLabel(r), Credential: name, Profile: name, Operation: string(policy.ActionUse)}
			if err := compareProfileDecisions(in, snapshot, c, secret, converted, tableOwner, convertedServed, r, lifetimes, withheldVariant(in.Set.Withholds(r, name)), report); err != nil {
				return err
			}
		}
	}
	// A profile with no legacy policy may be present as a refused file entry or an App-operation profile.
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		credential := profiles[name].Credential
		if _, known := legacy[name]; known || (in.controlCredential != "" && credential != in.controlCredential) || !in.Served(credential) {
			continue
		}
		// The set does not serve a refused file entry, but its row holds the entry's scope, tier and
		// proxy limits. The entry's requesters and maxGrant are in no row: they limit a permit, and a
		// refused entry gets none.
		entry := in.Profiles.Lookup(name)
		if entry == nil && profiles[name].BindingAppID == "" {
			addDecisionDifference(report, Case{Credential: credential, Profile: name, Variant: "profile row"}, "no such profile", "a converted row")
		}
		if entry != nil {
			if entry.Source != credential {
				addDecisionDifference(report, Case{Credential: credential, Profile: name, Operation: string(policy.ActionUse), Variant: "credential"}, entry.Source, credential)
			}
			refused := policy.Secret{Name: name, Proxy: policy.ProfileKind(entry, in.Sources[credential].Proxy), Profile: entry}
			if err := compareDecisionScope(in, refused, profiles[name], credentials[credential], report); err != nil {
				return err
			}
		}
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			d, err := snapshot.Decide(policy.ActionUse, name, r, policy.Lifetime{Seconds: 1}, policy.Target{}, in.JudgeEnabled, in.Groups)
			if err != nil {
				return fmt.Errorf("converted-only profile %s for %s: %w", name, principalLabel(r), err)
			}
			report.Sources["by-name cases"]++
			if d.Outcome != policy.Deny {
				addDecisionDifference(report, Case{Principal: principalLabel(r), Credential: credential, Profile: name, Operation: string(policy.ActionUse)}, policy.Deny, d.Kind)
			}
		}
	}
	if in.controlCredential != "" {
		return nil
	}
	return compareAuthorityDecisions(ctx, in, snapshot, principals, credentials, report)
}

// withheldVariant is how the variant of a case starts: "withheld " if its requester withholds the name
// that it asks for, and nothing if not.
func withheldVariant(withheld bool) string {
	if withheld {
		return "withheld "
	}
	return ""
}

// compareProfileDecisions compares one requester's answers for one profile. variant starts the variant of
// each case, before the lifetime.
func compareProfileDecisions(in Inputs, snapshot *cedarpolicy.Snapshot, c Case, legacy, converted policy.Secret, tableOwner string, convertedServed bool, r policy.Requester, lifetimes []decisionLifetime, variant string, report *Report) error {
	for _, lifetime := range lifetimes {
		before, err := legacyDecision(in.Set, legacy, r, lifetime, in.JudgeEnabled)
		if err != nil {
			return fmt.Errorf("legacy decision for %s on %s: %w", c.Principal, c.Profile, err)
		}
		after := decisionResult{Reason: policy.ReasonNoPolicyPermits}
		if convertedServed {
			after, err = convertedDecision(snapshot, in.Groups, converted, r, lifetime, in.JudgeEnabled)
			if err != nil {
				return fmt.Errorf("converted decision for %s on %s: %w", c.Principal, c.Profile, err)
			}
		}
		report.Sources["by-name cases"]++
		shouldRoute := legacy.Owner == policy.OwnerShared && before.Approver == record.AnyoneApprover
		if !shouldRoute && before == after {
			continue
		}
		c.Variant = variant + lifetime.String()
		d := Difference{Gate: "decisions", Case: c, Before: before.String(), After: after.String()}
		if shouldRoute {
			want := before
			want.Approver = tableOwner
			if after != before && after == want {
				d.Kind = SharedApprovalByOwner
				report.ExpectedDifferences = append(report.ExpectedDifferences, d)
				continue
			}
			d.Expected = want.String()
		}
		report.Differences = append(report.Differences, d)
	}
	return nil
}

func compareDecisionScope(in Inputs, legacy policy.Secret, converted policyrev.ProfileRow, credential policyrev.CredentialAttributes, report *Report) error {
	// Both paths pass the GitHub block to the same narrowing code. Comparing that input
	// also checks targets outside the enumerated repository cases.
	c := Case{Credential: legacy.Profile.Source, Profile: legacy.Name, Operation: string(policy.ActionUse)}
	var block *policy.GitHubBlock
	before, err := json.Marshal(legacy.Profile.GitHub)
	if err != nil {
		return err
	}
	// Read as the load reads a row (policy.DecodeExact), not as JSON that drops a name it does
	// not know: a row holding "repository" where "repositories" belongs is every repository of
	// the installation to a loose read, which equals a profile that really holds them all and
	// says nothing about a row the load refuses. Such a row is a difference between the two
	// sides, never an error that ends the report.
	if err := policy.DecodeExact("github", converted.GitHub, &block); err != nil {
		c.Variant = "github scope"
		addDecisionDifference(report, c, string(before), "the converted row cannot be read: "+err.Error())
		return nil
	}
	if !reflect.DeepEqual(legacy.Profile.GitHub, block) {
		c.Variant = "github scope"
		addDecisionDifference(report, c, string(before), string(converted.GitHub))
	}
	if err := compareProxyKind(in, c, legacy.Proxy, converted, credential, report); err != nil {
		return err
	}
	wasAllow, err := json.Marshal(legacy.Profile.Allow)
	if err != nil {
		return err
	}
	var allow []proxyrules.Allow
	if len(converted.Allow) != 0 {
		if err := policy.DecodeExact("allow", converted.Allow, &allow); err != nil {
			c.Variant = "proxy allow"
			addDecisionDifference(report, c, string(wasAllow), "the converted row cannot be read: "+err.Error())
			return nil
		}
	}
	if !reflect.DeepEqual(legacy.Profile.Allow, allow) {
		c.Variant = "proxy allow"
		addDecisionDifference(report, c, string(wasAllow), string(converted.Allow))
	}
	if legacy.Profile.Tier != converted.Tier {
		c.Variant = "tier"
		addDecisionDifference(report, c, legacy.Profile.Tier, converted.Tier)
	}
	if converted.BindingAppID != "" {
		c.Variant = "binding"
		addDecisionDifference(report, c, "a profile people use", "a binding of App "+converted.BindingAppID)
	}
	return nil
}

func legacyAppProfiles(in Inputs) map[string]policy.Secret {
	profiles := make(map[string]policy.Secret)
	for name, secret := range in.Set.Secrets {
		if secret.Profile != nil && policy.ActsAsGitHubApp(secret.Type()) {
			profiles[name] = secret
		}
	}
	return profiles
}

func decisionLifetimes(secret policy.Secret, snapshot *cedarpolicy.Snapshot) []decisionLifetime {
	signed := []int{1}
	judge, _ := snapshot.JudgeSeconds(secret.Name)
	for _, cap := range []int{int(secret.Judge), int(secret.MaxGrant / time.Second), int(judge), int(snapshot.MaxGrant(secret.Name) / time.Second)} {
		if cap > 0 {
			signed = append(signed, cap, cap+1)
		}
	}
	slices.Sort(signed)
	lifetimes := []decisionLifetime{{}, {session: true}}
	for _, seconds := range slices.Compact(signed) {
		lifetimes = append(lifetimes, decisionLifetime{seconds: seconds})
	}
	return lifetimes
}

func compareAuthorityDecisions(ctx context.Context, in Inputs, snapshot *cedarpolicy.Snapshot, principals []policy.Requester, credentials map[string]policyrev.CredentialAttributes, report *Report) error {
	for name, secret := range in.Sources {
		if policy.ActsAsGitHubApp(secret.Type()) {
			if _, exists := credentials[name]; !exists {
				credentials[name] = policyrev.CredentialAttributes{}
			}
		}
	}
	compiled := snapshot.Compiled()
	// Broker-wide administration is refused from the converted policies themselves, so that the
	// schema is not the only thing saying no.
	converted := snapshot.Rows()
	report.Sources[administerBreadthSource] += Count(len(converted.Policies))
	report.Differences = append(report.Differences, administerBreadth(converted)...)
	// Today's answer to the github_app field comes from the broker's own checks of it, under the
	// deployment's settings. A copy of them here could miss a condition the converter misses too.
	field := &requests.Machine{GitHubAppFieldOff: in.GitHubAppFieldOff, GitHubAppFieldRequesters: in.Legacy.FieldRequesters, GitHubAppFieldSecrets: in.Legacy.FieldSecrets}
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		served := in.Served(name)
		_, unserved := in.Unserved[name]
		_, hadSource := in.Sources[name]
		tableOwner := policy.CanonicalConversionOwner(in.Owners[name])
		if hadSource && tableOwner != credentials[name].Owner {
			addDecisionDifference(report, Case{Credential: name, Variant: "owner"}, tableOwner, credentials[name].Owner)
		}
		if hadSource {
			if why := administerOwnerUnknown(in.Groups, name, tableOwner); why != "" {
				report.Unknown = append(report.Unknown, why)
			}
		}
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			for _, row := range []struct {
				action policy.Action
				before bool
			}{
				// The set still serves an App whose value the run could not use. The report names such an
				// App with its own reason, so the route is not asked for it. While the field is on, the
				// converted policy is asked for every App in Unserved, whatever the reason there, since it
				// must hold no permit for one. A restricted member is denied every profile, so the route
				// has none to answer the field from.
				{policy.ActionAppField, served && !unserved && !r.Restricted && field.AnswersGitHubAppField(in.Set, name, r)},
				{"administer", hadSource && administers(in.Groups, tableOwner, r)},
			} {
				var after bool
				if credentials[name].Kind != "" && !r.Restricted &&
					(row.action != policy.ActionAppField || (served || unserved) && !in.GitHubAppFieldOff) &&
					(row.action != "administer" || r.Person) {
					a := compiled.Authorize(cedarpolicy.Request{Action: row.action, Name: name, ResourceType: "Credential", Requester: r, Decision: policy.Automatic, Groups: in.Groups})
					if err := cedarAnswerError(a); err != nil {
						return fmt.Errorf("%s on %s for %s: %w", row.action, name, principalLabel(r), err)
					}
					after = a.Kind == policy.Automatic
				}
				report.Sources["authority cases"]++
				if row.before != after {
					addDecisionDifference(report, Case{Principal: principalLabel(r), Credential: name, Operation: string(row.action)}, automaticWord(row.before), automaticWord(after))
				}
			}
		}
	}
	return nil
}

func administers(groups record.Groups, owner string, r policy.Requester) bool {
	if r.Restricted || !r.Person {
		return false
	}
	switch {
	case policy.ValidPersonOwner(owner):
		return owner == record.CanonicalLogin(r.Operator)
	case policy.ValidGroupOwner(owner):
		return record.GroupAdmits(groups, owner, r.Operator)
	default:
		return false
	}
}

func principalLabel(r policy.Requester) string {
	return cmp.Or(r.Holder, r.Operator, r.Service)
}

func addDecisionDifference(report *Report, c Case, before, after string) {
	report.Differences = append(report.Differences, Difference{Gate: "decisions", Case: c, Before: before, After: after})
}

func cedarAnswerError(a cedarpolicy.Answer) error {
	if a.Err != nil {
		return a.Err
	}
	if len(a.Errors) != 0 {
		return fmt.Errorf("Cedar evaluation failed for policies %v", a.ErrorTexts)
	}
	return nil
}

func automaticWord(allow bool) string {
	if allow {
		return policy.Automatic
	}
	return policy.Deny
}
