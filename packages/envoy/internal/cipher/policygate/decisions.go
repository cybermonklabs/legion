package policygate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
	switch {
	case d.MaxSeconds != 0 || d.Kind == "":
		return d.answer()
	case d.Session:
		return d.answer() + " for session"
	}
	return fmt.Sprintf("%s for %ds", d.answer(), d.Seconds)
}

// answer is d without the lifetime that was asked for.
func (d decisionResult) answer() string {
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
	return answer
}

// evaluateToday is what the policy of today answers. Its error for a project whose state nobody read names
// that project, which no report may print, so the error is given without the name.
func evaluateToday(set *policy.Set, name string, r policy.Requester) (policy.Decision, error) {
	d, err := set.Evaluate(name, r)
	if errors.Is(err, policy.ErrNoProjectState) {
		err = policy.ErrNoProjectState
	}
	return d, err
}

func legacyDecision(set *policy.Set, secret policy.Secret, r policy.Requester, requested decisionLifetime, judgeEnabled bool) (decisionResult, error) {
	life := requested.effective(secret)
	maxSeconds := int(secret.MaxGrant / time.Second)
	judge := false
	if seconds, ok := set.JudgeSeconds(secret.Name); judgeEnabled && ok && !secret.PersonApprovesEveryRelease() {
		pre, err := evaluateToday(set, secret.Name, r)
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
	d, err := evaluateToday(set, secret.Name, r)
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
			return decisionResult{}, cedarDecisionError(pre, err)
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
		return decisionResult{}, cedarDecisionError(d, err)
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
	private := privateContext(appProjects(in, rows.Credentials))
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
		asked := decisionPair{today: secret, converted: converted, tableOwner: policy.CanonicalConversionOwner(in.Owners[credential]),
			convertedServed: convertedServed, ways: judgeWays(in, snapshot, name)}
		lifetimes := decisionLifetimes(secret, snapshot)
		projects := secretProjects(secret.Project, attr.Project)
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := askedBy(r, "")
			c.Credential, c.Profile, c.Operation = credential, name, string(policy.ActionUse)
			if convertedServed && convertedSource != credential {
				addDecisionDifference(report, c, credential, convertedSource)
			}
			withheld := in.Set.Withholds(r, name)
			ask := func(question string, r policy.Requester, lifetimes []decisionLifetime) {
				asked.compare(in, snapshot, c, r, lifetimes, question, withheldVariant(withheld), report)
				if withheld || r.Restricted {
					return
				}
				// The App's own name is withheld too: it can also be an entry of the profiles file, and then
				// each side must agree on which App it withholds.
				variants := []string{withheldVariant(true), "source withheld "}
				for i, own := range slices.Compact([]string{name, credential}) {
					r.Withheld = []string{own}
					asked.compare(in, snapshot, c, r, lifetimes, question, variants[i], report)
				}
			}
			ask("", r, lifetimes)
			if r.Restricted {
				continue
			}
			for _, q := range furtherQuestions(r, projects, private, lifetimes) {
				ask(q.variant, q.r, q.lifetimes)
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
		asked := decisionPair{today: secret, converted: converted, tableOwner: policy.CanonicalConversionOwner(in.Owners[name]),
			convertedServed: convertedServed, ways: judgeWays(in, snapshot, name)}
		lifetimes := decisionLifetimes(secret, snapshot)
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := askedBy(r, "")
			c.Credential, c.Profile, c.Operation = name, name, string(policy.ActionUse)
			asked.compare(in, snapshot, c, r, lifetimes, "", withheldVariant(in.Set.Withholds(r, name)), report)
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
			report.Sources["by-name cases"]++
			// Each kind on its own, so that one permit does not hide another.
			for _, kind := range []string{policy.Automatic, "judge", "person"} {
				a := snapshot.Compiled().Authorize(cedarpolicy.Request{Action: policy.ActionUse, Name: name, ResourceType: "Profile", Requester: r,
					Groups: in.Groups, Lifetime: policy.Lifetime{Seconds: 1}, Decision: kind, Withheld: snapshot.Withholds(r, name)})
				if err := cedarAnswerError(a); err != nil {
					report.unanswered("converted-only profile "+name, err)
					continue
				}
				if a.Kind == kind {
					c := askedBy(r, "")
					c.Credential, c.Profile, c.Operation = credential, name, string(policy.ActionUse)
					addDecisionDifference(report, c, policy.Deny, kind)
				}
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

// decisionPair is one profile as each side serves it, and the settings of the judge it is asked under.
type decisionPair struct {
	today, converted policy.Secret
	tableOwner       string
	convertedServed  bool
	ways             []judgeWay
}

// compare compares one requester's answers for the profile, under each setting of the judge and for each
// lifetime. The variant of a case is question, the setting, withheld and the lifetime, in that order. The
// setting alone is shown of it.
func (p decisionPair) compare(in Inputs, snapshot *cedarpolicy.Snapshot, c Case, r policy.Requester, lifetimes []decisionLifetime, question, withheld string, report *Report) {
	for _, way := range p.ways {
		setting := strings.TrimSpace(way.variant)
		c.shown = &setting
		for _, lifetime := range lifetimes {
			before, err := legacyDecision(in.Set, p.today, r, lifetime, way.judge)
			if err != nil {
				report.unanswered("legacy decision on "+c.Profile, err)
				continue
			}
			after := decisionResult{Reason: policy.ReasonNoPolicyPermits}
			if p.convertedServed {
				after, err = convertedDecision(snapshot, in.Groups, p.converted, r, lifetime, way.judge)
				if err != nil {
					report.unanswered("converted decision on "+c.Profile, err)
					continue
				}
			}
			report.Sources["by-name cases"]++
			shouldRoute := p.today.Owner == policy.OwnerShared && before.Approver == record.AnyoneApprover
			if !shouldRoute && before == after {
				continue
			}
			c.Variant = question + way.variant + withheld + lifetime.String()
			d := Difference{Gate: "decisions", Case: c, Before: before.String(), After: after.String()}
			answers := [3]string{before.answer(), after.answer()}
			if shouldRoute {
				want := before
				want.Approver = p.tableOwner
				if after != before && after == want {
					report.ExpectedDifferences = append(report.ExpectedDifferences, d)
					continue
				}
				d.Expected, answers[2] = want.String(), want.answer()
			}
			// Two answers that differ in the lifetime alone are shown with it: it is one that a tier or a cap sets.
			if before == after || answers[0] != answers[1] {
				d.answers = &answers
			}
			report.Differences = append(report.Differences, d)
		}
	}
}

func compareDecisionScope(in Inputs, legacy policy.Secret, converted policyrev.ProfileRow, credential policyrev.CredentialAttributes, report *Report) error {
	// Both paths pass the GitHub block to the same narrowing code. Comparing that input
	// also checks targets outside the enumerated repository cases.
	c := Case{Credential: legacy.Profile.Source, Profile: legacy.Name, Operation: string(policy.ActionUse)}
	var block *policy.GitHubBlock
	if err := json.Unmarshal(converted.GitHub, &block); err != nil {
		return fmt.Errorf("converted GitHub scope for %s: %w", converted.Name, err)
	}
	if !reflect.DeepEqual(legacy.Profile.GitHub, block) {
		before, err := json.Marshal(legacy.Profile.GitHub)
		if err != nil {
			return err
		}
		c.Variant = "github scope"
		addDecisionDifference(report, c, string(before), string(converted.GitHub))
	}
	if err := compareProxyKind(in, c, legacy.Proxy, converted, credential, report); err != nil {
		return err
	}
	var allow []proxyrules.Allow
	if len(converted.Allow) != 0 {
		if err := json.Unmarshal(converted.Allow, &allow); err != nil {
			return fmt.Errorf("converted proxy allow for %s: %w", converted.Name, err)
		}
	}
	if !reflect.DeepEqual(legacy.Profile.Allow, allow) {
		before, after, query, err := allowTexts(legacy.Profile.Allow, allow)
		if err != nil {
			return err
		}
		c.Variant = "proxy allow" + query
		addDecisionDifference(report, c, before, after)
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
	// Today's answer to the github_app field comes from the broker's own checks of it, under the
	// deployment's settings. A copy of them here could miss a condition the converter misses too.
	//
	// With the field off neither side answers it, and the conversion writes the same permits all the same.
	// So both are then asked as if it were on, and the variant says so.
	field := &requests.Machine{GitHubAppFieldRequesters: in.Legacy.FieldRequesters, GitHubAppFieldSecrets: in.Legacy.FieldSecrets}
	fieldVariant := ""
	if in.GitHubAppFieldOff {
		fieldVariant = fieldAsIfOn
	}
	converted := snapshot.Rows().Profiles
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		served := in.Served(name)
		_, unserved := in.Unserved[name]
		_, hadSource := in.Sources[name]
		tableOwner := policy.CanonicalConversionOwner(in.Owners[name])
		if hadSource && tableOwner != credentials[name].Owner {
			addDecisionDifference(report, Case{Credential: name, Variant: "owner"}, tableOwner, credentials[name].Owner)
		}
		tokens := fieldProfiles(in, snapshot, converted, name, credentials[name])
		for _, r := range principals {
			if err := ctx.Err(); err != nil {
				return err
			}
			for _, row := range []struct {
				action  policy.Action
				before  bool
				variant string
			}{
				// The set still serves an App whose value the run could not use. The report names such an
				// App with its own reason, so the route is not asked for it. The converted policy is asked
				// for every App in Unserved, whatever the reason there, since it must hold no permit for
				// one. A restricted member is denied every profile, so the route has none to answer the
				// field from.
				{policy.ActionAppField, served && !unserved && !r.Restricted && field.AnswersGitHubAppField(in.Set, name, r), fieldVariant},
				{"administer", hadSource && administers(in.Groups, tableOwner, r), ""},
			} {
				var after bool
				if credentials[name].Kind != "" && !r.Restricted &&
					(row.action != policy.ActionAppField || served || unserved) &&
					(row.action != "administer" || r.Person) {
					a := compiled.Authorize(cedarpolicy.Request{Action: row.action, Name: name, ResourceType: "Credential", Requester: r, Decision: policy.Automatic, Groups: in.Groups})
					if err := cedarAnswerError(a); err != nil {
						report.unanswered(fmt.Sprintf("%s on %s", row.action, name), err)
						continue
					}
					after = a.Kind == policy.Automatic
				}
				report.Sources["authority cases"]++
				c := askedBy(r, row.variant)
				c.Credential, c.Operation, c.Variant = name, string(row.action), row.variant
				if row.before != after {
					addDecisionDifference(report, c, automaticWord(row.before), automaticWord(after))
					continue
				}
				if row.action != policy.ActionAppField || !served || r.Restricted {
					continue
				}
				for _, profile := range tokens {
					d, err := snapshot.Decide(policy.ActionAppField, name, r, policy.Lifetime{Seconds: 1}, policy.Target{Profile: profile, Token: policy.Token{Handed: true}}, false, in.Groups)
					if err != nil {
						report.unanswered(fmt.Sprintf("%s on %s", row.action, profile), cedarDecisionError(d, err))
						continue
					}
					report.Sources["authority cases"]++
					if given := d.Outcome == policy.Automatic; row.before != given {
						c.Profile = profile
						addDecisionDifference(report, c, automaticWord(row.before), automaticWord(given))
					}
				}
			}
		}
	}
	return nil
}

// fieldProfiles is each profile of app whose token both sides may hand over with the github_app field. The
// permit of the field is the App's own. Where a policy that applies reads the repository, the converted side
// answers it at each repository that the token of one profile reaches, so an App with one answer can have
// another for a profile. Where one side alone refuses the profile itself, compareCredentialRows and
// compareDecisionScope name the field of the row that changed.
func fieldProfiles(in Inputs, snapshot *cedarpolicy.Snapshot, converted []policyrev.ProfileRow, app string, credential policyrev.CredentialAttributes) []string {
	var names []string
	for _, row := range converted {
		if row.Credential == app && requests.GitHubAppFieldNarrows(in.Set.Secrets[row.Name], app) && fieldNarrows(in, snapshot, row, credential) {
			names = append(names, row.Name)
		}
	}
	return names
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

// failedPolicies is the IDs of the policies that Cedar could not evaluate.
type failedPolicies []string

func (f failedPolicies) Error() string {
	return "Cedar evaluation failed for policies " + strings.Join(f, ", ")
}

// errCedarQuestion stands for a question that Cedar did not take, whoever asked it.
var errCedarQuestion = errors.New("Cedar did not take the question, as it does with one that its schema does not allow")

// cedarDecisionError is what a report says of a failed Snapshot.Decide: the IDs of the policies that Cedar
// could not evaluate, where it names any, and otherwise what was missing. Cedar's own words can quote an entity,
// such as a person's login, or the lifetime and the withheld names of one session.
func cedarDecisionError(d policy.Decision, err error) error {
	if len(d.Policies) != 0 {
		return failedPolicies(d.Policies)
	}
	for _, known := range []error{policy.ErrNoProjectState, policy.ErrUnknownSecret} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errCedarQuestion
}

// cedarAnswerError is what a report says of an answer that failed, as cedarDecisionError is, and nil for one
// that did not.
func cedarAnswerError(a cedarpolicy.Answer) error {
	if a.Err == nil && len(a.Errors) == 0 {
		return nil
	}
	return cedarDecisionError(policy.Decision{Policies: a.Errors}, a.Err)
}

func automaticWord(allow bool) string {
	if allow {
		return policy.Automatic
	}
	return policy.Deny
}
