package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/shellword"
)

func (s *secretSession) githubOwnersCheck(id string, held secretstore.HeldTags) secretstore.TagCheck {
	return secretstore.TagCheck{What: "another write left it a type without the GitHub owners it needs", Holds: func(now map[string]string) error {
		secretType, owners := policy.TypeFromTags(now), now[policy.TagGitHubOwners]
		if _, err := policy.GitHubOwnersFor(secretType, owners); err == nil {
			return nil
		}
		name := policy.DisplayName(s.settings.SecretsPrefix, id)
		return fmt.Errorf("%w, leaving type %q with github-owners %q, which the broker refuses; this retag's write landed beside another writer's, and nothing was restored. This retag read %s and found %s. Give that type its owners with `%s`, or drop the type with `%s`",
			secretstore.ErrTagsChanged, secretType, owners, tagPairs(held.Tags), tagPairs(now),
			shellword.Command(s.backend.RerunPrefix(), "secret", "retag", name, "--type", secretType, "--github-owners", "LOGINS"),
			shellword.Command(s.backend.RerunPrefix(), "secret", "retag", name, "--type", policy.TagRemoved))
	}}
}

func tagPairs(tags map[string]string) string {
	pairs := make([]string, 0, len(tags))
	for key, value := range tags {
		pairs = append(pairs, key+"="+value)
	}
	slices.Sort(pairs)
	if len(pairs) == 0 {
		return "no tags"
	}
	return strings.Join(pairs, " ")
}

