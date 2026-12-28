package policygate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const appOperationsRoute = "app-operations"

// inRepositories is the pattern check the App-operations route made before the policy store
// decided it: a repository matches owner/name exactly, or owner/*. The gate's old side keeps it,
// since that is the answer it compares the converted decision against.
func inRepositories(patterns []string, repository string) bool {
	owner, _, _ := strings.Cut(repository, "/")
	for _, pattern := range patterns {
		if strings.EqualFold(pattern, repository) || strings.EqualFold(pattern, owner+"/*") {
			return true
		}
	}
	return false
}

// apiAccountsSetting names the accounts the App-operations route authenticates a caller as.
const apiAccountsSetting = "BROKER_API_ACCOUNTS"

// appOperationCallerKinds says, of each principal kind the converter can write (principalKinds),
// whether an App-operation caller can be one. POST /v1/github/app-operations takes account
// authentication (api/routes_table.go, accountScopedAuth): the route looks the account the
// caller's identity token proved up in BROKER_API_ACCOUNTS and refuses an account no entry names,
// 403 ACCOUNT_NOT_LISTED (api/server.go, accountCaller), before the handler reads the body,
// checks the caller's operation table or looks its binding up (api/handlers_app_operations.go,
// appOperation); a credential that is no account identity token at all, a person's session among
// them, is refused before that, 401 ACCOUNT_TOKEN_INVALID. An account is a ServiceAccount subject
// or a Google service account and nothing else (config.ParseAccount), the conversion writes it as
// a Workload principal (cedarconvert/appops.go), and the schema admits that kind alone for
// app-operation, which is why a request of this action is given no Person and no Service parent
// (cedarpolicy/entities.go).
//
// So a caller is a workload. A service does call this route, as the account it runs as, and that
// account is a workload here: what no caller can be is a Service principal, a service's own name,
// as no caller can be a Person principal, a person's login. Neither is an account of either form,
// so the route's admission refuses a caller of either kind before any policy, and appOutsiders
// compares no case of them rather than asking a decision about a Workload of a spelling no caller
// can hold.
var appOperationCallerKinds = map[string]bool{"Person": false, "Service": false, "Workload": true}

// appOutsiderAccounts are the accounts the outsider workloads take: one of each form an identity
// provider of this build reads (boot.AccountForms), because the form is what this route's caller
// lookup reads. This is not the spec's "a workload of each rule": that phrase is the Decisions
// gate's, for its own trust rules, and several trust rules can write one form, so one account per
// form is the narrower thing this route can hold a caller to. appOutsiders compares what these
// parse to against boot.AccountForms, so a form no account here covers blocks the gate.
var appOutsiderAccounts = []string{
	"system:serviceaccount:policy-gate-outsider:policy-gate-outsider",
	"google:policy-gate-outsider@policy-gate-outsider.iam.gserviceaccount.com",
}

// operationPrincipal is a caller the route's cases are compared for: an account
// BROKER_API_ACCOUNTS names, or a principal just outside the route, which carries its kind.
type operationPrincipal struct {
	account   string           // the spelling the route's caller lookup keys on
	requester policy.Requester // the principal as a decision reads it
	kind      string           // an outsider's kind (principalKinds); empty for a listed account
}

type operationCase struct {
	test           Case
	accountIsBound bool
	patterns       []string
	body           wire.AppOperationRequest
	principal      operationPrincipal
}

// accountNotListed is the refusal the route gives a caller BROKER_API_ACCOUNTS does not name,
// written where authenticate looks the proved account up and before the handler runs. The
// conversion moves no step before that lookup, so it is what an outsider principal gets from both
// sides, whatever a binding profile would have said had it been reached.
func accountNotListed() routeAnswer { return routeRefusal(403, "ACCOUNT_NOT_LISTED", "") }

func outsiderVariant(kind string) string { return "outside-" + strings.ToLower(kind) }

