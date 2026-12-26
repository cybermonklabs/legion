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
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const appOperationsRoute = "app-operations"

type operationCase struct {
	test           Case
	accountIsBound bool
	patterns       []string
	body           wire.AppOperationRequest
}

func compareAppOperations(ctx context.Context, in Inputs, snap *cedarpolicy.Snapshot, _ []policy.Requester, report *Report) error {
	profiles, appIDs := convertedRequestProfiles(snap)
	unconfiguredBindings(in, profiles, appIDs, report)
	if len(in.Legacy.AppOperations) == 0 {
		return nil
	}
	omitted := expectedOmissions(in, snap)
	const unknownOperation = "policyGateUnknownOperation"
	operations := append(slices.Clone(appops.All), unknownOperation)
	known := map[string]bool{}
	for _, names := range in.APIAccounts {
		for _, account := range names {
			known[account] = true
		}
	}
	outsider := freshProbeName("google:policy-gate-outsider@example.invalid", func(s string) bool { return known[s] })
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
		accounts := slices.Sorted(maps.Keys(known))
		accounts = append(accounts, outsider)
		var cases []operationCase
		for _, account := range accounts {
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
					c := Case{Principal: account, Credential: binding.Source, Profile: profile, Operation: operation, Repository: variant.repository, Variant: variant.kind}
					isBound := slices.Contains(bound, account)
					if !isBound {
						c.Variant = "outside-account"
					}
					if operation == unknownOperation {
						c.Variant = "outside-operation"
					}
					cases = append(cases, operationCase{c, isBound, patterns, operationBody(operation, owner, repo)})
				}
			}
		}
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
			if before.status == 0 {
				if !candidate.accountIsBound || call.Repository != "" && len(candidate.patterns) != 0 && !appops.InRepositories(candidate.patterns, call.Repository) {
					before = routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none")
				} else {
					var actualID string
					if in.Served(binding.Source) {
						actualID = in.AppIDs[binding.Source]
					}
					before = signingAnswer(binding.Source, binding.AppID, actualID)
				}
				row := profiles[profile]
				if row.BindingAppID == "" {
					after = routeRefusal(403, "APP_REPOSITORY_NOT_PERMITTED", "none")
					if row.Name == "" && omitted[binding.Source] {
						// The conversion owes this credential no profile, so no policy was asked
						// here and this contradicts no legacy answer. configuredBinding still
						// compares a profile that exists, and report.go files the credential.
						after.stage = stageNotAsked
					}
				} else {
					out := ghrequest.DecideAppOperation(snap, policy.Requester{Holder: c.Principal}, in.Groups, row.Name, call.Operation, call.Repository)
					if out.Allowed {
						var actualID string
						if in.Served(row.Credential) {
							actualID = appIDs[row.Credential]
						}
						after = signingAnswer(row.Credential, row.BindingAppID, actualID)
					} else {
						after = cedarRefusal("APP_REPOSITORY_NOT_PERMITTED", out)
					}
				}
			}
			report.count(appOperationsRoute, profile)
			report.compare(appOperationsRoute, c, before, after, false)
		}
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
// consequence there, and report.go files the credential itself, as Unknown under P20 or as an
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
			out = append(out, repositoryCase{freshProbeName(githubname.Entry(owner, "outside-probe"), func(name string) bool { return appops.InRepositories(patterns, name) }), "outside-repository"})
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

func convertedRequestProfiles(snapshot *cedarpolicy.Snapshot) (map[string]policyrev.ProfileRow, map[string]string) {
	rows := snapshot.Rows()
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
