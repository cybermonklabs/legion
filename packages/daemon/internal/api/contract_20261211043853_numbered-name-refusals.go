package api

// 20261211043853 numbered-name-refusals: under tmux, `POST /legion/v1/plans/register`
// refuses a plan that defines a role named `<x>-<n>-gh`, from number 2, with `409 PLAN_REFUSED`.
// It reserves every numbered agent's adjacent GitHub directory even when neither the plan nor
// the deployment defines `<x>` and the plan names the role at only one step. Pod runtimes
// permit these names because their GitHub directories occupy separate volumes.
// Boot and `legion config check` apply the same tmux role-name rule and, under pod runtimes,
// refuse operator volumes named with any claim.SlotVolumePrefixes prefix and a numbered agent's
// name, without needing that agent's role to be defined. Number 1 reserves neither name.
//
// The route, status, code and PlanRefusal shape already exist; only the refusal's causes grow.
// Older clients read the same reasons, so no shaping band, answer row or enumerated-value row
// is added, and the plan-route code census gains no code. Deploy the daemon with plugins and a
// worker image built for its contract, as the boot gates require; no client schema or stored
// state migration is needed.
const numberedNameRefusalsContract = 20261211043853

func init() {
	registerEntry(contractEntry{id: numberedNameRefusalsContract, slug: "numbered-name-refusals"})
}