// appOutsiders builds the principals just outside the route, for the kind a caller can be: one
// account of each form the account parser of this build reads. Each must be an account that
// parser reads, so that no account a caller could never hold stands in a comparison.
//
// A kind no caller can be gets no principal and no case here, and is named in the report instead
// (Report.AppOperationKindsNotCompared). Its principal would reach a decision only as a Workload
// of a spelling no caller can hold (cedarpolicy/entities.go), which would be an invented
// principal rather than a refusal of today's; the route's admission refuses a caller of that kind
// first, which is where a test drives it. The gate still holds the finding to the serving path:
// every spelling of such a kind must be one the account parser refuses, so a route that had begun
// to admit the kind is reported here. A kind appOperationCallerKinds declares neither way, a kind
// no outsider can be named for, and an account form no outsider covers are populations this run
// is missing: named, never invented.
func appOutsiders(in Inputs, rows policyrev.Rows, known map[string]bool, report *Report) []operationPrincipal {
	people, services, workloads := principalPopulations(in, rows)
	names := gateOutsiders(people, services, workloads)
	forms := map[string]bool{}
	var out []operationPrincipal
	for _, kind := range principalKinds {
		callable, declared := appOperationCallerKinds[kind]
		switch {
		case !declared:
			report.missingPopulation("whether an App-operation caller can be of kind " + kind + ", so the " + appOperationsRoute + " route compares no principal of it")
		case callable:
			for _, form := range appOutsiderAccounts {
				account := freshProbeName(form, func(name string) bool { return known[name] })
				parsed, err := config.ParseAccount(apiAccountsSetting, account, account)
				if err != nil {
					// The form belongs to a provider this build may not hold; the coverage of
					// boot.AccountForms below decides whether that leaves a form out.
					continue
				}
				forms[string(parsed.Kind)] = true
				out = append(out, operationPrincipal{account: account, requester: policyPrincipal{kind: kind, name: account}.requester(), kind: kind})
			}
		case names[kind] == "":
			report.missingPopulation("a spelling of kind " + kind + " to hold the " + appOperationsRoute + " route's caller lookup to")
		default:
			report.AppOperationKindsNotCompared = append(report.AppOperationKindsNotCompared, kind)
			for _, spelling := range appOutsiderSpellings(kind, names[kind]) {
				if _, err := config.ParseAccount(apiAccountsSetting, spelling, spelling); err != nil {
					continue
				}
				report.Differences = append(report.Differences, Difference{Gate: appOperationsRoute,
					Case:   Case{Principal: spelling, Variant: outsiderVariant(kind)},
					Before: "no account of this route, refused where it looks its caller up",
					After:  "an account " + apiAccountsSetting + " can name, so a caller can be of this kind and this gate compares none"})
			}
		}
	}
	if accountForms := boot.AccountForms(); len(forms) != len(accountForms) {
		report.missingPopulation(fmt.Sprintf("outsider workloads of %d of the %d account forms this broker reads", len(forms), len(accountForms)))
	}
	report.Sources["app-operations outsider forms"] = Count(len(forms))
	return out
}

// appOutsiderSpellings are the spellings a principal of kind, named name, could present to this
// route's caller lookup: its own name, that name written as a Google account, and the holder a
// decision would read it as.
func appOutsiderSpellings(kind, name string) []string {
	return []string{name, "google:" + name, policyPrincipal{kind: kind, name: name}.requester().Holder}
}

