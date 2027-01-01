package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const ownerMe = "me"

func checkOwnerTier(owner, tier string) (string, error) {
	var errs []error
	switch lower := strings.ToLower(owner); {
	case owner == "", owner == ownerMe, owner == policy.OwnerShared, policy.ValidGroupOwner(owner):
	case policy.ValidGroupOwner(lower):
		errs = append(errs, fmt.Errorf("--owner group:EMAIL names a group by its lowercase email, as every requesters entry naming the group does, so it is written in lower case %s", valueNotPrinted))
	case policy.ValidPersonOwner(lower):
		owner = lower
	default:
		errs = append(errs, fmt.Errorf("--owner is %s, %s, a person's email or group:EMAIL, a group's lowercase email %s", ownerMe, policy.OwnerShared, valueNotPrinted))
	}
	if tier != "" && tier != policy.TierAgent && tier != policy.TierHuman {
		errs = append(errs, fmt.Errorf("--tier is %s or %s %s", policy.TierAgent, policy.TierHuman, valueNotPrinted))
	}
	if len(errs) > 0 {
		return "", usageErr{errors.Join(errs...)}
	}
	return owner, nil
}

const valueNotPrinted = "(the value is not printed)"

func ruleOf(err error, rules ...error) string {
	for _, rule := range rules {
		if errors.Is(err, rule) {
			return rule.Error() + " " + valueNotPrinted
		}
	}
	return "the value does not parse " + valueNotPrinted
}

const tagNone = policy.TagRemoved

func checkType(secretType string) error {
	if secretType == "" || secretType == tagNone || policy.ValidType(secretType) {
		return nil
	}
	return usageErr{fmt.Errorf("--type is %s or %s %s", strings.Join(policy.Types, ", "), tagNone, valueNotPrinted)}
}

func checkMaxGrant(maxGrant string, orNone bool) error {
	if maxGrant == "" || (orNone && maxGrant == tagNone) {
		return nil
	}
	if _, err := policy.ParseMaxGrant(maxGrant); err != nil {
		return usageErr{fmt.Errorf("--max-grant: %w", err)}
	}
	return nil
}

func checkGitHubOwners(owners string, orNone bool) (string, error) {
	if owners == "" || (orNone && owners == tagNone) {
		return owners, nil
	}
	for _, field := range strings.Fields(owners) {
		if !strings.EqualFold(field, tagNone) {
			continue
		}
		if orNone {
			return "", usageErr{fmt.Errorf("--github-owners: none removes the tag and is given alone, as --github-owners none; a GitHub login list names no none %s", valueNotPrinted)}
		}
		return "", usageErr{fmt.Errorf("--github-owners: none names no GitHub account, and removes the tag only on retag; a github-app secret needs at least one login %s", valueNotPrinted)}
	}
	parsed, err := policy.ParseGitHubOwners(owners)
	if err != nil {
		return "", usageErr{errors.New("--github-owners: " + ruleOf(err, policy.ErrGitHubOwnersComma, policy.ErrGitHubOwnersLogin, policy.ErrGitHubOwnersMissing))}
	}
	return parsed, nil
}

func checkGitHubOwnersFor(secretType, owners string, named bool) error {
	if !policy.TypeNeedsGitHubOwners(secretType) {
		if named {
			return usageErr{fmt.Errorf("--github-owners is read only on a %s, %s or %s secret, and this one's type is %q", policy.TypeGitHubApp, policy.TypeGitHubAppKMS, policy.TypeGitHubInstallations, secretType)}
		}
		return nil
	}
	_, err := policy.GitHubOwnersFor(secretType, owners)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, policy.ErrGitHubOwnersMissing):
		return usageErr{fmt.Errorf("%s secret needs --github-owners naming at least one GitHub account, or the broker refuses it as %s", withArticle(secretType), policy.ReasonGitHubOwnersMissing)}
	default:
		return usageErr{fmt.Errorf("the secret's github-owners tag %q is malformed (%w), and the broker refuses it as %s: name the accounts with --github-owners", owners, err, policy.ReasonGitHubOwnersMalformed)}
	}
}

