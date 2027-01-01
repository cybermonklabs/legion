#!/usr/bin/env bash





set -euo pipefail

usage() {
  cat <<'USAGE'
usage: operator-token-minters.sh [flags]
  --project ID               the project that runs the operator's cluster
  --cluster NAME             the operator's cluster, one of the project's
  --location LOCATION        the operator's cluster's location (a region or a zone); needed when the
                             project holds more than one cluster named --cluster
  --pool-project ID          the project whose workload pool (ID.svc.id.goog) the operator's and
                             the broker's ServiceAccounts are in, and whose fleet's member clusters
                             share it (default --project)
  --fleet none               the pool project has no fleet: an empty membership listing passes, and
                             each membership listed is a finding (without it, an empty listing is
                             UNKNOWN, since it cannot be told from one that saw nothing)
  --rbac-only-member ID      a member of the pool project's fleet that is no GKE cluster and whose
                             cloud grants nothing beside its RBAC; repeatable (without it, such a
                             member is UNKNOWN)
  --service-agent EMAIL      another Google service agent the deployment needs, allowed in the IAM
                             steps and written into --report; EMAIL is
                             service-<number>@gcp-sa-<product>.iam.gserviceaccount.com and nothing
                             else (GKE's, GKE Hub's and Compute Engine's agents of the projects
                             read are allowed without it); repeatable
  --namespace NS             the operator's namespace (default envoy-operator)
  --service-account NAME     the operator's Kubernetes ServiceAccount (default envoy-operator)
  --guarded NS/NAME          one more namespace and ServiceAccount the pool's Workload Identity binds
                             to a Google service account, guarded as the operator's pair is, which is
                             always guarded, as the broker's (--broker-workload) is when it is named;
                             repeatable
  --gsa EMAIL                the Google service account the operator's ServiceAccount acts as
  --agent-namespace NS|GLOB  a namespace whose ServiceAccounts agents run as, or a glob of such
                             names with * and ?; repeatable. Every ServiceAccount outside the system
                             namespaces is reviewed; these name the groups reviewed alone, and one
                             must hold a ServiceAccount
  --broker-account EMAIL     the secrets broker's Google service account, which mints the
                             operator's token for the secret ENVOY_OPERATOR
  --broker-workload NS/NAME  the broker's Kubernetes ServiceAccount, bound to --broker-account by
                             name, or by its UID on --cluster
  --sql-instance NAME        the Cloud SQL instance of the broker's database, in --project
  --db-secret NS/NAME        the Secret holding the broker's database login
  --broker-state gs://BUCKET[/PATH]  where the broker program's Pulumi state is kept
  --signing-secret NAME      the Secret Manager secret of the writer hold's signing key
  --secret NAME              the broker secret of the operator's credential (default ENVOY_OPERATOR)
  --rbac-render FILE         a JSON render of the cluster's RBAC program; repeatable
  --iam-preview FILE         `pulumi preview --json --show-sames` of an IAM program; repeatable
  --analysis-scope organizations/N|folders/N|projects/ID
                             Policy Analyzer's scope (default: the project's top ancestor)
  --credentials-arg ARG      one gcloud flag, --name or --name=value, passed to each
                             `gcloud container clusters get-credentials`; repeatable
  --report FILE              also write the result as JSON
USAGE
}
usage_error() {
  echo "operator-token-minters: $1" >&2
  usage >&2
  exit 2
}

for ((arg = 1; arg <= $#; arg++)); do
  case "${!arg}" in
    --report)
      next=$((arg + 1))
      [ "$next" -gt "$#" ] || rm -f -- "${!next}" 2>/dev/null || usage_error "--report names a file this run cannot delete"
      ;;
    --report=*)
      report_arg="${!arg}"
      rm -f -- "${report_arg#--report=}" 2>/dev/null || usage_error "--report names a file this run cannot delete"
      ;;
  esac
