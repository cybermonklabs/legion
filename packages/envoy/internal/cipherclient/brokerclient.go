package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	TokenPath              = "/v1/oauth/token"
	GrantTypeTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"

	CredentialRenewBefore      = 15 * time.Minute
	SignInAskEvery             = CredentialRenewBefore / 3
	liveMargin                 = 10 * time.Second
	defaultRetryWait           = 15 * time.Second
	maxRetryWait               = 5 * time.Minute
	liveRetryLeast             = time.Second
	unregisteredLogEvery       = 30 * time.Minute
	maxRetryAfter              = time.Minute
	callBound                  = 2 * time.Minute
	issuerUnavailable          = "ISSUER_UNAVAILABLE"
	refusalDescriptionWithheld = "(description not printed: it may hold a credential)"

	replacedNamed = 16
)

// PathTryAgain is the Token.PathProblem of an answer that could not tell the session's mail path.
// The hub refuses such a token for good, so a Client asks for another one every PathAskEvery.
const PathTryAgain = "try_again"

// PathAnotherList is the Token.PathProblem of an answer whose list of projects differs, in the parts
// that Token.ListDiffers names, from the one that the session's connections hold. The hub admits the
// token once that list is free.
const PathAnotherList = "another_list"

// PathAskEvery is how far apart a client asks for a new token because the hub refuses the one it
// has.
const PathAskEvery = 30 * time.Second

// Token is one of the broker's access tokens. Path is the session's mail path and PathProblem why
// its program gets no mail with this token, each as the broker words it and "" where it said none:
// with a problem and no path the path is unknown, and with neither the broker told nothing of it.
// PathPlace is how many times the path was changed until the broker read it, 0 for a session that
// never moved, and nil where the broker did not say it.
// ListDiffers is one or more of the words projects, access and identity, joined by one space.
type Token struct {
	AccessToken         string
	TokenType           string
	Expiry              time.Time
	CredentialID        string
	CredentialExpiresAt time.Time
	Scope               string
	ApproveRequest      *ApproveRequest
	Path                string
	PathPlace           *int64
	PathProblem         string
	ListDiffers         string
	authority           json.RawMessage
	renewsAt            time.Time
}

// ErrNoAuthority is that the auth service answered a token without its authority, as one of a release
// before the member does, so its session cannot compute the subject of a role send.
var ErrNoAuthority = errors.New("the auth service named no authority for this token")

// Authority is what the token may do, as the answer of its trade stated it. A renewed token brings its
// own, so a caller takes the authority and whatever it computes from it from one Token. An answer with
// no authority, or with one outside the form, still gives a token that serves everything else.
//
// It reads the members' values and not the one text of native.DecodeTokenAnswer, since a JSON writer
// may escape a character such as & in an object that stands inside another.
func (t *Token) Authority() (native.TokenAnswer, error) {
	if t.authority == nil {
		return native.TokenAnswer{}, ErrNoAuthority
	}
	var authority native.TokenAnswer
	if err := json.Unmarshal(t.authority, &authority); err != nil {
		return native.TokenAnswer{}, errors.New("the auth service answered invalid authority for this token")
	}
	return authority, nil
}

type ApproveRequest struct {
	State           string
	Code            string
	ExpiresAt       time.Time
	VerificationURI string
}

type RefusedError struct {
	Status                 int
	Code, Description      string
	Identity               string
	podSessionUnregistered bool
	subjectNotHonoured     bool
	answer                 oauth2.RetrieveError
}

func newRefusedError(identity string, status int, code, description string, secrets ...string) *RefusedError {
	return tradeRefusedError(identity, status, code, description, refusalContext{}, secrets...)
}

type refusalContext struct {
	person, session string
}

func tradeRefusedError(identity string, status int, code, description string, sent refusalContext, secrets ...string) *RefusedError {
	code = brokerOAuthCode(code)
	podSessionUnregistered := code == "invalid_grant" && strings.HasPrefix(description, oauthwire.PodSessionNotRegistered+":")
	subjectNotHonoured := status == http.StatusBadRequest &&
		(code == "invalid_request" && strings.HasSuffix(description, "Token is not valid or has expired.") ||
			code == "invalid_grant" && strings.HasSuffix(description, "The machine login the subject token belongs to has ended."))
	description = safeBrokerDescription(description, sent, secrets)
	return &RefusedError{
		Status: status, Code: code, Description: description, Identity: identity,
		podSessionUnregistered: podSessionUnregistered, subjectNotHonoured: subjectNotHonoured,
		answer: oauth2.RetrieveError{
			Response:         &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status))},
			ErrorCode:        code,
			ErrorDescription: description,
		},
	}
}

func safeBrokerDescription(description string, sent refusalContext, secrets []string) string {
	if description == "" {
		return ""
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(description, secret) {
			return refusalDescriptionWithheld
		}
	}
	if !knownBrokerDescription(description, sent) {
		return refusalDescriptionWithheld
	}
	return redact.Description(description)
}

func knownBrokerDescription(description string, sent refusalContext) bool {
	hint := description
	for _, prefix := range brokerDescriptionPrefixes {
		if description == prefix && strings.HasSuffix(prefix, ".") {
			return true
		}
		if rest, ok := strings.CutPrefix(description, prefix+" "); ok {
			hint = rest
			break
		}
	}
	for _, pattern := range brokerDescriptionPatterns() {
		matches := pattern.FindStringSubmatch(hint)
		if matches == nil {
			continue
		}
		var namedPerson string
		for i, slot := range pattern.SubexpNames() {
			switch slot {
			case "session":
				if matches[i] != sent.session {
					return false
				}
			case "person":
				if (sent.person != "" && strings.ToLower(matches[i]) != strings.ToLower(sent.person)) ||
					(namedPerson != "" && matches[i] != namedPerson) {
					return false
				}
				namedPerson = matches[i]
			case "refs":
				if strings.Count(matches[i], ", ") >= 32 {
					return false
				}
			case "fixedSessions":
				if strings.Count(matches[i], " or ") >= 32 {
					return false
				}
			case "issuers":
				if strings.Count(matches[i], " ") >= 32 {
					return false
				}
			}
		}
		return true
	}
	return false
}

var brokerDescriptionPrefixes = []string{
	"The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.",
	"The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.",
	"The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server.",
	"The authorization server encountered an unexpected condition that prevented it from fulfilling the request.",
	"The requested scope is invalid, unknown, or malformed.",
	oauthwire.PodSessionNotRegistered + ":",
	oauthwire.SessionNameNotThisRegistrars + ":",
}

