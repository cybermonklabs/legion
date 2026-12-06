#!/usr/bin/env bash
# shellcheck disable=SC2016 # each single-quoted $name below is a jq variable, not the shell's
# packages/envoy/infra/scripts/operator-token-minters.test.sh
#
# Proves operator-token-minters.sh's verdicts without a cluster or a cloud. A plant on a real
# cluster or project needs RoleBinding and IAM writes, which no identity this check runs as holds,
# so every plant and every control of the check runs here, against a fake kubectl, gcloud and curl
# put first on PATH (operator-token-minters/test-fakes.sh writes them). The fakes answer from one
# world of files this test writes:
#
#   - kubectl answers a SubjectAccessReview as the RBAC authorizer does, from the world's grants
#     (each a subject, a verb, an API group, a resource and subresource, a namespace or none for
#     cluster-wide, and a resource name or none), with the built-in cluster-admin binding of the
#     group system:masters allowed everything; it lists ServiceAccounts, every namespace's or one
#     namespace's of one name (--field-selector metadata.name=), each with the uid its world entry
#     holds (sa_uid) or uid-<namespace>-<name>, and refuses the second in a world marked
#     refuse-serviceaccount-read; it lists a namespace's pods and the cluster's admission policies
#     and their bindings, and reads a namespace;
#   - gcloud describes a role from the answer the test wrote for it beside the world's role table
#     (edit_roles; roles/container.admin's list is the real role's, read with `gcloud iam roles
#     describe roles/container.admin` on 2026-11-20, cut to the permissions the check names and a
#     few beside them), describes a project (the world's own refused in a world marked
#     refuse-project-describe), lists the project's clusters (and says on stderr, as gcloud 593.0.0
#     does, which zones did not respond), writes a kubeconfig for a GKE cluster's get-credentials and
#     for a fleet membership's, prints an access token, and answers Policy Analyzer as the API does: a
#     binding on the resource itself or on its project is seen from any scope, one on the
#     organization only from the organization's scope, a group is expanded only with --expand-groups
#     and --output-group-edges, and a role is given as its permissions only with --expand-roles;
#   - curl answers the GKE Hub API's list of the fleet's memberships, one membership a page, the
#     locations it could not reach on the first page, so a reader that stops at one page, or reads
#     `unreachable` from another, misses what the world holds;
#   - gcloud's `secrets describe` answers a broker secret with its tags as its annotations, or as
#     Secret Manager's NOT_FOUND and PERMISSION_DENIED are printed.
#
# Each row resets the world (so each plant is removed after its row), plants one thing, and holds
# the run to its exit and to the line naming what it planted. A row of a list of rights instead
# plants the whole list in one world: each right on a ServiceAccount of its own (plant_rights), or
# each permission through a role of its own on one member (plant_permissions), and holds one run a
# world to each right's line (want_planted); row bf is two worlds. The rows are in 34 files of
# operator-token-minters/, by concern, each listing its rows in its header. The worlds fence_world,
# uid_world and uid_follow_world are built once a file's process and copied for each row and item
# that uses them (world_once). After the world and its helpers, each file's rows run in a process of
# their own, beside the other files' (run_row_file):
#
#   - test-rows-run-1.sh: the run as a whole: a clean world, a standing person (in a cluster too),
#     each step's witness, the admin tag, the report;
#   - test-rows-run-2.sh: the run as a whole: pasted text, broken parts, the reads it declares, the
#     test's own readings;
#   - test-rows-run-3.sh: the run as a whole: no part can vanish from it, and a role file unread;
#   - test-rows-code.sh: the code read of the RBAC render and the IAM preview;
#   - test-rows-rbac-1.sh: Kubernetes RBAC: each right of the list, and who can become a holder;
#   - test-rows-rbac-2.sh: Kubernetes RBAC: custom resources, and rights limited by name;
#   - test-rows-rbac-3.sh: Kubernetes RBAC: the Users and Groups a binding names, and a
#     ServiceAccount's User name;
#   - test-rows-rbac-4.sh: Kubernetes RBAC: writes to a binding, and client certificates;
#   - test-rows-rbac-5.sh: Kubernetes RBAC: token Secrets, and rights a live role limits by name;
#   - test-rows-rbac-6.sh: Kubernetes RBAC: GKE's kube-apiserver binding, and a User by uniqueId;
#   - test-rows-iam-1.sh: Google IAM: GKE IAM, the accounts' minters, and the hold writers;
#   - test-rows-iam-2.sh: Google IAM: IAM writers, and a fleet member's project;
#   - test-rows-iam-3.sh: Google IAM: Google's service agents, and Deployment Manager;
#   - test-rows-iam-4.sh: Google IAM: the broker's ServiceAccount by its UID, and its UID unread;
#   - test-rows-iam-5.sh: Google IAM: the broker's member by UID in other worlds, on every check;
#   - test-rows-iam-6.sh: Google IAM: the follow of a ServiceAccount named by its UID;
#   - test-rows-iam-7.sh: Google IAM: a member by UID whose ServiceAccount is not followed;
#   - test-rows-iam-8.sh: Google IAM: a group as a finding, the renders' writers, the broker's
#     principal;
#   - test-rows-pool-1.sh: the pool's other clusters: the project's, and the fleet's members;
#   - test-rows-pool-2.sh: the pool's other clusters: a fleet member's subjects, escalation rights;
#   - test-rows-pool-3.sh: the pool's other clusters: the pool project's own, and the settings;
#   - test-rows-pool-4.sh: the pool's other clusters: their labels, a guarded namespace there, a
#     disabled GKE Hub API;
#   - test-rows-pool-5.sh: the pool's other clusters: the audited clusters, the node escape and the
#     kubelet's names, a fleet member that is no GKE cluster, another Autopilot cluster's workload
#     allowlists;
#   - test-rows-admission-1.sh: admission power: the rights on the admission objects;
#   - test-rows-admission-2.sh: admission power: a webhook's backend;
#   - test-rows-admission-3.sh: admission power: policy engines, and a policy's parameters;
#   - test-rows-admission-4.sh: each kubectl -o json answer not as the API server wrote it;
#   - test-rows-admission-5.sh: the answer to the reviews, review's calls, and their CPU pins;
#   - test-rows-become.sh: who can become a principal with a finding through a right a live role
#     limits by name;
#   - test-rows-fence-1.sh: the broker's pod fence as reviewed, its writers, and its residual;
#   - test-rows-fence-2.sh: the broker's pod fence: each way it fails and credits nothing;
#   - test-rows-fence-3.sh: the broker's pod fence: each binding spec its contract holds;
#   - test-rows-fence-4.sh: the broker's pod fence: its verdict's fields, rules, and other grants;
#   - test-rows-fence-5.sh: the broker's pod fence: another pod taking a token Secret of the broker's.
#
# Every name here is an example name: example-project, example.com, and the namespaces and
# accounts below. Run from anywhere, with bash 5.1 or later (each waits with `wait -n -p`):
# bash packages/envoy/infra/scripts/operator-token-minters.test.sh
# Rows (cy) and (cz) also need taskset and Linux's /proc/self/status, with which they pin review's
# calls to one CPU (pin_one_cpu); without either, those two rows fail.
# OPERATOR_MINTERS_TEST_ROWS="b p" runs those rows alone, as a control run by hand does, and
# OPERATOR_MINTERS_SCRIPT names another copy of the script to run them against; a copy keeps the
# directory operator-token-minters/ beside it, whose files it sources (the rows files are this
# test's own, beside it). Each row file is a part, test-rows-<part>.sh, and the test runs in four
# forms. With --parts it prints the parts, one a line, longest first, and runs nothing else. With a
# part's name it runs the setup and that part's rows alone, printing each row as it passes, then the
# part's count and seconds and `all <n> rows passed`; any other argument, or more than one, exits 2
# before the setup, naming the parts. With no argument it runs every part, up to one row file a
# core at a time, longest first, and prints each file's rows in the order of the list above once
# every file has ended, with the seconds the file took. OPERATOR_MINTERS_TEST_SLOTS names another
# count, and bounds a row's items too: a row of one plant per item runs its items each in a world
# of its own (each), up to 8 at a time and never more than the slots, so under
# OPERATOR_MINTERS_TEST_SLOTS=1 a part runs one row file and one item at a time, and keeps about one
# core busy (rows (cy) and (cz) pin their overlapping review calls to one CPU). CI runs each part as
# a pool entry of its own under OPERATOR_MINTERS_TEST_SLOTS=1, in envoy-go-checks
# (.github/workflows/ci-job-envoy-go-checks.yaml).
# Each run of the check records the kubectl reads it made (the fake's record_read), and a read
# reads.json does not declare fails its row (run_only). reads.json is held to an inventory too, not
# only a bound: each entry must be a read some run of the check made (unused_reads), so a right the
# auditor's ClusterRole would grant and no step uses fails the suite. With no argument the test
# holds it once every part has ended, over the records of every part's process. A part alone
# cannot say so, and prints that it did not check; it writes its records, a file a process, into
# the directory OPERATOR_MINTERS_TEST_CALLS names (else into its own temporary directory, removed at
# its exit). The fourth form, --reads DIR, runs no row and only holds reads.json to the records in
# DIR, which should hold only the records of one run of every part: it fails naming each entry no
# record matches, and refuses a DIR that is missing or holds no record (exit 1), which has
# enumerated nothing. CI runs each part with OPERATOR_MINTERS_TEST_CALLS naming one directory, and
# --reads on it once every part has passed.
set -euo pipefail
shopt -s inherit_errexit

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly check="${OPERATOR_MINTERS_SCRIPT:-$script_dir/operator-token-minters.sh}"

# The row files of operator-token-minters/, test-rows-<name>.sh, in the header's reading order, which
# is the order their rows print in. Each is a part, which the command line below names.
readonly row_files=(run-1 run-2 run-3 code rbac-1 rbac-2 rbac-3 rbac-4 rbac-5 rbac-6 iam-1 iam-2 iam-3 iam-4
  iam-5 iam-6 iam-7 iam-8 pool-1 pool-2 pool-3 pool-4 pool-5 admission-1 admission-2 admission-3 admission-4
  admission-5 become fence-1 fence-2 fence-3 fence-4 fence-5)
# The same files longest first, the order their processes start in and --parts prints them.
# Wall seconds measured on 2026-12-06, one part at a time in this shared 2-CPU gVisor pod, with
# Bash's TIMEFORMAT=%R and `time env OPERATOR_MINTERS_TEST_SLOTS=2
# OPERATOR_MINTERS_TEST_CALLS=<records> bash operator-token-minters.test.sh <part>` (setup included):
# pool-5 120.985, run-1 103.775, iam-1 69.281, code 67.658, iam-8 66.838, pool-2 65.468,
# run-2 56.841, fence-1 45.930, pool-1 43.546, rbac-2 43.114, rbac-6 42.936, admission-4 42.882,
# fence-2 42.142, rbac-1 34.548, iam-5 33.013, iam-4 31.818, iam-2 31.501, rbac-3 30.092,
# admission-2 29.985, iam-3 27.277, pool-4 27.189, rbac-4 26.722, pool-3 26.412, iam-6 25.758,
# iam-7 23.524, admission-3 23.449, rbac-5 22.941, run-3 20.915, fence-3 20.394, fence-4 17.392,
# become 16.185, admission-1 16.135, fence-5 15.978. admission-5 ended at (cy)'s CPU-pin failure
# after 8.810 seconds: gVisor supplies no Cpus_allowed_list, so this is not a whole-part timing.
# It is last; every part that could be measured whole is ordered by its measured wall time.
readonly row_file_schedule=(pool-5 run-1 iam-1 code iam-8 pool-2 run-2 fence-1 pool-1 rbac-2 rbac-6
  admission-4 fence-2 rbac-1 iam-5 iam-4 iam-2 rbac-3 admission-2 iam-3 pool-4 rbac-4 pool-3 iam-6
  iam-7 admission-3 rbac-5 run-3 fence-3 fence-4 become admission-1 fence-5 admission-5)
# The two lists and the files on disk must hold the same names, so that a row file on disk is a
# part and every part is listed; the test stops before anything else when they do not.
on_disk=("$script_dir"/operator-token-minters/test-rows-*.sh)
on_disk=("${on_disk[@]##*/test-rows-}")
on_disk=("${on_disk[@]%.sh}")
if [ "$(printf '%s\n' "${row_files[@]}" | sort)" != "$(printf '%s\n' "${row_file_schedule[@]}" | sort)" ] ||
  [ "$(printf '%s\n' "${row_files[@]}" | sort)" != "$(printf '%s\n' "${on_disk[@]}" | sort)" ]; then
  echo "FAIL: the row files in reading order (${row_files[*]}), in start order (${row_file_schedule[*]}) and on disk (${on_disk[*]}) differ" >&2
  exit 1