func checkRequesters(list string, orNone bool) (string, error) {
	if list == "" || (orNone && list == tagNone) {
		return list, nil
	}
	for _, field := range strings.Fields(list) {
		if !strings.EqualFold(field, tagNone) {
			continue
		}
		if orNone {
			return "", usageErr{fmt.Errorf("--requesters: none removes the tag and is given alone, as --requesters none; a requesters list names no none %s", valueNotPrinted)}
		}
		return "", usageErr{fmt.Errorf("--requesters: none names no person or service, and removes the tag only on retag; leave --requesters off to let every session the owner and tier allow ask %s", valueNotPrinted)}
	}
	parsed, err := policy.ParseRequesterShapes(list)
	if err != nil {
		return "", usageErr{errors.New("--requesters: " + ruleOf(err, policy.ErrRequestersComma, policy.ErrRequestersEntry, policy.ErrRequestersMissing))}
	}
	return parsed, nil
}

const adminTrue = policy.AdminTrue

func checkScopes(scopes string, orNone bool) (string, error) {
	if scopes == "" || (orNone && scopes == tagNone) {
		return scopes, nil
	}
	for _, field := range strings.Fields(scopes) {
		if !strings.EqualFold(field, tagNone) {
			continue
		}
		if orNone {
			return "", usageErr{fmt.Errorf("--scopes: none removes the tag and is given alone, as --scopes none; a scope list names no none %s", valueNotPrinted)}
		}
		return "", usageErr{fmt.Errorf("--scopes: none names no OAuth scope, and removes the tag only on retag; leave --scopes off to mint the cloud-platform scope alone %s", valueNotPrinted)}
	}
	parsed, err := policy.ParseScopes(scopes)
	if err != nil {
		return "", usageErr{errors.New("--scopes: " + ruleOf(err, policy.ErrScopesComma, policy.ErrScopesEntry, policy.ErrScopesDuplicate, policy.ErrScopesMissing))}
	}
	return parsed, nil
}

func checkAdmin(admin string, orNone bool) error {
	if admin == "" || admin == adminTrue || (orNone && admin == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--admin is %s or %s %s, or the broker refuses the secret as %s", adminTrue, tagNone, valueNotPrinted, policy.ReasonAdminMalformed)}
	}
	return usageErr{fmt.Errorf("--admin is %s %s, or the broker refuses the secret as %s; leave --admin off for a secret whose grant is no administrator's", adminTrue, valueNotPrinted, policy.ReasonAdminMalformed)}
}

func checkProject(project string, orNone bool) error {
	if project == "" || (orNone && project == tagNone) {
		return nil
	}
	if _, err := policy.ParseProject(project); err == nil {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--project is one Dispatch project key (%s) or %s %s, or the broker refuses the secret as %s", contracts.ProjectKeyRule, tagNone, valueNotPrinted, policy.ReasonProjectMalformed)}
	}
	return usageErr{fmt.Errorf("--project is one Dispatch project key (%s) %s, or the broker refuses the secret as %s; leave --project off for a secret of no project", contracts.ProjectKeyRule, valueNotPrinted, policy.ReasonProjectMalformed)}
}

func checkProjectChannels(channels string, orNone bool) error {
	if channels == "" || channels == policy.ProjectChannelsSlack || (orNone && channels == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--project-channels is %s or %s %s, or the broker refuses the secret as %s", policy.ProjectChannelsSlack, tagNone, valueNotPrinted, policy.ReasonProjectChannelsMalformed)}
	}
	return usageErr{fmt.Errorf("--project-channels is %s %s, or the broker refuses the secret as %s; leave --project-channels off for a secret no project's owner limits", policy.ProjectChannelsSlack, valueNotPrinted, policy.ReasonProjectChannelsMalformed)}
}

func checkJudge(judge string, orNone bool) error {
	if judge == "" || (orNone && judge == tagNone) {
		return nil
	}
	if _, err := policy.ParseJudge(judge); err == nil {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--judge is whole seconds from 1 to %d or %s %s, or the broker refuses the secret as %s", policy.MaxJudgeSeconds, tagNone, valueNotPrinted, policy.ReasonJudgeOutOfRange)}
	}
	return usageErr{fmt.Errorf("--judge is whole seconds from 1 to %d %s, or the broker refuses the secret as %s; leave --judge off for a secret a person decides", policy.MaxJudgeSeconds, valueNotPrinted, policy.ReasonJudgeOutOfRange)}
}