var brokerDescriptionPatterns = sync.OnceValue(func() []*regexp.Regexp {
	const (
		mailbox        = `[A-Za-z0-9._+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63}){1,3}`
		account        = `[a-z0-9][a-z0-9.-]{0,62}`
		kubeAccount    = `system:serviceaccount:` + account + `:[a-z0-9][a-z0-9.-]{0,252}`
		repository     = `[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}`
		workflow       = `[A-Za-z0-9_./-]{1,200}`
		project        = `[A-Z][A-Z0-9]{1,15}`
		fixedSession   = `[A-Za-z0-9._:@/+=,-]{1,200}`
		refPattern     = `refs/[A-Za-z0-9_./*?\[\]-]{1,200}`
		scope          = `[a-z][a-z0-9_-]{0,63}`
		issuer         = `'[a-z0-9-]{1,64}'`
		sessionRule    = "a session name is printable, carries no whitespace, '*' or '>', and is at most {bytes} bytes"
		reservedRule   = "that opens {reservedSessionRule}"
		daemonRule     = oauthwire.LegionDaemonSessionPrefix + ", which only a Legion daemon's own entry fixes, so no request names one for itself"
		personPodRule  = oauthwire.PersonPodSessionPrefix + ", which the broker gives a person's pod alone, named for that pod's UID, so no caller states one for itself"
		sessionHeld    = "The session name '{session}' belongs to another identity"
		untilExpiry    = " it until {days} days after the last token minted under it expires"
		ownName        = ". Ask under a name of your own."
		orOwnName      = ", or ask under a name of your own."
		jobRun         = "a run of {repository} on {ref} ran a job written in {workflowRef}, "
		subjectRefusal = "The subject token was refused: "
		policy         = subjectRefusal + "exchange: "
		noEntry        = policy + "no entry lists this identity: "
		claimMissing   = policy + "the subject token carries no such claim: "
		badSession     = policy + "the request names an unusable session: "
		needSession    = policy + "the request names no session and the entry fixes none: "
		machineRefused = policy + "the machine is not one the entry allows: {mailbox} presented a token minted "
		fixedProjects  = policy + "the request names projects other than the one its entry gives: "
	)
	slots := strings.NewReplacer(
		`\{person\}`, `(?P<person>`+mailbox+`)`,
		`\{session\}`, `(?P<session>[^'\s\p{Z}\p{C}]{1,128})`,
		`\{mailbox\}`, mailbox,
		`\{account\}`, kubeAccount,
		`\{identity\}`, `(?:`+kubeAccount+`|`+repository+`/`+workflow+`|`+mailbox+`)`,
		`\{repository\}`, repository,
		`\{workflow\}`, workflow,
		`\{workflowRef\}`, `[A-Za-z0-9_./@-]{1,400}`,
		`\{ref\}`, `refs/[A-Za-z0-9_./-]{1,200}`,
		`\{refList\}`, `(?P<refs>`+refPattern+`(?:, `+refPattern+`)*)`,
		`\{claim\}`, `[A-Za-z0-9_.:-]{1,64}`,
		`\{claimForm\}`, `(?:`+regexp.QuoteMeta(contracts.CommitIDRule)+`|a positive decimal number a signed 64-bit integer holds)`,
		`\{fixed\}`, `(?P<fixedSessions>`+fixedSession+`(?: or `+fixedSession+`)*)`,
		`\{project\}`, project,
		`\{projects\}`, project+`(?: `+project+`){0,31}`,
		`\{jobList\}`, `(?:public(?:,`+project+`){0,16}|`+project+`)`,
		`\{service\}`, `[A-Za-z0-9._-]{1,100}`,
		`\{cloudProject\}`, `[a-z][a-z0-9-]{4,29}`,
		`\{instance\}`, account,
		`\{instances\}`, `[A-Za-z0-9*?._\[\]-]{1,100}`,
		`\{bytes\}`, `[0-9]{1,6}`,
		`\{days\}`, `[0-9]{1,4}`,
		`\{uri\}`, `[A-Za-z0-9:/._-]{1,200}`,
		`\{issuer\}`, issuer,
		`\{issuers\}`, `\[(?P<issuers>`+issuer+`(?: `+issuer+`)*)\]`,
		`\{scope\}`, scope,
		`\{scopes\}`, scope+`(?:, `+scope+`){0,7}`,
		`\{reservedSessionRule\}`, `(?:`+regexp.QuoteMeta(daemonRule)+`|`+regexp.QuoteMeta(personPodRule)+`)`,
	)
	templates := []string{
		"no entry lists the account this token names",
		"too many token requests; try again later",
		"RATE_LIMITED: too many token requests; try again later",
		"the proof's iat is outside the broker's skew window",
		"Token is not valid or has expired.",
		"No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key.",
		"{person} revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.",
		"{person}'s sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on. Sign in again with `agent-secrets login`.",
		"{person}'s sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it. Sign in again with `agent-secrets login`.",
		"The Google account this token was minted for no longer holds {person}: another account holds that address now, and the broker takes no sign-in of the account it replaced.",
		"The machine login the subject token belongs to has ended.",
		"The machine login has ended.",
		"Another live machine login holds the key this proof was signed with. A machine makes a key of its own.",
		"Another live machine login holds the key this proof was signed with. A sign-in makes a box key of its own.",
		"A live read token is bound to the key this proof was signed with. Make a new key.",
		"The token names a project its person cannot see: {project}.",
		subjectRefusal + "its entry names the project {project}, which its person {person} cannot see.",
		subjectRefusal + "its entry names no project, and its person {person} is a restricted member, who sees only the projects that name them.",
		"Dispatch could not be asked whether the token's person sees the projects it names; try again.",
		"Claim 'iss' from token names no issuer this broker's exchange takes.",
		"Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again.",
		subjectRefusal + "the pod acts for {person}, a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project.",
		"The person pods' cluster could not be asked whom this pod acts for; try again.",
		"The pod's roster is unavailable; try again.",
		"Dispatch could not be asked what kind of member the person this pod acts for is, so this broker cannot tell whether a token acting as them may be minted; try again.",
		"Whether the machine this sign-in acts through may write under the session name could not be decided; try again.",
		sessionHeld + ": the one the broker's configuration fixes it for" + ownName,
		sessionHeld + " of {person}: one of their Dispatch sign-ins, which holds" + untilExpiry + ". Trade under it with that sign-in" + orOwnName,
		sessionHeld + " of {person}: their sign-in on a machine or their machine login, which holds" + untilExpiry + ". Trade under it as that identity" + orOwnName,
		sessionHeld + ": another person, who holds" + untilExpiry + ownName,
		sessionHeld + ": a machine's own Google identity, which holds" + untilExpiry + ". Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`" + orOwnName,
		sessionHeld + ": a machine's own Google identity, which holds" + untilExpiry + " and may not trade under it now" + ownName,
		sessionHeld + ": a Kubernetes service account's pods, which hold" + untilExpiry + ownName,
		sessionHeld + ": a GitHub Actions workflow, which holds" + untilExpiry + ownName,
		sessionHeld + ", which holds" + untilExpiry + ownName,
		sessionHeld + ": one the broker's configuration fixes it for, or one that has written under it within the last {days} days" + ownName,
		"No registration says this pod may write under the session name '{session}'. A pod writes under a session name its deployment registered for it.",
		"Refused: this pod's registration for session '{session}' is bound to another key; a role trades only for its own session.",
		"Refused: this pod's registration for session '{session}' was released; a pod trades only under a registration its registrar has not released.",
		"The session name '{session}' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds.",
		"The session name '{session}' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds.",
		"Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it.",
		"A trade for the approve capability's proxy placeholder asks for the scope read, and a trade narrowed to reading approves nothing: trade for the placeholder without the scope, a cut or a DPoP-Holder proof.",
		"{person}'s credentials are held by Dispatch; they work again when {person} signs in to Dispatch, or when Dispatch can confirm {person} with Google again",
		"Google's Workspace Directory no longer confirms {person}; their credentials work again once it does",
		"The 'as_of' parameter names a cut, and only a trade that asks for the scope read may name one.",
		"The 'as_of' parameter is not an RFC 3339 time with at most six fractional digits.",
		"The 'as_of' parameter names the zero time, which is no cut: a trade that reads the present names no cut.",
		"The 'as_of' parameter names a time later than this trade, and a cut is a time that has passed.",
		"The scope 'read' narrows a token to reading, and a job entry's token is minted whole, with no scope: ask for it without that scope.",
		"A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'.",
		"A result entry's run is granted the scope results alone, and its trade may not ask for the scope read.",
		"A deploy entry's run is granted the scope deploys alone, and its trade may not ask for the scope read.",
		"A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true. Trade for read without the parameter.",
		"{person}'s sign-in on this machine holds no launcher credential yet, and a read trade makes none. Sign in with `agent-secrets login` first.",
		"{person}'s sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none. One ordinary trade of the sign-in renews it, as `agent-secrets` makes; then trade for read again.",
		"A person's read trade sends a DPoP-Holder proof: the box key proves the sign-in and is bound to no read token, so the token is bound to a key made for its holder.",
		"The DPoP-Holder header binds a read token to its holder's key, and this trade does not ask for the scope read. Ask for it, or send no DPoP-Holder header.",
		"The DPoP-Holder proof was refused: a trade sends one, a DPoP proof of this request signed with the key it embeds, spent nowhere before.",
		"The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own.",
		"The key this read token would be bound to signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Send a DPoP-Holder proof by a key made for the token's holder, and the token is bound to that key.",
		"The key this proof was signed with signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Ask for the scope read with a DPoP-Holder proof by a key made for the token's holder, or trade with a key that holds no launcher credential.",
		"this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
		`the scope "{scope}" is not consentable; a Dispatch sign-in may approve only {scopes}`,
		"a machine login's launcher_credential detail carries no actions member, not even an empty list",
		"a device login names exactly one scope, machine or dispatch",
		"DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off",
		`SCOPE_NOT_CONSENTABLE: the scope "{scope}" is not consentable; a Dispatch sign-in may approve only {scopes}`,
		"ACTIONS_ON_MACHINE_LOGIN: a machine login's launcher_credential detail carries no actions member, not even an empty list",
		"SCOPE_INVALID: a device login names exactly one scope, machine or dispatch",
		policy + "the subject token is bound to no pod: {account} presented a token bound to no pod, which proves only that the account exists.",
		noEntry + "no entry lists the service account {account}.",
		policy + "the identity's entry does not name the issuer of its token: the entry of {account} names the issuers {issuers}, and its token is of {issuer}.",
		policy + "the entry fixes the session name its tokens carry: {account}'s tokens all name the session {fixed}, which every pod of it may use, so its pods are registered for no name.",
		badSession + "the registration of {account} names a session of {bytes} bytes; " + sessionRule + ".",
		badSession + "the registration of {account} names a session " + reservedRule + ".",
		noEntry + "{repository} ran {workflowRef}, whose job is written in {workflowRef}; an entry lists the workflow a job runs in.",
		claimMissing + "the subject token's workflow_ref {workflowRef} is not {repository}/<path>@{ref}: its repository, the path of its workflow file and its ref.",
		noEntry + "no entry lists the workflow {workflow} of {repository} on {ref}.",
		noEntry + jobRun + "and the result entry of that workflow takes it at {ref}: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it.",
		noEntry + jobRun + "the workflow of a result entry of {repository}, and a result entry takes the runs of its own repository alone.",
		claimMissing + "the subject token's repository_id claim is not a canonical positive decimal string.",
		noEntry + "the subject token's repository_id does not match the deploy entry.",
		noEntry + "the deploy entry of {workflowRef} requires job_workflow_ref {workflowRef}.",
		policy + "two entries list this identity: the result entries of the workflow {workflow} of {repository} under the ref patterns {refList} all match {ref}; list the workflow under patterns no ref matches two of.",
		claimMissing + "the subject token carries no email claim, so it names no account (ask for it with format=full).",
		noEntry + "no entry lists the Google account {mailbox}.",
		policy + "the subject token's email address is not verified: {mailbox} presented a token whose email_verified is not true.",
		policy + "a token that names no person names no project: {mailbox} is the service {service} and names no person, and the request named {projects}.",
		policy + "a token that names no person names no project: {account} reads as the service {service} and names no person, and the request named {projects}.",
		policy + "the subject token carries no Compute Engine claims: {mailbox} presented a token carrying no Compute Engine identity, and its entry takes machines of the project {cloudProject} named {instances}.",
		machineRefused + "in the project {cloudProject}, and its entry takes machines of {cloudProject}.",
		machineRefused + "on the instance {instance}, and its entry takes the names {instances}.",
		policy + "the person's token came with no machine acting for them: a person signs in on a machine, so the machine's own Google identity token is presented as the actor token (" + oauthwire.ActorTokenTypeMachine + ").",
		claimMissing + "the actor token carries no email claim, so it names no machine (ask for it with format=full).",
		noEntry + "no entry lists the Google account {mailbox}, which the actor token names as the machine.",
		policy + "the subject token's email address is not verified: the machine {mailbox} presented an actor token whose email_verified is not true.",
		claimMissing + "the subject token carries no sub claim, so it names no person.",
		claimMissing + "the subject token carries no email claim of an address's shape, so it names no person.",
		policy + "the person's Google account is not in the sign-in domain: {person} signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain.",
		claimMissing + "the subject token names no machine credential id, so it is not a machine login's token.",
		claimMissing + "the machine credential records no approver to act for.",
		policy + "the request names a session the entry does not fix: {identity}'s tokens name the session {fixed}.",
		policy + "the request names no session and the entry fixes several: {identity}'s tokens name the session {fixed}.",
		needSession + "{identity} is listed with no session of its own, so the request names one.",
		needSession + "{identity} is the account of a person's pod, whose token writes under the session its trade names, and this trade names none.",
		badSession + "{identity} named a session of {bytes} bytes; " + sessionRule + ".",
		badSession + "{identity} named a session " + reservedRule + ".",
		claimMissing + "the subject token carries no {claim} claim.",
		claimMissing + "the subject token's {claim} claim is not a non-empty string.",
		claimMissing + "the subject token's {claim} claim is not {claimForm}.",
		fixedProjects + "{identity}'s entry names no project, and the request named {projects}.",
		fixedProjects + "{identity} writes the project {project} that its entry names, and the request named {projects}.",
		fixedProjects + "{identity}'s entry gives its token the projects {jobList}, and the request named {project}, which that list does not name.",
		policy + "a restricted member's machine login names exactly one project: {person} is a restricted member, who sees only the projects that name them, and the trade asked for {bytes}; set AGENT_SECRETS_PROJECTS to the one project this session works on.",
		policy + "the machine login's approver is of no member kind the decision was told: {person}'s machine login was decided with member kind {bytes}.",
		policy + "a restricted member's Dispatch sign-in is given no token: {person} is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead.",
		subjectRefusal + "the subject token was not minted for {uri}, which is the audience this broker accepts from {uri}.",
	}
	patterns := make([]*regexp.Regexp, 0, len(templates))
	for _, template := range templates {
		patterns = append(patterns, regexp.MustCompile("^"+slots.Replace(regexp.QuoteMeta(template))+"$"))
	}
	return patterns
})