fi
# reads: the manifest of the Kubernetes reads the auditor's ClusterRole grants, each with the step
# that makes it (verify_kubectl_reads holds every run to it).
readonly reads="$script_dir/operator-token-minters/reads.json"
# unused_reads MANIFEST CALLS_FILE...: each entry of MANIFEST (reads.json's form) that no call the
# files record matches as verify_kubectl_reads matches one, a line each as JSON: a read the
# auditor's ClusterRole would grant that no run of the check made.
unused_reads() {
  local manifest="$1"
  shift
  sort -u -- "$@" | jq -R -s -c --slurpfile manifest "$manifest" '
    [split("\n")[] | select(length > 0) | split("|") | {step: .[0], verb: .[1], group: .[2], resource: .[3], url: (.[4] // "")}] as $calls
    | $manifest[0][] | . as $entry
    | select(any($calls[]; .step == $entry.step and .verb == $entry.verb
        and (if $entry.nonResourceURL then .url == $entry.nonResourceURL
             else .url == "" and .group == $entry.apiGroup and .resource == $entry.resource end)) | not)'
}
# reads_inventory DIR: reads.json as an inventory of the call records in DIR (calls.* files, a
# process's each, a line a read: step|verb|group|resource|url): passes when each entry is a read
# some record holds, else fails naming each entry none holds. A DIR that is missing, or whose
# records hold no read, has enumerated nothing, and fails rather than reading as every entry unused
# or none.
reads_inventory() {
  local dir="$1" files unused
  [ -d "$dir" ] || { echo "FAIL: no directory $dir of call records, so reads.json could not be held to them" >&2; return 1; }
  files=("$dir"/calls.*)
  [ -e "${files[0]}" ] && grep -q . -- "${files[@]}" ||
    { echo "FAIL: no run of the check recorded a kubectl read in $dir, so reads.json could not be held to them" >&2; return 1; }
  unused="$(unused_reads "$reads" "${files[@]}")"
  [ -z "$unused" ] || { printf 'FAIL: reads.json entries no run of the check read:\n%s\n' "$unused" >&2; return 1; }
  echo "PASS: every reads.json entry is a read some run of the check made (${#files[@]} processes recorded)"
}
# The command line, read before the setup, so that --parts, --reads and a refused argument make
# nothing. --parts prints the parts in their start order and exits; --reads DIR holds reads.json to
# the call records in DIR and exits (reads_inventory); a part's name runs that part alone (part); no
# argument runs every part; any other argument, or more than one but --reads DIR, exits 2 naming
# them.
part=""
if [ "${1-}" = --reads ]; then
  [ "$#" -eq 2 ] || {
    echo "usage: operator-token-minters.test.sh --reads DIR" >&2
    exit 2
  }
  reads_inventory "$2"
  exit 0
elif [ "$#" -gt 1 ]; then
  echo "usage: operator-token-minters.test.sh [--parts | --reads DIR | PART]" >&2
  echo "operator-token-minters.test.sh: $# arguments, where it takes one at most; the parts are: ${row_file_schedule[*]}" >&2
  exit 2
elif [ "${1-}" = --parts ]; then
  printf '%s\n' "${row_file_schedule[@]}"
  exit 0
elif [ "$#" -eq 1 ]; then
  for name in "${row_file_schedule[@]}"; do
    [ "$1" != "$name" ] || part="$1"
  done
  [ -n "$part" ] || {
    echo "operator-token-minters.test.sh: no part $1; the parts are: ${row_file_schedule[*]}" >&2
    exit 2
  }
fi
# slots: how many row files run at a time, and the bound on a row's items (each runs at most
# min(8, slots) at once), held to a count before the setup.
slots="${OPERATOR_MINTERS_TEST_SLOTS:-$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)}"
[[ $slots =~ ^[1-9][0-9]*$ ]] || {
  echo "FAIL: OPERATOR_MINTERS_TEST_SLOTS is $slots, which is no count of row files to run at a time" >&2
  exit 2
}

# test_root holds what every row reads (the fakes, the world each row starts from, the fence's copy
# of the check) and a directory for each row file's process. temporary_dir is where the running rows
# write: test_root until the rows start, then each row file's own (run_row_file).
test_root="$(mktemp -d "${TMPDIR:-/tmp}/operator-token-minters-test.XXXXXX")"
readonly test_root
trap 'rm -rf "$test_root"' EXIT
temporary_dir="$test_root"
readonly fake_bin="$test_root/bin"
# world is the world the current row plants in; a row run beside others has one of its own.
world="$temporary_dir/world"
mkdir -p "$fake_bin"
# calls_dir: each process's record of the kubectl reads its runs of the check (or of fence_check,
# which differs from it only in its contract's digests) made, a file a process (run_only):
# OPERATOR_MINTERS_TEST_CALLS's directory when it names one, else one under test_root, which every
# part of a run with no argument writes into.
readonly calls_dir="${OPERATOR_MINTERS_TEST_CALLS:-$test_root/kubectl-calls}"
mkdir -p "$calls_dir"
# The auditor's reads may grant no Secret read. Every part checks the manifest and checks that the
# same predicate rejects a copy with a Secret entry. record_read leaves any get secrets UNMAPPED,
# so run_only also fails a row immediately if the check asks for one, whatever exit the row wants.
jq -e 'all(.[]; .resource != "secrets")' "$reads" >/dev/null ||
  { echo "FAIL: reads.json grants a Secret read" >&2; exit 1; }
jq '. + [{step: "control", verb: "list", apiGroup: "", resource: "secrets"}]' "$reads" >"$test_root/reads-with-secret.json"
if jq -e 'all(.[]; .resource != "secrets")' "$test_root/reads-with-secret.json" >/dev/null; then
  echo "FAIL: the no-Secret-read predicate accepted its control with a Secret entry" >&2
  exit 1
fi
echo "PASS: reads.json grants no Secret read; its control with a Secret entry fails"

# Every row asks the reviews in one kubectl call, so a world that answers the nth call its own way
# (the fake's review-follow-* markers) names a round, not a worker's share of one; row (cy)'s
# chunked item sets REVIEW_WORKERS itself and wants the same finding.
export REVIEW_WORKERS=1

readonly project=example-project
readonly number=123456789012
readonly org=100
readonly gsa=envoy-operator@example-project.iam.gserviceaccount.com
readonly control_gsa=envoy-operator-control@example-project.iam.gserviceaccount.com
readonly broker=secrets-broker@example-project.iam.gserviceaccount.com
readonly worker_gsa=worker@example-project.iam.gserviceaccount.com
readonly ci_gsa=ci-runner@example-project.iam.gserviceaccount.com
readonly grade_ci=grade-ci@example-grade.iam.gserviceaccount.com
readonly grade_ci_res="//iam.googleapis.com/projects/example-grade/serviceAccounts/$grade_ci"
# shellcheck disable=SC2034 # the IAM and pool row files read it
readonly grade_res="//cloudresourcemanager.googleapis.com/projects/example-grade"
# shellcheck disable=SC2034 # the IAM row files read it
readonly applier=applier@example-project.iam.gserviceaccount.com
# shellcheck disable=SC2034 # test-rows-iam-1.sh reads it
readonly applier_res="//iam.googleapis.com/projects/example-project/serviceAccounts/applier@example-project.iam.gserviceaccount.com"
# shellcheck disable=SC2034 # the IAM row files read it
readonly relay=relay@example-project.iam.gserviceaccount.com
# shellcheck disable=SC2034 # the IAM row files read it
readonly relay_res="//iam.googleapis.com/projects/example-project/serviceAccounts/relay@example-project.iam.gserviceaccount.com"
# shellcheck disable=SC2034 # test-rows-pool-2.sh and test-rows-run-1.sh read it
readonly route_pair=envoy-route/envoy-route-password-reader
# shellcheck disable=SC2034 # test-rows-run-1.sh reads it
readonly fixture="${OPERATOR_MINTERS_FIXTURE:-$script_dir/testdata/operator-token-minters-report.json}"
readonly wi_member="serviceAccount:example-project.svc.id.goog[envoy-operator/envoy-operator]"
readonly control_wi_member="serviceAccount:example-project.svc.id.goog[envoy-operator-control/envoy-operator]"
readonly broker_wi_member="serviceAccount:example-project.svc.id.goog[secrets-broker/secrets-broker]"
# The project's Compute Engine service agent, which the reading accepts (principals.sh,
# service_agent). The base world gives it roles/owner on the organization for one reason: so that
# every analysis lists a holder without a person. No deployment grants an agent that; do not copy it.
readonly compute_agent="serviceAccount:service-$number@compute-system.iam.gserviceaccount.com"
readonly project_res="//cloudresourcemanager.googleapis.com/projects/$project"
readonly org_res="//cloudresourcemanager.googleapis.com/organizations/$org"
readonly gsa_res="//iam.googleapis.com/projects/$project/serviceAccounts/$gsa"
readonly control_gsa_res="//iam.googleapis.com/projects/$project/serviceAccounts/$control_gsa"
readonly broker_res="//iam.googleapis.com/projects/$project/serviceAccounts/$broker"
# shellcheck disable=SC2034 # the IAM row files and test-rows-run-1.sh read it
readonly sql_res="//sqladmin.googleapis.com/projects/$project/instances/example-instance"
readonly signing_res="//secretmanager.googleapis.com/projects/$number/secrets/hold-signing-example"
# shellcheck disable=SC2034 # row (sp), in test-rows-run-1.sh, reads it: the base world binds no one on the bucket
readonly bucket_res="//storage.googleapis.com/projects/_/buckets/example-state"
# The renders bucket: its applier (--renders-admin, the witness) and the four writers, each held by
# its binding's condition to its own object.
readonly renders_bucket=example-renders
readonly renders_res="//storage.googleapis.com/projects/_/buckets/$renders_bucket"
readonly renders_admin=renders-admin@example-project.iam.gserviceaccount.com
readonly render_writers=(writer-a@example-project.iam.gserviceaccount.com=program-a/object
  writer-b@example-project.iam.gserviceaccount.com=program-b/object writer-c@example-project.iam.gserviceaccount.com=program-c/object
  writer-d@example-project.iam.gserviceaccount.com=program-d/object)
# render_condition OBJECT: the condition that holds a writer's binding to OBJECT alone.
render_condition() { printf 'resource.name == "projects/_/buckets/%s/objects/%s"' "$renders_bucket" "$1"; }
# renders_allowances: the allowances --report lists for the renders flags every run passes.
renders_allowances() {
  jq -nc --arg admin "$renders_admin" '[{flag: "--renders-admin", value: $admin}] + [$ARGS.positional[] | {flag: "--render-writer", value: .}]' \
    --args "${render_writers[@]}"
}
# Example Kubernetes UIDs, each a lower-case UUID as Kubernetes makes every metadata.uid (sa_uid
# plants one on a ServiceAccount): the broker's, another ServiceAccount's, ci/runner's on two
# clusters, agent-sessions/runner-w's, and one that no ServiceAccount of any world holds.
readonly broker_uid=3f6c2a9e-8b1d-4e7a-9c5f-0d2b4a6e8c10
readonly other_uid=7a1e5c3b-2d4f-4a6b-8e9d-1c3f5a7b9d20
readonly ci_uid=5d2e8f1a-6b3c-4d7e-9f0a-1b2c3d4e5f60
readonly ci_uid2=8c4a2e6f-1d3b-4f5a-a7c9-2e4f6a8c0b12
# shellcheck disable=SC2034 # test-rows-fence-1.sh reads it
readonly runner_uid=2b7d9f1c-3e5a-4c6b-8d0f-a1c3e5f7b9d2
readonly unlisted_uid=9e8d7c6b-5a4f-4e3d-b2c1-0f9e8d7c6b5a

# The fakes, written into $fake_bin.
# shellcheck source=packages/envoy/infra/scripts/operator-token-minters/test-fakes.sh
. "$script_dir/operator-token-minters/test-fakes.sh"

# --- The world. ---

# edit FILE JQ [ARGS...]: rewrites a world JSON file through a jq program. The program and the file
# come first: after --args, jq takes every word as a positional string. The shell holds jq's output
# and writes it back, so the edit starts jq alone: $( ... ) drops the last line break jq prints,
# which the write puts back unless jq printed nothing.
edit() {
  local file="$1" program="$2" next
  shift 2
  next="$(jq "$program" "$file" "$@")"
  printf '%s' "${next:+$next$'\n'}" >"$file"
}
# subject_grant CLUSTER SUBJECT VERB GROUP RESOURCE SUBRESOURCE GRANT_NAMESPACE RESOURCE_NAME: one
# RBAC grant to SUBJECT, a JSON subject (sa_subject, group_subject, user_subject) on that cluster; an
# empty GRANT_NAMESPACE is a ClusterRoleBinding's, and an empty RESOURCE_NAME names no resource. The
# edit that adds it builds it, so no other jq starts.
subject_grant() {
  local cluster="$1" subject="$2" verb="$3" group="$4" resource="$5" sub="$6" namespace="$7" name="$8"
  edit "$world/clusters/$cluster/grants.json" '. + [{subject: $s, verb: $v, group: $g, resource: $r, subresource: $sub,
      namespace: (if $ns == "" then null else $ns end), name: (if $n == "" then null else $n end),
      binding: "a planted binding"}]' \
    --argjson s "$subject" --arg v "$verb" --arg g "$group" --arg r "$resource" --arg sub "$sub" --arg ns "$namespace" --arg n "$name"
}
# plain VALUE...: whether each VALUE holds letters, digits and . _ : @ / - alone, which jq writes in
# a JSON string as they are (the fakes' plain, in test-fakes.sh).
plain() {
  local value
  for value in "$@"; do
    [[ "$value" != *[!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:@/-]* ]] || return 1
  done
}
# sa_subject NAMESPACE NAME, group_subject NAME, user_subject NAME: a JSON subject, the bytes jq -nc
# prints for it: by the shell, with no process, where its names are plain, else by jq.
sa_subject() {
  if plain "$1" "$2"; then
    printf '{"kind":"ServiceAccount","namespace":"%s","name":"%s"}\n' "$1" "$2"
  else
    jq -nc --arg ns "$1" --arg n "$2" '{kind: "ServiceAccount", namespace: $ns, name: $n}'
  fi
}
group_subject() {
  if plain "$1"; then printf '{"kind":"Group","name":"%s"}\n' "$1"; else jq -nc --arg n "$1" '{kind: "Group", name: $n}'; fi
}
user_subject() {
  if plain "$1"; then printf '{"kind":"User","name":"%s"}\n' "$1"; else jq -nc --arg n "$1" '{kind: "User", name: $n}'; fi
}
# iam ATTACHED ROLE MEMBER...: one IAM binding.
iam() {
  local attached="$1" role="$2"
  shift 2
  edit "$world/iam.json" '. + [{attached: $a, role: $r, members: $ARGS.positional}]' --arg a "$attached" --arg r "$role" --args "$@"
}
# iam_if ATTACHED ROLE CONDITION MEMBER...: one IAM binding under a condition expression.
iam_if() {
  local attached="$1" role="$2" condition="$3"
  shift 3
  edit "$world/iam.json" '. + [{attached: $a, role: $r, condition: {expression: $c}, members: $ARGS.positional}]' \
    --arg a "$attached" --arg r "$role" --arg c "$condition" --args "$@"
}
# unbind ATTACHED ROLE: removes the world's bindings of that role on that resource.
unbind() { edit "$world/iam.json" 'map(select((.attached == $a and .role == $r) | not))' --arg a "$1" --arg r "$2"; }
# edit_roles PROGRAM [ARGS...]: rewrites the world's role table, roles.json, through a jq program as
# edit does (its input is the table, or null where the world holds none yet; it yields one table:
# role names, each holding its permissions), and with it, for each role the table holds, the fake
# gcloud's answer to `iam roles describe ROLE`: describe/role-<ROLE, each % made %25, each / %2F
# and each line break %0A> (two roles never share a file, and an empty name, . or .. is a file name
# too), holding what the fake printed when it read the table with a jq of its own. A role the write
# takes out of the table loses its file, by rm (no write of the test's takes one out). Every write
# of roles.json is this one, so each answer is its table's, and the fake answers with no process.
# The one jq that edits the table prints the answers after it, each after a line `+<file>` (a role
# taken out: `-<file>` alone), which no line of a pretty-printed object starts with, so the shell
# splits them by those lines.
edit_roles() {
  local program="$1" input=(-n) out entry name gone=()
  shift
  [ ! -e "$world/roles.json" ] || input=("$world/roles.json")
  out="$(jq -r 'def answer_file: "role-" + (gsub("%"; "%25") | gsub("/"; "%2F") | gsub("\n"; "%0A"));
    (. // {} | keys) as $before | ('"$program"') as $t
    | $t,
      ($t | to_entries[] | "+\(.key | answer_file)", {name: .key, title: .key, stage: "GA", etag: "AA==", includedPermissions: .value}),
      ($before - ($t | keys) | .[] | "-\(answer_file)")' "${input[@]}" "$@")"
  entry="${out%%$'\n'[-+]*}"
  printf '%s' "${entry:+$entry$'\n'}" >"$world/roles.json"
  out="${out:${#entry}}"
  while [ -n "$out" ]; do
    out="${out:1}"
    entry="${out%%$'\n'[-+]*}"
    out="${out:${#entry}}"
    name="${entry%%$'\n'*}"
    if [ "${name:0:1}" = + ]; then
      printf '%s\n' "${entry#*$'\n'}" >"$world/describe/${name:1}"
    else
      gone+=("$world/describe/${name:1}")
    fi
  done
  [ "${#gone[@]}" -eq 0 ] || rm -f -- "${gone[@]}"
}
# role ROLE PERMISSION...: ROLE in the world's role table, holding the PERMISSIONs alone, over any
# role of that name.
role() { edit_roles '. + {($r): $ARGS.positional}' --arg r "$1" --args "${@:2}"; }
# add_sa CLUSTER NAMESPACE NAME: one more ServiceAccount, and its namespace, on a cluster's world.
add_sa() {
  edit "$world/clusters/$1/serviceaccounts.json" '. + [{namespace: $ns, name: $n}]' --arg ns "$2" --arg n "$3"
  grep -qxF -- "$2" "$world/clusters/$1/namespaces" || echo "$2" >>"$world/clusters/$1/namespaces"
}
# sa_uid CLUSTER NAMESPACE NAME UID: the ServiceAccount NAMESPACE/NAME of a cluster's world holds
# the metadata.uid UID (the fake answers uid-<namespace>-<name>, no UUID, for one that holds none);
# fails the row when the world holds no such ServiceAccount, so a plant that missed cannot pass.
sa_uid() {
  jq -e --arg ns "$2" --arg n "$3" 'any(.[]; .namespace == $ns and .name == $n)' "$world/clusters/$1/serviceaccounts.json" >/dev/null ||
    fail "sa_uid: cluster $1 holds no ServiceAccount $2/$3"
  edit "$world/clusters/$1/serviceaccounts.json" 'map(if .namespace == $ns and .name == $n then .uid = $u else . end)' \
    --arg ns "$2" --arg n "$3" --arg u "$4"
}
# uid_member UID [POOL [NUMBER]]: the Workload Identity member that names a ServiceAccount by its UID,
# of the workload pool POOL (this project's, $project.svc.id.goog, when empty or not given) of the
# project number NUMBER (this project's when not given).
uid_member() {
  printf '%s\n' "principal://iam.googleapis.com/projects/${3:-$number}/locations/global/workloadIdentityPools/${2:-$project.svc.id.goog}/kubernetes.serviceaccount.uid/$1"
}
# add_cluster NAME LOCATION: a second cluster, whose system namespaces' controllers may make
# namespaces and ServiceAccounts, as a cluster's own controllers may.
add_cluster() {
  edit "$world/clusters.json" '. + [{name: $n, location: $l, status: "RUNNING"}]' --arg n "$1" --arg l "$2"
  make_cluster "$1"
}
# make_cluster NAME: a cluster's own world (its namespaces, ServiceAccounts and grants) and no
# entry in the project's list, as a fleet member in another project or outside GKE has; its pods
# are kube-system's kube-dns, running on a node, whose ServiceAccount holds no right asked, as every
# GKE cluster runs kube-system's pods (node_escape's census witness).
make_cluster() {
  mkdir -p "$world/clusters/$1"
  printf '%s\n' default kube-system gke-managed-system gmp-system apps >"$world/clusters/$1/namespaces"
  jq -n '[{namespace: "kube-system", name: "namespace-controller"}, {namespace: "gke-managed-system", name: "addon-manager"},
          {namespace: "gmp-system", name: "collector"}, {namespace: "default", name: "default"}, {namespace: "apps", name: "deployer"}]' \
    >"$world/clusters/$1/serviceaccounts.json"
  jq -n '[{metadata: {namespace: "kube-system", name: "kube-dns-5c6f9b8d4-x2k7q"},
           spec: {serviceAccountName: "kube-dns", nodeName: "node-1"}, status: {phase: "Running"}}]' >"$world/clusters/$1/pods.json"
  echo '[]' >"$world/clusters/$1/grants.json"
  subject_grant "$1" "$(sa_subject kube-system namespace-controller)" create "" namespaces "" "" ""
  subject_grant "$1" "$(sa_subject gke-managed-system addon-manager)" create "" serviceaccounts "" "" ""
  subject_grant "$1" "$(sa_subject gmp-system collector)" create "" namespaces "" "" ""
}
# add_member JSON: one more membership of the fleet, last in its list: {id, location, gke:
# {project, location, cluster}} for a GKE cluster, else {id, location, cluster: <its world's name>}.
add_member() { edit "$world/fleet.json" '.memberships += [$m]' --argjson m "$1"; }
# A GKE member of the fleet in another project, example-grade (project number 222222222222), whose
# cluster is grade-cluster.
grade_member() {
  make_cluster grade-cluster
  add_member '{"id": "grade", "location": "global", "gke": {"project": "example-grade", "location": "us-east1", "cluster": "grade-cluster"}}'
  mkdir -p "$world/numbers"
  echo 222222222222 >"$world/numbers/example-grade"
}
# cluster_admin CLUSTER SUBJECT: the built-in cluster-admin role bound to SUBJECT there.
cluster_admin() { subject_grant "$1" "$2" "*" "*" "*" "*" "" ""; }
# shellcheck disable=SC2034 # the pool row files read it
grade_step="live: Workload Identity on fleet member grade (cluster example-grade/us-east1/grade-cluster)"
# shellcheck disable=SC2034 # test-rows-pool-1.sh, test-rows-pool-3.sh and test-rows-pool-4.sh read it
fleet_step="live: Workload Identity: the fleet of project $project"
# A fleet member that is no GKE cluster, edge, on the cluster edge-cluster.
edge_member() {
  make_cluster edge-cluster
  add_member '{"id": "edge", "location": "global", "cluster": "edge-cluster"}'
}
# refuse_live: every live step refused (the operator's cluster's reviews and Policy Analyzer), so
# each finding a run prints is the code read's.
refuse_live() {
  : >"$world/clusters/operator-cluster/refuse-sar"
  : >"$world/refuse-analyze"
}
# hook_config SELECTOR CLIENT [RULES]: one MutatingWebhookConfiguration, hook-config, of one webhook,
# pods.example.com, calling CLIENT; SELECTOR exclude names the guarded namespaces out, legion names
# legion alone in, and empty sets none; RULES, a JSON array, its rules (none when absent).
hook_config() {
  jq -n --arg selector "${1:-}" --argjson client "$2" --argjson rules "${3:-null}" '[{kind: "MutatingWebhookConfiguration", metadata: {name: "hook-config"},
    webhooks: [{name: "pods.example.com", clientConfig: $client}
      + (if $selector == "exclude" then {namespaceSelector: {matchExpressions: [{key: "kubernetes.io/metadata.name", operator: "NotIn",
          values: ["envoy-operator", "secrets-broker"]}]}}
         elif $selector == "legion" then {namespaceSelector: {matchLabels: {"kubernetes.io/metadata.name": "legion"}}}
         else {} end)
      + (if $rules != null then {rules: $rules} else {} end)]}]'
}
# The broker's pod fence's world (broker-fence.sh), which the rows of test-rows-fence-1.sh to
# test-rows-fence-4.sh and the report fixture's (z) run in: comment-delivery's Google account and
# its resource, the broker's Workload Identity member, and the contract the check under test carries.
readonly comment_delivery=comment-delivery@example-project.iam.gserviceaccount.com
# shellcheck disable=SC2034 # test-rows-fence-1.sh and test-rows-iam-5.sh read it
readonly comment_delivery_res="//iam.googleapis.com/projects/$project/serviceAccounts/$comment_delivery"
readonly fence_wi_member="serviceAccount:example-project.svc.id.goog[dispatch/envoy-broker]"
fence_contract="$(dirname "$check")/operator-token-minters/broker-fence.json"
readonly fence_contract
# fence_objects: the fence the rows' worlds hold: each policy and binding broker-fence.json holds by
# its spec, as reviewed, and, for the two it holds by a digest alone (the workload policies, whose
# rules name a private account), this test's own example policy of that name. No world here can hash
# to those digests, so the rows run fence_check, a copy whose contract holds the example's digests;
# (fg) holds the check itself to refusing the example.
fence_objects() {
  jq '
    [["apps", "deployments"], ["apps", "replicasets"], ["apps", "statefulsets"], ["apps", "daemonsets"], ["batch", "jobs"], ["batch", "cronjobs"]] as $workloads
    | "request.userInfo.username == \u0027broker-ci@example-project.iam.gserviceaccount.com\u0027 || !(has(object.spec.template.spec.serviceAccountName) && object.spec.template.spec.serviceAccountName == \u0027envoy-broker\u0027)" as $workload
    | [.objects[] | {apiVersion: "admissionregistration.k8s.io/v1", kind, metadata: {name}}
       + if .digest then
           (if .name == "broker-workload-create" then "CREATE" else "UPDATE" end) as $op
           | {spec: {failurePolicy: "Fail",
               matchConstraints: {resourceRules: [$workloads[] | {apiGroups: [.[0]], apiVersions: ["v1"], operations: [$op], resources: [.[1]]}]},
               validations: [{expression: $workload, message: "only broker CI names the broker'"'"'s account in a workload"}]}}
         else {spec} end]' "$fence_contract"
}
# script_copy NAME: a copy of the script and its parts under the test's temporary directory, for a
# row that breaks or removes one part; prints the copy's script path, for run_script.
script_copy() {
  local copy="$temporary_dir/copy-$1"
  rm -rf "$copy"
  mkdir -p "$copy"
  cp "$check" "$copy/operator-token-minters.sh"
  cp -r "$(dirname "$check")/operator-token-minters" "$copy/"
  printf '%s' "$copy/operator-token-minters.sh"
}
# fence_check: the copy of the check under test whose broker-fence.json holds fence_objects' example
# policies by their digests, as the check's own broker-fence.jq and broker-fence.sh compute them;
# fence_example_digests: those digests by policy name.
fence_check="$(script_copy fence-check)"
readonly fence_check
fence_objects | jq -c -L "$(dirname "$check")/operator-token-minters" --slurpfile contract "$fence_contract" \
  'include "rec"; include "broker-fence"; [objs] | fence_read($contract[0]) | if .state == "read" then . else error("the example fence is \(.state)") end' \
  >"$temporary_dir/fence-example-read.json"
# example_digests READ: sets fence_example_digests to {"<name>":"sha256:<hex>",...} as jq -c prints
# it, for each policy fence_read's answer READ holds by a digest (null for none). A digest is the
# sha256 of the spec as jq -S -c prints it, line break included. One jq prints each policy's name,
# as a JSON string, and its spec, a line each, so one sha256sum hashes every spec, each written to
# a file of its own.
example_digests() {
  local text lines sums files=() i sum
  text="$(jq -S -c '.objects[] | select(.digest != "") | (.name | tostring), .spec' "$1")"
  fence_example_digests=null
  [ -n "$text" ] || return 0
  mapfile -t lines <<<"$text"
  for ((i = 1; i < ${#lines[@]}; i += 2)); do
    files+=("$temporary_dir/fence-example-spec-$i")
    printf '%s\n' "${lines[i]}" >"${files[-1]}"
  done
  text="$(sha256sum -- "${files[@]}")"
  mapfile -t sums <<<"$text"
  fence_example_digests=""
  for ((i = 0; i < ${#sums[@]}; i++)); do
    # sha256sum starts the line of a file name holding a backslash or a line break with a backslash
    sum="${sums[i]%% *}"
    fence_example_digests+=",${lines[2 * i]}:\"sha256:${sum#\\}\""
  done
  fence_example_digests="{${fence_example_digests:1}}"
}
example_digests "$temporary_dir/fence-example-read.json"
readonly fence_example_digests
jq --argjson digests "$fence_example_digests" '.objects |= map(if .digest then .digest = $digests[.name] else . end)' "$fence_contract" \
  >"$(dirname "$fence_check")/operator-token-minters/broker-fence.json"

# fence_world: the base world with the broker in dispatch: its ServiceAccount, bound to the broker's
# Google account through Workload Identity; its pod, which takes the broker's database login, and
# Dispatch's own, which takes dispatch-dispatch, each Secret declared by the Secret render, as the
# dispatch/ and broker/ programs declare them; the example fence (fence_objects) in the render and
# on the cluster as GKE returns it (each policy with GKE's selector skipping its own namespaces, and
# the API server's matchPolicy, objectSelector and scope, which the check must read as left out);
# and the grants the fence answers: comment-delivery's exec, dispatch-measure's exec and
# legion/worker's port forward in dispatch (row fk plants dispatch-measure's pod patch, which is no
# credit). fence_world_build makes it, once a row file's process (world_once).
fence_world() { world_once fence-world fence_world_build; }
fence_world_build() {
  base_world
  edit "$world/clusters/operator-cluster/serviceaccounts.json" '. + [{namespace: "dispatch", name: "envoy-broker", gsa: $b}, {namespace: "dispatch", name: "dispatch"},
    {namespace: "legion", name: "dispatch-measure"}]' --arg b "$broker"
  echo dispatch >>"$world/clusters/operator-cluster/namespaces"
  unbind "$broker_res" roles/iam.workloadIdentityUser
  iam "$broker_res" roles/iam.workloadIdentityUser "$fence_wi_member"
  jq -n '[{metadata: {namespace: "dispatch", name: "envoy-broker-7c9d5f-abcde"},
           spec: {serviceAccountName: "envoy-broker", containers: [{name: "broker",
             env: [{name: "BROKER_DATABASE_URL", valueFrom: {secretKeyRef: {name: "envoy-broker-db", key: "url"}}}]}]}},
          {metadata: {namespace: "dispatch", name: "dispatch-6b8f4c-fghij"},
           spec: {serviceAccountName: "dispatch", containers: [{name: "dispatch", envFrom: [{secretRef: {name: "dispatch-dispatch"}}]}]}}]' \
    >"$world/clusters/operator-cluster/pods.json"
  edit "$world/secret-render.json" '.items += [{apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {namespace: "dispatch", name: "dispatch-dispatch"}},
    {apiVersion: "v1", kind: "Secret", type: "Opaque", metadata: {namespace: "dispatch", name: "envoy-broker-db"}}]'
  fence_objects >"$world/fence.json"
  edit "$world/render.json" '.items += $f[0]
    + [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "comment-delivery", namespace: "dispatch"},
        rules: [{apiGroups: [""], resources: ["pods/exec"], verbs: ["get", "create"]}]},
       {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "comment-delivery", namespace: "dispatch"},
        roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "comment-delivery"},
        subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: $cd}]}]' \
    --slurpfile f "$world/fence.json" --arg cd "$comment_delivery"
  jq '[.[] | .metadata += {uid: "uid-\(.metadata.name)", resourceVersion: "7001", generation: (if .kind == "ValidatingAdmissionPolicy" then 3 else 1 end)}
        | .spec |= (if has("matchConstraints") then
                 .matchConstraints += {matchPolicy: "Equivalent", objectSelector: {}, namespaceSelector: {matchExpressions: [
                   {key: "kubernetes.io/metadata.name", operator: "NotIn", values: ["kube-system", "gke-gmp-system", "gke-managed-cim"]}]}}
                 | .matchConstraints.resourceRules |= map(. + {scope: "*"})
               else .matchResources += {matchPolicy: "Equivalent", objectSelector: {}} end)]' \
    "$world/fence.json" >"$world/clusters/operator-cluster/admission-policies.json"
  subject_grant operator-cluster "$(user_subject "$comment_delivery")" create "" pods exec dispatch ""
  subject_grant operator-cluster "$(user_subject "$comment_delivery")" get "" pods exec dispatch ""
  subject_grant operator-cluster "$(sa_subject legion dispatch-measure)" create "" pods exec dispatch ""
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods portforward dispatch ""
}
# fence_edit WHERE PROGRAM [ARGS...]: rewrites each fence object of the render (WHERE declared), of
# the cluster (live) or of both through a jq program over one object.
fence_edit() {
  local where="$1" program="$2"
  shift 2
  [ "$where" = live ] || edit "$world/render.json" ".items |= map($program)" "$@"
  [ "$where" = declared ] || edit "$world/clusters/operator-cluster/admission-policies.json" "map($program)" "$@"
}
# fence_run ARGS...: the check pinned to fence_objects (fence_check, or run_script's copy when a row
# names one) with the full flags, the broker as dispatch/envoy-broker with its database login there,
# then ARGS, against the current world; sets output and status as run does.
# shellcheck disable=SC2120 # the row files pass ARGS; this file's one call, in fence_pod_change_shared, passes none
fence_run() { run_script="${run_script:-$fence_check}" run --broker-workload dispatch/envoy-broker --db-secret dispatch/envoy-broker-db "$@"; }
# The CREDIT and ALLOWANCE lines (fa) wants, and the FINDING lines the same grants are once the fence
# is not credited. A credit's sentence names the use the policy refuses; the allowance's, the
# residual of broker-fence.json.
credit_line() { echo "CREDIT $1: $2, its use on envoy-broker-* pods refused by the ValidatingAdmissionPolicy $3 (bound Deny, failurePolicy Fail), declared and live alike"; }
fence_residual="$(jq -r .residual.text "$fence_contract")"
readonly fence_residual
allowance_line() { echo "ALLOWANCE $1: $2, $fence_residual"; }
# The NO CREDIT reason for a pod outside the fence's names, before the pods it names (rows fb, zd, ze
# and zl).
# shellcheck disable=SC2034 # test-rows-fence-2.sh and test-rows-fence-5.sh read it
readonly fence_outside_why="pods of dispatch run as envoy-broker, take a Secret of the broker's, or take a Secret no --secret-render declares (whose token it may hold, since the check reads no Secret), under a name the fence's connect rule does not hold (envoy-broker-*)"
fence_credits_want=(
  "serviceAccount:$comment_delivery|create pods/exec in dispatch|broker-pod-connect"
  "serviceAccount:$comment_delivery|get pods/exec in dispatch|broker-pod-connect"
  "system:serviceaccount:legion:dispatch-measure|create pods/exec in dispatch|broker-pod-connect"
  "system:serviceaccount:legion:worker|create pods/portforward in dispatch|broker-pod-connect"
  "serviceAccount:$comment_delivery|create pods/exec in dispatch, declared by RoleBinding dispatch/comment-delivery|broker-pod-connect"
  "serviceAccount:$comment_delivery|get pods/exec in dispatch, declared by RoleBinding dispatch/comment-delivery|broker-pod-connect"
)
want_fence_credits() {
  local entry principal right policy
  for entry in "${fence_credits_want[@]}"; do
    IFS='|' read -r principal right policy <<<"$entry"
    want_line "$(credit_line "$principal" "$right" "$policy")" "$1"
    want_line "$(allowance_line "$principal" "$right")" "$1"
  done
}
want_fence_findings() {
  local entry principal right policy
  for entry in "${fence_credits_want[@]}"; do
    IFS='|' read -r principal right policy <<<"$entry"
    want_line "FINDING $principal: $right" "$1"
  done
  [ "$(count_prefix "CREDIT ")" -eq 0 ] || fail "$1: a CREDIT line"
  [ "$(count_prefix "ALLOWANCE ")" -eq 0 ] || fail "$1: an ALLOWANCE line"
}
# become_shared RESOURCE WAY...: rows (ai) and (aq), who can become a ServiceAccount with a finding,
# every way in one world and one run. RESOURCE, when not empty, is the one namespaced, creatable
# resource the world's discovery lists (api-resources), for a way on a custom resource. ci/runner
# may create pods in envoy-operator, and each WAY, `verb|group|resource|subresource|name=the right
# the run names` (an empty or left-out name names none), is granted in ci to a becomer of its own,
# deploy/bot-<its place among the WAYs>, in deploy, which no grant gives a right in, so each chain
# names ci/runner alone. The run must exit 1, its last line must count its FINDING and UNKNOWN lines
# (want_recorded), and each WAY's line must name its own becomer.
become_shared() {
  local resource_line="$1" way verb group resource sub name i=0
  shift
  base_world
  [ -z "$resource_line" ] || echo "$resource_line" >"$world/clusters/operator-cluster/api-resources"
  add_sa operator-cluster ci runner
  subject_grant operator-cluster "$(sa_subject ci runner)" create "" pods "" envoy-operator ""
  for way in "$@"; do
    i=$((i + 1))
    IFS='|' read -r verb group resource sub name <<<"${way%%=*}"
    add_sa operator-cluster deploy "bot-$i"
    subject_grant operator-cluster "$(sa_subject deploy "bot-$i")" "$verb" "$group" "$resource" "$sub" ci "$name"
  done
  run
  want_status 1 "deploy/bot-1 to bot-$#, each with one way to become ci/runner in ci"
  want_recorded "deploy/bot-1 to bot-$#, each with one way to become ci/runner in ci"
  i=0
  for way in "$@"; do
    i=$((i + 1))
    want_line "FINDING system:serviceaccount:deploy:bot-$i: ${way#*=} in ci, so it can become system:serviceaccount:ci:runner, which can create pods in envoy-operator" \
      "deploy/bot-$i with ${way#*=} in ci"
  done
}
# fence_pod_change_shared SUBRESOURCE CREDIT ENTRY...: rows (fk) and (fh), a change of a pod in
# dispatch (SUBRESOURCE empty) or of its ephemeral containers (SUBRESOURCE ephemeralcontainers) is
# no credit, every ENTRY in one world and one run. Each ENTRY, `verb|who`, grants VERB on that pods
# resource in dispatch to legion/WHO, a ServiceAccount of fence_world's that holds a grant the fence
# credits. The run must exit 1, its last line must count its FINDING and UNKNOWN lines
# (want_recorded), each ENTRY's finding must be on a line of its own, no line may hold `CREDIT
# system:serviceaccount:legion:WHO: VERB CREDIT`, and the fence's credits stand (want_fence_credits).
fence_pod_change_shared() {
  local sub="$1" credit="$2" entry verb who right what
  shift 2
  right="pods${sub:+/$sub}"
  what="patch or update of $right in dispatch, each on a ServiceAccount of its own"
  fence_world
  for entry in "$@"; do
    IFS='|' read -r verb who <<<"$entry"
    subject_grant operator-cluster "$(sa_subject legion "$who")" "$verb" "" pods "$sub" dispatch ""
  done
  # shellcheck disable=SC2119 # fence_run's ARGS are flags for the check; this run takes none
  fence_run
  want_status 1 "$what"
  want_recorded "$what"
  for entry in "$@"; do
    IFS='|' read -r verb who <<<"$entry"
    want_line "FINDING system:serviceaccount:legion:$who: $verb $right in dispatch" "legion/$who with $verb $right in dispatch"
    ! has_prefix "CREDIT system:serviceaccount:legion:$who: $verb $credit" ||
      fail "legion/$who with $verb $right in dispatch: the grant is credited"
  done
  want_fence_credits "$what"
}

