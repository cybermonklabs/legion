package natscallout

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/program"
)

const answerLimit = 838_860

const unencodable = math.MaxInt

const measuredSession = "00000000-0000-7000-8000-000000000000"

var measuredContext = strings.Repeat("0", sha256.Size*2)

// A label is as long whatever its record's id is, so any id measures it. Two equal records get one label,
// so an account that is measured beside a service's name has an id of its own.
const (
	measuredID      = "measured"
	measuredAccount = "measured-account"
)

var measuredLogin = oauthwire.Introspection{Service: measuredID, Records: oauthwire.TokenRecords{
	Request: measuredID, Credential: measuredID, SignIn: measuredID, Registration: measuredID, Account: measuredAccount,
}}

type answerSubject struct {
	kind, user string
	path       sessionpath.Path
	phase      natsgrant.OperatorPhase
	step       natslayout.Step
}

func (s answerSubject) String() string {
	var details []string
	if s.path != "" {
		details = append(details, "path "+string(s.path))
	}
	if s.user != "" {
		details = append(details, "user "+s.user)
	}
	if s.phase != "" {
		details = append(details, "hold phase "+string(s.phase))
	}
	if s.step != natslayout.StepNone {
		details = append(details, "layout step "+string(s.step))
	}
	if len(details) == 0 {
		return "kind " + s.kind
	}
	return "kind " + s.kind + " (" + strings.Join(details, ", ") + ")"
}

type answerSize struct {
	subject answerSubject
	bytes   int
}

func checkAnswerSize(settings Settings, deps Deps, level int, issuer, xkey nkeys.KeyPair, account string) error {
	sizes, err := answerSizes(settings, deps, level, issuer, xkey, account)
	if err != nil {
		return err
	}
	largest := slices.MaxFunc(sizes, func(a, b answerSize) int { return cmp.Compare(a.bytes, b.bytes) })
	if largest.bytes <= answerLimit {
		return nil
	}
	size := fmt.Sprintf("is %d bytes", largest.bytes)
	if largest.bytes == unencodable {
		size = "is over 1 MiB and cannot be encoded"
	}
	record := ""
	if deps.records != nil && (largest.subject.kind == credentialProgram || largest.subject.kind == natsgrant.KindDispatch) {
		record = ", or its program record"
	}
	return fmt.Errorf("natscallout: the sign-in answer to %s %s, and the limit is %d bytes; it holds the denies of %d projects and %d machine ids, so shorten BROKER_NATS_LEGION_PROJECTS or BROKER_NATS_LISTENER_MACHINE_IDS%s",
		largest.subject, size, answerLimit, len(settings.Protected.Projects()), len(settings.Protected.ListenerMachineIDs()), record)
}

// answerSizes makes its labels with a key of its own, since the service starts before the login's
// database has given it the real one. A label is as long whatever the key is.
func answerSizes(settings Settings, deps Deps, level int, issuer, xkey nkeys.KeyPair, account string) ([]answerSize, error) {
	deps = hubDeps(settings, deps)
	if deps.Label != nil {
		label, err := NewLabel(make([]byte, labelKeyBytes))
		if err != nil {
			return nil, err
		}
		deps.Label = func() (func(kind, id string) string, ReadResult) { return label, ReadOK }
	}
	req, serverXKey, err := throwawayRequest()
	if err != nil {
		return nil, err
	}
	admitted, err := longestDecisions(admittedClients(settings, deps, req.UserNkey), account)
	if err != nil {
		return nil, err
	}
	req.Received = deps.now()
	sizes := make([]answerSize, 0, len(admitted))
	for _, a := range admitted {
		a.decision.Expires = req.Received.Add(natsgrant.CalloutUserLife)
		user, refused := admit(account, settings.Protected, level, req, a.decision, nil, req.Received, nil)
		if refused != nil {
			return nil, fmt.Errorf("natscallout: the sign-in answer to %s cannot be measured: %w", a.subject, refused)
		}
		encoded, err := sign(issuer, req, user, nil)
		if errors.Is(err, jwt.ErrTokenTooLarge) {
			return append(sizes, answerSize{a.subject, unencodable}), nil
		}
		if err != nil {
			return nil, err
		}
		sealed, err := xkey.Seal([]byte(encoded), serverXKey)
		if err != nil {
			return nil, err
		}
		sizes = append(sizes, answerSize{a.subject, len(sealed)})
	}
	return sizes, nil
}

func throwawayRequest() (req Request, serverXKey string, err error) {
	for _, key := range []struct {
		create func() (nkeys.KeyPair, error)
		public *string
	}{
		{nkeys.CreateUser, &req.UserNkey},
		{nkeys.CreateServer, &req.ServerID},
		{nkeys.CreateCurveKeys, &serverXKey},
	} {
		pair, err := key.create()
		if err != nil {
			return Request{}, "", err
		}
		if *key.public, err = pair.PublicKey(); err != nil {
			return Request{}, "", err
		}
	}
	return req, serverXKey, nil
}

type admittedClient struct {
	subject answerSubject
	labels  []string
	decide  func(natslayout.Layout) (decision Decision, admitted bool, err error)
}