func cmdSecretRetag(opts secretstore.WriterOptions, args []string, stdout, stderr io.Writer) int {
	const form = "secret retag"
	flagArgs, positional := splitArgs(args, secretFlagValues)
	flags := secretFlags(form, stderr)
	newOwner := flags.String("owner", "", "the new owner: me (the email of the person your AWS or Google sign-in names), shared, a person's email, or group: and a Google group's lowercase email")
	newTier := flags.String("tier", "", "the new tier: agent or human")
	var f tagFlags
	flags.StringVar(&f.Type, "type", "", strings.Join(policy.Types, ", ")+" or none")
	flags.StringVar(&f.GitHubOwners, "github-owners", "", `the GitHub accounts a github-app or github-app-kms secret mints for, or a github-installations secret hands stored tokens over for, separated by spaces ("<login> <login>"), or none`)
	flags.StringVar(&f.Requesters, "requesters", "", `the people (each by their lowercase sign-in email), Google groups (each as group: and its lowercase email) and registered services that may ask for this secret at all, separated by spaces ("<email> group:<email> <service>"), or none; an admin secret, a google-service-account one and an anthropic-federation one each need a --max-grant of an hour or less, and a secret that only lists who may ask keeps its own cap, or none`)
	flags.StringVar(&f.Scopes, "scopes", "", `the OAuth scopes the token a google-service-account secret mints carries, each the part of a Google scope after https://www.googleapis.com/auth/, separated by spaces ("cloud-platform bigquery"), or none; read on that type alone, and a secret without it mints cloud-platform`)
	flags.StringVar(&f.Admin, "admin", "", "true marks a secret whose grant is an administrator's, or none removes the mark: such a secret is human tier, so a person approves each release, names its requesters, and bounds its grants to an hour with --max-grant")
	flags.StringVar(&f.Project, "project", "", "the key of the Dispatch project the secret belongs to (PRIV), whose private secret goes only to a session naming the project in AGENT_SECRETS_PROJECTS, or none: the secret then belongs to no project")
	flags.StringVar(&f.ProjectChannels, "project-channels", "", "slack (a session or pod whose credential names a private Dispatch project spends the secret only through the airlock, on a Slack post to a channel that project's owner named) or none")
	flags.StringVar(&f.MaxGrant, "max-grant", "", "the longest grant duration this secret allows, or none")
	flags.StringVar(&f.DefaultGrant, "default-grant", "", "session (no --ttl lasts until the session ends) or none (12 hours)")
	flags.StringVar(&f.Judge, "judge", "", "whole seconds from 1 to 900, the longest grant the model judge makes of this secret when it decides a request for it against its guidance, or none: a person decides it")
	flags.StringVar(&f.Guidance, "guidance", "", "the instruction the model judge follows when it decides a request for this secret, in at most 2000 characters (on AWS Secrets Manager at most 256, of letters, digits, spaces and _ . : / = + - @), or none")
	flags.StringVar(&f.Proxy, "proxy", "", "the kind of the broker's profiles file this secret is served behind, one lowercase word such as github or anthropic, or none: the secret is then released as its value")
	flags.StringVar(&f.ProxyNarrowed, "proxy-narrowed", "", "true (the secret is served only through its one profile, whose allow narrows its kind's) or none")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	name, slug, err := secretName(positional)
	if err == nil && policy.ActsAsGitHubApp(f.Type) {
		err = gitHubAppPolicyFlag(flags)
	}
	if err == nil && *newOwner == "" && *newTier == "" && f == (tagFlags{}) {
		err = retagFlagsRequired()
	}
	if err == nil {
		*newOwner, err = checkOwnerTier(*newOwner, *newTier)
	}
	if err == nil {
		err = checkType(f.Type)
	}
	if err == nil {
		f.GitHubOwners, err = checkGitHubOwners(f.GitHubOwners, true)
	}
	if err == nil {
		f.Requesters, err = checkRequesters(f.Requesters, true)
	}
	if err == nil {
		f.Scopes, err = checkScopes(f.Scopes, true)
	}
	if err == nil {
		err = checkAdmin(f.Admin, true)
	}
	if err == nil {
		err = checkProject(f.Project, true)
	}
	if err == nil {
		err = checkProjectChannels(f.ProjectChannels, true)
	}
	if err == nil {
		err = checkMaxGrant(f.MaxGrant, true)
	}
	if err == nil {
		err = checkDefaultGrant(f.DefaultGrant, true)
	}
	if err == nil {
		err = checkJudge(f.Judge, true)
	}
	if err == nil {
		err = checkGuidance(f.Guidance, true)
	}
	if err == nil {
		err = checkProxy(f.Proxy, true)
	}
	if err == nil {
		err = checkProxyNarrowed(f.ProxyNarrowed, true)
	}
	remove := noneRemoves(f)
	set := optionalTags(f)
	if err == nil && len(remove) > 0 && (*newOwner != "" || *newTier != "" || len(set) > 0) {
		err = usageErr{errors.New("none removes a tag in a retag of its own: run the removal and the other changes as two retags")}
	}
	if err != nil {
		return secretFail(stderr, form, err)
	}
	s, err := openSession(context.Background(), opts, stderr, form)
	if err != nil {
		return secretFail(stderr, form, err)
	}
	defer s.Close()
	id := s.id(slug)
	held, err := s.backend.CurrentTags(s.ctx, id)
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	app := policy.ActsAsGitHubApp(policy.TypeFromTags(held.Tags))
	if app {
		if err := gitHubAppPolicyFlag(flags); err != nil {
			return secretFailIn(stderr, form, s, err)
		}
	}
	after := maps.Clone(held.Tags)
	if after == nil {
		after = map[string]string{}
	}
	for _, key := range remove {
		delete(after, key)
	}
	maps.Copy(after, set)
	if *newOwner != "" {
		if after[policy.TagOwner], err = s.ownerTag(*newOwner); err != nil {
			return secretFailIn(stderr, form, s, err)
		}
	}
	if *newTier != "" {
		after[policy.TagTier] = *newTier
	}
	rewrite, err := guardRetag(held.Tags, after, set, &remove)
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	named := f.GitHubOwners != "" && f.GitHubOwners != tagNone
	if err := checkGitHubOwnersFor(policy.TypeFromTags(after), after[policy.TagGitHubOwners], named); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if err := checkTagsFor(after); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	owner, tier := after[policy.TagOwner], after[policy.TagTier]
	written := map[string]string{}
	for key, value := range after {
		if held.Tags[key] != value || key == policy.TagOwner || key == policy.TagTier {
			written[key] = value
		}
	}
	if rewrite != "" {
		written[policy.TagRequesters] = rewrite
	}
	if err := checkTagValues(s.backend, written); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if len(remove) == 0 && !policy.ActsAsGitHubApp(policy.TypeFromTags(after)) && (owner == "" || tier == "") {
		return secretFailIn(stderr, form, s, usageErr{fmt.Errorf("%s has no owner tag or no tier tag, and a retag sends both: name the missing one with --owner or --tier", name)})
	}
	if err := s.requireTypeTag(name, policy.TypeFromTags(after)); err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	unchecked, err := checkRetagValue(s, name, held, after)
	if err != nil {
		return secretFailIn(stderr, form, s, err)
	}
	if len(remove) > 0 {
		if err := s.backend.RemoveTags(s.ctx, id, held, remove, s.githubOwnersCheck(id, held)); err != nil {
			reportRemovalFailure(s, stderr, form, name, rewrite, err)
			rereadIfLanded(s, stdout, stderr, form, name, err)
			return 1
		}
		fmt.Fprintf(stdout, "retagged %s in %s (removed %s)\n", name, s.storeName(), strings.Join(remove, ", "))
		if unchecked != "" {
			fmt.Fprintf(stderr, "agent-secrets %s: %s\n", form, unchecked)
		}
		if rewrite != "" {
			if err := writeGuardRewrite(s, id, after, rewrite); err != nil {
				reportRewriteFailure(s, stderr, form, name, rewrite, held, err)
				if secretstore.Unknown(err) {
					rereadOpen(s, stdout, stderr, form, name)
					return 1
				}
				rereadRetag(s, stdout, stderr, form, name, policy.TypeFromTags(after))
				return 1
			}
			fmt.Fprintf(stdout, "retagged %s in %s (requesters=%s)\n", name, s.storeName(), rewrite)
		}
		return rereadRetag(s, stdout, stderr, form, name, policy.TypeFromTags(after))
	}
	if owner != "" {
		set[policy.TagOwner] = owner
	}
	if tier != "" {
		set[policy.TagTier] = tier
	}
	if err := s.backend.SetTags(s.ctx, id, held, set, s.githubOwnersCheck(id, held)); err != nil {
		reportSetFailure(s, stderr, form, name, unchecked, owner, held, err)
		rereadIfLanded(s, stdout, stderr, form, name, err)
		return 1
	}
	if owner == "" && tier == "" {
		fmt.Fprintf(stdout, "retagged %s in %s\n", name, s.storeName())
	} else {
		fmt.Fprintf(stdout, "retagged %s in %s (owner=%s, tier=%s)\n", name, s.storeName(), owner, tier)
	}
	if unchecked != "" {
		fmt.Fprintf(stderr, "agent-secrets %s: %s\n", form, unchecked)
	}
	return rereadRetag(s, stdout, stderr, form, name, policy.TypeFromTags(after))
}