done
PROJECT="" CLUSTER="" LOCATION="" POOL_PROJECT="" NAMESPACE=envoy-operator KSA=envoy-operator GSA="" BROKER="" BROKER_WORKLOAD=""
SQL_INSTANCE="" DB_SECRET="" BROKER_STATE="" SIGNING_SECRET="" SECRET=ENVOY_OPERATOR ANALYSIS_SCOPE="" REPORT="" FLEET=""
AGENT_NAMESPACES=() RBAC_RENDERS=() IAM_PREVIEWS=() CREDENTIALS_ARGS=() GUARDED_FLAGS=() RBAC_ONLY_MEMBERS=() SERVICE_AGENTS=()
total_args=$#
while [ "$#" -gt 0 ]; do
  place=$((total_args - $# + 1))
  flag="$1"
  shift
  case "$flag" in
    -h | --help) usage; exit 0 ;;
    --*=*) set -- "${flag#*=}" "$@"; flag="${flag%%=*}" ;;
  esac
  case "$flag" in
    --project | --cluster | --location | --pool-project | --namespace | --service-account | --gsa | --agent-namespace | --broker-account | \
      --broker-workload | --sql-instance | --db-secret | --broker-state | --signing-secret | --secret | \
      --rbac-render | --iam-preview | --analysis-scope | --credentials-arg | --report | --guarded | --fleet | --rbac-only-member | \
      --service-agent)
      [ "$#" -gt 0 ] || usage_error "$flag needs a value"
      value="$1"
      shift
      ;;
    *)
      if [[ "$flag" =~ ^--[a-z][a-z0-9-]*$ ]]; then
        usage_error "unknown flag $flag"
      fi
      usage_error "argument $place is no flag this check takes"
      ;;
  esac
  case "$flag" in
    --project) PROJECT="$value" ;;
    --cluster) CLUSTER="$value" ;;
    --location) LOCATION="$value" ;;
    --pool-project) POOL_PROJECT="$value" ;;
    --namespace) NAMESPACE="$value" ;;
    --service-account) KSA="$value" ;;
    --gsa) GSA="$value" ;;
    --agent-namespace) AGENT_NAMESPACES+=("$value") ;;
    --broker-account) BROKER="$value" ;;
    --broker-workload) BROKER_WORKLOAD="$value" ;;
    --sql-instance) SQL_INSTANCE="$value" ;;
    --db-secret) DB_SECRET="$value" ;;
    --broker-state) BROKER_STATE="$value" ;;
    --signing-secret) SIGNING_SECRET="$value" ;;
    --secret) SECRET="$value" ;;
    --rbac-render) RBAC_RENDERS+=("$value") ;;
    --iam-preview) IAM_PREVIEWS+=("$value") ;;
    --analysis-scope) ANALYSIS_SCOPE="$value" ;;
    --credentials-arg) CREDENTIALS_ARGS+=("$value") ;;
    --report) REPORT="$value" ;;
    --guarded) GUARDED_FLAGS+=("$value") ;;
    --fleet) FLEET="$value" ;;
    --rbac-only-member) RBAC_ONLY_MEMBERS+=("$value") ;;
    --service-agent) SERVICE_AGENTS+=("$value") ;;
  esac
done
credential_prefix='^((gh[pousr]_|github_pat_)[A-Za-z0-9._-]{20,}|(sk-|dsp_|ddsat_|ddpat_|ddapp_|ya29\.|xox[a-z]-|glpat-|npm_)[A-Za-z0-9_-]{20,}|AIza[A-Za-z0-9_-]{35,}|(AKIA|ASIA)[A-Z0-9]{16}([^A-Za-z0-9_]|$))'
refuse_form() {
  local flag="$1" pattern="$2" form="$3" which="its value" value
  shift 3
  [ "$#" -le 1 ] || which="one of its values"
  for value in "$@"; do
    [ -z "$value" ] || [[ "$value" =~ $pattern ]] || usage_error "$flag is $form; $which is not"
    [[ ! "$value" =~ $credential_prefix ]] || usage_error "$flag is $form; $which is shaped as a credential its issuer marks"
  done
}
project_id='([a-z][-.a-z0-9]*[a-z0-9]:)?[a-z][-a-z0-9]{4,28}[a-z0-9]'
k8s_label='^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'
account_email='^[a-z0-9][-a-z0-9]*@[a-z0-9][-.:a-z0-9]*\.gserviceaccount\.com$'
refuse_form --project "^$project_id\$" "a Google Cloud project ID" "$PROJECT"
refuse_form --pool-project "^$project_id\$" "a Google Cloud project ID" "$POOL_PROJECT"
refuse_form --cluster '^[a-z]([-a-z0-9]{0,38}[a-z0-9])?$' "a GKE cluster name" "$CLUSTER"
refuse_form --location '^[a-z]+-[a-z]+[0-9]+(-[a-z])?$' "a Google Cloud region or zone" "$LOCATION"
refuse_form --namespace "$k8s_label" "a Kubernetes namespace name" "$NAMESPACE"
refuse_form --service-account '^[a-z0-9]([-.a-z0-9]{0,251}[a-z0-9])?$' "a Kubernetes ServiceAccount name" "$KSA"
refuse_form --gsa "$account_email" "a Google service account's email" "$GSA"
refuse_form --broker-account "$account_email" "a Google service account's email" "$BROKER"
refuse_form --agent-namespace '^[-*?a-z0-9]{1,63}$' "a Kubernetes namespace name, or a glob of one with * and ?" \
  ${AGENT_NAMESPACES[@]+"${AGENT_NAMESPACES[@]}"}