func brokerOAuthCode(code string) string {
	if code == oauthwire.MembershipHeld || redact.RegisteredCode(code) {
		return code
	}
	return ""
}

func refusedIdentity(s Source) string {
	if person, ok := s.(*PersonIdentity); ok {
		return person.Describe()
	}
	return "this machine's identity"
}

func (e *RefusedError) Error() string { return e.PrintableText() }

func (e *RefusedError) PrintableText() string {
	identity := e.Identity
	if identity == "" {
		identity = "the identity traded"
	}
	text := withCode(fmt.Sprintf("the secrets broker refused %s: HTTP %d", identity, e.Status), e.Code)
	if e.Description != "" {
		text += ": " + e.Description
	}
	return text
}

func (e *RefusedError) Unwrap() error { return &e.answer }

func (e *RefusedError) saidCode() string { return e.Code }

func (e *RefusedError) Permanent() bool {
	switch {
	case oauthrefusal.Outage(e.Status), e.Code == "invalid_dpop_proof", e.Code == "use_dpop_nonce", e.PodSessionUnregistered(),
		e.Code == oauthwire.MembershipHeld:
		return false
	}
	return true
}

func (e *RefusedError) PodSessionUnregistered() bool {
	return e.podSessionUnregistered
}

func IsFinalRefusal(err error) bool {
	var refused *RefusedError
	return (errors.As(err, &refused) && refused.Permanent()) || errors.Is(err, ErrSignInEnded) ||
		errors.Is(err, ErrDeviceLoginEnded) || errors.Is(err, ErrDeviceLoginReplaced)
}