# The checked permissions of roles/container.admin, as `gcloud iam roles describe` lists them, with
# a few beside them it also holds.
readonly container_admin=(
  container.clusterRoleBindings.create container.clusterRoleBindings.get container.clusterRoleBindings.update
  container.clusterRoles.bind container.clusterRoles.escalate container.clusters.get container.clusters.impersonate
  container.cronJobs.create container.cronJobs.update container.daemonSets.create container.daemonSets.update
  container.deployments.create container.deployments.update container.jobs.create container.jobs.update
  container.namespaces.create container.namespaces.update container.nodes.proxy container.pods.attach container.pods.create container.pods.exec container.pods.get
  container.pods.portForward container.pods.update container.replicaSets.create container.replicaSets.update
  container.replicationControllers.create container.replicationControllers.update
  container.mutatingWebhookConfigurations.create container.mutatingWebhookConfigurations.update
  container.validatingWebhookConfigurations.create container.validatingWebhookConfigurations.update
  container.certificateSigningRequests.approve container.certificateSigningRequests.create container.clusters.update
  container.roleBindings.create container.roleBindings.update container.roles.bind container.roles.escalate
  container.secrets.create container.secrets.get container.secrets.list container.secrets.update container.serviceAccounts.create
  container.serviceAccounts.createToken container.serviceAccounts.update
  container.statefulSets.create container.statefulSets.update container.subjectAccessReviews.create
  resourcemanager.projects.get
)