func admittedClients(settings Settings, deps Deps, userKey string) []admittedClient {
	labels := func(records ...record) []string {
		longest, _ := deps.labelsWhereRead(records...)
		return longest
	}
	session := labels(sessionRecords(measuredLogin, measuredID)...)
	clients := []admittedClient{{answerSubject{kind: credentialSession}, session, func(layout natslayout.Layout) (Decision, bool, error) {
		decision, err := sessionDecision(measuredSession, layout)
		if err != nil {
			return Decision{}, false, err
		}
		sends, err := natsgrant.RoleSession(measuredSession, measuredContext)
		decision.Grant = joined(decision.Grant, sends)
		return decision, true, err
	}}}
	if deps.NativeGrant != nil {
		native := labels(append(sessionRecords(measuredLogin, measuredID), record{"list", measuredID})...)
		clients = append(clients, admittedClient{answerSubject{kind: credentialSession, path: sessionpath.Native}, native, func(layout natslayout.Layout) (Decision, bool, error) {
			decision, err := sessionDecision(measuredSession, layout)
			if err != nil {
				return Decision{}, false, err
			}
			if decision.Account == natslayout.ClientsAccount {
				return Decision{}, false, nil
			}
			decision.Grant, err = deps.NativeGrant(measuredSession, measuredContext)
			return decision, true, err
		}})
	}
	if deps.ClickHouseIssuer != "" {
		clients = append(clients, admittedClient{answerSubject{kind: credentialClickHouse}, labels(clickHouseRecord), func(layout natslayout.Layout) (Decision, bool, error) {
			decision, placed := clickHouseDecision(userKey, layout)
			return decision, placed, nil
		}})
	}
	if settings.Programs != nil {
		longest := labels(serviceRecords(measuredID, measuredID)...)
		clients = append(clients, admittedClient{answerSubject{kind: credentialProgram}, longest, func(layout natslayout.Layout) (Decision, bool, error) {
			name, err := program.Name(measuredID, longestProgramAccount)
			if err != nil {
				return Decision{}, false, err
			}
			return programDecision(name, natsgrant.ProgramRights{}, layout)
		}})
		if deps.records != nil {
			for _, name := range deps.records().Programs() {
				clients = append(clients, admittedClient{answerSubject{kind: credentialProgram, user: name}, longest, func(layout natslayout.Layout) (Decision, bool, error) {
					return programDecision(name, deps.recorded(name), layout)
				}})
			}
		}
	}
	for _, entry := range settings.Services {
		service := labels(serviceRecords(entry.Account.Address, measuredID)...)
		if entry.Kind != config.NATSOperator {
			if grant, admitted := longestGrant(deps, entry); admitted {
				for _, user := range entry.Users() {
					subject := answerSubject{kind: string(entry.Kind)}
					if user != entry.User() {
						subject.user = user
					}
					clients = append(clients, admittedClient{subject, service, func(layout natslayout.Layout) (Decision, bool, error) {
						decision, placed := serviceDecision(entry, user, grant, layout)
						return decision, placed, nil
					}})
				}
			}
			continue
		}
		if _, err := scopeGrant(entry, natsgrant.Permissions{}); err != nil {
			continue
		}
		for _, user := range entry.Users() {
			for _, phase := range natsgrant.OperatorPhases() {
				clients = append(clients, admittedClient{answerSubject{kind: string(entry.Kind), user: user, phase: phase}, service, func(layout natslayout.Layout) (Decision, bool, error) {
					return operatorDecision(entry, user, layout, phase)
				}})
			}
		}
	}
	return clients
}

// longestGrant is the longest grant that the service gives entry's client, and false where it admits
// none. A daemon's projects do not depend on which of its issuers signed its token.
func longestGrant(deps Deps, entry config.NATSService) (grant natsgrant.Permissions, admitted bool) {
	issuers := entry.Issuers
	if len(issuers) == 0 {
		issuers = []string{""}
	}
	for _, issuer := range issuers {
		if grant, err := entryGrant(deps, entry, issuer); err == nil {
			return grant, true
		}
	}
	return natsgrant.Permissions{}, false
}

type clientDecision struct {
	subject  answerSubject
	decision Decision
}

func longestDecisions(clients []admittedClient, account string) ([]clientDecision, error) {
	declared, err := stepLayouts()
	if err != nil {
		return nil, err
	}
	layouts := []natslayout.Layout{{}}
	for _, step := range carriedSteps {
		layouts = append(layouts, declared[step])
	}
	var longest []clientDecision
	for _, client := range clients {
		first := len(longest)
		for _, layout := range layouts {
			decision, admitted, err := client.decide(layout)
			if err != nil {
				return nil, err
			}
			if !admitted {
				continue
			}
			decision.Account, decision.Labels = cmp.Or(decision.Account, account), client.labels
			client.subject.step = layout.Step
			same := slices.IndexFunc(longest[first:], func(kept clientDecision) bool {
				kept.decision.Account = decision.Account
				return reflect.DeepEqual(kept.decision, decision)
			})
			switch {
			case same < 0:
				longest = append(longest, clientDecision{client.subject, decision})
			case len(decision.Account) > len(longest[first+same].decision.Account):
				longest[first+same] = clientDecision{client.subject, decision}
			}
		}
	}
	return longest, nil
}