type UnavailableError struct {
	Status           int
	OAuthError, Code string
	RetryAfter       time.Duration
	text, unquoted   string
}

func (e *UnavailableError) Error() string { return e.text }

func (e *UnavailableError) IssuerUnavailable() bool { return e.Code == issuerUnavailable }

type outageGate struct {
	until  time.Time
	outage *UnavailableError
}

// Config is what a Client trades and for whom. Paths are the mail paths that the session's program
// can run. Replaces are the sessions that this one replaces, the newest first: each trade names the
// first 16 until the session is admitted at the hub (Client.Admitted). A trade says nothing of
// either where it is empty.
type Config struct {
	BrokerURL            cipheraddr.Address
	Key                  *ecdsa.PrivateKey
	HolderKey            *ecdsa.PrivateKey
	Subject              Source
	Actor                Source
	Session              string
	Projects             []string
	NoLauncherCredential bool
	Scope                string
	AsOf                 string
	ApproveRequest       bool
	Paths                []string
	Replaces             []string
	HTTP                 *http.Client
	UserAgent            string
	Log                  *slog.Logger
	Now                  func() time.Time
	After                func(time.Duration) <-chan time.Time
}

type Client struct {
	brokerURL            cipheraddr.Address
	key                  *ecdsa.PrivateKey
	holderKey            *ecdsa.PrivateKey
	subject              Source
	actor                Source
	session              string
	file                 *tokenFile
	projects             string
	noLauncherCredential bool
	scope                string
	asOf                 string
	approveRequest       bool
	paths                string
	replaces             string
	admitted             atomic.Bool
	http                 *http.Client
	userAgent            string
	log                  *slog.Logger
	now                  func() time.Time
	after                func(time.Duration) <-chan time.Time
	timeouts             clock.Timeouts
	wake                 chan struct{}

	mu      sync.Mutex
	armedMu ctxlock.Mutex
	held    atomic.Pointer[Token]
	gate    atomic.Pointer[outageGate]
}

func WithoutTrailingSlashes(raw string) string { return strings.TrimRight(raw, "/") }

func New(cfg Config) (*Client, error) {
	brokerURL := cipheraddr.New(WithoutTrailingSlashes(strings.TrimSpace(cfg.BrokerURL.Raw())))
	switch {
	case brokerURL.Empty():
		return nil, errors.New("brokerclient: no broker URL")
	case ProxiedLocalhost(brokerURL.Raw()):
		return nil, fmt.Errorf("brokerclient: the broker URL %w", ErrProxiedLocalhost)
	case cfg.Key == nil:
		return nil, errors.New("brokerclient: no DPoP key: a trade is judged on a proof of the caller's own key")
	case cfg.Subject == nil:
		return nil, errors.New("brokerclient: no subject token source: nothing names the identity to trade")
	case cfg.HolderKey != nil && !asksForRead(cfg.Scope):
		return nil, errors.New("brokerclient: the DPoP-Holder proof binds a read token to its holder's key; ask for the scope read, or send no holder key")
	}
	if oauthwire.ValidProjects(cfg.Projects) != nil {
		return nil, fmt.Errorf("brokerclient: the projects to trade for are not at most %d project keys, sorted and each named once", oauthwire.MaxProjects)
	}
	client := &Client{
		wake:                 make(chan struct{}, 1),
		brokerURL:            brokerURL,
		key:                  cfg.Key,
		holderKey:            cfg.HolderKey,
		subject:              cfg.Subject,
		actor:                cfg.Actor,
		session:              cfg.Session,
		projects:             oauthwire.JoinProjects(cfg.Projects),
		noLauncherCredential: cfg.NoLauncherCredential,
		scope:                cfg.Scope,
		asOf:                 cfg.AsOf,
		approveRequest:       cfg.ApproveRequest,
		paths:                strings.Join(cfg.Paths, " "),
		replaces:             strings.Join(cfg.Replaces[:min(len(cfg.Replaces), replacedNamed)], " "),
		http:                 cfg.HTTP,
		userAgent:            cfg.UserAgent,
		log:                  cfg.Log,
		now:                  cfg.Now,
		after:                cfg.After,
	}
	if client.http == nil {
		client.http = http.DefaultClient
	}
	if client.now == nil {
		client.now = time.Now
	}
	if client.after == nil {
		client.after = time.After
	}
	return client, nil
}

// NewWithTimeouts keeps IO give-up separate from token and proof time.
func NewWithTimeouts(cfg Config, timeouts clock.Timeouts) (*Client, error) {
	client, err := New(cfg)
	if err != nil {
		return nil, err
	}
	client.timeouts = timeouts
	return client, nil
}

// Key returns the key that proves possession of the exchanged token.
func (c *Client) Key() *ecdsa.PrivateKey {
	if c.holderKey != nil {
		return c.holderKey
	}
	return c.key
}

func (c *Client) Now() time.Time { return c.now() }

func (c *Client) Token(ctx context.Context) (*Token, error) {
	if c.file != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return c.file.token(c.session, c.now)
	}
	return waitOut(ctx, c, func() (*Token, error) {
		if err := c.lock(ctx); err != nil {
			return nil, fmt.Errorf("wait for the secrets broker's token, which another call is trading: %w", err)
		}
		defer c.unlock()
		return c.token(ctx)
	})
}