func compareAppOperations(ctx context.Context, in Inputs, snap *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	rows := snap.Rows()
	profiles, appIDs := convertedRequestProfiles(rows)
	unconfiguredBindings(in, profiles, appIDs, report)
	if len(in.Legacy.AppOperations) == 0 {
		return nil
	}
	omitted := expectedOmissions(in, snap)
	known := map[string]bool{}
	for _, names := range in.APIAccounts {
		for _, account := range names {
			known[account] = true
		}
	}
	outsiders := appOutsiders(in, rows, known, report)
	kindCases := map[string]int{}
	askedPolicy := false
	for _, caller := range slices.Sorted(maps.Keys(in.Legacy.AppOperations)) {
		binding := in.Legacy.AppOperations[caller]
		if in.controlCredential != "" && in.controlCredential != binding.Source {
			continue
		}
		profile := binding.Source + ".app-operations." + caller
		configuredBinding(in, binding, profile, profiles[profile], appIDs, omitted[binding.Source], report)
		bound := in.APIAccounts[caller]
		if len(bound) == 0 {
			report.missingPopulation("API accounts for App-operation binding " + profile)
		}
		principals := make([]operationPrincipal, 0, len(known)+len(outsiders))
		for _, account := range slices.Sorted(maps.Keys(known)) {
			principals = append(principals, operationPrincipal{account: account, requester: policy.Requester{Holder: account}})
		}
		principals = append(principals, outsiders...)
		cases := operationCases(in, binding.Source, profile, bound, principals)
		report.expect(appOperationsRoute, profile, len(cases))
		allowed := api.AppOperationsOf(caller)
		for _, candidate := range cases {
			if err := ctx.Err(); err != nil {
				return err
			}
			c := candidate.test
			// The legacy and converted paths share these checks before consulting policy.
			call, before, err := validateOperation(allowed, candidate.body)
			if err != nil {
				return fmt.Errorf("app operation %s: %w", c.Operation, err)
			}
			after := before
			row := profiles[profile]
			switch {
			case candidate.principal.kind != "":
				// The route refuses a caller no entry names where it looks the proved account up,
				// before it reads the body or asks any policy, and the conversion moves no step
				// before that lookup: that refusal is both sides' answer. What the converted
				// policy would have said is still asked, so an admission it gives a principal of
				// this kind, or a policy that decides nothing about one, is reported rather than
				// left behind the refusal that comes first.
				before, after = accountNotListed(), accountNotListed()
				if row.BindingAppID == "" || call.Operation == "" {
					break
				}
				askedPolicy = true
				kindCases[candidate.principal.kind]++
				out := ghrequest.DecideAppOperation(snap, candidate.principal.requester, in.Groups, row.Name, call.Operation, call.Repository)
				if out.Allowed {
					after = convertedSigning(in, row, appIDs)
				} else if refusal := cedarRefusal("APP_REPOSITORY_NOT_PERMITTED", out); refusal.stage == stageUndecided {
					after = refusal
				}
			case before.status == 0:
				if !candidate.accountIsBound || call.Repository != "" && len(candidate.patterns) != 0 && !inRepositories(candidate.patterns, call.Repository) {
					before = routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none")
				} else {
					var actualID string
					if in.Served(binding.Source) {
						actualID = in.AppIDs[binding.Source]
					}
					before = signingAnswer(binding.Source, binding.AppID, actualID)
				}
				if row.BindingAppID == "" {
					after = routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none")
					if row.Name == "" && omitted[binding.Source] {
						// The conversion owes this credential no profile, so no policy was asked
						// here and this contradicts no legacy answer. configuredBinding still
						// compares a profile that exists, and report.go files the credential.
						after.stage = stageNotAsked
					}
				} else {
					askedPolicy = true
					out := ghrequest.DecideAppOperation(snap, candidate.principal.requester, in.Groups, row.Name, call.Operation, call.Repository)
					if out.Allowed {
						after = convertedSigning(in, row, appIDs)
					} else {
						after = cedarRefusal("APP_REPOSITORY_NOT_PERMITTED", out)
					}
				}
			}
			report.count(appOperationsRoute, profile)
			report.compare(appOperationsRoute, c, before, after, false)
		}
	}
	// Nonempty coverage, by construction, for the kind a caller can be: a kind appOutsiders built
	// a principal for and this route compared no case of is a kind nothing here refused, which a
	// census of cases cannot show, since a kind that contributes nothing lowers what the route
	// expects and what it counts alike. A kind no caller can be is named in the report instead,
	// as a kind this gate compares nothing of; it is not counted here and is never a pass.
	for _, kind := range principalKinds {
		if !appOperationCallerKinds[kind] {
			continue
		}
		report.Sources["app-operations outsiders/"+kind] = Count(kindCases[kind])
		if askedPolicy && kindCases[kind] == 0 {
			report.Differences = append(report.Differences, Difference{Gate: appOperationsRoute,
				Case:   Case{Principal: kind, Variant: outsiderVariant(kind)},
				Before: "an outsider principal of this kind refused, as today",
				After:  "no case compared",
			})
		}
	}
	if !askedPolicy {
		// App operations are configured and no binding profile was compared, so no outsider
		// principal was compared either and this run is evidence of nothing on this route.
		report.Unknown = append(report.Unknown, "App-operation cases for the configured bindings: none compared, so no outsider principal was compared either")
	}
	// The old unbound-caller response is intentionally not a policy difference.
	for _, caller := range slices.Sorted(maps.Keys(in.APIAccounts)) {
		if _, bound := in.Legacy.AppOperations[caller]; bound || in.controlCredential != "" {
			continue
		}
		for _, account := range in.APIAccounts[caller] {
			report.expect(appOperationsRoute, "", 1)
			report.count(appOperationsRoute, "")
			out := ghrequest.DecideAppOperation(snap, policy.Requester{Holder: account}, in.Groups, "", wire.AppOperationGetApp, "")
			if out.Allowed || out.Refusal == nil || out.Refusal.Reason != "none" {
				return fmt.Errorf("unbound caller %s did not get an unbound policy decision", caller)
			}
		}
	}
	return nil
}