func guardRetag(heldTags, after, set map[string]string, remove *[]string) (rewrite string, err error) {
	guardRequesters(after)
	heldList, heldListed := heldTags[policy.TagRequesters]
	afterList, afterListed := after[policy.TagRequesters]
	removing := slices.Contains(*remove, policy.TagRequesters)
	switch {
	case afterListed && removing:
		*remove = slices.DeleteFunc(*remove, func(key string) bool { return key == policy.TagRequesters })
		if len(*remove) > 0 {
			return "", usageErr{fmt.Errorf("--requesters none on a secret that keeps a %s tag writes the requesters tag as %s alone, which holds its rollback guards and is a write, no removal: run --requesters none in a retag of its own", guardTags(), afterList)}
		}
		set[policy.TagRequesters] = afterList
	case afterListed && len(*remove) == 0:
		if _, named := set[policy.TagRequesters]; named || !heldListed || afterList != heldList {
			set[policy.TagRequesters] = afterList
		}
	case afterListed:
		if !heldListed || afterList != heldList {
			rewrite = afterList
		}
	case heldListed && !removing && len(*remove) > 0:
		*remove = append(*remove, policy.TagRequesters)
	case heldListed && !removing:
		after[policy.TagRequesters] = heldList
	}
	return rewrite, nil
}

func writeGuardRewrite(s *secretSession, id string, after map[string]string, rewrite string) error {
	held, err := s.backend.CurrentTags(s.ctx, id)
	if err != nil {
		return err
	}
	tags := map[string]string{policy.TagRequesters: rewrite}
	for _, key := range []string{policy.TagOwner, policy.TagTier} {
		if value := after[key]; value != "" {
			tags[key] = value
		}
	}
	return s.backend.SetTags(s.ctx, id, held, tags, s.githubOwnersCheck(id, held))
}

func checkRetagValue(s *secretSession, name string, held secretstore.HeldTags, after map[string]string) (unchecked string, err error) {
	secretType := policy.TypeFromTags(after)
	if !policy.ValidType(secretType) || secretType == policy.TypeFromTags(held.Tags) {
		return "", nil
	}
	value, err := s.backend.Read(s.ctx, held.Source, secretstore.ReadOptions{IncludeDeleted: true})
	switch {
	case err == nil:
		return "", checkValueFor(secretType, value)
	case s.backend.AccessDenied(err):
		return fmt.Sprintf("the tags are written, but %s's value was not checked as %s secret's: the store refused this sign-in the read, which needs %s. The broker refuses a value its decoder refuses, and reports %s unservable with the decoder's reason", name, withArticle(secretType), s.backend.ValueReadPermission(), name), nil
	default:
		return "", fmt.Errorf("read %s's value to check it as %s secret's, so nothing is written: %w", name, withArticle(secretType), err)
	}
}

func printUnknownRetag(s *secretSession, stderr io.Writer, form, name string) {
	fmt.Fprintf(stderr, "agent-secrets %s: read the tags as they now stand with `%s`, and run this retag again if they do not hold its change\n",
		form, secretShowCommand(s, name))
}

func rereadIfLanded(s *secretSession, stdout, stderr io.Writer, form, name string, err error) {
	switch {
	case secretstore.Landed(err):
		rereadAfter(s, stdout, stderr, form, name, true, nil)
	case secretstore.Unknown(err):
		rereadOpen(s, stdout, stderr, form, name)
	}
}