func (c *Client) token(ctx context.Context) (*Token, error) {
	held := c.held.Load()
	now := c.now()
	if held != nil && now.Before(held.renewsAt) {
		return held, nil
	}
	if _, outage := c.outageLeft(now); outage != nil {
		if held != nil && now.Before(held.Expiry) {
			return held, nil
		}
		c.held.Store(nil)
		return nil, outage
	}
	token, err := c.tradeHeld(ctx)
	if err == nil {
		return token, nil
	}
	if held := c.held.Load(); held != nil && c.now().Before(held.Expiry) {
		c.logRetried(ctx, err, held, "the token in hand is still live")
		return held, nil
	}
	c.held.Store(nil)
	return nil, err
}

func waitOut[T any](ctx context.Context, c *Client, attempt func() (T, error)) (T, error) {
	started := c.now()
	end, deadlined := started.Add(callBound), false
	if deadline, ok := ctx.Deadline(); ok {
		end, deadlined = started.Add(time.Until(deadline)), true
	}
	var none T
	for {
		answer, err := attempt()
		var outage *UnavailableError
		if !errors.As(err, &outage) {
			return answer, err
		}
		now := c.now()
		left, waiting := c.outageLeft(now)
		switch {
		case waiting == nil:
			return answer, err
		case !now.Add(left).Before(end):
			bound := "this call's deadline"
			if !deadlined {
				bound = fmt.Sprintf("the %s a call with no deadline tries for", callBound)
			}
			return none, fmt.Errorf("%w; tried for %s, and the wait of %s the broker asked for runs past %s", err, now.Sub(started), left, bound)
		}
		select {
		case <-ctx.Done():
			return none, fmt.Errorf("%w; tried for %s, until the call's context ended", err, c.now().Sub(started))
		case <-c.after(left):
		}
	}
}

func (c *Client) outageLeft(now time.Time) (time.Duration, *UnavailableError) {
	if gate := c.gate.Load(); gate != nil && now.Before(gate.until) {
		return gate.until.Sub(now), gate.outage
	}
	return 0, nil
}

func (c *Client) waitOutage(ctx context.Context) bool {
	for {
		left, outage := c.outageLeft(c.now())
		if outage == nil {
			return true
		}
		if !c.sleep(ctx, left) {
			return false
		}
	}
}

func (c *Client) live() *Token {
	if held := c.held.Load(); held != nil && c.now().Add(liveMargin).Before(held.Expiry) {
		return held
	}
	return nil
}

func (c *Client) Drop(token *Token) { c.drop(context.Background(), token) }

func (c *Client) drop(ctx context.Context, token *Token) {
	if token == nil {
		return
	}
	if c.lock(ctx) != nil {
		for {
			held := c.held.Load()
			if held == nil || held.AccessToken != token.AccessToken || c.held.CompareAndSwap(held, nil) {
				return
			}
		}
	}
	defer c.unlock()
	if held := c.held.Load(); held != nil && held.AccessToken == token.AccessToken {
		c.held.Store(nil)
	}
}

// Admitted tells the client that the hub admitted a connection of its session: no later trade names
// the sessions that this one replaces. natscred.Session tells it of each admission, and a host that
// presents the client's tokens to the hub in another way tells it itself.
func (c *Client) Admitted() { c.admitted.Store(true) }

func (c *Client) lock(ctx context.Context) error {
	if c.timeouts == nil {
		c.mu.Lock()
		return nil
	}
	return c.armedMu.LockContext(ctx)
}

func (c *Client) unlock() {
	if c.timeouts == nil {
		c.mu.Unlock()
		return
	}
	c.armedMu.Unlock()
}

func (c *Client) Run(ctx context.Context, onToken func(context.Context, *Token) error) error {
	if c.file != nil {
		return errTokenFileTrade
	}
	wait := defaultRetryWait
	var since, logged time.Time
	var last *Token
	for {
		if !c.waitOutage(ctx) {
			return nil
		}
		if c.lock(ctx) != nil {
			return nil
		}
		token, err := c.tradeAfter(ctx, last)
		held := c.held.Load()
		c.unlock()
		switch {
		case err == nil:
			if !since.IsZero() {
				c.logf(ctx, "the secrets broker answered this pod's session once it was registered",
					"session", c.session, "waited", c.now().Sub(since))
			}
			wait = defaultRetryWait
			since, logged = time.Time{}, time.Time{}
			last = token
			if err := onToken(ctx, token); err != nil {
				return err
			}
			if !c.sleep(ctx, token.renewsAt.Sub(c.now())) {
				return nil
			}
			continue
		case ctx.Err() != nil:
			return nil
		}
		var refused *RefusedError
		isRefusal := errors.As(err, &refused)
		now := c.now()
		left, _ := c.outageLeft(now)
		step := retryStep(wait, left, held, now)
		switch {
		case IsFinalRefusal(err):
			return err
		case isRefusal && refused.PodSessionUnregistered():
			if since.IsZero() {
				since = now
			}
			if logged.IsZero() || now.Sub(logged) >= unregisteredLogEvery {
				c.logf(ctx, "the secrets broker has no registration for this pod's session yet; trading again until it lands",
					"session", c.session, "waited", now.Sub(since), "status", refused.Status, "code", refused.Code, "in", step.String())
				logged = now
			}
		default:
			c.logRetried(ctx, err, held, "asking again", "in", step.String())
		}
		if !c.sleep(ctx, step) {
			return nil
		}
		if wait *= 2; wait > maxRetryWait {
			wait = maxRetryWait
		}
	}
}

func (c *Client) tradeAfter(ctx context.Context, last *Token) (*Token, error) {
	if last != nil && last.PathProblem == PathTryAgain {
		if held := c.held.Load(); held != nil && c.now().Before(held.renewsAt) {
			return held, nil
		}
	}
	return c.tradeHeld(ctx)
}

func (c *Client) RenewalAt(token *Token) time.Time {
	if token.renewsAt.IsZero() {
		return c.renewalAt(token, c.now())
	}
	return token.renewsAt
}

func retriedTrade(err error) (string, []any) {
	var refused *RefusedError
	if errors.As(err, &refused) {
		return "the secrets broker refused a trade, which a later trade may cure",
			[]any{"status", refused.Status, "code", refused.Code}
	}
	const unanswered = "a trade got no usable answer from the secrets broker"
	var outage *UnavailableError
	var status *quotingError
	switch {
	case errors.As(err, &outage):
		return unanswered, []any{"status", outage.Status, "code", outage.OAuthError}
	case errors.As(err, &status):
		return unanswered, []any{"status", status.status, "code", status.code}
	default:
		return unanswered, nil
	}
}

func (c *Client) logRetried(ctx context.Context, err error, held *Token, then string, extra ...any) {
	what, attrs := retriedTrade(err)
	attrs = append(attrs, extra...)
	due, named := credentialDueAt(held)
	if !named || c.now().Before(due) {
		c.logf(ctx, what+"; "+then, attrs...)
		return
	}
	attrs = append(attrs, "credential_expires_at", held.CredentialExpiresAt.UTC().Format(time.RFC3339))
	if id := credentialIDForLog(held.CredentialID, held.AccessToken); id != "" {
		attrs = append(attrs, "credential_id", id)
	}
	c.logAt(ctx, slog.LevelWarn, what+"; "+then+", but the launcher credential in hand expires soon: once it has, the broker renews no machine's own session and no person's sign-in session enrolled under it, and each ends one lease later unless a later trade lands first", attrs...)
}