refuse_form --sql-instance '^[a-z]([-a-z0-9]{0,96}[a-z0-9])?$' "a Cloud SQL instance name" "$SQL_INSTANCE"
refuse_form --signing-secret '^[-_A-Za-z0-9]{1,255}$' "a Secret Manager secret ID" "$SIGNING_SECRET"
refuse_form --secret '^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$' "a broker secret name, uppercase letters, digits and single underscores starting with a letter" "$SECRET"
refuse_form --rbac-only-member "$k8s_label" "a fleet membership ID" ${RBAC_ONLY_MEMBERS[@]+"${RBAC_ONLY_MEMBERS[@]}"}
refuse_form --credentials-arg '^--[a-z][-a-z0-9]*(=[^[:space:]]+)?$' "one gcloud flag, --name or --name=value" \
  ${CREDENTIALS_ARGS[@]+"${CREDENTIALS_ARGS[@]}"}
refuse_form --analysis-scope "^(organizations/[0-9]+|folders/[0-9]+|projects/([0-9]+|$project_id))\$" \
  "organizations/N, folders/N or projects/ID" "$ANALYSIS_SCOPE"
[ -n "$POOL_PROJECT" ] || POOL_PROJECT="$PROJECT"
case "$FLEET" in "" | none) ;; *) usage_error "--fleet takes none and nothing else" ;; esac
for agent in ${SERVICE_AGENTS[@]+"${SERVICE_AGENTS[@]}"}; do
  [[ "$agent" =~ ^service-[0-9]+@gcp-sa-[a-z0-9-]+\.iam\.gserviceaccount\.com$ ]] ||
    usage_error "--service-agent takes a Google service agent, service-<number>@gcp-sa-<product>.iam.gserviceaccount.com; one of its values is not one"
done
allowances_json() {
  {
    for value in ${SERVICE_AGENTS[@]+"${SERVICE_AGENTS[@]}"}; do printf -- '--service-agent\t%s\n' "$value"; done
    for value in ${RBAC_ONLY_MEMBERS[@]+"${RBAC_ONLY_MEMBERS[@]}"}; do printf -- '--rbac-only-member\t%s\n' "$value"; done
    [ -z "${FLEET:-}" ] || printf -- '--fleet\t%s\n' "$FLEET"
    for value in ${CREDENTIALS_ARGS[@]+"${CREDENTIALS_ARGS[@]}"}; do printf -- '--credentials-arg\t%s\n' "$value"; done
  } | jq -R -s -c '[split("\n")[] | select(length > 0) | split("\t") | {flag: .[0], value: .[1]}]'
}
GUARDED=("$NAMESPACE/$KSA")
pair_name='^[a-z0-9]([-a-z0-9]*[a-z0-9])?/[a-z0-9]([-.a-z0-9]*[a-z0-9])?$'
refuse_form --broker-workload "$pair_name" "<namespace>/<name>, each a Kubernetes name" "$BROKER_WORKLOAD"
refuse_form --guarded "$pair_name" "<namespace>/<serviceaccount>, each a Kubernetes name" ${GUARDED_FLAGS[@]+"${GUARDED_FLAGS[@]}"}
[ -z "$BROKER_WORKLOAD" ] || [ "$BROKER_WORKLOAD" = "${GUARDED[0]}" ] || GUARDED+=("$BROKER_WORKLOAD")
for pair in ${GUARDED_FLAGS[@]+"${GUARDED_FLAGS[@]}"}; do
  case " ${GUARDED[*]} " in *" $pair "*) ;; *) GUARDED+=("$pair") ;; esac