// operationCases is every case of one App-operation binding: each principal asking each operation, and
// one the broker does not know, of each repository its own patterns or a bound peer's reach or miss.
func operationCases(in Inputs, credential, profile string, bound []string, principals []operationPrincipal) []operationCase {
	const unknownOperation = "policyGateUnknownOperation"
	operations := append(slices.Clone(appops.All), unknownOperation)
	var cases []operationCase
	for _, p := range principals {
		account := p.account
		patterns := in.Legacy.Repositories[account]
		for _, operation := range operations {
			variants := []repositoryCase{{}}
			if operation == wire.AppOperationGetRepositoryInstallation {
				variants = operationRepositories(patterns)
				for _, peer := range bound {
					if peer == account || len(in.Legacy.Repositories[peer]) == 0 {
						continue
					}
					for _, probe := range operationRepositories(in.Legacy.Repositories[peer]) {
						if probe.kind == "" && !slices.ContainsFunc(variants, func(c repositoryCase) bool { return c.repository == probe.repository }) {
							variants = append(variants, repositoryCase{probe.repository, "peer-account-repository"})
						}
					}
				}
			}
			for _, variant := range variants {
				owner, repo, _ := githubname.SplitEntry(variant.repository)
				c := Case{Principal: account, Credential: credential, Profile: profile, Operation: operation, Repository: variant.repository, Variant: variant.kind}
				isBound := slices.Contains(bound, account)
				switch {
				case p.kind != "":
					c.Variant = outsiderVariant(p.kind)
				case !isBound:
					c.Variant = "outside-account"
				}
				if operation == unknownOperation {
					c.Variant = "outside-operation"
				}
				cases = append(cases, operationCase{c, isBound, patterns, operationBody(operation, owner, repo), p})
			}
		}
	}
	return cases
}