func reportRemovalFailure(s *secretSession, stderr io.Writer, form, name, rewrite string, err error) {
	fmt.Fprintf(stderr, "agent-secrets %s: %v; looked in %s\n", form, s.refusedAs(err), s.storeName())
	switch {
	case rewrite != "" && (secretstore.Landed(err) || secretstore.Unknown(err)):
		outcome := "the removal landed"
		if secretstore.Unknown(err) {
			outcome = "whether the removal landed is unknown"
		}
		fmt.Fprintf(stderr, "agent-secrets %s: %s, so its second write, %s's requesters as %q, was not made; read the tags as they now stand with `%s`, and run this retag again\n",
			form, outcome, name, rewrite, secretShowCommand(s, name))
	case secretstore.Unknown(err):
		printUnknownRetag(s, stderr, form, name)
	}
}

func reportRewriteFailure(s *secretSession, stderr io.Writer, form, name, rewrite string, held secretstore.HeldTags, err error) {
	show := fmt.Sprintf("looked in %s. Read the tags as they now stand with `%s`", s.storeName(), secretShowCommand(s, name))
	switch {
	case secretstore.Landed(err):
		fmt.Fprintf(stderr, "agent-secrets %s: the removal stands, and %s's requesters were written as %q, but %v; %s\n", form, name, rewrite, s.refusedAs(err), show)
	case secretstore.Unknown(err):
		fmt.Fprintf(stderr, "agent-secrets %s: the removal stands, but whether %s's requesters were written as %q is unknown: %v; %s\n", form, name, rewrite, err, show)
	case errors.Is(err, secretstore.ErrTagsChanged):
		fmt.Fprintf(stderr, "agent-secrets %s: the removal stands, but another writer changed %s's tags after it, so its requesters were not written as %q: %v; %s\n", form, name, rewrite, s.refusedAs(err), show)
	default:
		_, heldProject, heldKinds := policy.SplitGuards(held.Tags[policy.TagRequesters])
		_, wantProject, wantKinds := policy.SplitGuards(rewrite)
		holds, wants := [2]bool{heldProject, heldKinds}, [2]bool{wantProject, wantKinds}
		var states []string
		for i, g := range rollbackGuards {
			switch {
			case holds[i] && !wants[i]:
				states = append(states, fmt.Sprintf("The requesters tag still holds %s, which only a broker from legion-envoy-v29.23.0 up to the release before %s reads, as a refusal", g.guard, g.era))
			case wants[i] && !holds[i]:
				states = append(states, fmt.Sprintf("The requesters tag does not hold %s yet, so a broker from before %s would %s", g.guard, g.era, g.risk))
			}
		}
		state := "The requesters tag holds what it held before this retag"
		if len(states) > 0 {
			state = strings.Join(states, "; ")
		}
		fmt.Fprintf(stderr, "agent-secrets %s: the removal stands, but writing %s's requesters as %q failed: %v; looked in %s. %s; run this retag again to write it\n", form, name, rewrite, s.refusedAs(err), s.storeName(), state)
	}
}

func reportSetFailure(s *secretSession, stderr io.Writer, form, name, unchecked, owner string, held secretstore.HeldTags, err error) {
	fmt.Fprintf(stderr, "agent-secrets %s: %v; looked in %s\n", form, s.refusedAs(err), s.storeName())
	if unchecked != "" && secretstore.Landed(err) {
		fmt.Fprintf(stderr, "agent-secrets %s: %s\n", form, unchecked)
	}
	if secretstore.Unknown(err) {
		printUnknownRetag(s, stderr, form, name)
	}
	if s.backend.AccessDenied(err) && !secretstore.Landed(err) && (held.Tags[policy.TagOwner] == policy.OwnerShared || owner == policy.OwnerShared) {
		fmt.Fprintf(stderr, "agent-secrets %s: %s\n", form, sharedRetagRefused)
	}
}

func rereadRetag(s *secretSession, stdout, stderr io.Writer, form, name, secretType string) int {
	r, ok := reread(s, stdout, stderr, form, name, secretType, true, nil)
	if !ok {
		return 1
	}
	if r.Told && r.Type != secretType {
		fmt.Fprintf(stderr, "agent-secrets %s: the retag in %s stands, but %s serves %s as %s, not %s: it still sees the old tags. Run this retag again to ask it to reread them, and store no value in %s until a retag's `broker: serving %s` line says it serves %s as %s\n", form, s.storeName(), s.src.brokerAt(), name, servedTypeName(s, r.Type), typeName(secretType), name, name, name, typeName(secretType))
		return 1
	}
	return 0
}

func typeName(secretType string) string {
	if secretType == "" {
		return "a stored secret"
	}
	return secretType
}

func servedTypeName(s *secretSession, t string) string {
	if t == "" {
		return typeName(t)
	}
	return s.settings.words(t)
}
