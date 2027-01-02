package natscallout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/program"
)

// Programs lets programs that follow topics sign in (package program). It lists no program and gives none a right:
// GoogleProjects says which projects of Google Cloud are ours, and AgentAccounts shuts accounts out. An account of
// Kubernetes signs in so from each cluster whose tokens the auth service takes for NATS. An account of Google does
// from GoogleProjects alone, since Google signs a token for an account of anybody's project. A role of AWS does not.
//
// AgentAccounts are the accounts that agents' pods run as, with those of Google that such a pod gets a token
// for. None of them signs in so: each agent of such a pod could, and would read and confirm the mail of one
// program. The service does not start without one, nor with one that it cannot read, since a deployment that
// forgot or misspelled them would let every agent's pod in. Nor does it start without Deps.Ended and Deps.Label.
type Programs struct {
	GoogleProjects []string
	AgentAccounts  []identity.Account
}

func (p *Programs) check(deps Deps) error {
	if p == nil {
		return nil
	}
	if len(p.AgentAccounts) == 0 {
		return errors.New("natscallout: programs may sign in, and no account is named that agents' pods run as: name them, or each agent's pod could sign in as a program")
	}
	for _, account := range p.AgentAccounts {
		if !isReadable(account) {
			return fmt.Errorf("natscallout: programs may sign in, and the account %q of kind %q, named as one that agents' pods run as, is no service account of Kubernetes or of a Google Cloud project: no pod would match it, and its agents could sign in as a program", account.Address, account.Kind)
		}
	}
	for _, project := range p.GoogleProjects {
		if !google.IsProjectID(project) {
			return fmt.Errorf("natscallout: programs may sign in from the Google Cloud project %q, which is no project id", project)
		}
	}
	if deps.Ended == nil || deps.Label == nil {
		return errors.New("natscallout: programs may sign in, and the service cannot read both which pods have ended and the key of the labels: a program whose pod has ended could sign in, and nobody could end its connection")
	}
	return nil
}

// isReadable reports whether a checked token can be of account. It takes an account that several programs can
// run as too, since agents' pods can.
func isReadable(account identity.Account) bool {
	_, err := program.Name(google.DefaultIssuer, account.Address)
	if err != nil && !errors.Is(err, program.ErrSharedAccount) {
		return false
	}
	if strings.HasPrefix(account.Address, oauthwire.AccountSubjectPrefix) {
		return boot.IsPodKind(account.Kind)
	}
	return account.Kind == google.Kind
}

const programNamePrefix = credentialProgram + "/"

// longestProgramAccount has the longest namespace and the longest name that Kubernetes takes, so no program's name
// is longer than its.
var longestProgramAccount = oauthwire.AccountSubjectPrefix + strings.Repeat("n", 63) + ":" + strings.Repeat("a", 253)

func decideProgram(ctx context.Context, deps Deps, req Request, layout natslayout.Layout) (Decision, error) {
	if deps.programs == nil {
		return Decision{}, refuse(labelNoCredential, "no credential this hub admits")
	}
	if layout.Step != natslayout.StepNative && layout.Step != natslayout.StepNone {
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
	decision, placed, err := programDecision(name, deps.recorded(name), layout)
	if err != nil {
		return Decision{}, err
	}
	if !placed {
		return Decision{}, noAccount(natslayout.Occupant{Kind: natslayout.KindProgram, User: req.User})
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

func (d Deps) recorded(name string) natsgrant.ProgramRights {
	if d.records == nil {
		return natsgrant.ProgramRights{}
	}
	return d.records().Program(name)
}

func programDecision(name string, recorded natsgrant.ProgramRights, layout natslayout.Layout) (decision Decision, placed bool, err error) {
	var onTheLog []string
	if layout.Step == natslayout.StepNone {
		onTheLog = recorded.PublishEntries(name)
	}
	if layout.Step != natslayout.StepNative && len(onTheLog) == 0 {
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
	grant.Publish = append(grant.Publish, onTheLog...)
	account, placed := placeOf(layout, natslayout.Occupant{Kind: natslayout.KindProgram})
	return Decision{Name: programNamePrefix + name, Grant: grant, Drawn: true, Account: account}, placed, nil
}