func checkGuidance(guidance string, orNone bool) error {
	switch {
	case guidance == tagNone && !orNone:
		return usageErr{fmt.Errorf("--guidance %s removes the guidance tag, in a retag; leave --guidance off for a secret that carries none", tagNone)}
	case utf8.RuneCountInString(guidance) > policy.MaxGuidanceRunes:
		return guidanceTooLong(guidance)
	}
	return nil
}

func guidanceTooLong(guidance string) error {
	return usageErr{fmt.Errorf("--guidance is at most %d characters, the whole text the model judge shows its model, and this one is %d: shorten it, or the broker refuses the secret as %s", policy.MaxGuidanceRunes, utf8.RuneCountInString(guidance), policy.ReasonGuidanceTooLong)}
}

func checkTagsFor(tags map[string]string) error {
	duration, _ := policy.ParseMaxGrant(tags[policy.TagMaxGrant])
	requesters, _, _ := policy.SplitGuards(tags[policy.TagRequesters])
	set := policy.TagSet{
		Type:         policy.TypeFromTags(tags),
		Owner:        tags[policy.TagOwner],
		Tier:         tags[policy.TagTier],
		Requesters:   requesters,
		Scopes:       tags[policy.TagScopes],
		BoundAccount: "",
		Admin:        tags[policy.TagAdmin] == adminTrue,
		MaxGrant:     duration,
		Guidance:     tags[policy.TagGuidance],
	}
	return tagRefusal(policy.TagRules(set), set, tags)
}

type rollbackGuard struct {
	guard     string
	tags      []string
	era, risk string
}

var rollbackGuards = [2]rollbackGuard{
	{policy.RequestersRollbackGuard, []string{policy.TagProject, policy.TagProjectChannels}, "the project tags", "serve this secret by owner and tier alone"},
	{policy.KindsRollbackGuard, []string{policy.TagProxy, policy.TagProxyNarrowed}, "the kinds", "release this secret as its value"},
}

func guardRequesters(tags map[string]string) {
	list, project, kinds := policy.SplitGuards(tags[policy.TagRequesters])
	held := [2]bool{project, kinds}
	var want [2]bool
	for i, g := range rollbackGuards {
		want[i] = slices.ContainsFunc(g.tags, func(tag string) bool { _, carried := tags[tag]; return carried })
	}
	if want == ([2]bool{}) && held == ([2]bool{}) {
		return
	}
	if list = policy.WithGuards(list, want[0], want[1]); list == "" {
		delete(tags, policy.TagRequesters)
		return
	}
	tags[policy.TagRequesters] = list
}

