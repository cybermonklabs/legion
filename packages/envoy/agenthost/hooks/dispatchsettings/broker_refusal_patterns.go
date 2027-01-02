package dispatchsettings

import (
	"regexp"
	"strconv"
	"strings"
)

const (
	personSlot        = `(?<person>[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63}){1,3})`
	projectSlot       = `[A-Z][A-Z0-9]{1,15}`
	sessionSlot       = `(?<session>[^'\s]{1,128})`
	k8sAccount        = `system:serviceaccount:[a-z0-9][a-z0-9.-]{0,62}:[a-z0-9][a-z0-9.-]{0,252}`
	repositoryForm    = `[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}`
	workflowPath      = `[A-Za-z0-9_./-]{1,200}`
	gitRef            = `refs/[A-Za-z0-9_./-]{1,200}`
	workflowRef       = `[A-Za-z0-9_./@-]{1,400}`
	refPattern        = `refs/[A-Za-z0-9_./*?\[\]-]{1,200}`
	refPatternList    = refPattern + `(?:, ` + refPattern + `){0,31}`
	commitIDRuleWords = "40 lowercase hex characters, or 64 for a SHA-256 repository"
	identityForm      = `(?:` + k8sAccount + `|` + repositoryForm + `/` + workflowPath + `|` + emailForm + `)`
	fixedSession      = `[A-Za-z0-9._:@/+=,-]{1,200}`
	fixedSessions     = fixedSession + `(?: or ` + fixedSession + `){0,31}`
	projectList       = projectSlot + `(?: ` + projectSlot + `){0,31}`
	jobList           = `(?:public(?:,` + projectSlot + `){0,16}|` + projectSlot + `)`
	serviceForm       = `[A-Za-z0-9._-]{1,100}`
	cloudProject      = `[a-z][a-z0-9-]{4,29}`
	instanceForm      = `[a-z0-9][a-z0-9-]{0,62}`
	instancePattern   = `[A-Za-z0-9*?._\[\]-]{1,100}`
	numberForm        = `[0-9]{1,6}`
	claimName         = `[A-Za-z0-9_.:-]{1,64}`
	uriForm           = `[A-Za-z0-9:/._-]{1,200}`
	issuerName        = `'[a-z0-9-]{1,64}'`
	issuerList        = `\[` + issuerName + `(?: ` + issuerName + `){0,31}\]`
	scopeWord         = `[a-z][a-z0-9_-]{0,63}`
	scopeList         = scopeWord + `(?:, ` + scopeWord + `){0,7}`
	sessionRule       = `a session name is printable, carries no whitespace, '\*' or '>', and is at most [0-9]{1,4} bytes`
	daemonSessionRule = `that opens legion-daemon:, which only a Legion daemon's own entry fixes, so no request names one for itself`
	jsSpaceClass      = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`
	samePersonGroup   = "person_again_"
)

var claimForm = `(?:` + regexp.QuoteMeta(commitIDRuleWords) + `|a positive decimal number a signed 64-bit integer holds)`

var formatSlot = regexp.MustCompile(`%[sdq]`)

func formatPattern(format string, slots ...string) string {
	words := formatSlot.Split(format, -1)
	if len(words) != len(slots)+1 {
		panic("the format " + strconv.Quote(format) + " takes " + strconv.Itoa(len(words)-1) + " slots")
	}
	var out strings.Builder
	for at, word := range words {
		out.WriteString(regexp.QuoteMeta(word))
		if at < len(slots) {
			out.WriteString(slots[at])
		}
	}
	return out.String()
}

var policySentinels = map[string]string{
	"noEntry":              "exchange: no entry lists this identity",
	"issuerNotNamed":       "exchange: the identity's entry does not name the issuer of its token",
	"noPodBinding":         "exchange: the subject token is bound to no pod",
	"sessionMismatch":      "exchange: the request names a session the entry does not fix",
	"sessionRequired":      "exchange: the request names no session and the entry fixes none",
	"sessionNotChosen":     "exchange: the request names no session and the entry fixes several",
	"sessionInvalid":       "exchange: the request names an unusable session",
	"claimMissing":         "exchange: the subject token carries no such claim",
	"emailNotVerified":     "exchange: the subject token's email address is not verified",
	"notInDomain":          "exchange: the person's Google account is not in the sign-in domain",
	"noActorToken":         "exchange: the person's token came with no machine acting for them",
	"noComputeEngine":      "exchange: the subject token carries no Compute Engine claims",
	"machineNotAllowed":    "exchange: the machine is not one the entry allows",
	"sessionFixed":         "exchange: the entry fixes the session name its tokens carry",
	"projectsFixed":        "exchange: the request names projects other than the one its entry gives",
	"projectsNoPerson":     "exchange: a token that names no person names no project",
	"twoEntries":           "exchange: two entries list this identity",
	"restrictedOneProject": "exchange: a restricted member's machine login names exactly one project",
	"approverKindUnknown":  "exchange: the machine login's approver is of no member kind the decision was told",
	"restrictedSignIn":     "exchange: a restricted member's Dispatch sign-in is given no token",
}

func policy(sentinel, format string, slots ...string) string {
	return regexp.QuoteMeta("The subject token was refused: "+policySentinels[sentinel]+": ") + formatPattern(format, slots...) + `\.`
}

func policyRefusalSources() []string {
	return []string{
		policy("noPodBinding", "%s presented a token bound to no pod, which proves only that the account exists", k8sAccount),
		policy("noEntry", "no entry lists the service account %s", k8sAccount),
		policy("issuerNotNamed", "the entry of %s names the issuers %q, and its token is of %q", k8sAccount, issuerList, issuerName),
		policy("sessionFixed", "%s's tokens all name the session %s, which every pod of it may use, so its pods are registered for no name", k8sAccount, fixedSessions),
		policy("sessionInvalid", "the registration of %s names a session of %d bytes; %s", k8sAccount, numberForm, sessionRule),
		policy("sessionInvalid", "the registration of %s names a session %s", k8sAccount, daemonSessionRule),
		policy("noEntry", "%s ran %s, whose job is written in %s; an entry lists the workflow a job runs in", repositoryForm, workflowRef, workflowRef),
		policy("claimMissing", "the subject token's workflow_ref %s is not %s/<path>@%s: its repository, the path of its workflow file and its ref", workflowRef, repositoryForm, gitRef),
		policy("noEntry", "no entry lists the workflow %s of %s on %s", workflowPath, repositoryForm, gitRef),
		policy("noEntry", "a run of %s on %s ran a job written in %s, and the result entry of that workflow takes it at %s: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it", repositoryForm, gitRef, workflowRef, gitRef),
		policy("noEntry", "a run of %s on %s ran a job written in %s, the workflow of a result entry of %s, and a result entry takes the runs of its own repository alone", repositoryForm, gitRef, workflowRef, repositoryForm),
		policy("claimMissing", "the subject token's repository_id claim is not a canonical positive decimal string"),
		policy("noEntry", "the subject token's repository_id does not match the deploy entry"),
		policy("noEntry", "the deploy entry of %s requires job_workflow_ref %s", workflowRef, workflowRef),
		policy("twoEntries", "the result entries of the workflow %s of %s under the ref patterns %s all match %s; list the workflow under patterns no ref matches two of", workflowPath, repositoryForm, refPatternList, gitRef),
		policy("claimMissing", "the subject token carries no email claim, so it names no account (ask for it with format=full)"),
		policy("noEntry", "no entry lists the Google account %s", emailForm),
		policy("emailNotVerified", "%s presented a token whose email_verified is not true", emailForm),
		policy("projectsNoPerson", "%s is the service %s and names no person, and the request named %s", emailForm, serviceForm, projectList),
		policy("projectsNoPerson", "%s reads as the service %s and names no person, and the request named %s", k8sAccount, serviceForm, projectList),
		policy("noComputeEngine", "%s presented a token carrying no Compute Engine identity, and its entry takes machines of the project %s named %s", emailForm, cloudProject, instancePattern),
		policy("machineNotAllowed", "%s presented a token minted in the project %s, and its entry takes machines of %s", emailForm, cloudProject, cloudProject),
		policy("machineNotAllowed", "%s presented a token minted on the instance %s, and its entry takes the names %s", emailForm, instanceForm, instancePattern),
		policy("noActorToken", "a person signs in on a machine, so the machine's own Google identity token is presented as the actor token (%s)", uriForm),
		policy("claimMissing", "the actor token carries no email claim, so it names no machine (ask for it with format=full)"),
		policy("noEntry", "no entry lists the Google account %s, which the actor token names as the machine", emailForm),
		policy("emailNotVerified", "the machine %s presented an actor token whose email_verified is not true", emailForm),
		policy("claimMissing", "the subject token carries no sub claim, so it names no person"),
		policy("claimMissing", "the subject token carries no email claim of an address's shape, so it names no person"),
		policy("notInDomain", "%s signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain", personSlot),
		policy("claimMissing", "the subject token names no machine credential id, so it is not a machine login's token"),
		policy("claimMissing", "the machine credential records no approver to act for"),
		policy("sessionMismatch", "%s's tokens name the session %s", identityForm, fixedSessions),
		policy("sessionNotChosen", "%s's tokens name the session %s", identityForm, fixedSessions),
		policy("sessionRequired", "%s is listed with no session of its own, so the request names one", identityForm),
		policy("sessionRequired", "%s is the account of a person's pod, whose token writes under the session its trade names, and this trade names none", identityForm),
		policy("sessionInvalid", "%s named a session of %d bytes; %s", identityForm, numberForm, sessionRule),
		policy("sessionInvalid", "%s named a session %s", identityForm, daemonSessionRule),
		policy("claimMissing", "the subject token carries no %s claim", claimName),
		policy("claimMissing", "the subject token's %s claim is not a non-empty string", claimName),
		policy("claimMissing", "the subject token's %s claim is not %s", claimName, claimForm),
		policy("projectsFixed", "%s's entry names no project, and the request named %s", identityForm, projectList),
		policy("projectsFixed", "%s writes the project %s that its entry names, and the request named %s", identityForm, projectSlot, projectList),
		policy("projectsFixed", "%s's entry gives its token the projects %s, and the request named %s, which that list does not name", identityForm, jobList, projectSlot),
		policy("restrictedOneProject", "%s is a restricted member, who sees only the projects that name them, and the trade asked for %d; set AGENT_SECRETS_PROJECTS to the one project this session works on", personSlot, numberForm),
		policy("approverKindUnknown", "%s's machine login was decided with member kind %d", personSlot, numberForm),
		policy("restrictedSignIn", "%s is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead", personSlot),
		regexp.QuoteMeta("The subject token was refused: ") + formatPattern("the subject token was not minted for %s, which is the audience this broker accepts from %s", uriForm, uriForm) + `\.`,
	}
}

func knownRefusalSources() []string {
	return append([]string{
		personSlot + "(?:'s sign-in on this machine was revoked| revoked this machine's sign-in), so the key this proof was signed with trades nothing\\. Sign in again with `agent-secrets login`\\.",
		personSlot + "'s sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on\\. Sign in again with `agent-secrets login`\\.",
		personSlot + "'s sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it\\. Sign in again with `agent-secrets login`\\.",
		"The Google account this token was minted for no longer holds " + personSlot + ": another account holds that address now, and the broker takes no sign-in of the account it replaced\\.",
		"The machine login the subject token belongs to has ended\\.",
		"The machine login has ended\\.",
		"Another live machine login holds the key this proof was signed with\\. A (?:machine makes a key of its own|sign-in makes a box key of its own)\\.",
		"A live read token is bound to the key this proof was signed with\\. Make a new key\\.",
		"The token names a project its person cannot see: " + projectSlot + "\\.",
		"The subject token was refused: its entry names the project " + projectSlot + ", which its person " + personSlot + " cannot see\\.",
		"The subject token was refused: its entry names no project, and its person " + personSlot + " is a restricted member, who sees only the projects that name them\\.",
		"Dispatch could not be asked whether the token's person sees the projects it names; try again\\.",
		"Dispatch could not be asked whether the token's person sees every public project; try again\\.",
		"Send envoy_member=true exactly once to ask for the word member of the token's rights\\.",
		"Access to a project was lost while this request was decided; try again\\.",
		"The sign-in names no project, and its person " + personSlot + " is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as 'projects'\\.",
		"Claim 'iss' from token names no issuer this broker's exchange takes\\.",
		"Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again\\.",
		"The subject token was refused: the pod acts for " + personSlot + ", a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project\\.",
		"The person pods' cluster could not be asked whom this pod acts for; try again\\.",
		"The pod's roster is unavailable; try again\\.",
		"Dispatch could not be asked what kind of member the person this pod acts for is, so this broker cannot tell whether a token acting as them may be minted; try again\\.",
		"Whether the machine this sign-in acts through may write under the session name could not be decided; try again\\.",
		"The session name '" + sessionSlot + "' belongs to another identity: the one the broker's configuration fixes it for\\. Ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity of " + personSlot + ": (?:one of their Dispatch sign-ins, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it with that sign-in|their sign-in on a machine or their machine login, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it as that identity), or ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity: another person, who holds it until [0-9]{1,4} days after the last token minted under it expires\\. Ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity: a machine's own Google identity, which holds it until [0-9]{1,4} days after the last token minted under it expires\\. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity: a machine's own Google identity, which holds it until [0-9]{1,4} days after the last token minted under it expires and may not trade under it now\\. Ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity(?:: a Kubernetes service account's pods, which hold|: the instances of an OIDC issuer's workload account, which hold|: a GitHub Actions workflow, which holds|, which holds) it until [0-9]{1,4} days after the last token minted under it expires\\. Ask under a name of your own\\.",
		"The session name '" + sessionSlot + "' belongs to another identity: one the broker's configuration fixes it for, or one that has written under it within the last [0-9]{1,4} days\\. Ask under a name of your own\\.",
		"No registration says this pod may write under the session name '" + sessionSlot + "'\\. A pod writes under a session name its deployment registered for it\\.",
		"Refused: this pod's registration for session '" + sessionSlot + "' is bound to another key; a role trades only for its own session\\.",
		"Refused: this pod's registration for session '" + sessionSlot + "' was released; a pod trades only under a registration its registrar has not released\\.",
		"The session name '" + sessionSlot + "' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds\\.",
		"The session name '" + sessionSlot + "' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds\\.",
		"Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it\\.",
		"A trade for the approve capability's proxy placeholder asks for the scope read, and a trade narrowed to reading approves nothing: trade for the placeholder without the scope, a cut or a DPoP-Holder proof\\.",
		personSlot + "'s credentials are held by Dispatch; they work again when \\k<person> signs in to Dispatch, or when Dispatch can confirm \\k<person> with Google again",
		"Google's Workspace Directory no longer confirms " + personSlot + "; their credentials work again once it does",
		"The 'as_of' parameter names a cut, and only a trade that asks for the scope read may name one\\.",
		"The 'as_of' parameter is not an RFC 3339 time with at most six fractional digits\\.",
		"The 'as_of' parameter names the zero time, which is no cut: a trade that reads the present names no cut\\.",
		"The 'as_of' parameter names a time later than this trade, and a cut is a time that has passed\\.",
		"The scope 'read' narrows a token to reading, and a job entry's token is minted whole, with no scope: ask for it without that scope\\.",
		"A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'\\.",
		"A result entry's run is granted the scope results alone, and its trade may not ask for the scope read\\.",
		"A deploy entry's run is granted the scope deploys alone, and its trade may not ask for the scope read\\.",
		"A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true\\. Trade for read without the parameter\\.",
		personSlot + "'s sign-in on this machine holds no launcher credential yet, and a read trade makes none\\. Sign in with `agent-secrets login` first\\.",
		personSlot + "'s sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none\\. One ordinary trade of the sign-in renews it, as `agent-secrets` makes; then trade for read again\\.",
		"A person's read trade sends a DPoP-Holder proof: the box key proves the sign-in and is bound to no read token, so the token is bound to a key made for its holder\\.",
		"The DPoP-Holder header binds a read token to its holder's key, and this trade does not ask for the scope read\\. Ask for it, or send no DPoP-Holder header\\.",
		"The DPoP-Holder proof was refused: a trade sends one, a DPoP proof of this request signed with the key it embeds, spent nowhere before\\.",
		"The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own\\.",
		"The key this read token would be bound to signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key\\. Send a DPoP-Holder proof by a key made for the token's holder, and the token is bound to that key\\.",
		"The key this proof was signed with signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key\\. Ask for the scope read with a DPoP-Holder proof by a key made for the token's holder, or trade with a key that holds no launcher credential\\.",
		"this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
		"the scope \"" + scopeWord + "\" is not consentable; a Dispatch sign-in may approve only " + scopeList,
		"a machine login's launcher_credential detail carries no actions member, not even an empty list",
		"a device login names exactly one scope, machine or dispatch",
	}, policyRefusalSources()...)
}

var countedGroup = regexp.MustCompile(`\(\?:([^()]*)\)\{0,(\d+)\}`)

func goRefusalSource(source string) string {
	source = strings.ReplaceAll(source, `\s`, jsSpaceClass)
	for again := 0; strings.Contains(source, `\k<person>`); again++ {
		source = strings.Replace(source, `\k<person>`, "(?<"+samePersonGroup+strconv.Itoa(again)+">"+emailForm+")", 1)
	}
	source = countedGroup.ReplaceAllStringFunc(source, func(group string) string {
		parts := countedGroup.FindStringSubmatch(group)
		count, _ := strconv.Atoi(parts[2])
		return strings.Repeat("(?:"+parts[1], count) + strings.Repeat(")?", count)
	})
	return "^" + source + "$"
}

func init() {
	for _, source := range knownRefusalSources() {
		knownBrokerRefusalPatterns = append(knownBrokerRefusalPatterns, knownRefusal{pattern: regexp.MustCompile(goRefusalSource(source))})
	}
}