func credentialDueAt(token *Token) (due time.Time, named bool) {
	if token == nil || token.CredentialExpiresAt.IsZero() {
		return time.Time{}, false
	}
	return token.CredentialExpiresAt.Add(-CredentialRenewBefore), true
}

func credentialIDForLog(id, token string) string {
	parsed, err := uuid.Parse(id)
	if err == nil && parsed.String() == id && id != token {
		return id
	}
	return ""
}

func (c *Client) renewalAt(token *Token, now time.Time) time.Time {
	at := halfLeft(token.Expiry, now)
	if again := now.Add(PathAskEvery); token.PathProblem == PathTryAgain && again.Before(at) {
		at = again
	}
	if due, named := credentialDueAt(token); named && token.CredentialExpiresAt.After(now) {
		if credential := renewalBy(due, token.CredentialExpiresAt, now); credential.Before(at) {
			at = credential
		}
	}
	return at
}

func halfLeft(end, now time.Time) time.Time {
	if left := end.Sub(now); left > 0 {
		return now.Add(left / 2)
	}
	return now
}

func renewalBy(due, end, now time.Time) time.Time {
	if !end.After(now) {
		return now
	}
	if half := halfLeft(end, now); half.After(due) {
		return half
	}
	return due
}

func retryStep(wait, outage time.Duration, held *Token, now time.Time) time.Duration {
	if held != nil && now.Before(held.Expiry) {
		if held.PathProblem == PathTryAgain {
			return max(held.renewsAt.Sub(now), outage)
		}
		wait = min(wait, max(liveRetryLeast, held.Expiry.Sub(now)/2))
	}
	return max(wait, outage)
}

func (c *Client) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-c.wake:
		return true
	case <-c.after(d):
		return true
	}
}

func (c *Client) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Client) logf(ctx context.Context, message string, args ...any) {
	c.logAt(ctx, slog.LevelInfo, message, args...)
}

func (c *Client) logAt(ctx context.Context, level slog.Level, message string, args ...any) {
	if c.log == nil {
		return
	}
	c.log.Log(ctx, level, message, append([]any{"broker", c.brokerURL, "identity", c.subject.Describe()}, args...)...)
}

func (c *Client) tradeHeld(ctx context.Context) (*Token, error) {
	token, err := c.trade(ctx)
	switch {
	case err == nil:
		c.held.Store(token)
	case IsFinalRefusal(err):
		c.held.Store(nil)
	case ctx.Err() == nil:
		if held := c.held.Load(); held != nil && held.PathProblem == PathTryAgain {
			later := *held
			if later.renewsAt = c.now().Add(PathAskEvery); later.renewsAt.After(later.Expiry) {
				later.renewsAt = later.Expiry
			}
			c.held.Store(&later)
		}
	}
	return token, err
}

func (c *Client) trade(ctx context.Context) (*Token, error) {
	if login, ok := c.subject.(*DeviceLoginIdentity); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deviceLoginAttempt)
		defer cancel()
		_, want, err := login.loaded(ctx)
		if err != nil {
			return nil, err
		}
		got, err := proof.Thumbprint(&c.key.PublicKey)
		if err != nil || got != want {
			return nil, errors.New("brokerclient: a device login trade must be proved with the device login's own DPoP key")
		}
	}
	if subject, ok := c.subject.(Spender); ok {
		var leastLife time.Duration
		if asksForRead(c.scope) {
			leastLife = readTradeSubjectLife
		}
		var token *Token
		if err := subject.Spend(ctx, leastLife, func(raw, kind string) error {
			var err error
			token, err = c.exchange(ctx, raw, kind)
			return err
		}); err != nil {
			return nil, err
		}
		return token, nil
	}
	subject, subjectType, err := c.subject.Token(ctx)
	if err != nil {
		return nil, err
	}
	return c.exchange(ctx, subject, subjectType)
}

func asksForRead(scope string) bool {
	return slices.Contains(strings.Fields(scope), oauthwire.ScopeRead)
}

func (c *Client) exchange(ctx context.Context, subject, subjectType string) (*Token, error) {
	form := url.Values{
		"grant_type":         {GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {subject},
		"subject_token_type": {subjectType},
	}
	if c.session != "" {
		form.Set(oauthwire.FormSession, c.session)
	}
	if c.projects != "" {
		form.Set(oauthwire.FormProjects, c.projects)
	}
	if c.scope != "" {
		form.Set("scope", c.scope)
	}
	if c.asOf != "" {
		form.Set(oauthwire.FormAsOf, c.asOf)
	}
	if c.approveRequest {
		form.Set(oauthwire.FormApprove, "true")
	}
	if c.paths != "" {
		form.Set(oauthwire.FormPaths, c.paths)
	}
	if c.replaces != "" && !c.admitted.Load() {
		form.Set(oauthwire.FormReplaces, c.replaces)
	}
	if c.noLauncherCredential {
		form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	}
	if c.actor != nil {
		actor, actorType, err := c.actor.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the machine this person signed in on: %w", err)
		}
		if actorType == oauthwire.SubjectTokenTypeGoogle {
			actorType = oauthwire.ActorTokenTypeMachine
		}
		form.Set("actor_token", actor)
		form.Set("actor_token_type", actorType)
	}
	answer, err := c.post(ctx, form)
	if err != nil {
		return nil, err
	}
	attrs := []any{"session", c.session, "expires", answer.Expiry.UTC().Format(time.RFC3339)}
	if id := credentialIDForLog(answer.CredentialID, answer.AccessToken); id != "" && id != subject && id != form.Get("actor_token") {
		attrs = append(attrs, "credential", id)
	}
	c.logf(ctx, "traded an identity for one of the broker's access tokens", attrs...)
	return answer, nil
}

type tokenAnswer struct {
	AccessToken         string          `json:"access_token"`
	TokenType           string          `json:"token_type"`
	IssuedTokenType     string          `json:"issued_token_type"`
	ExpiresIn           json.RawMessage `json:"expires_in"`
	RefreshToken        string          `json:"refresh_token"`
	CredentialID        string          `json:"credential_id"`
	CredentialExpiresAt string          `json:"credential_expires_at"`
	Scope               string          `json:"scope"`
	ApproveRequest      *struct {
		State           string          `json:"state"`
		Code            string          `json:"code"`
		ExpiresAt       json.RawMessage `json:"expires_at"`
		VerificationURI string          `json:"verification_uri"`
	} `json:"approve_request"`
	Path        string          `json:"envoy_path"`
	PathPlace   *int64          `json:"envoy_path_place"`
	PathProblem string          `json:"envoy_path_problem"`
	ListDiffers string          `json:"envoy_list_differs"`
	Authority   json.RawMessage `json:"authority"`
}

