// packages/envoy/cmd/cipher/secret_tags.go
//
// The secret forms' tag rules: what each tag flag accepts, under the broker's own rules, and the
// tags a write sends.
package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ownerMe is the --owner value that names the person the sign-in names (secretSession.ownerTag).
const ownerMe = "me"

// checkOwnerTier answers the owner --owner names - me, shared, a person's email, lowercased,
// which must be one the broker accepts as a person owner (policy.ValidPersonOwner), or a group as
// group: and its lowercase email (policy.ValidGroupOwner) - and refuses any other --owner and a
// --tier that is neither agent nor human; "" passes either, for a form where it is optional. A
// group is refused rather than lowercased when it holds an upper-case letter, as a requesters
// entry naming it is (policy.ErrRequestersEntry): a group-owned google-service-account secret's
// list names its owner group exactly as the owner tag does (policy.RequesterRule), so the two are
// written alike. A value it refuses is not printed, as no tag flag's is (valueNotPrinted).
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

// valueNotPrinted is how a refusal of a tag flag's value, or of a NAME, stands in for that value:
// a flag's value is where a person who pasted a credential in the wrong place puts it, so every
// such refusal names the flag and the rule the value broke, never the value.
const valueNotPrinted = "(the value is not printed)"

// ruleOf is err, a refusal of one of internal/cipher/policy's tag parsers, as a form prints it: the
// first of rules err is, the parser's own sentinel naming the rule, and never the parser's text,
// which quotes the entry it refused ("not %q"). An error that is none of rules prints as fixed
// text.
func ruleOf(err error, rules ...error) string {
	for _, rule := range rules {
		if errors.Is(err, rule) {
			return rule.Error() + " " + valueNotPrinted
		}
	}
	return "the value does not parse " + valueNotPrinted
}

// tagNone is the value of --type, --github-owners, --requesters, --scopes, --admin, --project,
// --project-channels, --max-grant, --default-grant, --judge, --guidance, --target-kind, --proxy
// and --proxy-narrowed that removes the tag, the one the broker refuses as a github-owners login
// (policy.TagRemoved).
const tagNone = policy.TagRemoved

// checkType is --type's rule: a type the broker mints (policy.ValidType), or none.
func checkType(secretType string) error {
	if secretType == "" || secretType == tagNone || policy.ValidType(secretType) {
		return nil
	}
	return usageErr{fmt.Errorf("--type is %s or %s %s", strings.Join(policy.Types, ", "), tagNone, valueNotPrinted)}
}

// checkMaxGrant is --max-grant's rule, the broker's own (policy.ParseMaxGrant), or none where
// orNone allows it.
func checkMaxGrant(maxGrant string, orNone bool) error {
	if maxGrant == "" || (orNone && maxGrant == tagNone) {
		return nil
	}
	if _, err := policy.ParseMaxGrant(maxGrant); err != nil {
		return usageErr{fmt.Errorf("--max-grant: %w", err)}
	}
	return nil
}

// checkGitHubOwners is --github-owners' rule, the broker's own (policy.ParseGitHubOwners): GitHub
// account logins separated by spaces, which the shell quotes as one argument; a comma is refused.
// none is a sentinel, not a login: alone, and only where orNone allows it (retag), it removes the
// tag; given on create, or beside a login, or in another case, it is refused, since it would
// otherwise be written as a login or dropped as the removal (optionalTags), leaving a github-app
// secret the broker refuses. It answers the list as the broker reads it, lowercased, sorted and
// single-spaced, so the tag is written as it will be served.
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