# broker_secret NAME ADMIN: the broker's view of its secret NAME, stored at human tier with the admin
# tag ADMIN ("true", or "" for none), as the fake's secrets describe and list answer it.
broker_secret() {
  jq -n --arg name "$1" --arg admin "$2" --arg slug "agent-secrets-$(printf '%s' "$1" | tr 'A-Z_' 'a-z-')" '{
    name: $name, store: "GCP Secret Manager project 123456789012", secret_name: "projects/123456789012/secrets/\($slug)",
    owner: "owner@example.com", tier: "human", type: "google-service-account", github_owners: "",
    requesters: "owner@example.com", scopes: "", admin: $admin, max_grant: "1h", default_grant: "", has_value: true,
    created: "2026-11-17T12:00:00Z", last_changed: "2026-11-17T12:00:00Z", versions: {"1": ["ENABLED"]}}' >"$world/secrets/$1.json"
}
# The Pulumi preview step used by the base world and preview_step; rows that add outputs use it too.
readonly preview_step_jq='
  def step($name; $type; $inputs): {op: "same", urn: "urn:pulumi:example::iam::\($type)::\($name)", provider: "example-provider",
    newState: {urn: "urn:pulumi:example::iam::\($type)::\($name)", custom: true, type: $type, inputs: $inputs}};'