func (c *Client) post(ctx context.Context, form url.Values) (*Token, error) {
	body, shown, err := c.send(ctx, form)
	if err != nil {
		return nil, err
	}
	var answer tokenAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, notJSON(shown, err)
	}
	return c.read(shown, answer)
}

func (c *Client) send(ctx context.Context, form url.Values) ([]byte, string, error) {
	endpoint := c.brokerURL.Raw() + TokenPath
	shown := c.brokerURL.Call(endpoint)
	if _, outage := c.outageLeft(c.now()); outage != nil {
		return nil, shown, outage
	}
	var cancel context.CancelFunc
	if c.timeouts == nil {
		ctx, cancel = context.WithTimeout(ctx, tradeTimeout)
	} else {
		ctx, cancel = c.timeouts.WithTimeout(ctx, tradeTimeout)
	}
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, shown, c.brokerURL.Error(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	base := c.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tradeProof := &dpopTransport{key: c.key, base: base}
	if c.holderKey != nil && asksForRead(form.Get("scope")) {
		tradeProof.base = holderProofTransport{key: c.holderKey, trade: tradeProof, base: base}
	}
	proofed := redirects.Refused(&http.Client{Transport: tradeProof, Timeout: c.http.Timeout})
	resp, err := proofed.Do(req)
	if err != nil {
		return nil, shown, fmt.Errorf("trade %s at %s: %w", c.subject.Describe(), shown, brokerIOError(err))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, redact.AnswerLimit))
	if err != nil {
		return nil, shown, fmt.Errorf("read the broker's answer from %s: %w", shown, brokerIOError(err))
	}
	if resp.StatusCode/100 == 2 {
		return body, shown, nil
	}
	var answer struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Code             string `json:"code"`
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
	}
	decoded := json.Unmarshal(body, &answer) == nil
	refusal := decoded && answer.Error != ""
	if !decoded || redact.Cut(body) {
		answer.Error, answer.ErrorDescription, answer.Code = "", "", ""
	}
	code := brokerOAuthCode(answer.Error)
	if resp.StatusCode/100 == 4 && refusal {
		sent := refusalContext{session: form.Get(oauthwire.FormSession)}
		if person, ok := c.subject.(*PersonIdentity); ok {
			sent.person = person.Person
		}
		refused := tradeRefusedError(refusedIdentity(c.subject), resp.StatusCode, code, answer.ErrorDescription, sent,
			form.Get("subject_token"), form.Get("actor_token"), answer.AccessToken, answer.RefreshToken)
		return nil, shown, c.brokerURL.Error(refused)
	}
	if resp.StatusCode/100 == 5 {
		return nil, shown, c.unavailable(shown, resp.StatusCode, resp.Header, code, answer.Code)
	}
	sentence := fmt.Sprintf("the broker at %s answered HTTP %d", shown, resp.StatusCode)
	return nil, shown, &quotingError{
		text: c.answerCode(sentence, code), unquoted: withCode(sentence, code), status: resp.StatusCode, code: code,
	}
}

func brokerIOError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	var classified *brokerIOFailure
	if errors.As(err, &classified) && classified != nil {
		return classified
	}
	text := redact.Class(err).Error()
	switch text {
	case redact.ClassNotAURL, redact.ClassNameResolution, redact.ClassRefused, redact.ClassTimedOut, redact.ClassTLS:
	default:
		text = redact.ClassRequestFailed
	}
	return &brokerIOFailure{
		text:    text,
		matches: func(target error) bool { return errors.Is(err, target) },
	}
}

type brokerIOFailure struct {
	text    string
	matches func(error) bool
}

func (e *brokerIOFailure) Error() string        { return e.text }
func (e *brokerIOFailure) Is(target error) bool { return e.matches(target) }

type holderProofTransport struct {
	key   *ecdsa.PrivateKey
	trade *dpopTransport
	base  http.RoundTripper
}

func (h holderProofTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h.trade.mu.Lock()
	nonce := h.trade.nonce
	h.trade.mu.Unlock()
	target := *req.URL
	target.User, target.RawQuery, target.Fragment = nil, "", ""
	compact, err := dpopproof.Sign(h.key, req.Method, target.String(), nonce, "")
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("sign the DPoP-Holder proof: %w", err)
	}
	signed := req.Clone(req.Context())
	signed.Header.Set(oauthwire.HeaderDPoPHolder, compact)
	return h.base.RoundTrip(signed)
}

func (c *Client) unavailable(shown string, status int, header http.Header, oauthCode, code string) *UnavailableError {
	now := c.now()
	wait, _ := serverwait.Read(header, now)
	outage := &UnavailableError{Status: status, OAuthError: oauthCode, RetryAfter: min(wait, maxRetryAfter)}
	if code == issuerUnavailable {
		outage.Code = code
	}
	sentence := fmt.Sprintf("the broker at %s answered HTTP %d", shown, status)
	if outage.IssuerUnavailable() {
		sentence = fmt.Sprintf("the secrets broker at %s could not check the token of %s, because its issuer's discovery document or key set could not be read: HTTP %d",
			shown, refusedIdentity(c.subject), status)
	}
	outage.text = c.answerCode(sentence, oauthCode)
	outage.unquoted = withCode(sentence, oauthCode)
	if status == http.StatusServiceUnavailable && outage.RetryAfter > 0 {
		c.gate.Store(&outageGate{until: now.Add(outage.RetryAfter), outage: outage})
	}
	return outage
}

type quotingError struct {
	text, unquoted string
	status         int
	code           string
}

func (e *quotingError) Error() string { return e.text }

func notJSON(shown string, err error) error {
	var field *json.UnmarshalTypeError
	if errors.As(err, &field) && field.Field != "" {
		return fmt.Errorf("the broker at %s answered an invalid %s", shown, field.Field)
	}
	return fmt.Errorf("the broker's answer from %s is not JSON of the expected form", shown)
}

func (c *Client) answerCode(sentence, code string) string {
	if code == "" {
		return sentence
	}
	return sentence + " " + c.brokerURL.Words(code)
}

// withCode is sentence followed by code, the error member of the broker's answer, where it is a
// registered one (redact.RegisteredCode), which is the specification's constant and no text the
// broker chose; sentence saying the member is not printed where it is any other; and sentence
// alone where the answer named none.
func withCode(sentence, code string) string {
	switch {
	case code == "":
		return sentence
	case brokerOAuthCode(code) != "":
		return sentence + " " + code
	}
	return sentence + "; its error is not printed"
}

type AirlockGrant struct {
	Placeholder, GrantID string
	ExpiresAt            time.Time
	Release              oauthwire.AirlockRelease
}

type placeholderAnswer struct {
	AccessToken     string                    `json:"access_token"`
	IssuedTokenType string                    `json:"issued_token_type"`
	ExpiresIn       json.Number               `json:"expires_in"`
	GrantID         string                    `json:"grant_id"`
	Proxy           *oauthwire.AirlockRelease `json:"proxy"`
}

var resultsPrefix = cipheraddr.MintedPlaceholderPrefix(oauthwire.AirlockResultsWord)

var ErrPlaceholderForm = fmt.Errorf("the broker answered a placeholder that is not of the form it mints a result grant's in (%s and %d letters and digits)", resultsPrefix, cipheraddr.PlaceholderLength)

