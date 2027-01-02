package natscallout

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/program"
)

// Programs says which service accounts sign in as programs that follow topics (package program). An account of
// Kubernetes does from each cluster whose tokens the auth service takes for NATS. An account of Google does
// from GoogleProjects alone, since Google signs a token for an account of anybody's project.
//
// AgentAccounts are the accounts that agents' pods run as, with those of Google that such a pod gets a token
// for. None of them signs in so: each agent of such a pod could, and would read and confirm the mail of one
// program. The service does not start without one, since a deployment that forgot them would let every agent's
// pod in.
type Programs struct {
	GoogleProjects []string
	AgentAccounts  []identity.Account
}

func (p *Programs) check() error {
	if p != nil && len(p.AgentAccounts) == 0 {
		return errors.New("natscallout: programs may sign in, and no account is named that agents' pods run as: name them, or each agent's pod could sign in as a program")
	}
	return nil
}

const programNamePrefix = credentialProgram + "/"

// measuredAccount has the longest namespace and the longest name that Kubernetes takes, so no program's name
// is longer than its.
var measuredAccount = oauthwire.AccountSubjectPrefix + strings.Repeat("n", 63) + ":" + strings.Repeat("a", 253)

func decideProgram(ctx context.Context, deps Deps, req Request, layout natslayout.Layout) (Decision, error) {
	if deps.programs == nil {
		return Decision{}, refuse(labelNoCredential, "no credential this hub admits")
	}
	if layout.Step != natslayout.StepNative {
		return Decision{}, noAccount(natslayout.Occupant{Kind: natslayout.KindProgram, User: req.User})
	}
	caller, err := platformCaller(ctx, deps, req)
	if err != nil {
		return Decision{}, err
	}
	name, err := deps.programs.name(req.Password, caller.Account)
	if err != nil {
		return Decision{}, err
	}
	ended, unread := serviceEnded(ctx, deps, caller)
	if ended {
		return Decision{}, refuse(labelServiceEnded, serviceEndedReason)
	}
	if unread != nil {
		return Decision{}, refuse(labelLoginDatabase, endUnreadReason).because(unread)
	}
	labels, err := deps.labels(serviceRecords(caller.Account.Address, caller.Pod)...)
	if err != nil {
		return Decision{}, err
	}
	decision, _, err := programDecision(name, layout)
	if err != nil {
		return Decision{}, err
	}
	decision.Expires, decision.Labels = caller.Expiry, labels
	if longest := req.Received.Add(natsgrant.MailLoginLife); decision.Expires.After(longest) {
		decision.Expires = longest
	}
	return outsideTheHold(ctx, deps, decision)
}

// name is the name of the program whose checked token is token, of account. It reads the token's own issuer,
// since a caller's Issuer is the name that the settings give a cluster, and the program knows its token alone.
func (p Programs) name(token string, account identity.Account) (string, error) {
	issuer, err := oidc.UnverifiedIssuer(token)
	if err != nil {
		return "", refuse(labelServiceToken, "service token not verified").because(err)
	}
	refused := func(reason string) *Refusal {
		return refuse(labelProgram, "program not admitted: "+account.Address+" "+reason)
	}
	name, err := program.Name(issuer, account.Address)
	switch {
	case slices.Contains(p.AgentAccounts, account):
		return "", refused("is the account of agents' pods")
	case errors.Is(err, program.ErrSharedAccount):
		return "", refused("is an account that several programs can run as")
	case err != nil:
		return "", refused("names no program").because(err)
	case !boot.IsPodKind(account.Kind) && !p.takesProjectOf(account.Address):
		return "", refused("is of no Google Cloud project that this hub lets programs in from")
	}
	return name, nil
}

func (p Programs) takesProjectOf(address string) bool {
	return slices.ContainsFunc(p.GoogleProjects, func(project string) bool {
		return strings.HasSuffix(address, "@"+project+".iam.gserviceaccount.com")
	})
}

func programDecision(name string, layout natslayout.Layout) (decision Decision, placed bool, err error) {
	if layout.Step != natslayout.StepNative {
		return Decision{}, false, nil
	}
	rights := program.Rights(name)
	contextID, err := rights.ContextID(name)
	if err != nil {
		return Decision{}, false, err
	}
	grant, err := natsgrant.Program(name, contextID)
	if err != nil {
		return Decision{}, false, err
	}
	account, placed := placeOf(layout, natslayout.Occupant{Kind: natslayout.KindProgram})
	return Decision{Name: programNamePrefix + name, Grant: grant, Drawn: true, Account: account}, placed, nil
}