build_world() {
  mkdir -p "$world/clusters/operator-cluster" "$world/secrets" "$world/describe"
  printf '%s\n' "$project" >"$world/project"
  printf '%s\n' "$number" >"$world/number"
  jq -n '[{name: "operator-cluster", location: "us-central1", status: "RUNNING", autopilot: {enabled: true}}]' >"$world/clusters.json"
  # The pool project's fleet, holding the operator's cluster alone.
  jq -n --arg p "$project" '{project: $p, unreachable: [],
    memberships: [{id: "operator-cluster", location: "global", gke: {project: $p, location: "us-central1", cluster: "operator-cluster"}}]}' \
    >"$world/fleet.json"
  printf '%s\n' default kube-system legion agent-sessions legion-abc123-sessions envoy-operator secrets-broker example-db \
    >"$world/clusters/operator-cluster/namespaces"
  jq -n --arg worker "$worker_gsa" --arg gsa "$gsa" --arg broker "$broker" '[
    {namespace: "legion", name: "default"}, {namespace: "legion", name: "worker", gsa: $worker},
    {namespace: "agent-sessions", name: "agent-session"}, {namespace: "legion-abc123-sessions", name: "default"},
    {namespace: "kube-system", name: "generic-garbage-collector"}, {namespace: "envoy-operator", name: "envoy-operator", gsa: $gsa},
    {namespace: "secrets-broker", name: "secrets-broker", gsa: $broker}]' >"$world/clusters/operator-cluster/serviceaccounts.json"
  echo '[]' >"$world/clusters/operator-cluster/grants.json"
  # The operator's own Role, bound to its Google service account alone.
  local user
  user="$(user_subject "$gsa")"
  subject_grant operator-cluster "$user" create "" serviceaccounts token envoy-operator envoy-operator
  subject_grant operator-cluster "$user" create "" pods "" envoy-operator ""
  subject_grant operator-cluster "$user" create batch jobs "" envoy-operator ""

  local owner_perms=("${container_admin[@]}" iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
    iam.serviceAccounts.signJwt iam.serviceAccounts.signBlob iam.serviceAccounts.actAs iam.serviceAccounts.implicitDelegation
    iam.serviceAccountKeys.create cloudsql.users.create cloudsql.users.update secretmanager.versions.access storage.objects.get
    gkehub.memberships.create gkehub.memberships.update resourcemanager.projects.setIamPolicy resourcemanager.folders.setIamPolicy
    resourcemanager.organizations.setIamPolicy iam.serviceAccounts.setIamPolicy secretmanager.secrets.setIamPolicy iam.roles.update
    deploymentmanager.deployments.create deploymentmanager.deployments.update)
  # Every base role in one write of the table (edit_roles): a word ROLE: starts ROLE, which holds the
  # words after it alone, as role writes it.
  local base_roles=(
    roles/container.admin: "${container_admin[@]}"
    roles/owner: "${owner_perms[@]}"
    roles/iam.serviceAccountTokenCreator: iam.serviceAccounts.get iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
      iam.serviceAccounts.implicitDelegation iam.serviceAccounts.list iam.serviceAccounts.signBlob iam.serviceAccounts.signJwt
      resourcemanager.projects.get resourcemanager.projects.list
    roles/iam.serviceAccountKeyAdmin: iam.serviceAccountKeys.create iam.serviceAccountKeys.delete iam.serviceAccountKeys.disable
      iam.serviceAccountKeys.enable iam.serviceAccountKeys.get iam.serviceAccountKeys.list iam.serviceAccounts.get iam.serviceAccounts.list
      resourcemanager.projects.get resourcemanager.projects.list
    roles/iam.serviceAccountUser: iam.serviceAccounts.actAs iam.serviceAccounts.get iam.serviceAccounts.list resourcemanager.projects.get
      resourcemanager.projects.list
    roles/iam.workloadIdentityUser: iam.serviceAccounts.get iam.serviceAccounts.getAccessToken iam.serviceAccounts.getOpenIdToken
      iam.serviceAccounts.list
    roles/cloudsql.admin: cloudsql.instances.get cloudsql.users.create cloudsql.users.delete cloudsql.users.get cloudsql.users.list
      cloudsql.users.update resourcemanager.projects.get
    roles/secretmanager.secretAccessor: resourcemanager.projects.get resourcemanager.projects.list secretmanager.versions.access
    roles/storage.objectViewer: resourcemanager.projects.get resourcemanager.projects.list storage.objects.get storage.objects.list
    roles/container.serviceAgent: container.pods.create container.pods.update container.serviceAccounts.createToken container.secrets.get
    roles/viewer: container.pods.get resourcemanager.projects.get storage.objects.list
    # Its deployments.* names read with `gcloud iam roles describe roles/deploymentmanager.editor` on
    # 2026-11-23.
    roles/deploymentmanager.editor: deploymentmanager.deployments.cancelPreview deploymentmanager.deployments.create
      deploymentmanager.deployments.delete deploymentmanager.deployments.get deploymentmanager.deployments.list
      deploymentmanager.deployments.stop deploymentmanager.deployments.update resourcemanager.projects.get
    # Its names checked against `gcloud iam roles describe roles/gkehub.admin` on 2026-11-21.
    roles/gkehub.admin: gkehub.features.create gkehub.features.update gkehub.memberships.create gkehub.memberships.delete
      gkehub.memberships.get gkehub.memberships.list gkehub.memberships.update gkehub.membershipbindings.create
      gkehub.membershipbindings.update gkehub.namespaces.create gkehub.namespaces.update gkehub.rbacrolebindings.create
      gkehub.rbacrolebindings.update gkehub.scopes.create gkehub.scopes.list gkehub.scopes.setIamPolicy gkehub.scopes.update
      resourcemanager.projects.get
    # The IAM writers' roles, each name checked against `gcloud iam roles describe` on 2026-11-21, cut
    # to the permission the check names and a few beside it.
    roles/resourcemanager.projectIamAdmin: resourcemanager.projects.get resourcemanager.projects.getIamPolicy
      resourcemanager.projects.setIamPolicy
    roles/resourcemanager.folderIamAdmin: resourcemanager.folders.get resourcemanager.folders.getIamPolicy
      resourcemanager.folders.setIamPolicy
    roles/resourcemanager.organizationAdmin: resourcemanager.organizations.get resourcemanager.organizations.getIamPolicy
      resourcemanager.organizations.setIamPolicy
    roles/iam.serviceAccountAdmin: iam.serviceAccounts.create iam.serviceAccounts.get iam.serviceAccounts.getIamPolicy
      iam.serviceAccounts.setIamPolicy
    roles/secretmanager.admin: secretmanager.secrets.get secretmanager.secrets.getIamPolicy secretmanager.secrets.setIamPolicy
      secretmanager.versions.access
    roles/iam.roleAdmin: iam.roles.create iam.roles.get iam.roles.list iam.roles.update
    # Its storage names, and roles/run.serviceAgent's, read with `gcloud iam roles describe` on
    # 2026-11-26, cut to the names the renders step asks and a few beside them.
    roles/storage.admin: storage.buckets.get storage.buckets.getIamPolicy storage.buckets.setIamPolicy storage.buckets.update
      storage.managedFolders.setIamPolicy storage.objects.create storage.objects.delete storage.objects.get storage.objects.list
      storage.objects.update
    roles/run.serviceAgent: run.services.get storage.buckets.update storage.objects.create storage.objects.delete
      storage.objects.update
    roles/example.renderWrite: storage.objects.create storage.objects.delete
    roles/example.folderAdmin: storage.managedFolders.get storage.managedFolders.setIamPolicy
  )
  edit_roles 'reduce $ARGS.positional[] as $w ({table: {}};
      if $w | endswith(":") then .role = $w[:-1] | .table[.role] = [] else .table[.role] += [$w] end)
    | .table' --args "${base_roles[@]}"

  # No person holds anything here: nobody holds the operator identity standing, a person included
  # (INFRA-840's R16), so every person a row plants is a finding, and row (sp) plants each of the
  # shapes a person's grant takes. The group cluster-admins holds no binding here either; rows plant
  # its binding where they need one. No job mints the operator's token either: the broker's
  # roles/iam.serviceAccountTokenCreator on the operator's account, live and declared, is a finding
  # (R16 admits no automated job), which row (o) plants. Every analysis must still list a holder, as
  # a real one always does (an answer listing none reads UNKNOWN), so the organization's
  # roles/owner is held by a principal the reading accepts: the project's Compute Engine service
  # agent, Google's own, which nobody signs in as. That grant exists only so this fixture's analyses
  # list a holder with no person; no deployment grants an agent the organization's roles/owner, and
  # this is no pattern to copy.
  echo '[]' >"$world/iam.json"
  jq -n '{"group:cluster-admins@example.com": ["user:admin@example.com"]}' >"$world/groups.json"
  iam "$org_res" roles/owner "$compute_agent"
  iam "$project_res" roles/container.serviceAgent "serviceAccount:service-$number@container-engine-robot.iam.gserviceaccount.com"
  iam "$project_res" roles/viewer "serviceAccount:$ci_gsa"
  iam "$gsa_res" roles/iam.workloadIdentityUser "$wi_member"
  iam "$control_gsa_res" roles/iam.workloadIdentityUser "$control_wi_member"
  iam "$broker_res" roles/iam.workloadIdentityUser "$broker_wi_member"
  iam "$signing_res" roles/secretmanager.secretAccessor "serviceAccount:$gsa"
  iam "$renders_res" roles/storage.admin "serviceAccount:$renders_admin"
  local writer
  for writer in "${render_writers[@]}"; do
    iam_if "$renders_res" roles/example.renderWrite "$(render_condition "${writer#*=}")" "serviceAccount:${writer%%=*}"
  done

  # The broker's secrets under the prefix: the scratch secret ENVOY_OPERATOR_CONTROL alone, so the
  # admin-tag step finds no ENVOY_OPERATOR and sees the prefix holds the broker's secrets. A secret
  # that releases the operator's credential is a standing route whatever its tags (INFRA-840's
  # R16), so the clean world holds none; row (l) stores ENVOY_OPERATOR at each set of tags.
  broker_secret ENVOY_OPERATOR_CONTROL ""

  # The code: the RBAC render and the IAM program's preview, each declaring only what (a) allows, so
  # no person and no group; row (sp) declares a person in a preview of its own.
  jq -n --arg gsa "$gsa" '{apiVersion: "v1", kind: "List", items: [
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "envoy-operator-runtime", namespace: "envoy-operator"},
     rules: [{apiGroups: [""], resources: ["serviceaccounts/token"], resourceNames: ["envoy-operator"], verbs: ["create"]},
             {apiGroups: [""], resources: ["pods"], verbs: ["create"]}, {apiGroups: ["batch"], resources: ["jobs"], verbs: ["create"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "envoy-operator-runtime", namespace: "envoy-operator"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "envoy-operator-runtime"},
     subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: $gsa}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding", metadata: {name: "everyone-views"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "view"},
     subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "system:authenticated"}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role", metadata: {name: "sessions", namespace: "legion"},
     rules: [{apiGroups: [""], resources: ["pods", "pods/exec"], verbs: ["create", "delete"]}]},
    {apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding", metadata: {name: "sessions", namespace: "legion"},
     roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "sessions"},
     subjects: [{kind: "ServiceAccount", name: "worker", namespace: "legion"}]}]}' >"$world/render.json"
  # The Secret render: the broker's database login, --db-secret, as the broker's Secret program
  # declares it (a render that declares no Secret is UNKNOWN).
  jq -n '{apiVersion: "v1", kind: "List", items: [{apiVersion: "v1", kind: "Secret", type: "Opaque",
    metadata: {namespace: "example-db", name: "broker-db-login"}}]}' >"$world/secret-render.json"
  jq -n --arg p "$project" --arg gsa "$gsa" --arg wi "$wi_member" --arg ci "$ci_gsa" "$preview_step_jq"'
    {steps: [
      step("operator-workload"; "gcp:serviceaccount/iAMMember:IAMMember";
           {serviceAccountId: "projects/\($p)/serviceAccounts/\($gsa)", role: "roles/iam.workloadIdentityUser", member: $wi}),
      step("operator-reads-signing-key"; "gcp:secretmanager/secretIamMember:SecretIamMember";
           {project: $p, secretId: "projects/\($p)/secrets/hold-signing-example", role: "roles/secretmanager.secretAccessor", member: "serviceAccount:\($gsa)"}),
      step("ci-uses-a-key"; "gcp:kms/cryptoKeyIAMMember:CryptoKeyIAMMember";
           {cryptoKeyId: "projects/\($p)/locations/global/keyRings/example/cryptoKeys/example", role: "roles/cloudkms.cryptoKeyEncrypterDecrypter", member: "serviceAccount:\($ci)"}),
      {op: "delete", urn: "urn:pulumi:example::iam::gcp:projects/iAMMember:IAMMember::gone", provider: "example-provider",
       oldState: {type: "gcp:projects/iAMMember:IAMMember", inputs: {project: $p, role: "roles/owner", member: "serviceAccount:\($ci)"}}}
    ]}' >"$world/preview.json"
}
# The world (a) runs against, built once; base_world gives each row a fresh copy of it, whole, so
# the role answers under describe/ stay with their table.
readonly base="$temporary_dir/base"
build_world
mv "$world" "$base"
base_world() {
  rm -rf "$world"
  cp -a "$base" "$world"
}
# world_once NAME BUILD: a fresh copy of the world BUILD makes from the base, which a row file's
# process builds once, on first use, as NAME under its temporary_dir, and copies for each row and
# item as base_world copies the base, so a row's plants stay in its own copy. Items of one `each`
# may build it at once: each builds in a directory of its own process and renames it into place,
# and one whose rename finds another's there drops its own and copies that one.
world_once() {
  local built="$temporary_dir/$1" building="$temporary_dir/$1.$BASHPID"
  if [ ! -d "$built" ]; then
    world="$building" "$2"
    mv -T "$building" "$built" 2>/dev/null || rm -rf "$building"
  fi
  rm -rf "$world"
  cp -a "$built" "$world"
}
# uid_world: the base world with the broker's ServiceAccount secrets-broker/secrets-broker holding the
# UID broker_uid on the operator's cluster, so a run reads it (the rows on the broker's member by UID).
# uid_world_build makes it, once a row file's process (world_once).
uid_world() { world_once uid-world uid_world_build; }
uid_world_build() {
  base_world
  sa_uid operator-cluster secrets-broker secrets-broker "$broker_uid"
}
# uid_unknown STEP SENTENCE MEMBER REASON: the UNKNOWN line STEP prints for a holder MEMBER that may
# name the broker's ServiceAccount by its UID, where SENTENCE is the right its finding would name
# and REASON why the run cannot compare MEMBER with that ServiceAccount's member by UID.
uid_unknown() {
  printf '%s\n' "UNKNOWN $1: $2, and whether $3 names the broker's ServiceAccount secrets-broker/secrets-broker by its UID cannot be told: $4"
}
# uid_refused: that REASON in a world marked refuse-serviceaccount-read on the operator's cluster.
# shellcheck disable=SC2034 # test-rows-code.sh and test-rows-iam-4.sh read it
readonly uid_refused="the UID of secrets-broker/secrets-broker is not read: the API server refused the list of ServiceAccounts named secrets-broker in secrets-broker (it needs list on serviceaccounts, container.serviceAccounts.list on GKE): Error from server (Forbidden): serviceaccounts is forbidden: User \"reader@example-project.iam.gserviceaccount.com\" cannot list resource \"serviceaccounts\" in API group \"\" at the cluster scope: requires one of [\"container.serviceAccounts.list\"] permission(s)."
# preview_step NAME TYPE INPUTS [OP]: one more resource the IAM preview shows unchanged (or OP),
# of TYPE, its urn urn:pulumi:example::iam::TYPE::NAME and its inputs the JSON object INPUTS.
preview_step() {
  edit "$world/preview.json" "$preview_step_jq"'.steps += [(step($n; $t; $i) | .op = $op)]' \
    --arg n "$1" --arg t "$2" --argjson i "$3" --arg op "${4:-same}"
}
# broker_member_step NAME MEMBER: a preview step NAME (gcp:serviceaccount/iAMMember:IAMMember) giving
# MEMBER roles/iam.workloadIdentityUser on the broker's account.
broker_member_step() {
  preview_step "$1" gcp:serviceaccount/iAMMember:IAMMember \
    "$(jq -nc --arg sa "projects/$project/serviceAccounts/$broker" --arg m "$2" '{serviceAccountId: $sa, role: "roles/iam.workloadIdentityUser", member: $m}')"
}
# --- The broker's ServiceAccount named by its UID: what the rows (ua) to (ul), (uo), (ut) and (um) of
# test-rows-iam-4.sh and test-rows-iam-5.sh share, which the follow's rows (un) and (ve) read too.
# uid_N is the broker's name member, uid_U its member by UID, and uid_U2 the member by UID of
# legion/worker (other_uid, which a row that names it plants). The row files read these variables,
# not all of which this file reads. ---
# shellcheck disable=SC2034 # the row files read them
{
  uid_N="$broker_wi_member"
  uid_U="$(uid_member "$broker_uid")"
  uid_U2="$(uid_member "$other_uid")"
  uid_broker_step="live: minters of the broker account $broker"
  uid_gsa_step="live: minters of $gsa"
  uid_signing_step="live: hold writers: the signing key hold-signing-example"
  uid_pair_note="the broker's ServiceAccount secrets-broker/secrets-broker is allowed as"
  # The broker step's witness UNKNOWN when neither of the broker's members is listed.
  uid_neither="UNKNOWN $uid_broker_step: the analysis lists neither $uid_N nor $uid_U, one of which holds a permission on it by design, so it cannot be read as complete"
  # The reason the run cannot compare a member by UID when the pool project's number is not read,
  # and the signing step's and the renders step's own UNKNOWNs then (the renders bucket's project is
  # the pool project here, whose number they read too).
  uid_number_reason="the number of the pool project $project is not read: gcloud projects describe $project gave no number (it needs resourcemanager.projects.get)"
  uid_signing_unknown="UNKNOWN $uid_signing_step: the project number, which the key's resource name holds, is unknown: gcloud projects describe $project was refused (it needs resourcemanager.projects.get): ERROR: (gcloud.projects.describe) PERMISSION_DENIED: Permission 'resourcemanager.projects.get' denied on resource '//cloudresourcemanager.googleapis.com/projects/$project' (or it may not exist)."
  uid_renders_unknown="UNKNOWN live: render writers of gs://$renders_bucket: the number of the renders bucket's project $project cannot be read (gcloud projects describe needs resourcemanager.projects.get there): ERROR: (gcloud.projects.describe) PERMISSION_DENIED: Permission 'resourcemanager.projects.get' denied on resource '//cloudresourcemanager.googleapis.com/projects/$project' (or it may not exist)."
}
# The rights the broker, gsa and signing steps name for a member X on the broker account's workload
# binding (uid_b, uid_g X, uid_k X), as the check prints each for any member it finds there: a line
# is `FINDING X: <right>`.
uid_b() { printf '%s\n' "iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken on $broker_res through roles/iam.workloadIdentityUser, granted at $broker_res"; }
uid_g() {
  printf '%s\n' "iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res: $1 -> impersonates serviceAccount:$broker (roles/iam.workloadIdentityUser) -> roles/iam.serviceAccountTokenCreator, granted at $gsa_res"
}
uid_k() {
  printf '%s\n' "secretmanager.versions.access on $signing_res: $1 -> impersonates serviceAccount:$broker (roles/iam.workloadIdentityUser) -> impersonates serviceAccount:$gsa (roles/iam.serviceAccountTokenCreator) -> roles/secretmanager.secretAccessor, granted at $signing_res"
}
# uid_bgk X: the broker, gsa and signing steps' FINDING lines of X on the broker account's workload
# binding. Its gsa and signing lines are chains through the broker's minting grant, which a row
# plants (uid_mints).
uid_bgk() { printf '%s\n' "FINDING $1: $(uid_b)" "FINDING $1: $(uid_g "$1")" "FINDING $1: $(uid_k "$1")"; }
# uid_mints: the broker's roles/iam.serviceAccountTokenCreator on the operator's account, live, by
# which it mints the secret ENVOY_OPERATOR's token: the link each chain of the gsa and signing steps
# through the broker's members (uid_g, uid_k) passes. Since INFRA-840's R16 the grant is a standing
# route, so the base world holds none: a row whose subject is such a chain plants it, and wants the
# grant's own findings beside its own lines, the gsa step's (uid_mints_gsa) and the signing step's
# chain through it (uid_mints_signing), uid_mints_lines both.
uid_mints() { iam "$gsa_res" roles/iam.serviceAccountTokenCreator "serviceAccount:$broker"; }
# shellcheck disable=SC2034 # the row files read them
{
  uid_mints_gsa="FINDING serviceAccount:$broker: iam.serviceAccounts.getAccessToken, iam.serviceAccounts.getOpenIdToken, iam.serviceAccounts.signJwt, iam.serviceAccounts.signBlob, iam.serviceAccounts.implicitDelegation on $gsa_res through roles/iam.serviceAccountTokenCreator, granted at $gsa_res, the secrets broker's minting grant: it mints the operator's token with no second person approving each use, an open route until INFRA-840's grant door exists"
  uid_mints_signing="FINDING serviceAccount:$broker: secretmanager.versions.access on $signing_res: serviceAccount:$broker -> impersonates serviceAccount:$gsa (roles/iam.serviceAccountTokenCreator) -> roles/secretmanager.secretAccessor, granted at $signing_res"
  uid_mints_lines=("$uid_mints_gsa" "$uid_mints_signing")
}
# uid_workload MEMBER...: the broker account's roles/iam.workloadIdentityUser binding holds MEMBERs
# alone, or no binding of that role when none is given.
uid_workload() {
  unbind "$broker_res" roles/iam.workloadIdentityUser
  [ "$#" -eq 0 ] || iam "$broker_res" roles/iam.workloadIdentityUser "$@"
}
# uid_pass STEP TEXT WHAT: the step STEP passed, its PASS line holding TEXT.
uid_pass() {
  awk -v p="PASS $1: " -v t="$2" 'index($0, p) == 1 && index($0, t) > 0 { found = 1 } END { exit !found }' <<<"$output" ||
    fail "$3: no line 'PASS $1: …' holding '$2'"
}