// configuredBinding compares one App-operation mapping as data: the credential, the App ID the
// mapping declares, and the App ID that credential is. The third is a conversion input whose
// preservation is the point — a dropped one already fails the conversion, a changed one failed
// nothing until this check — and the gate's own controls mutate converted rows. It reads no
// policy, so a control's baseline and its faulted run hold the same rows and subtract them, and
// it is not a case: it adds nothing to the census, and Operation "binding" keeps it from
// standing in for one, which is the field sameControlDifference keys on.
//
// One row is conditioned, and only one: a credential that expectedOmissions names converts to a
// credential row with no App ID and no profile, so "configured but not converted" is the expected
// consequence there, and report.go files the credential itself, as Unknown or as an
// expected unserved refusal. Every other row still blocks for such a credential —
// an invented profile, a changed credential name, a changed declared ID — because each is data
// about what will sign the moment its value lands, which is why the mapping is compared even
// where no request could sign. A credential the gate could not bind (NotCompared) has no served
// ID to compare, so that field alone is left out of its rows.
//
// A mapping whose source changed reads here as no converted binding, and unconfiguredBindings
// reports the converted profile beside it. The two rows are the evidence of the change; which
// replaced which is the reader's to draw, since the profile name is the only key either side has.
func configuredBinding(in Inputs, binding config.AppOperationBinding, profile string, row policyrev.ProfileRow, appIDs map[string]string, omissionExpected bool, report *Report) {
	if _, owned := in.Unserved[row.Credential]; row.Name != "" && owned {
		// report.go reports this row as a profile present for an unserved App. One failure, one
		// row: it is not reported here as well.
		return
	}
	_, unbound := in.NotCompared[binding.Source]
	before := binding.Source + ":" + binding.AppID
	if !unbound {
		before += ":" + in.AppIDs[binding.Source]
	}
	after := "no converted binding"
	switch {
	case row.Name != "":
		after = row.Credential + ":" + row.BindingAppID
		if !unbound {
			after += ":" + appIDs[row.Credential]
		}
	case omissionExpected:
		return
	}
	if before != after {
		report.Differences = append(report.Differences, Difference{Gate: appOperationsRoute,
			Case: Case{Credential: binding.Source, Profile: profile, Operation: "binding"}, Before: before, After: after})
	}
}

// expectedOmissions names the credentials the conversion owes no App-operation profile: those
// report.go counts as credential-only, where the converted credential row is present with the
// App kind and no App ID. A credential whose row is missing altogether is not among them.
func expectedOmissions(in Inputs, snap *cedarpolicy.Snapshot) map[string]bool {
	if len(in.Unserved) == 0 {
		return nil
	}
	omitted := make(map[string]bool, len(in.Unserved))
	for _, row := range snap.Rows().Credentials {
		if isCredentialOnly(in, row) {
			omitted[row.Name] = true
		}
	}
	return omitted
}

// unconfiguredBindings reports each converted App-operation profile that no configured mapping
// names: a binding that exists only after conversion, the absent value of the same fact and as
// blocking as a changed one. It runs before the configured mappings, and before the return for a
// deployment that configures none, which is where a converted-only binding matters most, and it
// runs whatever any credential's state, since an invented binding on a credential with no App ID
// is the case no per-case comparison can see. An orphan has no configured source to filter a
// control run on, so it is filtered on the credential its own profile name carries, which is the
// credential that run compares.
func unconfiguredBindings(in Inputs, profiles map[string]policyrev.ProfileRow, appIDs map[string]string, report *Report) {
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		credential, caller, ok := strings.Cut(name, ".app-operations.")
		if !ok || in.controlCredential != "" && in.controlCredential != credential {
			continue
		}
		if binding, configured := in.Legacy.AppOperations[caller]; configured && binding.Source == credential {
			continue
		}
		row := profiles[name]
		if _, owned := in.Unserved[row.Credential]; owned {
			// report.go reports this row as a profile present for an unserved App.
			continue
		}
		after := row.Credential + ":" + row.BindingAppID
		if _, unbound := in.NotCompared[row.Credential]; !unbound {
			after += ":" + appIDs[row.Credential]
		}
		report.Differences = append(report.Differences, Difference{Gate: appOperationsRoute,
			Case: Case{Credential: credential, Profile: name, Operation: "binding"}, Before: "no configured mapping", After: after})
	}
}

// convertedSigning is who signs an operation that the converted policy admits: the App that row names,
// where the broker serves it.
func convertedSigning(in Inputs, row policyrev.ProfileRow, appIDs map[string]string) routeAnswer {
	var actualID string
	if in.Served(row.Credential) {
		actualID = appIDs[row.Credential]
	}
	return signingAnswer(row.Credential, row.BindingAppID, actualID)
}