func guardTags() string {
	var names []string
	for _, g := range rollbackGuards {
		names = append(names, g.tags...)
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

func tagRefusal(reason string, set policy.TagSet, tags map[string]string) error {
	switch reason {
	case "":
		return nil
	case policy.ReasonScopesType:
		holder := "a stored secret"
		if set.Type != "" {
			holder = withArticle(set.Type) + " secret"
		}
		if set.Type == policy.TypeGoogleLogin {
			holder = "a " + policy.TypeGoogleLogin + " secret no person owns"
		}
		return usageErr{fmt.Errorf("--scopes narrows the token a %s secret mints, or declares what a person's %s secret was consented for, and no other secret's minter reads it, so %s holds none: remove the scopes tag with --scopes none, in a retag of its own, or write --type %s, or the broker refuses it as %s", policy.TypeGoogleServiceAccount, policy.TypeGoogleLogin, holder, policy.TypeGoogleServiceAccount, policy.ReasonScopesType)}
	case policy.ReasonAdminTier:
		return usageErr{fmt.Errorf("an admin secret releases an administrator's credential, which a person approves each release of, so it is human tier, not %q: write --tier %s, or the broker refuses it as %s", set.Tier, policy.TierHuman, policy.ReasonAdminTier)}
	case policy.ReasonAdminRequesters:
		return usageErr{fmt.Errorf("an admin secret names who may ask for an administrator's credential, never leaving it to owner and tier alone: write --requesters, or the broker refuses it as %s", policy.ReasonAdminRequesters)}
	case policy.ReasonTypeHumanTier:
		return usageErr{fmt.Errorf("%s secret can release an organization administrator's credential, which a person approves each release of, so it is human tier, not %q: write --tier %s, or the broker refuses it as %s", withArticle(set.Type), set.Tier, policy.TierHuman, policy.ReasonTypeHumanTier)}
	case policy.ReasonTypeAgentTier:
		return usageErr{fmt.Errorf("%s secret is served at agent tier alone, not %q: write --tier %s, or the broker refuses it as %s", withArticle(set.Type), set.Tier, policy.TierAgent, policy.ReasonTypeAgentTier)}
	case policy.ReasonMaxGrantRequired:
		demands := withArticle(set.Type) + " secret"
		if set.Admin {
			demands = "an admin secret"
		}
		if set.MaxGrant == 0 {
			return usageErr{fmt.Errorf("%s releases a credential whose grant is reviewed while it is live, so it bounds its grants to an hour: name one with --max-grant 1h or less, or the broker refuses it as %s", demands, policy.ReasonMaxGrantRequired)}
		}
		return usageErr{fmt.Errorf("%s releases a credential whose grant is reviewed while it is live, so it bounds its grants to an hour, not %s: write --max-grant 1h or less, or the broker refuses it as %s", demands, tags[policy.TagMaxGrant], policy.ReasonMaxGrantRequired)}
	case policy.ReasonRequestersNotOwner:
		switch fault := policy.RequesterRule(set); fault {
		case policy.RequesterFaultOwnerNotPerson:
			return usageErr{fmt.Errorf("%s secret mints a token acting as that account, so it is served to the one person who owns it, or to the members of the one group that does, and %q is neither a person nor a group: own it with --owner me or --owner group:EMAIL, or the broker refuses it as %s", withArticle(set.Type), set.Owner, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultServiceBelowHumanTier:
			_, services, _ := policy.SplitRequesters(set.Requesters)
			return usageErr{fmt.Errorf("%s secret lists a registered service, here %q, only at %s tier, where a person approves each pod that asks: write --tier %s, or leave the service out of --requesters, or the broker refuses it as %s", withArticle(set.Type), services[0], policy.TierHuman, policy.TierHuman, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultNotTheOwnerOnce, policy.RequesterFaultNotTheOwnerGroupOnce:
			_, services, _ := policy.SplitRequesters(set.Requesters)
			wanted := strings.Join(append([]string{set.Owner}, services...), " ")
			held := ""
			if set.Requesters != "" {
				held = fmt.Sprintf(", not %q", set.Requesters)
			}
			if fault == policy.RequesterFaultNotTheOwnerGroupOnce {
				return usageErr{fmt.Errorf("%s secret owned by a group is served to the group's members, beside the registered services a %s-tier one may list, so its requesters name %s once and no person%s: write --requesters %q, or the broker refuses it as %s", withArticle(set.Type), policy.TierHuman, set.Owner, held, wanted, policy.ReasonRequestersNotOwner)}
			}
			return usageErr{fmt.Errorf("%s secret is served to the one person who owns it, beside the registered services a %s-tier one may list, so its requesters name %s once%s: write --requesters %q, or the broker refuses it as %s", withArticle(set.Type), policy.TierHuman, set.Owner, held, wanted, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultUserDataUnlisted:
			return usageErr{fmt.Errorf("a %s secret's token is a person's own prefix of its bucket, so the secret names who may hold a prefix: write --requesters with those people and groups, or the broker refuses it as %s", policy.TypeUserData, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultUserDataService:
			_, services, _ := policy.SplitRequesters(set.Requesters)
			return usageErr{fmt.Errorf("a %s secret's token is a person's own prefix of its bucket, and a registered service's pod, here %q, acts for no person and has no prefix: leave the service out of --requesters, or the broker refuses it as %s", policy.TypeUserData, services[0], policy.ReasonRequestersNotOwner)}
		}
	case policy.ReasonGuidanceTooLong:
		return guidanceTooLong(set.Guidance)
	}
	return usageErr{fmt.Errorf("the broker refuses a secret carrying these tags as %s, and this agent-secrets has no message naming the flag that fixes it: write tags the broker accepts", reason)}
}

type tagFlags struct {
	Type            string
	GitHubOwners    string
	Requesters      string
	Scopes          string
	Admin           string
	Project         string
	ProjectChannels string
	MaxGrant        string
	DefaultGrant    string
	Judge           string
	Guidance        string
	Proxy           string
	ProxyNarrowed   string
}

type tagFlag struct {
	flag, tag string
	field     func(*tagFlags) *string
}

var tagFlagTable = []tagFlag{
	{"--type", policy.TagType, func(f *tagFlags) *string { return &f.Type }},
	{"--github-owners", policy.TagGitHubOwners, func(f *tagFlags) *string { return &f.GitHubOwners }},
	{"--requesters", policy.TagRequesters, func(f *tagFlags) *string { return &f.Requesters }},
	{"--scopes", policy.TagScopes, func(f *tagFlags) *string { return &f.Scopes }},
	{"--admin", policy.TagAdmin, func(f *tagFlags) *string { return &f.Admin }},
	{"--project", policy.TagProject, func(f *tagFlags) *string { return &f.Project }},
	{"--project-channels", policy.TagProjectChannels, func(f *tagFlags) *string { return &f.ProjectChannels }},
	{"--max-grant", policy.TagMaxGrant, func(f *tagFlags) *string { return &f.MaxGrant }},
	{"--default-grant", policy.TagDefaultGrant, func(f *tagFlags) *string { return &f.DefaultGrant }},
	{"--judge", policy.TagJudge, func(f *tagFlags) *string { return &f.Judge }},
	{"--guidance", policy.TagGuidance, func(f *tagFlags) *string { return &f.Guidance }},
	{"--proxy", policy.TagProxy, func(f *tagFlags) *string { return &f.Proxy }},
	{"--proxy-narrowed", policy.TagProxyNarrowed, func(f *tagFlags) *string { return &f.ProxyNarrowed }},
}

func optionalTags(f tagFlags) map[string]string {
	tags := map[string]string{}
	for _, t := range tagFlagTable {
		if value := *t.field(&f); value != "" && value != tagNone {
			tags[t.tag] = value
		}
	}
	if _, typed := tags[policy.TagType]; typed {
		tags[policy.TagRollbackGuard] = policy.RollbackGuardValue
	}
	return tags
}

func noneRemoves(f tagFlags) []string {
	var remove []string
	for _, t := range tagFlagTable {
		if *t.field(&f) != tagNone {
			continue
		}
		remove = append(remove, t.tag)
		if t.tag == policy.TagType {
			remove = append(remove, policy.LegacyTypeTag, policy.TagRollbackGuard)
		}
	}
	return remove
}

func retagFlagsRequired() error {
	flags := []string{"--owner", "--tier"}
	for _, t := range tagFlagTable {
		flags = append(flags, t.flag)
	}
	return usageErr{errors.New(strings.Join(flags, ", ") + " or a combination is required")}
}

func createCommand(name, owner, tier string, f tagFlags) []string {
	command := []string{"secret", "create", name, "--owner", owner, "--tier", tier}
	for _, t := range tagFlagTable {
		if value := *t.field(&f); value != "" {
			command = append(command, t.flag, value)
		}
	}
	return command
}

func checkDefaultGrant(value string, orNone bool) error {
	if value == "" || value == policy.DefaultGrantSession || (orNone && value == tagNone) {
		return nil
	}
	return usageErr{fmt.Errorf("--default-grant is %s %s", policy.DefaultGrantSession, valueNotPrinted)}
}

func checkProxy(kind string, orNone bool) error {
	switch {
	case kind == "" || (orNone && kind == tagNone):
		return nil
	case kind == tagNone:
		return usageErr{fmt.Errorf("--proxy %s removes the proxy tag, in a retag; leave --proxy off for a secret released as its value", tagNone)}
	}
	for i := range len(kind) {
		if kind[i] >= 'a' && kind[i] <= 'z' {
			continue
		}
		if orNone {
			return usageErr{fmt.Errorf("--proxy is the name of a kind of the broker's profiles file, one lowercase word such as github or anthropic, or %s %s", tagNone, valueNotPrinted)}
		}
		return usageErr{fmt.Errorf("--proxy is the name of a kind of the broker's profiles file, one lowercase word such as github or anthropic %s", valueNotPrinted)}
	}
	return nil
}

func checkProxyNarrowed(value string, orNone bool) error {
	if value == "" || value == policy.ProxyNarrowedTrue || (orNone && value == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--proxy-narrowed is %s or %s %s", policy.ProxyNarrowedTrue, tagNone, valueNotPrinted)}
	}
	return usageErr{fmt.Errorf("--proxy-narrowed is %s %s", policy.ProxyNarrowedTrue, valueNotPrinted)}
}