# --- The follow of a ServiceAccount of the pool named by its UID: what the rows (un), (va) and (vc)
# to (vf) of test-rows-iam-6.sh and test-rows-iam-7.sh share. Each item runs in uid_follow_world's
# world (row cd's world with ci/runner's UID, ci_uid, planted on the operator's cluster) or, for
# (un), in that world with the broker's ServiceAccount in ci/runner's place, with a member M holding
# roles/iam.workloadIdentityUser on grade-ci's account, an RBAC finding's. uid_follow_run keeps each
# item's run; the row then holds each item, and an item by UID against its control, the same world
# with a member by name as M (uid_twin). uid_follow_world_build makes uid_follow_world's world, once a
# row file's process (world_once). ---
uid_follow_world() { world_once uid-follow-world uid_follow_world_build; }
uid_follow_world_build() {
  base_world
  grade_member
  cluster_admin grade-cluster "$(user_subject "$grade_ci")"
  add_sa operator-cluster ci runner
  sa_uid operator-cluster ci runner "$ci_uid"
  subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" ci ""
}
# uid_become NAMESPACE:NAME [CLUSTER]: how a line of the follow ends that becomes that ServiceAccount,
# and so acts as grade-ci, on CLUSTER (as a finding names a cluster; the operator's when empty, whose
# lines name none).
uid_become() { printf '%s\n' ", so it can become system:serviceaccount:$1, which can act as $grade_ci through Workload Identity${2:+ on cluster $2}"; }
# shellcheck disable=SC2034 # the row files read them
{
  uid_ci_name="serviceAccount:$project.svc.id.goog[ci/runner]"
  uid_grade_cluster="example-grade/us-east1/grade-cluster"
  # The name member's follow line in uid_follow_world's world, as row cd prints it: legion/worker's
  # on the operator's cluster.
  uid_wf="FINDING system:serviceaccount:legion:worker: create pods in ci$(uid_become ci:runner)"
}
# uid_follow_member ITEM: the member M of an item of uid_follow_run.
uid_follow_member() {
  case "$1" in
    va-name | vc-name | vd-name | ve-name) printf '%s\n' "$uid_ci_name" ;;
    va-uid | vc-uid | ve-uid) uid_member "$ci_uid" ;;
    vc-uid2) uid_member "$ci_uid2" ;;
    vd-uid) uid_member "$unlisted_uid" ;;
    vd-numeric) uid_member 1e3 ;;
    vf-pool) uid_member "$ci_uid" other-project.svc.id.goog ;;
    vf-number) uid_member "$ci_uid" "" 999999999999 ;;
    vf-name) printf '%s\n' "serviceAccount:other-project.svc.id.goog[ci/runner]" ;;
    un-name) printf '%s\n' "$uid_N" ;;
    un-uid) printf '%s\n' "$uid_U" ;;
  esac
}
# uid_follow_run ITEM: the run of ITEM, <row>-<its member>, in its world, kept for uid_follow_load in
# $temporary_dir/uid-follow-ITEM.out and .status. (vc) adds other-cluster, whose ci/runner holds
# ci_uid2 and which apps/deployer may create pods in ci on; (vd-numeric) plants 1000 as ci/runner's
# UID in place of ci_uid; (ve) refuses the project's number, and unbinds GKE's service agent, whose
# project number is then unread too.
uid_follow_run() {
  case "$1" in
    un-*)
      uid_world
      grade_member
      cluster_admin grade-cluster "$(user_subject "$grade_ci")"
      subject_grant operator-cluster "$(sa_subject legion worker)" create "" pods "" secrets-broker ""
      ;;
    *) uid_follow_world ;;
  esac
  case "$1" in
    vc-*)
      add_cluster other-cluster us-east1
      add_sa other-cluster ci runner
      sa_uid other-cluster ci runner "$ci_uid2"
      subject_grant other-cluster "$(sa_subject apps deployer)" create "" pods "" ci ""
      ;;
    vd-numeric) sa_uid operator-cluster ci runner 1000 ;;
    ve-*)
      : >"$world/refuse-project-describe"
      unbind "$project_res" roles/container.serviceAgent
      ;;
  esac
  iam "$grade_ci_res" roles/iam.workloadIdentityUser "$(uid_follow_member "$1")"
  run
  printf '%s\n' "$status" >"$temporary_dir/uid-follow-$1.status"
  printf '%s\n' "$output" >"$temporary_dir/uid-follow-$1.out"
}
uid_follow_load() { status="$(<"$temporary_dir/uid-follow-$1.status")" output="$(<"$temporary_dir/uid-follow-$1.out")"; }
# uid_twin CONTROL A B [END...]: sets UID_TWIN to the FINDING, UNKNOWN and ALLOWANCE lines of the
# item CONTROL's run with A replaced by B wherever it is in them, less each line that ends with an END,
# which an item by UID wants beside what its row adds; fails when CONTROL printed no line ending with
# an END, so each END leaves out lines that are there.
# shellcheck disable=SC2034 # UID_TWIN is for the row files, which read it
uid_twin() {
  local control="$1" a="$2" b="$3" line end
  local -A ended=()
  shift 3
  UID_TWIN=()
  while IFS= read -r line; do
    for end in "$@"; do
      if [[ "$line" == *"$end" ]]; then
        ended[$end]=1
        continue 2
      fi
    done
    UID_TWIN+=("${line//"$a"/"$b"}")
  done < <(grep -E '^(FINDING|UNKNOWN|ALLOWANCE) ' "$temporary_dir/uid-follow-$control.out" || true)
  for end in "$@"; do
    [ -n "${ended[$end]:-}" ] || fail "the control $control printed no line ending '$end'"
  done
}

