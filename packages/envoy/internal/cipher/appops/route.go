package appops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// RequestDecisionWriter queues one decision for the batch that writes it to
// github_request_decisions. requests.RequestDecisionWriter satisfies it, and never blocks: a full
// queue drops the record rather than hold up the operation.
type RequestDecisionWriter interface {
	Record(rec ghrequest.Record)
}

// Decision decides one App operation on a binding profile. The zero Route decides with
// ghrequest.DecideAppOperation; a test gives its own to count what the route asks, or to put
// another check in Cedar's place.
type Decision func(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) ghrequest.Outcome

// Route is what POST /v1/github/app-operations decides, records and signs with: the live policy,
// whose head it reads for each decision and again before the request leaves, the writer each
// decision is recorded on, and the executor that signs the operation as the binding's App and sends
// it.
type Route struct {
	Policy    *policy.Current
	Decisions RequestDecisionWriter
	Executor  *Executor
	Decide    Decision
	// Legacy is what the deployment's settings still say, which decides an operation only while
	// the served set is unconverted (unconverted.go).
	Legacy Legacy
}

// RecordRoute is the route column of an App-operation decision.
const RecordRoute = "app-operation"

// recordHost is the host of every App operation: each one goes to GitHub's API, and none names a
// host of its own, so the record carries the host the decision was made about.
const recordHost = "api.github.com"

// reasonNone is the decision's reason where no permit of the kind admits the operation, and the
// reason a caller no binding profile names is refused by: no policy decided it, so none is named.
// It is ghrequest's own spelling, which a refusal body carries verbatim.
const reasonNone = "none"

// bindingSuffix separates a binding profile's credential from the caller the conversion made it
// for: one row named <credential>.app-operations.<caller> for each BROKER_GITHUB_APP_OPERATIONS
// entry, and only such a row carries a BindingAppID.
const bindingSuffix = ".app-operations."

// BindingProfile is caller's binding profile in snap: the one profile row that carries a
// BindingAppID and whose name ends in the caller's own suffix. A caller with no such row is a
// caller the conversion bound to no App, whose operations no app-operation permit can name, since
// every such permit's resource is a binding profile.
func BindingProfile(snap *cedarpolicy.Snapshot, caller string) (policyrev.ProfileRow, bool) {
	if snap == nil || caller == "" {
		return policyrev.ProfileRow{}, false
	}
	for _, row := range snap.Rows().Profiles {
		if row.BindingAppID != "" && strings.HasSuffix(row.Name, bindingSuffix+caller) {
			return row, true
		}
	}
	return policyrev.ProfileRow{}, false
}

// errPolicyMoved is an operation stopped just before it was sent, since the committed policy had
// moved past the one it was decided and signed under.
var errPolicyMoved = fmt.Errorf("%w: it moved while the App operation was signed", policy.ErrPolicyStale)

// Do decides call on caller's binding profile, records the decision, and signs and sends the
// operation as that binding's App. workload is the caller's verified account as
// BROKER_API_ACCOUNTS writes it, which is the Workload a converted app-operation permit names.
//
// An operation is a call to GitHub and no transaction of the broker's, so no lock can hold the
// policy still for it. It is decided under the committed revision itself
// (policy.Current.AtHeadRevision), and the head is read again once the request is signed and its
// connection open, immediately before it is sent (secrets.AppRequest.Check). A policy that moved by
// then sends nothing, and the operation is decided again from its first read, a bounded number of
// times under one policy at one committed revision (policy.Tries) and afresh under each later one: a
// revision is somebody's change, so the tries still end. Each decision is recorded under its own
// revision, and errPolicyMoved is the answer once they are spent. One that GitHub acted on is never
// sent again for the policy's sake.
//
// It answers the decision's *ghrequest.Refusal where policy refuses, and the executor's own error
// where signing or GitHub fails; the route turns each into its refusal. A caller no binding
// profile names, and a broker whose policy holds no Cedar rows at all, are refused the same way a
// profile no permit names is: no policy admits the operation, and none is named. A route that
// holds no policy to decide by has no conversion either, so it answers as one that binds no App
// (ErrUnbound).
func (rt *Route) Do(ctx context.Context, caller, workload string, call Call) (Answer, error) {
	if rt == nil || rt.Policy == nil {
		return Answer{}, ErrUnbound
	}
	ctx = policy.OneCatchUp(ctx)
	var tries policy.Tries
	var revision int64
	for {
		set, err := rt.Policy.AtHeadRevision(ctx)
		if err != nil {
			return Answer{}, err
		}
		if set.Head.Revision != revision {
			tries, revision = policy.Tries{}, set.Head.Revision
		}
		if !tries.Under(set) {
			return Answer{}, errPolicyMoved
		}
		call.Request.Check = func(ctx context.Context) error {
			holds, err := rt.Policy.HoldsRevision(ctx, set.Head)
			if err == nil && !holds {
				err = errPolicyMoved
			}
			return err
		}
		// Only Check answers errPolicyMoved, and its error keeps the request from being written, so
		// an operation that goes round again has sent nothing GitHub acted on.
		answer, err := rt.under(ctx, set, caller, workload, call)
		if !errors.Is(err, errPolicyMoved) {
			return answer, err
		}
	}
}