func (c *Client) AirlockPlaceholder(ctx context.Context) (*AirlockGrant, error) {
	if c.file != nil {
		return nil, errTokenFileTrade
	}
	return waitOut(ctx, c, func() (*AirlockGrant, error) {
		grant, err := c.placeholder(ctx)
		return grant, unquotedAnswer(err)
	})
}

// unquotedAnswer is err, a failure of AirlockPlaceholder's trade, with no text the broker chose in
// its own: a refusal (RefusedError) names the identity, the status and a registered error code
// (withCode), and it, an outage (UnavailableError) and every other failure that quotes the answer
// (quotingError) say what they leave out. Any other failure quotes no answer, and is err itself.
// It unwraps to err, so errors.As still reads a RefusedError or an UnavailableError beneath.
func unquotedAnswer(err error) error {
	var refused *RefusedError
	var outage *UnavailableError
	var quoting *quotingError
	switch {
	case errors.As(err, &refused):
		text := withCode(fmt.Sprintf("the secrets broker refused %s: HTTP %d", refused.Identity, refused.Status), refused.saidCode())
		if refused.Description != "" {
			text += "; its error_description is not printed"
		}
		return &unquotedError{text, err}
	case errors.As(err, &outage):
		return &unquotedError{outage.unquoted, err}
	case errors.As(err, &quoting):
		return &unquotedError{quoting.unquoted, err}
	}
	return err
}

// unquotedError is err printed as text, which quotes none of the broker's answer that err quotes.
type unquotedError struct {
	text string
	err  error
}

func (e *unquotedError) Error() string { return e.text }
func (e *unquotedError) Unwrap() error { return e.err }

func (c *Client) placeholder(ctx context.Context) (*AirlockGrant, error) {
	if _, outage := c.outageLeft(c.now()); outage != nil {
		return nil, outage
	}
	subject, subjectType, err := c.subject.Token(ctx)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"grant_type":           {GrantTypeTokenExchange},
		"client_id":            {oauthwire.ExchangeClientID},
		"subject_token":        {subject},
		"subject_token_type":   {subjectType},
		"requested_token_type": {oauthwire.TokenTypeProxyPlaceholder},
	}
	if c.noLauncherCredential {
		form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	}
	body, shown, err := c.send(ctx, form)
	if err != nil {
		return nil, err
	}
	var answer placeholderAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, notJSON(shown, err)
	}
	seconds, secondsErr := answer.ExpiresIn.Int64()
	const maxProxyPasswordBytes = 57 - len(cipheraddr.AirlockProxyUser) - 1
	switch {
	case answer.IssuedTokenType != oauthwire.TokenTypeProxyPlaceholder:
		return nil, fmt.Errorf("the broker at %s answered an issued_token_type other than the proxy placeholder's; its value is not printed", shown)
	case answer.AccessToken == "" || answer.GrantID == "" || answer.Proxy == nil ||
		answer.Proxy.Names[oauthwire.AirlockResultsName].Value != answer.AccessToken:
		return nil, fmt.Errorf("the broker at %s answered no placeholder of a result grant with its proxy release", shown)
	case answer.Proxy.ProxyPassword != answer.AccessToken &&
		(len(answer.Proxy.ProxyPassword) < 22 || len(answer.Proxy.ProxyPassword) > maxProxyPasswordBytes ||
			strings.Trim(answer.Proxy.ProxyPassword, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != ""):
		return nil, fmt.Errorf("the broker at %s answered an invalid proxy_password", shown)
	case secondsErr != nil || seconds <= 0:
		return nil, fmt.Errorf("the broker at %s answered no usable expires_in; its value is not printed", shown)
	case !cipheraddr.WholePlaceholder(answer.AccessToken, resultsPrefix):
		return nil, ErrPlaceholderForm
	}
	var attrs []any
	if id := credentialIDForLog(answer.GrantID, answer.AccessToken); id != "" && id != answer.Proxy.ProxyPassword {
		attrs = append(attrs, "grant", id)
	}
	c.logf(ctx, "traded a workflow run's identity for a proxy placeholder", attrs...)
	return &AirlockGrant{Placeholder: answer.AccessToken, GrantID: answer.GrantID, ExpiresAt: c.now().Add(time.Duration(seconds) * time.Second), Release: *answer.Proxy}, nil
}

func (c *Client) read(shown string, answer tokenAnswer) (*Token, error) {
	switch {
	case answer.AccessToken == "":
		return nil, fmt.Errorf("the broker at %s answered no access token", shown)
	case !strings.EqualFold(answer.TokenType, "DPoP"):
		return nil, fmt.Errorf("the broker at %s answered a token_type that is not DPoP, and this grant mints DPoP-bound tokens alone", shown)
	case answer.RefreshToken != "":
		return nil, fmt.Errorf("the broker at %s answered a refresh token (refresh_token), which this grant never issues; a renewal trades a fresh identity token instead", shown)
	}
	var expiry json.Number
	decodeErr := json.Unmarshal(answer.ExpiresIn, &expiry)
	seconds, err := expiry.Int64()
	if decodeErr != nil || err != nil || seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
		return nil, fmt.Errorf("the broker at %s answered no usable expires_in (a positive number of seconds)", shown)
	}
	now := c.now()
	token := &Token{
		AccessToken:  answer.AccessToken,
		TokenType:    answer.TokenType,
		Expiry:       now.Add(time.Duration(seconds) * time.Second),
		CredentialID: answer.CredentialID,
		Scope:        answer.Scope,
		Path:         answer.Path,
		PathPlace:    answer.PathPlace,
		PathProblem:  answer.PathProblem,
		ListDiffers:  answer.ListDiffers,
		authority:    answer.Authority,
	}
	if answer.CredentialExpiresAt != "" {
		expires, err := time.Parse(time.RFC3339, answer.CredentialExpiresAt)
		if err != nil {
			return nil, fmt.Errorf("the broker at %s answered a %s that is no RFC 3339 time", shown, oauthwire.ExtraCredentialExpiresAt)
		}
		token.CredentialExpiresAt = expires.UTC()
	}
	if request := answer.ApproveRequest; request != nil {
		switch request.State {
		case oauthwire.ApproveRequestPending, oauthwire.ApproveRequestApproved,
			oauthwire.ApproveRequestRefused, oauthwire.ApproveRequestExpired:
		default:
			return nil, fmt.Errorf("the broker at %s answered an invalid %s.state", shown, oauthwire.ExtraApproveRequest)
		}
		parsed := &ApproveRequest{State: request.State, Code: request.Code, VerificationURI: request.VerificationURI}
		if request.ExpiresAt != nil {
			var value string
			var expires time.Time
			err := json.Unmarshal(request.ExpiresAt, &value)
			if err == nil {
				expires, err = time.Parse(time.RFC3339, value)
			}
			if err != nil {
				return nil, fmt.Errorf("the broker at %s answered a %s.expires_at that is no RFC 3339 time", shown, oauthwire.ExtraApproveRequest)
			}
			parsed.ExpiresAt = expires.UTC()
		}
		token.ApproveRequest = parsed
	}
	token.renewsAt = c.renewalAt(token, now)
	return token, nil
}