# --- Running the check. ---

# The flags every run passes, naming every target, so that a run of (a)'s world can exit 0.
full_args() {
  printf '%s\n' --project "$project" --cluster operator-cluster --gsa "$gsa" \
    --agent-namespace legion --agent-namespace agent-sessions --agent-namespace 'legion-*-sessions' \
    --broker-account "$broker" --broker-workload secrets-broker/secrets-broker \
    --sql-instance example-instance --db-secret example-db/broker-db-login --broker-state gs://example-state/broker \
    --signing-secret hold-signing-example --secrets-prefix "projects/$number/secrets/agent-secrets-" \
    --rbac-render "$world/render.json" --secret-render "$world/secret-render.json" --iam-preview "$world/preview.json" \
    --renders-bucket "gs://$renders_bucket" --renders-project "$project" --renders-admin "$renders_admin"
  local writer
  for writer in "${render_writers[@]}"; do printf '%s\n' --render-writer "$writer"; done
}
output=""
status=0
# run ARGS...: the check with the full flags, then ARGS (a later flag of the same name wins for a
# single-value flag), against the current world; sets output and status.
run() {
  local args
  mapfile -t args < <(full_args)
  run_only "${args[@]}" "$@"
}
# args_without FLAG...: the full flags less each named flag and its value, one a line.
args_without() {
  local args drop i keep=()
  mapfile -t args < <(full_args)
  for ((i = 0; i < ${#args[@]}; i++)); do
    for drop in "$@"; do
      if [ "${args[$i]}" = "$drop" ]; then
        i=$((i + 1))
        continue 2
      fi
    done
    keep+=("${args[$i]}")
  done
  printf '%s\n' "${keep[@]}"
}
# read_keys MANIFEST: each entry of MANIFEST (reads.json's form) as the fake's recorder writes a call
# it matches, step|verb|apiGroup|resource|nonResourceURL, one a line.
read_keys() { jq -r '.[] | "\(.step)|\(.verb)|\(.apiGroup // "")|\(.resource // "")|\(.nonResourceURL // "")"' "$1"; }
# reads_declared: reads.json's keys (read_keys), read once by the setup, so a run's reads are held
# to it by the shell alone.
declare -A reads_declared=()
while IFS= read -r key; do reads_declared[$key]=1; done < <(read_keys "$reads")
# verify_kubectl_reads: every fake kubectl read the row made is one the auditor's production
# ClusterRole can grant, with the source step that issued it: each recorded call is a key of
# reads.json (or of the manifest OPERATOR_MINTERS_READS names, read for the run), matched by the
# shell with no process.
verify_kubectl_reads() {
  local manifest="${OPERATOR_MINTERS_READS:-$reads}" call step verb group resource url failure=""
  local -A declared=() seen=()
  [ -r "$manifest" ] || {
    output+=$'\n'"FAIL: the reads manifest $manifest cannot be read"
    return 1
  }
  if [ "$manifest" = "$reads" ]; then
    for call in "${!reads_declared[@]}"; do declared[$call]=1; done
  else
    while IFS= read -r call; do declared[$call]=1; done < <(read_keys "$manifest")
  fi
  while IFS= read -r call; do
    [ -n "$call" ] && [ -z "${seen[x$call]:-}" ] || continue
    seen[x$call]=1
    IFS='|' read -r step verb group resource url <<<"$call"
    if [ "$step" = UNMAPPED ]; then
      failure+="FAIL: the fake kubectl made a call its recorder maps to no verb and resource, so reads.json is not checked for it: kubectl $verb"$'\n'
    elif [ -z "${declared[$call]:-}" ] && [ -n "$url" ]; then
      failure+="FAIL: recorded kubectl $verb $url is absent from reads.json for $step"$'\n'
    elif [ -z "${declared[$call]:-}" ]; then
      failure+="FAIL: recorded kubectl $verb $resource is absent from reads.json for $step"$'\n'
    fi
  done <"$world/kubectl-calls.tsv"
  [ -z "$failure" ] || { output+=$'\n'"${failure%$'\n'}"; return 1; }
}
# run_only ARGS...: the check with ARGS alone; run_script names another copy of the script to run, as
# a row breaking one of its parts does (run_script=<copy> run). A run of the check itself (or of
# fence_check) adds its kubectl reads to calls_dir, in calls.<the row file's directory>.<its
# process>, which reads_inventory holds reads.json to. A read reads.json does not declare fails the
# row there and then, whatever the check's exit, so a row that wants a finding's exit 1 cannot pass
# on it; a row that holds the manifest itself to a missing read (expect_reads_failure=true, row rd)
# reads reads_failed instead.
# shellcheck disable=SC2034 # row (rd), in test-rows-run-2.sh, reads reads_failed
run_only() {
  status=0 reads_failed=false
  : >"$world/kubectl-calls.tsv"
  output="$(env PATH="$fake_bin:$PATH" OPERATOR_MINTERS_WORLD="$world" TMPDIR="$temporary_dir" bash "${run_script:-$check}" "$@" 2>&1)" || status=$?
  case "${run_script:-$check}" in
    "$check" | "$fence_check") cat "$world/kubectl-calls.tsv" >>"$calls_dir/calls.${temporary_dir##*/}.$BASHPID" ;;
  esac
  if ! verify_kubectl_reads; then
    reads_failed=true
    [ "${expect_reads_failure:-false}" = true ] || fail "a kubectl read this run made is not one reads.json declares"
  fi
}
# plant FILE OLD NEW: FILE with its one OLD made NEW; fails the row when FILE does not hold OLD once,
# so a plant that missed its line cannot pass as a control.
plant() {
  local text
  text="$(<"$1")"
  [ "$(grep -cF -- "$2" "$1")" -eq 1 ] || fail "the plant's line is not in $(basename "$1") once: $2"
  printf '%s\n' "${text/"$2"/"$3"}" >"$1"
}
fail() {
  echo "FAIL: $*" >&2
  printf 'the check printed (exit %s):\n%s\n' "$status" "$output" >&2
  exit 1
}
# has_line TEXT: a line of the output is TEXT (grep -qxF); has_prefix TEXT: a line holds TEXT,
# anywhere in it (grep -qF); count_prefix TEXT: how many lines start with TEXT read as a basic
# regular expression (grep -c "^TEXT"). Each answers in the shell, with no process, and starts that
# grep for a TEXT the shell could answer otherwise: one holding a line break (two patterns to grep)
# or a byte outside ASCII (which grep may read as part of a character), and for count_prefix one
# that is empty or holds a character special in a basic regular expression. The grep reads the
# output whole from a here-string, never a pipe into grep -q: under pipefail grep stops at its first
# match, and a long output's next write then fails the pipeline with SIGPIPE, reading a line that is
# there as one that is not.
has_line() {
  if [[ $1 == *$'\n'* || $1 == *[![:ascii:]]* ]]; then
    grep -qxF -- "$1" <<<"$output"
  else
    [[ $'\n'$output$'\n' == *$'\n'"$1"$'\n'* ]]
  fi
}
has_prefix() {
  if [[ $1 == *$'\n'* || $1 == *[![:ascii:]]* ]]; then
    grep -qF -- "$1" <<<"$output"
  else
    [[ $output == *"$1"* ]]
  fi
}
count_prefix() {
  if [[ -z $1 || $1 == *$'\n'* || $1 == *[![:ascii:]]* || $1 == *[]*.^\$\\[]* ]]; then
    grep -c "^$1" <<<"$output" || true
  else
    # with a line break before the output, a line starting with TEXT is TEXT after a line break, so
    # taking TEXT out after every line break shortens the output by TEXT's length a line
    local all=$'\n'"$output" rest
    rest=${all//$'\n'"$1"/$'\n'}
    printf '%s\n' "$(((${#all} - ${#rest}) / ${#1}))"
  fi
}
want_status() { [ "$status" -eq "$1" ] || fail "$2: exit $status, want $1"; }
want_line() { has_line "$1" || fail "$2: no line '$1'"; }
want_text() { has_prefix "$1" || fail "$2: no line holding '$1'"; }
# want_line_with PREFIX SUFFIX WHAT: one line of the output both starts with PREFIX and ends with
# SUFFIX, read as text by one awk (index and substr, no regex of either), so one line holding an
# item's own text and another ending with another item's resource and role do not pass as one.
want_line_with() {
  line_prefix="$1" line_suffix="$2" awk '
    BEGIN { prefix = ENVIRON["line_prefix"]; suffix = ENVIRON["line_suffix"] }
    index($0, prefix) == 1 && substr($0, length($0) - length(suffix) + 1) == suffix { found = 1; exit }
    END { exit !found }' <<<"$output" ||
    fail "$3: no line starting '$1' and ending '$2'"
}
# want_lines WHAT KINDS LINE...: the run's lines whose first word is one of KINDS (`FINDING UNKNOWN`)
# are exactly the LINEs, in any order, so a row holds the whole set and not only that a line is
# there; fails naming each LINE the run did not print and each line of KINDS it printed beside them.
want_lines() {
  local what="$1" kinds="$2" got want missing beside
  shift 2
  got="$(awk -v kinds=" $kinds " 'index(kinds, " " $1 " ") > 0' <<<"$output" | LC_ALL=C sort)"
  want="$(if [ "$#" -gt 0 ]; then printf '%s\n' "$@" | LC_ALL=C sort; fi)"
  missing="$(LC_ALL=C comm -13 <(printf '%s\n' "$got") <(printf '%s\n' "$want") | sed '/^$/d')"
  beside="$(LC_ALL=C comm -23 <(printf '%s\n' "$got") <(printf '%s\n' "$want") | sed '/^$/d')"
  [ -z "$missing$beside" ] || fail "$what: its $kinds lines are not the ones wanted; missing: ${missing//$'\n'/ | }; beside them: ${beside//$'\n'/ | }"
}
# want_step_unknown STEP TEXT WHAT: the step STEP (as its lines name it: `RBAC on operator-cluster`)
# read UNKNOWN holding TEXT, the run reached its end with no finding (its last line says so, which a
# run that stopped mid-way does not), exit 2, and the step did not pass. The rows that break a read
# share it, so a text one of them changes is fixed here once, and a run that stopped fails it by its
# own last line. want_rbac_unknown TEXT WHAT is it for the operator's RBAC step.
want_step_unknown() {
  want_status 2 "$3"
  want_text "UNKNOWN live: $1: $2" "$3"
  has_prefix "operator-token-minters: no finding, " ||
    fail "$3: the run did not reach its end with no finding; its last line is '$(tail -n 1 <<<"$output")'"
  ! has_prefix "PASS live: $1: " || fail "$3: the step $1 passed"
}
want_rbac_unknown() { want_step_unknown "RBAC on operator-cluster" "$1" "$2"; }
# full_labels FILE: each resource of the report FILE that names a cluster and is not
# cluster:<project>/<location>/<name>, or that names operator-cluster and is not
# cluster:example-project/us-central1/operator-cluster, the operator's: none prints nothing
# (rows zc and z).
full_labels() {
  jq -r --arg op "cluster:$project/us-central1/operator-cluster" '
    [(.findings[], .credited[], .residuals[]) | .resource | select(startswith("cluster:"))]
    | map(select((test("^cluster:[^/]+/[^/]+/[^/]+$") | not) or (endswith("/operator-cluster") and . != $op))) | unique[]' "$1"
}
# --- A list of rights in one world. A row of such a list plants every right of it in one world,
# each right on a ServiceAccount of its own (plant_rights), or each permission through a role of
# its own on one member (plant_permissions), and judges the world by one run of the check
# (want_planted): a run per right cost about 140 runs of the check a harness run. A right the check
# does not ask leaves its line out. The ServiceAccount rows also check each account's other
# findings (planted_problems); the permission rows check each role's line alone. What a finding
# belongs to is read from its own line, never from a cluster's label or a subject's form: the
# principal is the text before the line's first ": ", and a right's verb and resource are its first
# two words. A line wanted whole is built from what the caller passes (SUFFIX, MEMBER, ATTACHED), so
# a change to how the check names a cluster or a member changes those arguments alone. ---
OWN_FINDINGS=()
# plant_rights CLUSTER NAMESPACE SUFFIX ENTRY...: each ENTRY, `verb|group|resource|subresource|the
# binding's namespace|the resource name=the right the run names` (an empty namespace is
# cluster-wide, an empty name names none), granted on CLUSTER to NAMESPACE/right-<its place among
# the ENTRYs>, a ServiceAccount that holds nothing else; adds to OWN_FINDINGS the finding each must
# print, its right followed by SUFFIX (` on cluster <project>/<location>/<name>` off the operator's).
plant_rights() {
  local cluster="$1" ns="$2" suffix="$3" entry verb group resource sub gns name i=0
  shift 3
  for entry in "$@"; do
    i=$((i + 1))
    IFS='|' read -r verb group resource sub gns name <<<"${entry%%=*}"
    add_sa "$cluster" "$ns" "right-$i"
    subject_grant "$cluster" "$(sa_subject "$ns" "right-$i")" "$verb" "$group" "$resource" "$sub" "$gns" "$name"
    OWN_FINDINGS+=("system:serviceaccount:$ns:right-$i"$'\t'"${entry#*=}$suffix")
  done
}
# plant_permissions ATTACHED MEMBER PERMISSION...: each PERMISSION held by MEMBER on ATTACHED through
# a role of its own that grants nothing else, projects/<project>/roles/only.<permission>; adds to
# OWN_FINDINGS the finding each must print. Its write of each role (edit_roles) refuses a name
# roles.json already holds, so a row that plants a role its world (or another of its items) wrote
# stops there, under set -e, naming the role, rather than replace it; role writes over a name, for
# the rows that change an existing role on purpose.
plant_permissions() {
  local attached="$1" member="$2" permission only
  shift 2
  for permission in "$@"; do
    only="projects/$project/roles/only.$permission"
    edit_roles 'if has($r) then error("the role \($r) is already in roles.json") else . + {($r): $ARGS.positional} end' \
      --arg r "$only" --args "$permission"
    iam "$attached" "$only" "$member"
    OWN_FINDINGS+=("$member"$'\t'"$permission on $attached through $only, granted at $attached")
  done
}
# planted_problems MODE: each way the run's output departs from OWN_FINDINGS, one a line:
# `missing: FINDING ...` for each finding OWN_FINDINGS holds that the run did not print; with MODE
# own or only, `misread: FINDING ...` for each other finding naming a planted principal whose right
# is another planted principal's own, or does not start with the verb and resource of one of its
# own (a grant of one verb on one resource, naming no name or namespace, allows that verb on that
# resource by name and in each namespace too, and a chain from it starts with the right it becomes
# by); with MODE only, `unplanted: FINDING ...` for each finding naming any other principal. One
# awk reads the output whole.
planted_problems() {
  local planted="$temporary_dir/planted-${world##*/}.tsv"
  printf '%s\n' "${OWN_FINDINGS[@]}" >"$planted"
  awk -F'\t' -v mode="$1" '
    FNR == NR { want[$0] = 1; planted[$1] = 1; owned[$2] = 1; split($2, w, " "); stem[$1 "\t" w[1] " " w[2]] = 1; next }
    /^FINDING / {
      line = substr($0, 9); at = index(line, ": ")
      if (!at) next
      who = substr(line, 1, at - 1); right = substr(line, at + 2)
      if ((who "\t" right) in want) { seen[who "\t" right] = 1; next }
      if (who in planted) {
        split(right, w, " ")
        if (mode != "lines" && (right in owned || !((who "\t" w[1] " " w[2]) in stem))) print "misread: " $0
      } else if (mode == "only") print "unplanted: " $0
    }
    END { for (k in want) if (!(k in seen)) { sub(/\t/, ": ", k); print "missing: FINDING " k } }' "$planted" - <<<"$output"
}
# want_own_principals WHAT: no two entries of OWN_FINDINGS are on one principal (the text before an
# entry's tab), as items that share a world must not be: the check prints one principal's sentence
# once, and the fake answers each review by subject. Fails naming the principal two entries share.
want_own_principals() {
  local entry principal
  local -A seen=()
  for entry in "${OWN_FINDINGS[@]}"; do
    principal="${entry%%$'\t'*}"
    [ -z "${seen["p$principal"]:-}" ] || fail "$1: two entries of OWN_FINDINGS share the principal $principal"
    seen["p$principal"]=1
  done
}
# want_planted WHAT MODE: the run printed each finding OWN_FINDINGS holds and, with MODE own or only,
# nothing planted_problems names, and exited 1; it fails once, listing every problem, before it
# reads the exit. With MODE own or only it holds itself to its control: the output with the last
# planted finding moved onto the first planted principal reads as that finding misread and missing.
# Empties OWN_FINDINGS.
want_planted() {
  local problems last first moved
  problems="$(planted_problems "$2")"
  [ -z "$problems" ] || fail "$1: ${problems//$'\n'/; }"
  want_status 1 "$1"
  first="${OWN_FINDINGS[0]%%$'\t'*}" last="${OWN_FINDINGS[-1]}"
  if [ "$2" != lines ] && [ "$first" != "${last%%$'\t'*}" ]; then
    moved="${output/$'\n'"FINDING ${last/$'\t'/: }"$'\n'/$'\n'"FINDING $first: ${last#*$'\t'}"$'\n'}"
    [ "$moved" != "$output" ] || fail "$1: the control could not move the line 'FINDING ${last/$'\t'/: }'"
    problems="$(output="$moved" planted_problems "$2")"
    [[ "$problems" == *"misread: FINDING $first: ${last#*$'\t'}"* && "$problems" == *"missing: FINDING ${last/$'\t'/: }"* ]] ||
      fail "$1: the control, the finding of ${last%%$'\t'*} moved onto $first, read as: ${problems:-nothing}"
  fi
  OWN_FINDINGS=()
}
# new_container_rows PERMISSION...: each permission held by an agent's Google service account on the
# project through a role of its own that grants nothing else (plant_permissions), all in one world
# and one run; each is a finding naming its role.
new_container_rows() {
  base_world
  plant_permissions "$project_res" "serviceAccount:$worker_gsa" "$@"
  run
  want_planted "$* held by $worker_gsa, each through a role of its own" lines
  # An UNKNOWN beside the findings (a permission name the role does not hold) leaves exit 1 but
  # means the world is not the clean one plus these grants.
  [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "$* held by $worker_gsa: an UNKNOWN beside the findings"
}
# recorded_differ: why the counts of the check's last line do not stand, one line, or nothing when
# they do. A run that reaches the exit block (operator-token-minters.sh's result) ends on one of its
# three lines, since nothing prints after it; any other last line (the crash report's, a copy
# missing a part's, a --report that cannot be written, a usage error's text) is named. Otherwise its
# finding and unknown counts (no finding and nothing unknown are 0) must equal the lines the run
# printed that start `FINDING ` and `UNKNOWN `, which finding() and unknown() alone print, so a line
# printed and not recorded is named. The last line is the shell's own tail -n 1 of the output.
recorded_differ() {
  local last="${output##*$'\n'}" findings unknowns printed_findings printed_unknowns
  local exit1='^operator-token-minters: ([1-9][0-9]*) finding\(s\), (0|[1-9][0-9]*) unknown: exit 1$'
  local exit2='^operator-token-minters: no finding, ([1-9][0-9]*) unknown: exit 2$'
  if [[ $last =~ $exit1 ]]; then
    findings="${BASH_REMATCH[1]}" unknowns="${BASH_REMATCH[2]}"
  elif [[ $last =~ $exit2 ]]; then
    findings=0 unknowns="${BASH_REMATCH[1]}"
  elif [ "$last" = "operator-token-minters: no finding and nothing unknown: exit 0" ]; then
    findings=0 unknowns=0
  else
    printf "the run did not reach the exit block; its last line is '%s'\n" "$last"
    return 0
  fi
  printed_findings="$(count_prefix 'FINDING ')"
  printed_unknowns="$(count_prefix 'UNKNOWN ')"
  if [ "$findings" -ne "$printed_findings" ] || [ "$unknowns" -ne "$printed_unknowns" ]; then
    printf 'the last line counts %s finding(s) and %s unknown; the run printed %s FINDING and %s UNKNOWN lines\n' \
      "$findings" "$unknowns" "$printed_findings" "$printed_unknowns"
  fi
}
# want_recorded WHAT: the counts of the check's last line stand (recorded_differ prints nothing), else
# the row fails with WHAT and why.
want_recorded() {
  local differ
  differ="$(recorded_differ)"
  [ -z "$differ" ] || fail "$1: $differ"
}
rows=0
passed() {
  rows=$((rows + 1))
  echo "PASS: $1"
}
# row LETTER: whether a row runs: every row, or those OPERATOR_MINTERS_TEST_ROWS names.
row() { [ -z "${OPERATOR_MINTERS_TEST_ROWS:-}" ] || [[ " $OPERATOR_MINTERS_TEST_ROWS " == *" $1 "* ]]; }
# each FUNCTION ITEM...: FUNCTION ITEM for each item, each in a subshell with a world of its own,
# up to min(8, slots) at a time, so that OPERATOR_MINTERS_TEST_SLOTS bounds the items as it bounds
# the row files (one at a time under one slot); fails naming each item whose run failed, with what
# it printed. Once the bound is reached it waits for one of its own running items, named by their
# pids (wait -n -p), and drops that one: bash 5.2.21's `wait -n` with no pid also returns, at once,
# a job an earlier plain `wait` already reaped (an earlier each's last items), so it ran more items
# at once than the bound (row dg).
each() {
  local fn="$1" i=0 failed=0 each_slots=$((slots < 8 ? slots : 8)) each_done
  local -A each_running=()
  shift
  for item in "$@"; do
    i=$((i + 1))
    {
      set +e
      (
        set -e
        world="$temporary_dir/world-$fn-$i" "$fn" "$item"
      ) >"$temporary_dir/$fn-$i.out" 2>&1
      echo "$?" >"$temporary_dir/$fn-$i.status"
    } &
    each_running[$!]=1
    if [ "${#each_running[@]}" -ge "$each_slots" ]; then
      wait -n -p each_done "${!each_running[@]}"
      unset "each_running[$each_done]"
    fi
  done
  wait
  for ((i = 1; i <= $#; i++)); do
    if [ "$(cat "$temporary_dir/$fn-$i.status")" != 0 ]; then
      cat "$temporary_dir/$fn-$i.out" >&2
      failed=$((failed + 1))
    fi
  done
  [ "$failed" -eq 0 ] || { echo "FAIL: $failed of the $# items of $fn failed" >&2; exit 1; }
}
# cpus_first LIST: the first CPU of LIST, a Cpus_allowed_list value of /proc/<pid>/status (`0-3,8`
# or `3`); cpus_one LIST: whether LIST is one CPU. Each is the shell alone, no process. Rows (cy) and
# (cz) pin their items with them, and row (de) holds them to lists Linux printed.
cpus_first() { printf '%s\n' "${1%%[,-]*}"; }
cpus_one() { [[ $1 =~ ^[0-9]+$ ]]; }

# --- The rows. ---

# now_ms: the clock in milliseconds. A `date` with no %N, which is BSD's, gives whole seconds, so a
# file's time is read in seconds there rather than failing the arithmetic below.
now_ms() {
  local now
  now=$(date +%s%3N)
  [[ $now =~ ^[0-9]+$ ]] || now=$(($(date +%s) * 1000))
  printf '%s\n' "$now"
}
# run_row_file NAME: test-rows-NAME.sh's rows in a process of their own, which writes only under a
# directory of its own (its temporary_dir, holding its world), so no row reads a file another
# file's rows wrote; what they print goes to the function's own stdout and stderr, which its caller
# names, and how many passed, the process's exit and its milliseconds go to files of its own under
# test_root. The process runs under set -e, as `each` runs an item: a subshell an `||` tested would
# run with it off. A row file's rows set variables of any name at its top level (test-rows-rbac-2.sh
# reads a `name` there), so the file the count goes to is named, and made readonly, before they run.
run_row_file() {
  local name="$1" started
  started=$(now_ms)
  set +e
  (
    set -e
    readonly passed_file="$test_root/rows-$name.passed"
    temporary_dir="$test_root/rows-$name"
    world="$temporary_dir/world"
    rows=0
    mkdir "$temporary_dir"
    # shellcheck source=/dev/null # operator-token-minters/test-rows-NAME.sh, one of row_files
    . "$script_dir/operator-token-minters/test-rows-$name.sh"
    echo "$rows" >"$passed_file"
  )
  echo "$?" >"$test_root/rows-$name.status"
  echo "$(($(now_ms) - started))" >"$test_root/rows-$name.ms"
}
# With no argument, every part, up to slots row files at a time, longest first, each file's output
# held in files of its own under test_root until every file has ended. With a part, that part's file
# alone, its output printed as its rows pass, never held, so that a reader of the log (the CI pool
# stamps each line with the time it was written) sees when each row passed.
running=0
for name in "${row_file_schedule[@]}"; do
  [ -z "$part" ] || [ "$name" = "$part" ] || continue
  if [ "$running" -ge "$slots" ]; then
    wait -n || true
    running=$((running - 1))
  fi
  if [ -n "$part" ]; then
    run_row_file "$name" &
  else
    run_row_file "$name" >"$test_root/rows-$name.out" 2>"$test_root/rows-$name.err" &
  fi
  running=$((running + 1))
done
wait

# Each file's output whole, in reading order (a part run alone printed its own as it ran). A file's
# process that did not exit 0 with its count of passed rows written as its last act failed, whatever
# it printed.
failed=()
for name in "${row_files[@]}"; do
  [ -z "$part" ] || [ "$name" = "$part" ] || continue
  if [ -z "$part" ]; then
    cat "$test_root/rows-$name.out"
    cat "$test_root/rows-$name.err" >&2
  fi
  exited="$(cat "$test_root/rows-$name.status" 2>/dev/null || echo none)"
  file_rows="$(cat "$test_root/rows-$name.passed" 2>/dev/null || true)"
  milliseconds="$(cat "$test_root/rows-$name.ms" 2>/dev/null || echo 0)"
  if [ "$exited" != 0 ] || [[ ! $file_rows =~ ^(0|[1-9][0-9]*)$ ]]; then
    failed+=("test-rows-$name.sh (exit $exited)")
    continue
  fi
  rows=$((rows + file_rows))
  echo "rows of test-rows-$name.sh: $file_rows passed, $((milliseconds / 1000)).$(((milliseconds % 1000) / 100)) s"
done
[ "${#failed[@]}" -eq 0 ] || { echo "FAIL: the rows of ${failed[*]} failed" >&2; exit 1; }
[ "$rows" -gt 0 ] || { echo "FAIL: OPERATOR_MINTERS_TEST_ROWS=${OPERATOR_MINTERS_TEST_ROWS:-} names no row" >&2; exit 1; }
# reads.json as an inventory (reads_inventory): with no argument, over every part's records, once
# every part has ended. A part alone, or a subset of the rows, cannot say so, and says it did not
# check.
if [ -n "$part" ]; then
  echo "reads.json inventory: not checked by one part alone${OPERATOR_MINTERS_TEST_CALLS:+; its reads are recorded in $OPERATOR_MINTERS_TEST_CALLS for --reads}"
elif [ -n "${OPERATOR_MINTERS_TEST_ROWS:-}" ]; then
  echo "reads.json inventory: not checked, since OPERATOR_MINTERS_TEST_ROWS runs a subset of the rows"
else
  reads_inventory "$calls_dir"
fi
echo "all $rows rows passed"