// under is one decision of Do under set, and the call it allows.
func (rt *Route) under(ctx context.Context, set *policy.Set, caller, workload string, call Call) (Answer, error) {
	// One set decides which rule answers, and it is the committed head's: a conversion that commits
	// between two reads cannot mix the settings with the rows.
	//
	// The head is read before a conversion too, where the release before this one answered from the
	// set it last published. The settings are this process's own, and a head of another generation
	// or configuration may have taken away what they still allow, so a process that cannot use the
	// head refuses (policy.ErrPolicyStale), and so does one that cannot read it
	// (policy.ErrHeadUnread). A deployment that never converts is held to the same.
	if set.Unconverted() {
		return rt.unconverted(ctx, set, caller, workload, call)
	}
	snap, _ := set.Policies().(*cedarpolicy.Snapshot)
	if snap == nil {
		return Answer{}, &ghrequest.Refusal{Reason: reasonNone}
	}
	profile, _ := BindingProfile(snap, caller)
	decide := rt.Decide
	if decide == nil {
		decide = ghrequest.DecideAppOperation
	}
	out := decide(snap, policy.Requester{Holder: workload}, set.Groups(), profile.Name, call.Operation, call.Repository)
	rt.write(workload, profile.Name, call, out)
	if !out.Allowed {
		return Answer{}, out.Refusal
	}
	secretType, storeSource, served := set.CredentialSource(profile.Credential)
	if !served {
		return Answer{}, fmt.Errorf("%w: %s", ErrSourceUnserved, profile.Credential)
	}
	source := Source{Credential: profile.Credential, Type: secretType, Store: set.Store(), StoreSource: storeSource, AppID: profile.BindingAppID}
	return rt.Executor.Do(ctx, caller, source, call)
}

// UndecidedMessage is logged for an App operation Cedar could not be asked about, with why. The
// caller is answered the refusal alone, and the record holds its reason, so this line is the only
// place that says what failed.
const UndecidedMessage = "broker: Cedar could not decide a GitHub App operation"

// write records the decision in the form of an App operation: the operation's name as the method,
// its fixed GitHub path and the repository it named where it names one, and no path and no
// repository where it does not. An App operation carries no grant, so it records no lifetime,
// project or issue, and GitHub's permission table has no row for it, so it records no request
// type.
func (rt *Route) write(workload, profile string, call Call, out ghrequest.Outcome) {
	if out.Err != nil {
		slog.Error(UndecidedMessage, "workload", workload, "profile", profile, "operation", call.Operation, "revision", out.Revision, "error", out.Err)
	}
	if rt.Decisions == nil {
		return
	}
	rec := ghrequest.Record{
		Revision:  out.Revision,
		Route:     RecordRoute,
		Principal: workload,
		Profile:   profile,
		Kind:      policy.Automatic,
		Host:      recordHost,
		Method:    RecordRoute + ":" + call.Operation,
		Allowed:   out.Allowed,
		Policies:  out.Policies,
	}
	if call.Repository != "" {
		rec.Repositories = []string{strings.ToLower(call.Repository)}
		rec.Path = call.Request.Path
	}
	if out.Refusal != nil {
		rec.Reason, rec.Policies = out.Refusal.Reason, out.Refusal.Policies
	}
	rt.Decisions.Record(rec)
}