// signingAnswer is the answer of a route the policy admitted: it signs with the bound App, or
// refuses because the credential it would sign with is unserved or is not the App the binding
// names. Each answer carries that admission, so none of them agrees with a refusal by policy.
func signingAnswer(credential, boundID, actualID string) routeAnswer {
	switch {
	case actualID == "":
		unserved := routeRefusal(503, "APP_SOURCE_UNSERVED", "")
		unserved.stage = stageAdmitted
		return unserved
	case boundID != actualID:
		mismatch := routeRefusal(503, "APP_BINDING_MISMATCH", "")
		mismatch.stage = stageAdmitted
		return mismatch
	default:
		return routeAnswer{status: 200, credential: credential, appID: actualID, stage: stageAdmitted}
	}
}

func validateOperation(allowed []string, body wire.AppOperationRequest) (appops.Call, routeAnswer, error) {
	call, err := appops.CallOf(body)
	switch {
	case errors.Is(err, appops.ErrInvalid):
		return appops.Call{}, routeRefusal(400, "APP_OPERATION_INVALID", "invalid-operation"), nil
	case err != nil:
		return appops.Call{}, routeAnswer{}, err
	case !slices.Contains(allowed, call.Operation):
		return call, routeRefusal(403, "APP_OPERATION_NOT_PERMITTED", "operation-not-permitted"), nil
	default:
		return call, routeAnswer{}, nil
	}
}

func operationBody(operation, owner, repo string) wire.AppOperationRequest {
	body := wire.AppOperationRequest{Operation: operation}
	switch operation {
	case wire.AppOperationListInstallations:
		body.Page, body.PerPage = 1, 10
	case wire.AppOperationGetInstallation:
		body.InstallationID = 12345
	case wire.AppOperationGetRepositoryInstallation:
		body.Owner, body.Repo = owner, repo
	case wire.AppOperationListHookDeliveries:
		body.PerPage = 10
	case wire.AppOperationGetHookDelivery, wire.AppOperationRedeliverHookDelivery:
		body.DeliveryID = 12345
	}
	return body
}

type repositoryCase struct{ repository, kind string }

func operationRepositories(patterns []string) []repositoryCase {
	if len(patterns) == 0 {
		return []repositoryCase{{repository: "acme/widgets"}, {repository: "other/tools"}}
	}
	var out []repositoryCase
	owners := map[string]bool{}
	for _, pattern := range patterns {
		pattern = strings.ToLower(pattern)
		owner, _, _ := githubname.SplitEntry(pattern)
		owners[owner] = true
		if strings.HasSuffix(pattern, "/*") {
			out = append(out, repositoryCase{repository: freshProbeName(githubname.Entry(owner, "widgets"), func(name string) bool { return slices.Contains(patterns, name) })})
			continue
		}
		out = append(out, repositoryCase{repository: pattern})
		if !slices.ContainsFunc(patterns, func(p string) bool { return strings.EqualFold(p, githubname.Entry(owner, "*")) }) {
			out = append(out, repositoryCase{freshProbeName(githubname.Entry(owner, "outside-probe"), func(name string) bool { return inRepositories(patterns, name) }), "outside-repository"})
		}
	}
	owner := freshProbeName("outside-owner", func(name string) bool { return owners[name] })
	return append(out, repositoryCase{githubname.Entry(owner, "widgets"), "outside-owner"})
}

func freshProbeName(base string, used func(string) bool) string {
	name := base
	for i := 1; used(name); i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	return name
}

func convertedRequestProfiles(rows policyrev.Rows) (map[string]policyrev.ProfileRow, map[string]string) {
	profiles := make(map[string]policyrev.ProfileRow, len(rows.Profiles))
	ids := make(map[string]string, len(rows.Credentials))
	for _, row := range rows.Profiles {
		profiles[row.Name] = row
	}
	for _, row := range rows.Credentials {
		ids[row.Name] = row.Attributes.AppID
	}
	return profiles, ids
}