// checkGitHubOwnersFor applies the broker's github-owners rule (policy.GitHubOwnersFor) to the
// type and owners a secret will hold once a write lands, so create and retag refuse, before any
// write, a github-app secret the broker would then refuse as github-owners-missing or
// github-owners-malformed, each named as the broker names it. named says the command itself named
// --github-owners: owners named for a type that does not read them are refused too, since the
// broker would ignore them, while owners the secret already holds are left alone whatever its type
// becomes.
func checkGitHubOwnersFor(secretType, owners string, named bool) error {
	if !policy.TypeNeedsGitHubOwners(secretType) {
		if named {
			return usageErr{fmt.Errorf("--github-owners is read only on a %s or %s secret, and this one's type is %q", policy.TypeGitHubApp, policy.TypeGitHubInstallations, secretType)}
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

// checkRequesters is --requesters' rule, the broker's own (policy.ParseRequesterShapes): people
// by their lowercase sign-in email, Google groups as group: and the group's lowercase email, and
// services by their registered name, separated by spaces, which the shell quotes as one argument;
// a comma is refused. This CLI checks shapes rather than the registered list, since it holds
// none: an entry naming a service is checked for a service name's shape alone here, and a name
// the deployment does not register is caught by the broker's answer to the reread that follows
// the write. Nor does it read a group's members: an entry naming a group is checked for the
// form's shape alone, and the broker reads who is in the group. none is a sentinel, not a
// requester: alone, and only where orNone allows it (retag), it removes the tag; given on
// create, or beside a requester, it is refused, since it would otherwise be written as a service
// named none or dropped as the removal (optionalTags), leaving a secret nobody but none may ask
// for. It answers the list as the broker reads it, sorted, each entry once and single-spaced, so
// the tag is written as it will be served.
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

// adminTrue is the one value the admin tag holds, the policy's own AdminTrue: anything else, the
// empty string included, the broker refuses as policy.ReasonAdminMalformed, so --admin takes this
// one word, checkAdmin refuses the rest before any write, and checkTagsFor reads the mark off the
// tag by comparing against it. Aliased rather than restated, as tagNone aliases policy.TagRemoved,
// so this CLI cannot drift from the loader on what the tag says.
const adminTrue = policy.AdminTrue

// checkScopes is --scopes' rule, the broker's own (policy.ParseScopes): the names of the OAuth
// scopes a google-service-account secret's token carries, each the part of a Google scope that
// follows https://www.googleapis.com/auth/, separated by spaces, which the shell quotes as one
// argument; a comma, a whole scope URL, an upper-case name, a name given twice and a list naming
// no scope at all are each refused. none is a sentinel, not a scope name: alone, and only where
// orNone allows it (retag), it removes the tag; given on create, or beside a scope, it is
// refused, since "none" passes the broker's own pattern for a scope name and would otherwise be
// written as a scope by that name, or dropped as the removal (optionalTags), leaving a secret
// minting a token good for no API. It answers the list as the broker reads it, sorted and
// single-spaced, so the tag is written as it will be served.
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

// checkAdmin is --admin's rule: adminTrue, the one value the broker reads (policy.TagAdmin), or
// none where orNone allows it (retag) to remove the tag. Any other value is refused here, before
// anything is read or written, as the broker refuses it on the reread, policy.ReasonAdminMalformed,
// named as the broker names it: the mark says an administrator's credential is behind the secret,
// and a value saying anything else is a mistake rather than a secret that is no administrator's.
func checkAdmin(admin string, orNone bool) error {
	if admin == "" || admin == adminTrue || (orNone && admin == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--admin is %s or %s %s, or the broker refuses the secret as %s", adminTrue, tagNone, valueNotPrinted, policy.ReasonAdminMalformed)}
	}
	return usageErr{fmt.Errorf("--admin is %s %s, or the broker refuses the secret as %s; leave --admin off for a secret whose grant is no administrator's", adminTrue, valueNotPrinted, policy.ReasonAdminMalformed)}
}

// checkProject is --project's rule, the broker's own (policy.ParseProject): one Dispatch project
// key as written, an upper-case letter then one to nine upper-case letters or digits, or none
// where orNone allows it (retag) to remove the tag. Any other value — a key in lower case, two
// keys, white space around one, and on create the word none — is refused here, before anything
// is read or written, as the broker refuses it on the reread, policy.ReasonProjectMalformed,
// named as the broker names it: a tag the broker cannot read names no project it could check,
// and a secret carrying one is served to nobody. The value it refuses is not printed
// (valueNotPrinted).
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

// checkProjectChannels is --project-channels' rule: slack, the one value the broker reads
// (policy.ProjectChannelsSlack), or none where orNone allows it (retag) to remove the tag. Any
// other value — slack in another case, white space around it, a channel id, and on create the word
// none — is refused here, before anything is read or written, as the broker refuses it on the
// reread, policy.ReasonProjectChannelsMalformed, named as the broker names it: a value the broker
// cannot read names no limit it could apply, and a secret carrying one is served to nobody. The
// value it refuses is not printed (valueNotPrinted).
func checkProjectChannels(channels string, orNone bool) error {
	if channels == "" || channels == policy.ProjectChannelsSlack || (orNone && channels == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--project-channels is %s or %s %s, or the broker refuses the secret as %s", policy.ProjectChannelsSlack, tagNone, valueNotPrinted, policy.ReasonProjectChannelsMalformed)}
	}
	return usageErr{fmt.Errorf("--project-channels is %s %s, or the broker refuses the secret as %s; leave --project-channels off for a secret no project's owner limits", policy.ProjectChannelsSlack, valueNotPrinted, policy.ReasonProjectChannelsMalformed)}
}

// checkJudge is --judge's rule, the broker's own (policy.ParseJudge): whole seconds from 1 to
// policy.MaxJudgeSeconds, in digits alone, or none where orNone allows it (retag) to remove the
// tag. Any other value — 1800, 0, 15m, a sign, and on create the word none — is refused here,
// before anything is read or written, as the broker refuses it on the reread,
// policy.ReasonJudgeOutOfRange, named as the broker names it: a judge tag the broker cannot read as
// such a bound refuses the secret to everyone. The value it refuses is not printed
// (valueNotPrinted).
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

// checkGuidance is --guidance's rule: text of at most policy.MaxGuidanceRunes runes, the whole of
// what the model judge shows its model, as the broker refuses a longer one on the reread
// (policy.ReasonGuidanceTooLong), or none where orNone allows it (retag) to remove the tag. On
// create the word none is refused, since it would be written as the guidance itself. A guidance
// tag the secret already holds is weighed with its other tags (checkTagsFor), which a retag of
// another flag reaches.
func checkGuidance(guidance string, orNone bool) error {
	switch {
	case guidance == tagNone && !orNone:
		return usageErr{fmt.Errorf("--guidance %s removes the guidance tag, in a retag; leave --guidance off for a secret that carries none", tagNone)}
	case utf8.RuneCountInString(guidance) > policy.MaxGuidanceRunes:
		return guidanceTooLong(guidance)
	}
	return nil
}

// guidanceTooLong is the refusal of a guidance past policy.MaxGuidanceRunes, which counts its
// runes and never prints it.
func guidanceTooLong(guidance string) error {
	return usageErr{fmt.Errorf("--guidance is at most %d characters, the whole text the model judge shows its model, and this one is %d: shorten it, or the broker refuses the secret as %s", policy.MaxGuidanceRunes, utf8.RuneCountInString(guidance), policy.ReasonGuidanceTooLong)}
}

// checkTargetKind is --target-kind's rule, the broker's own: one of the four kinds the loader
// reads the target tag as (policy.TagTarget, record.TargetKinds), as written, or none where orNone
// allows it (retag) to remove the tag. Any other value — a kind in another case, a location such
// as request's --target takes, and on create the word none — is refused here, before anything is
// read or written, as the broker refuses it on the reread, policy.ReasonTargetMalformed, named as
// the broker names it. The value it refuses is not printed (valueNotPrinted). Whether the secret
// needs a kind at all turns on its judge tag and its name, which checkTagsFor weighs.
func checkTargetKind(kind string, orNone bool) error {
	if kind == "" || (orNone && kind == tagNone) || slices.Contains(record.TargetKinds, kind) {
		return nil
	}
	kinds := strings.Join(record.TargetKinds, ", ")
	if orNone {
		return usageErr{fmt.Errorf("--target-kind is one of %s, or %s %s, or the broker refuses the secret as %s", kinds, tagNone, valueNotPrinted, policy.ReasonTargetMalformed)}
	}
	return usageErr{fmt.Errorf("--target-kind is one of %s %s, or the broker refuses the secret as %s", kinds, valueNotPrinted, policy.ReasonTargetMalformed)}
}

// checkTagsFor applies the broker's cross-tag rules (policy.TagRules) to the tags a secret will
// hold once a write lands — its type, owner, tier, requesters, scopes, admin mark, max grant and
// guidance — so create (cmdSecretCreate) and retag (cmdSecretRetag) refuse, before any write,
// a secret the broker would then refuse to load. It builds the one policy.TagSet those rules
// weigh and hands it, beside the reason they answered and the map it was built from, to
// tagRefusal, which says that refusal as the flag that fixes it. It then weighs the rule the
// loader weighs after them, R12's (policy.JudgeScopeLacksTarget): a secret the model judge
// decides declares its target kind, but for the two names the loader exempts by their own names
// alone, so name is the secret's NAME, and a refusal names --target-kind.
//
// It reads those tags out of the map the write leaves behind — optionalTags with the owner and
// tier create will send, the after map retag computes — rather than out of the flags, because
// optionalTags has already dropped a flag left unset and a flag set to none, so the check reads
// the tags the broker will read: `--type none` leaves a stored secret, which carries no type at
// all and is not a secret of a type called none. Reading the map also leaves the check and the
// write one value, so no tag can be weighed in one form and written in another.
//
// The tier is one of the tags read because two of those rules turn on it: an admin secret is
// human tier, and a google-service-account secret may list a registered service beside its
// owner at human tier alone, so a check passing no tier would refuse a write the broker
// accepts. The max-grant tag is parsed here (policy.ParseMaxGrant) rather than by a second
// --max-grant rule: a malformed one is no duration at all, which the flag's own rule
// (checkMaxGrant) refused for a command that named it, and which the broker refuses as
// max-grant-malformed before it weighs policy.TagRules at all. The admin mark is the tag being
// adminTrue; a stored admin tag holding anything else is no rule of TagRules but
// policy.ReasonAdminMalformed, which the broker answers to the reread that follows the write,
// exactly as it answers for a stored requesters or scopes tag this CLI cannot repair. The
// requesters are read without either rollback guard (policy.SplitGuards), as the broker reads
// them: a guard has no @, so the rules would otherwise weigh it as a service on the list. The one
// field of the set left empty is BoundAccount, the deployment's BROKER_SERVICE_ACCOUNT_SECRETS
// binding, which `agent-secrets` never sees, just as it never sees BROKER_SERVICES and so calls
// ParseRequesterShapes rather than ParseRequesters: the rule it feeds, the one refusing a
// service on a secret bound to a dev-<name> account, is the broker's to apply on that reread.
//
// The judge decides a secret whose judge tag stands on a key no person approves every release
// of (policy.Secret.PersonApprovesEveryRelease): one with no admin mark and of no
// anthropic-federation type, which the set holds, so an administrator's key needs no kind.
func checkTagsFor(name string, tags map[string]string) error {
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
	if err := tagRefusal(policy.TagRules(set), set, tags); err != nil {
		return err
	}
	judged := tags[policy.TagJudge] != "" && !set.Admin && set.Type != policy.TypeAnthropicFederation
	if policy.JudgeScopeLacksTarget(name, judged, tags[policy.TagTarget]) {
		return usageErr{fmt.Errorf("a secret the model judge decides declares the kind of target a request for it names, which its judged grants are held to: write --target-kind with one of %s, or the broker refuses it as %s", strings.Join(record.TargetKinds, ", "), policy.ReasonJudgeScopeNoTarget)}
	}
	return nil
}

// rollbackGuard is one rollback guard this CLI writes into a secret's requesters tag: the entry,
// the tags whose presence brings it, and what a message says of a broker from before those tags:
// era, which names the tags as "the release before <era>" does, and risk, what such a broker
// would do with the secret were the guard not there.
type rollbackGuard struct {
	guard     string
	tags      []string
	era, risk string
}

// rollbackGuards is the two guards, in the order policy.SplitGuards answers them and
// policy.WithGuards takes them: the project tags' first, then the kinds'. A broker from before
// either pair of tags reads the guard as a service no deployment can register and refuses the
// secret, rather than serve it by owner and tier to every session, or release a secret behind
// the proxy as its value; this broker takes both out before it reads the list. guardRequesters
// writes them and reportRewriteFailure says what a failed write left of them, each by looping
// over this one table.
var rollbackGuards = [2]rollbackGuard{
	{policy.RequestersRollbackGuard, []string{policy.TagProject, policy.TagProjectChannels}, "the project tags", "serve this secret by owner and tier alone"},
	{policy.KindsRollbackGuard, []string{policy.TagProxy, policy.TagProxyNarrowed}, "the kinds", "release this secret as its value"},
}

// guardRequesters puts the rollback guards into the requesters tag of tags, the tags a secret
// holds once a write lands, after the list the tag holds and never in place of it: each of
// rollbackGuards where tags carry one of its tags, in the table's order (policy.WithGuards). It
// takes each out where they carry none of its tags, removing the requesters tag when the guards
// were all it held. A requesters tag no guard was written into, on a secret that carries none of
// those tags, is left exactly as it is, a malformed one included, which the broker refuses on the
// reread.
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

// guardTags is every tag that brings a rollback guard (rollbackGuards), as a message names them:
// "dispatch-project, project-channels, proxy or proxy-narrowed".
func guardTags() string {
	var names []string
	for _, g := range rollbackGuards {
		names = append(names, g.tags...)
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// tagRefusal says one cross-tag refusal as the flag that fixes it: reason is what
// policy.TagRules answered for set, and tags is the map set was built from. It answers nil for
// "", the answer for a secret the rules allow, and a usage error for every other reason, so it
// is this CLI's whole mirror of TagRules: an arm for
// policy.ReasonScopesType, policy.ReasonAdminTier, policy.ReasonAdminRequesters,
// policy.ReasonTypeHumanTier, policy.ReasonMaxGrantRequired, policy.ReasonRequestersNotOwner and
// policy.ReasonGuidanceTooLong,
// and one fallback refusal
// after the switch, which quotes the reason TagRules gave. That reason is this binary's own
// TagRules answer, so a reason, or a requesters fault, with no arm here is a gap in this build
// of agent-secrets, which the fallback refuses the write for rather than leave it to be written
// and refused on the reread (TestTagRefusalRefusesAReasonNoArmNames). A broker newer than this
// client, holding a rule this client's TagRules does not know, is caught by that reread alone.
//
// Every arm reads the set rather than a flag, so no message can name tags other than the ones
// the rules judged; the max-grant arm reads tags as well, to quote the cap too long as whoever
// named it wrote it. It takes the reason as an argument, rather than calling TagRules itself,
// so a test can hand it one.
func tagRefusal(reason string, set policy.TagSet, tags map[string]string) error {
	switch reason {
	case "":
		return nil
	case policy.ReasonScopesType:
		holder := "a stored secret"
		if set.Type != "" {
			holder = withArticle(set.Type) + " secret"
		}
		return usageErr{fmt.Errorf("--scopes narrows the token a %s secret mints, and no other type's minter reads it, so %s holds none: remove the scopes tag with --scopes none, in a retag of its own, or write --type %s, or the broker refuses it as %s", policy.TypeGoogleServiceAccount, holder, policy.TypeGoogleServiceAccount, policy.ReasonScopesType)}
	case policy.ReasonAdminTier:
		return usageErr{fmt.Errorf("an admin secret releases an administrator's credential, which a person approves each release of, so it is human tier, not %q: write --tier %s, or the broker refuses it as %s", set.Tier, policy.TierHuman, policy.ReasonAdminTier)}
	case policy.ReasonAdminRequesters:
		return usageErr{fmt.Errorf("an admin secret names who may ask for an administrator's credential, never leaving it to owner and tier alone: write --requesters, or the broker refuses it as %s", policy.ReasonAdminRequesters)}
	case policy.ReasonTypeHumanTier:
		return usageErr{fmt.Errorf("%s secret can release an organization administrator's credential, which a person approves each release of, so it is human tier, not %q: write --tier %s, or the broker refuses it as %s", withArticle(set.Type), set.Tier, policy.TierHuman, policy.ReasonTypeHumanTier)}
	case policy.ReasonMaxGrantRequired:
		demands := withArticle(set.Type) + " secret"
		if set.Admin {
			demands = "an admin secret"
		}
		if set.MaxGrant == 0 {
			return usageErr{fmt.Errorf("%s releases a credential whose grant is reviewed while it is live, so it bounds its grants to an hour: name one with --max-grant 1h or less, or the broker refuses it as %s", demands, policy.ReasonMaxGrantRequired)}
		}
		// The cap too long is quoted as the tag holds it, which is how whoever named it wrote
		// it ("90m"), and not as the duration it parsed to ("1h30m0s"), which is the one thing
		// the set says less plainly than the map.
		return usageErr{fmt.Errorf("%s releases a credential whose grant is reviewed while it is live, so it bounds its grants to an hour, not %s: write --max-grant 1h or less, or the broker refuses it as %s", demands, tags[policy.TagMaxGrant], policy.ReasonMaxGrantRequired)}
	case policy.ReasonRequestersNotOwner:
		// Which of the requesters conditions refused the write is policy.RequesterRule's
		// answer, weighed there in the policy's own order, most fundamental first, so the flag
		// each arm names fixes the condition that refused it and not another that happens to be
		// true beside it: a secret owned by shared is answered for its owner however its list
		// and tier read, and a list naming a service at agent tier is answered for the tier and
		// not for the person it leaves out.
		switch fault := policy.RequesterRule(set); fault {
		case policy.RequesterFaultOwnerNotPerson:
			return usageErr{fmt.Errorf("%s secret mints a token acting as that account, so it is served to the one person who owns it, or to the members of the one group that does, and %q is neither a person nor a group: own it with --owner me or --owner group:EMAIL, or the broker refuses it as %s", withArticle(set.Type), set.Owner, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultServiceBelowHumanTier:
			_, services, _ := policy.SplitRequesters(set.Requesters)
			return usageErr{fmt.Errorf("%s secret lists a registered service, here %q, only at %s tier, where a person approves each pod that asks: write --tier %s, or leave the service out of --requesters, or the broker refuses it as %s", withArticle(set.Type), services[0], policy.TierHuman, policy.TierHuman, policy.ReasonRequestersNotOwner)}
		case policy.RequesterFaultNotTheOwnerOnce, policy.RequesterFaultNotTheOwnerGroupOnce:
			// One message for every way a list fails to name the owner exactly once — no list
			// at all, a list of services alone, a list naming another person or a group, and
			// for a group owner a list naming a person or another group — because one write
			// fixes them all: the owner, beside the registered services the list already
			// names, which a human-tier secret of this type may keep. A list the secret holds
			// is quoted too, so the reader sees what the suggestion replaces.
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
		}
	case policy.ReasonGuidanceTooLong:
		return guidanceTooLong(set.Guidance)
	}
	// Two things reach here: a reason no case above names, and a policy.RequesterFault no case of
	// the inner switch names, policy.RequesterFaultServiceOnDevAccount among them. That fault
	// turns on the deployment's binding of the secret to an account, which checkTagsFor never
	// holds and always passes as an empty BoundAccount, so no run of this CLI reaches it that
	// way, while a caller handing tagRefusal a set of its own can.
	return usageErr{fmt.Errorf("the broker refuses a secret carrying these tags as %s, and this agent-secrets has no message naming the flag that fixes it: write tags the broker accepts", reason)}
}

// tagFlags is the value of each tag flag a create or a retag names, one field per flag: each form
// registers every flag straight into its field (flags.StringVar), so no second copy of the flags
// stands between what a command line names and what is written. It is a struct rather than
// fourteen string parameters for the reason policy.TagSet is one: a caller passing that many
// values in order would transpose two of them, and every transposition compiles and writes each
// value as another tag. tagFlagTable names each field's flag and tag.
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
	TargetKind      string
	Proxy           string
	ProxyNarrowed   string
}

// tagFlag is one tag flag of `secret create` and `secret retag`: the flag as a command line names
// it, the tag it writes, and the field of tagFlags that holds its value.
type tagFlag struct {
	flag, tag string
	field     func(*tagFlags) *string
}

// tagFlagTable is every tag flag, in the order the usage lines name them: the one list of them
// that the tags a write sends (optionalTags), the tags a retag's none removes (noneRemoves), a
// create's printed command line (createCommand) and the flags a retag must name one of
// (retagFlagsRequired) are each read from, so a flag can be left out of none of them alone.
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
	{"--target-kind", policy.TagTarget, func(f *tagFlags) *string { return &f.TargetKind }},
	{"--proxy", policy.TagProxy, func(f *tagFlags) *string { return &f.Proxy }},
	{"--proxy-narrowed", policy.TagProxyNarrowed, func(f *tagFlags) *string { return &f.ProxyNarrowed }},
}

// optionalTags is the tag of each flag of tagFlagTable that names a value: that value, and
// nothing for a flag left unset or set to none. A type brings the rollback guard with it
// (policy.TagRollbackGuard), which only the brokers from legion-envoy-v13.19.0 to the release
// before v16.0.0 read, and refuse: every broker from v16.0.0 to the release before the type tag
// ignores it and serves a secret that carries type alone as a stored secret. What keeps a type
// secret's key from such a broker is requireTypeTag, before this CLI writes, and a rollback floor
// at the release that reads the type tag, which the deployment keeps.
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

// noneRemoves is the tags a retag's none removes: the tag of each flag of tagFlagTable set to
// none, in the table's order. --type none also removes the old kind tag and the rollback guard
// written with the type, since a stored secret is safe on every broker.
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

// retagFlagsRequired is the usage error of a retag that names no flag: --owner, --tier and each
// flag of tagFlagTable.
func retagFlagsRequired() error {
	flags := []string{"--owner", "--tier"}
	for _, t := range tagFlagTable {
		flags = append(flags, t.flag)
	}
	return usageErr{errors.New(strings.Join(flags, ", ") + " or a combination is required")}
}

// createCommand is the `secret create` command line a create prints for piping its value in
// (readSecretValue's pipeTo, quoted by shellword.Command): the name, the owner and tier as the
// command named them, and each flag of tagFlagTable it named, with its value, in the table's order.
// A flag left out of it would be left out of the secret the printed command creates, and a dropped
// --proxy releases that secret as its value.
func createCommand(name, owner, tier string, f tagFlags) []string {
	command := []string{"secret", "create", name, "--owner", owner, "--tier", tier}
	for _, t := range tagFlagTable {
		if value := *t.field(&f); value != "" {
			command = append(command, t.flag, value)
		}
	}
	return command
}

// checkDefaultGrant is --default-grant's rule: "session", or none where orNone allows it.
func checkDefaultGrant(value string, orNone bool) error {
	if value == "" || value == policy.DefaultGrantSession || (orNone && value == tagNone) {
		return nil
	}
	return usageErr{fmt.Errorf("--default-grant is %s %s", policy.DefaultGrantSession, valueNotPrinted)}
}

// checkProxy is --proxy's rule: the name of a kind of the broker's profiles file, one lowercase
// word (a-z alone), or none where orNone allows it (retag) to take the secret out from behind the
// proxy. On create the word none is refused: it is a lowercase word, so the loop below would pass
// it, and optionalTags writes no tag for it, so the create would succeed with the secret released
// as its value and say nothing of the flag it dropped. Whether the deployment's file declares
// the kind is the broker's to say at its next load (policy.ReasonProxyKindUnknown); this CLI holds
// the name to its form, since a value of another form names no kind of any file. The value it
// refuses is not printed (valueNotPrinted).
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

// checkProxyNarrowed is --proxy-narrowed's rule: true, the one value the broker reads
// (policy.ProxyNarrowedTrue), or none where orNone allows it (retag) to remove the mark. A secret
// so marked is served through exactly one profile, and that profile has an allow of its own.
func checkProxyNarrowed(value string, orNone bool) error {
	if value == "" || value == policy.ProxyNarrowedTrue || (orNone && value == tagNone) {
		return nil
	}
	if orNone {
		return usageErr{fmt.Errorf("--proxy-narrowed is %s or %s %s", policy.ProxyNarrowedTrue, tagNone, valueNotPrinted)}
	}
	return usageErr{fmt.Errorf("--proxy-narrowed is %s %s", policy.ProxyNarrowedTrue, valueNotPrinted)}
}