done
refuse_form --db-secret "$pair_name" "<namespace>/<name>, each a Kubernetes name" "$DB_SECRET"
refuse_form --broker-state '^gs://[a-z0-9][-_.a-z0-9]{1,220}[a-z0-9](/.*)?$' "gs://<bucket>[/<path>]" "$BROKER_STATE"
command -v jq >/dev/null || usage_error "jq is not on PATH"

RUN_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/operator-token-minters.XXXXXX")"
KUBE_DIR=""
FINISHED=false
on_exit() {
  local status=$?
  set +e
  if [ "$FINISHED" != true ] && declare -F crash_report >/dev/null; then
    crash_report "$status"
    status=2
  fi
  rm -rf "$WORK" ${KUBE_DIR:+"$KUBE_DIR"}
  exit "$status"
}
trap on_exit EXIT
KUBE_DIR="$(mktemp -d -p /dev/shm operator-token-minters.XXXXXX)" ||
  usage_error "no private directory could be made in /dev/shm for the clusters' kubeconfigs"
mkdir -p "$WORK/roles"

lib_dir="${BASH_SOURCE[0]%/*}"
[ "$lib_dir" != "${BASH_SOURCE[0]}" ] || lib_dir=.
LIB="$(cd "${lib_dir:-/}" && pwd)/operator-token-minters"
missing=""
for part in output.sh rights.sh principals.sh checks.sh step-permission-names.sh step-code-rbac.sh step-clusters.sh \
  broker-uid.sh step-code-iam.sh reviews.sh admission-backends.sh broker-fence.sh step-rbac.sh iam-analysis.sh step-gke-iam.sh \
  step-workload-identity.sh step-live-iam.sh step-admin-tag.sh analysis.jq become-rights.jq broker-fence.jq broker-fence.json \
  code-iam.jq code-rbac.jq custom.jq custom-rights.jq fleet.jq guard-rights.jq binding-rights.jq rec.jq review-answer.jq \
  review-request.jq webhook-backends.jq; do
  [ -r "$LIB/$part" ] || missing="${missing:+$missing, }$part"
done
if [ -n "$missing" ]; then
  reason="the parts $missing of $LIB cannot be read, so no step runs"
  echo "UNKNOWN run: $reason"
  [ -z "$REPORT" ] ||
    { jq -n --arg run_at "$RUN_AT" --arg reason "$reason" --argjson allowances "$(allowances_json)" \
      '{run_at: $run_at, findings: [], credited: [], residuals: [], unknown: [{step: "run", reason: $reason}], allowances: $allowances}' >"$REPORT"; } 2>/dev/null ||
    echo "operator-token-minters: --report cannot be written" >&2
  echo "operator-token-minters: no step ran, 1 unknown: exit 2"
  FINISHED=true
  exit 2
fi
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/output.sh
. "$LIB/output.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/rights.sh
. "$LIB/rights.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/principals.sh
. "$LIB/principals.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/checks.sh
. "$LIB/checks.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/reviews.sh
. "$LIB/reviews.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/admission-backends.sh
. "$LIB/admission-backends.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/broker-fence.sh
. "$LIB/broker-fence.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-permission-names.sh
. "$LIB/step-permission-names.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-code-rbac.sh
. "$LIB/step-code-rbac.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-clusters.sh
. "$LIB/step-clusters.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/broker-uid.sh
. "$LIB/broker-uid.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-code-iam.sh
. "$LIB/step-code-iam.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/iam-analysis.sh
. "$LIB/iam-analysis.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-gke-iam.sh
. "$LIB/step-gke-iam.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-rbac.sh
. "$LIB/step-rbac.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-workload-identity.sh
. "$LIB/step-workload-identity.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-live-iam.sh
. "$LIB/step-live-iam.sh"
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/step-admin-tag.sh
. "$LIB/step-admin-tag.sh"

findings="${#FINDINGS[@]}"
unknowns="${#UNKNOWNS[@]}"
write_report
FINISHED=true
if [ "$findings" -gt 0 ]; then
  echo "operator-token-minters: $findings finding(s), $unknowns unknown: exit 1"
  exit 1
fi
if [ "$unknowns" -gt 0 ]; then
  echo "operator-token-minters: no finding, $unknowns unknown: exit 2"
  exit 2
fi
echo "operator-token-minters: no finding and nothing unknown: exit 0"
