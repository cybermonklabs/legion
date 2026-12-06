# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # fake_bin is the test's; each single-quoted $name is jq's or a fake's own, not this shell's
# operator-token-minters/test-fakes.sh: the fake kubectl, gcloud and curl that
# operator-token-minters.test.sh puts first on PATH, each answering from the world directory a run
# names. Sourced by the test, whose header says what each fake models.
# fake writes the fake command $1 from the body on stdin, after the header every fake shares: the
# world directory it reads, which each run names in OPERATOR_MINTERS_WORLD; world_input for the
# fakes that use it (gcloud, kubectl and curl); and the branch directory $fake_dir for the two
# fakes whose commands are split into one sourced file per branch (gcloud and kubectl). A fake
# starts the bash this test runs under ($BASH) by its path: a run calls the fakes about 56 times,
# and an `env bash` line would start env for each.
# branches splits one heredoc into per-command sourced files under $fake_dir ($fake_bin/.d, a
# dot-directory so "$fake_bin"/* still lists the three fakes alone and nothing in it is on PATH), in
# one awk: `@@ <name>` starts a file and `@@` ends it, so comments between them stay in
# test-fakes.sh and are not written into the branch file. Bash parses a whole `case ... esac` before
# it runs one branch; keeping each gcloud and kubectl branch in a small file of its own lets each
# call parse only the short dispatcher and its own command. curl stays whole (it has two short
# branches).
# world_input FILE DEFAULT: the fake's stdin becomes the world's FILE, or DEFAULT where the world
# holds none, for the jq that answers next, which reads it on its stdin; no process starts for
# either.
fake_dir="$fake_bin/.d"
mkdir -p "$fake_dir"
fake() {
  {
    printf '#!%s\nset -euo pipefail\nworld="${OPERATOR_MINTERS_WORLD:?the test names the world in OPERATOR_MINTERS_WORLD}"\n' "$BASH"
    case "$1" in
      gcloud | kubectl | curl) printf '%s\n' 'world_input() { if [ -e "$1" ]; then exec <"$1"; else exec <<<"$2"; fi; }' ;;
    esac
    case "$1" in
      gcloud | kubectl) printf 'fake_dir=%q\n' "$fake_dir" ;;
    esac
    cat
  } >"$fake_bin/$1"
  chmod +x "$fake_bin/$1"
}
branches() {
  awk -v d="$fake_dir" '
    /^@@ / { if (f) close(f); f = d "/" substr($0, 4); next }
    /^@@$/ { if (f) close(f); f = ""; next }
    f { print > f }
  '
}

# --- Fake gcloud. Every flag the check passes is --name=value or a bare --name, and the words
# before the first flag are the command. ---
fake gcloud <<'EOF'
read -r project <"$world/project"
read -r number <"$world/number"
words=()
declare -A flag=()
for arg in "$@"; do
  case "$arg" in
    --*=*) name="${arg%%=*}"; flag[${name#--}]="${arg#*=}" ;;
    --*) flag[${arg#--}]=true ;;
    *) words+=("$arg") ;;
  esac
done
refuse() { echo "ERROR: (gcloud.$1) PERMISSION_DENIED: $2" >&2; exit 1; }
case "${words[*]}" in
  "iam service-accounts list") . "$fake_dir/gcloud-iam-service-accounts-list" ;;
  "iam service-accounts describe "*) . "$fake_dir/gcloud-iam-service-accounts-describe" ;;
  "iam roles describe "*) . "$fake_dir/gcloud-iam-roles-describe" ;;
  "projects describe "*) . "$fake_dir/gcloud-projects-describe" ;;
  "projects get-ancestors "*) . "$fake_dir/gcloud-projects-get-ancestors" ;;
  "secrets list") . "$fake_dir/gcloud-secrets-list" ;;
  "secrets describe "*) . "$fake_dir/gcloud-secrets-describe" ;;
  "container clusters list") . "$fake_dir/gcloud-container-clusters-list" ;;
  "container clusters get-credentials "*) . "$fake_dir/gcloud-container-clusters-get-credentials" ;;
  "container clusters describe "*) . "$fake_dir/gcloud-container-clusters-describe" ;;
  "container fleet scopes list") . "$fake_dir/gcloud-container-fleet-scopes-list" ;;
  "container fleet memberships get-credentials "*) . "$fake_dir/gcloud-container-fleet-memberships-get-credentials" ;;
  "auth print-access-token") . "$fake_dir/gcloud-auth-print-access-token" ;;
  "asset analyze-iam-policy") . "$fake_dir/gcloud-asset-analyze-iam-policy" ;;
  *) echo "fake gcloud: unexpected call: gcloud $*" >&2; exit 2 ;;
esac
EOF

branches <<'EOF'
# A project's service accounts, from service-accounts/<project>.json; a project the world holds
# none for is refused, as IAM refuses iam.serviceAccounts.list to a caller without it.
@@ gcloud-iam-service-accounts-list
[ -e "$world/service-accounts/${flag[project]:-}.json" ] ||
  refuse iam.service-accounts.list "Permission 'iam.serviceAccounts.list' denied on resource (or it may not exist)."
cat "$world/service-accounts/${flag[project]:-}.json"
@@

# A service account by its uniqueId, from unique-ids.json ({uniqueId: email}), or NOT_FOUND.
@@ gcloud-iam-service-accounts-describe
id="${words[3]}"
email="$(jq -r --arg id "$id" '.[$id] // ""' "$world/unique-ids.json" 2>/dev/null || true)"
[ -n "$email" ] || { echo "ERROR: (gcloud.iam.service-accounts.describe) NOT_FOUND: Unknown service account." >&2; exit 1; }
jq -n --arg e "$email" --arg id "$id" '{email: $e, uniqueId: $id, name: "projects/-/serviceAccounts/\($e)"}'
@@

# A project's secrets, as `gcloud secrets list --format=json` prints them, every page: each `name`
# the full resource name projects/<number>/secrets/<id> (read with gcloud 594.0.0 on 2026-11-27:
# `gcloud secrets list --project=<id> --limit=1 --format=json` of a real project printed its one
# secret's name in that form, the project by its number). The world's project, by its number or its
# ID, holds agent-secrets-<slug> for each secrets/<NAME>.json and each id other-secrets lists, one a
# line; any other project holds none. refuse-secret-list answers as a caller without
# secretmanager.secrets.list is answered.
@@ gcloud-secrets-list
[ ! -e "$world/refuse-secret-list" ] ||
  refuse secrets.list "Permission 'secretmanager.secrets.list' denied for resource 'projects/${flag[project]:-}' (or it may not exist)."
case "${flag[project]:-}" in
  "$number" | "$project")
    {
      for file in "$world"/secrets/*.json; do
        [ -e "$file" ] || continue
        name="$(basename "$file" .json)"
        printf 'agent-secrets-%s\n' "$(printf '%s' "$name" | tr 'A-Z_' 'a-z-')"
      done
      cat "$world/other-secrets" 2>/dev/null || true
    } | jq -R -s --arg n "$number" '[split("\n")[] | select(length > 0) | {name: "projects/\($n)/secrets/\(.)", replication: {automatic: {}}}]'
    ;;
  *) echo '[]' ;;
esac
@@

# A broker secret, as Secret Manager holds it: projects/<number>/secrets/agent-secrets-<slug>, its
# broker tags as the secret's annotations, an empty tag as none (secrets/<NAME>.json holds the
# broker's view of it). Refused and missing secrets answer as gcloud 593.0.0 does (read on
# 2026-11-26). admin-outside-annotations puts admin beside the annotations instead, as a field
# Secret Manager does not have: the control that the check reads the annotations alone.
@@ gcloud-secrets-describe
id="${words[2]}"
[ ! -e "$world/refuse-secret-show" ] ||
  refuse secrets.describe "Permission 'secretmanager.secrets.get' denied for resource '$id' (or it may not exist)."
[[ "$id" =~ ^projects/$number/secrets/agent-secrets-([a-z0-9-]+)$ ]] ||
  { echo "ERROR: (gcloud.secrets.describe) NOT_FOUND: Secret [$id] not found." >&2; exit 1; }
name="$(printf '%s' "${BASH_REMATCH[1]}" | tr 'a-z-' 'A-Z_')"
[ -e "$world/secrets/$name.json" ] ||
  { echo "ERROR: (gcloud.secrets.describe) NOT_FOUND: Secret [$id] not found." >&2; exit 1; }
jq --arg id "$id" --arg outside "$([ -e "$world/admin-outside-annotations" ] && echo true || echo false)" '
  ({owner, tier, type, github_owners, requesters, scopes, admin, max_grant, default_grant}
   | with_entries(select(.value != null and .value != ""))) as $tags
  | {name: $id, createTime: .created, etag: "\"example\"", replication: {automatic: {}}}
  + if $outside == "true" then {annotations: ($tags | del(.admin)), admin: .admin} else {annotations: $tags} end' \
  "$world/secrets/$name.json"
@@

# The role's description, which the test wrote with the role table (edit_roles, in
# operator-token-minters.test.sh): describe/role-<the role, each % made %25, each / %2F and
# each line break %0A>, none for a role the table does not hold. The shell reads it whole and
# prints it, so no process starts. refuse-describe refuses every role.
@@ gcloud-iam-roles-describe
role="${words[3]}"
answer="${role//%/%25}"
answer="${answer//\//%2F}"
answer="role-${answer//$'\n'/%0A}"
[ ! -e "$world/refuse-describe" ] ||
  refuse iam.roles.describe "Permission 'iam.roles.get' denied on resource (or it may not exist)."
answer="$world/describe/$answer"
[ -e "$answer" ] || {
  echo "ERROR: (gcloud.iam.roles.describe) NOT_FOUND: The role named $role was not found." >&2
  exit 1
}
mapfile description <"$answer"
printf '%s' "${description[@]}"
@@

# plain VALUE...: whether each VALUE holds letters, digits and . _ : @ / - alone, which jq writes in
# a JSON string as they are, so a fixed answer of such values is printed by the shell with no
# process and any other value is answered by jq. The two project branches below source it.
@@ gcloud-plain
plain() {
  local value
  for value in "$@"; do
    [[ "$value" != *[!abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:@/-]* ]] || return 1
  done
}
@@

# The world's project (a world marked refuse-project-describe refuses it, so neither --project's
# number nor the pool project's, the same project by default, is read), or another project the world
# holds a number for (numbers/<project>), else NOT_FOUND, as gcloud answers a project the caller
# cannot see; printed by the shell where the project and its number are plain.
@@ gcloud-projects-describe
. "$fake_dir/gcloud-plain"
describe_project() {
  if plain "$1" "$2"; then
    printf '{\n  "projectId": "%s",\n  "projectNumber": "%s",\n  "name": "%s",\n  "lifecycleState": "ACTIVE",\n  "parent": {\n    "type": "organization",\n    "id": "100"\n  }\n}\n' "$1" "$2" "$1"
  else
    jq -n --arg p "$1" --arg n "$2" '{projectId: $p, projectNumber: $n, name: $p, lifecycleState: "ACTIVE", parent: {type: "organization", id: "100"}}'
  fi
}
if [ "${words[*]}" = "projects describe $project" ]; then
  [ ! -e "$world/refuse-project-describe" ] ||
    refuse projects.describe "Permission 'resourcemanager.projects.get' denied on resource '//cloudresourcemanager.googleapis.com/projects/$project' (or it may not exist)."
  describe_project "$project" "$number"
else
  other="${words[2]}"
  [ -e "$world/numbers/$other" ] ||
    { echo "ERROR: (gcloud.projects.describe) NOT_FOUND: Project $other not found or permission denied." >&2; exit 1; }
  describe_project "$other" "$(<"$world/numbers/$other")"
fi
@@

# A project's own ancestors when the world holds them (ancestors/<project>.json), else the
# project under organization 100 (printed by the shell when the project is plain).
@@ gcloud-projects-get-ancestors
. "$fake_dir/gcloud-plain"
if [ -e "$world/ancestors/${words[2]}.json" ]; then
  cat "$world/ancestors/${words[2]}.json"
elif plain "${words[2]}"; then
  printf '[\n  {\n    "id": "%s",\n    "type": "project"\n  },\n  {\n    "id": "100",\n    "type": "organization"\n  }\n]\n' "${words[2]}"
else
  jq -n --arg p "${words[2]}" '[{id: $p, type: "project"}, {id: "100", type: "organization"}]'
fi
@@

# The world's project's clusters, or another project's from pool-clusters/<project>.json; a
# project the world holds no clusters for is refused, as GKE refuses one the caller cannot read.
@@ gcloud-container-clusters-list
if [ "${flag[project]:-}" != "$project" ]; then
  [ -e "$world/pool-clusters/${flag[project]:-}.json" ] ||
    refuse container.clusters.list "Required \"container.clusters.list\" permission(s) for \"projects/${flag[project]:-}\"."
  cat "$world/pool-clusters/${flag[project]:-}.json"
  exit 0
fi
[ ! -e "$world/refuse-clusters" ] || refuse container.clusters.list "Required \"container.clusters.list\" permission(s) for \"projects/$project\"."
[ ! -e "$world/missing-zones" ] || echo "WARNING: The following zones did not respond: us-west1-b. List results may be incomplete." >&2
cat "$world/clusters.json"
@@

# A cluster of the project's own list, of another project's list, or a GKE member of the fleet,
# in the project named. A second cluster of one name has its world at clusters/<name>@<location>.
@@ gcloud-container-clusters-get-credentials
cluster="${words[3]}"
others="$world/pool-clusters/${flag[project]:-}.json"
[ -e "$others" ] || others=/dev/null
jq -e -n --arg c "$cluster" --arg l "${flag[location]:-}" --arg p "${flag[project]:-}" --arg project "$project" \
  --slurpfile fleet "$world/fleet.json" --slurpfile clusters "$world/clusters.json" --slurpfile others "$others" \
  '($p == $project and any($clusters[0][]; .name == $c and .location == $l))
   or any(($others[0] // [])[]; .name == $c and .location == $l)
   or any($fleet[0].memberships[]; .gke == {project: $p, location: $l, cluster: $c})' >/dev/null ||
  { echo "ERROR: (gcloud.container.clusters.get-credentials) NOT_FOUND: cluster $cluster in ${flag[location]:-} of project ${flag[project]:-} not found" >&2; exit 1; }
[ ! -e "$world/refuse-credentials-$cluster" ] ||
  refuse container.clusters.get-credentials "Required \"container.clusters.get\" permission(s) for \"projects/${flag[project]:-}/locations/${flag[location]:-}/clusters/$cluster\"."
[ -n "${KUBECONFIG:-}" ] || { echo "fake gcloud: get-credentials with no KUBECONFIG would write the caller's own kubeconfig" >&2; exit 2; }
if [ -d "$world/clusters/$cluster@${flag[location]:-}" ]; then cluster="$cluster@${flag[location]:-}"; fi
printf 'cluster: %s\n' "$cluster" >"$KUBECONFIG"
echo "Fetching cluster endpoint and auth data." >&2
@@

# A cluster of the project's own list, or a GKE member of the fleet (its `groups`, Google Groups
# for RBAC, and its `settings`, from fleet.json), as GKE describes it: authenticatorGroupsConfig
# when it is set.
@@ gcloud-container-clusters-describe
cluster="${words[3]}"
[ ! -e "$world/refuse-describe-$cluster" ] ||
  refuse container.clusters.describe "Required \"container.clusters.get\" permission(s) for \"projects/${flag[project]:-}/locations/${flag[location]:-}/clusters/$cluster\"."
jq -e --arg c "$cluster" --arg l "${flag[location]:-}" --arg p "${flag[project]:-}" --arg project "$project" --slurpfile fleet "$world/fleet.json" '
  first((if $p == $project then .[] | select(.name == $c and .location == $l) else empty end),
        ($fleet[0].memberships[] | select(.gke == {project: $p, location: $l, cluster: $c})
         | {name: $c, location: $l} + (if .groups then {authenticatorGroupsConfig: .groups} else {} end) + (.settings // {})))
  // error("no such cluster")' "$world/clusters.json" ||
  { echo "ERROR: (gcloud.container.clusters.describe) NOT_FOUND: cluster $cluster in ${flag[location]:-} of project ${flag[project]:-} not found" >&2; exit 1; }
@@

# As gcloud answers it: the permitted scopes at locations/global alone, so a scope elsewhere is
# not listed. The check lists scopes through the API (fake curl); this case lets a run of an
# older script, which asked gcloud, be compared on the same world.
@@ gcloud-container-fleet-scopes-list
[ ! -e "$world/refuse-scopes" ] || refuse container.fleet.scopes.list "Permission 'gkehub.scopes.list' denied on 'projects/${flag[project]:-}/locations/global/scopes'"
world_input "$world/scopes.json" '[]'
jq '[.[] | select(.name | contains("/locations/global/"))]'
@@

# A member of the fleet that is no GKE cluster, through the Connect gateway.
@@ gcloud-container-fleet-memberships-get-credentials
id="${words[4]}"
[ "${flag[project]:-}" = "$(jq -r .project "$world/fleet.json")" ] || { echo "fake gcloud: membership get-credentials in project ${flag[project]:-none}" >&2; exit 2; }
member="$(jq -c --arg id "$id" --arg l "${flag[location]:-}" 'first(.memberships[] | select(.id == $id and .location == $l and (has("gke") | not))) // empty' "$world/fleet.json")"
[ -n "$member" ] || { echo "ERROR: (gcloud.container.fleet.memberships.get-credentials) NOT_FOUND: membership $id in ${flag[location]:-} not found" >&2; exit 1; }
[ "$(jq -r '.refuse // false' <<<"$member")" != true ] ||
  refuse container.fleet.memberships.get-credentials "Permission 'gkehub.gateway.generateCredentials' denied on 'projects/$number/locations/${flag[location]:-}/memberships/$id'"
[ -n "${KUBECONFIG:-}" ] || { echo "fake gcloud: get-credentials with no KUBECONFIG would write the caller's own kubeconfig" >&2; exit 2; }
printf 'cluster: %s\n' "$(jq -r .cluster <<<"$member")" >"$KUBECONFIG"
echo "A new kubeconfig entry has been generated and set as the current context." >&2
@@

# The running identity's access token, or refused when the world holds refuse-token.
@@ gcloud-auth-print-access-token
[ ! -e "$world/refuse-token" ] || { echo "ERROR: (gcloud.auth.print-access-token) You do not currently have an active account selected." >&2; exit 1; }
echo example-access-token
@@

# A binding on the resource, on the project that holds it (a bucket's `_` and the project
# number are this world's project), or, from the organization's scope, on the organization.
# With --analyze-service-account-impersonation, each service account among the holders gets an
# analysis of who holds one of the six impersonation permissions on it, and so on through each
# service account those list, as the API's serviceAccountImpersonationAnalysis does. Each set of
# asked permissions is the keys of an object, so each of a role's permissions is one lookup. The
# world's marks are read by the shell's own tests, so the call starts the one jq alone. jq parses
# and compiles its program anew on each call, which on these worlds costs it more than running it,
# so the shell's own tests also decide what the program would only compare, and jq gets each as a
# boolean: each mark, each flag (on when its value is the word true; the groups are expanded when
# the values of --expand-groups and --output-group-edges, joined, read truetrue, unless
# OPERATOR_MINTERS_GROUP_STUB is drop, a stub that drops the expanded members: row sp's control)
# and whether the scope is the organization's. The scope is written once, its kind in the plural,
# as the answer and the refusal name it. refuse-analyze-search answers as Google answered a reader
# that holds analyzeIamPolicy and not searchAllResources, on 2026-11-20; refuse-analyze-of and
# empty-analysis-of each list resources, one a line, whose analysis alone is refused or empty. A
# binding under a condition (iam_if) carries it in its iamBinding. The program reads each regular
# expression's groups by place from match/2, not through capture or sub, which jq builds in jq on
# top of match and which cost more to compile and to run; a name that is no string fails in match
# with capture's message. The shell has nothing left to do after the jq, so the jq takes the fake's
# process (exec) and the shell forks no copy of itself to start it.
@@ gcloud-asset-analyze-iam-policy
[ "${flag[show-response]:-}" = true ] || { echo "fake gcloud: without --show-response gcloud prints its own summary, which this fake does not render" >&2; exit 2; }
scope=""
for kind in organization folder project; do
  [ -z "${flag[$kind]:-}" ] || scope="${kind}s/${flag[$kind]}"
done
[ ! -e "$world/refuse-analyze" ] || refuse asset.analyze-iam-policy "Permission 'cloudasset.assets.analyzeIamPolicy' denied on resource '//cloudresourcemanager.googleapis.com/$scope' (or it may not exist)."
[ ! -e "$world/refuse-analyze-search" ] || refuse asset.analyze-iam-policy "Caller doesn't have cloudasset.assets.searchAllResources permission on the requested scope"
[ ! -e "$world/refuse-analyze-of" ] || ! grep -qxF -- "${flag[full-resource-name]:-}" "$world/refuse-analyze-of" ||
  refuse asset.analyze-iam-policy "Permission 'cloudasset.assets.analyzeIamPolicy' denied on resource '${flag[full-resource-name]}'."
explored=true empty=false org_scope=false expand_groups=false expand_roles=false impersonation=false
[ ! -e "$world/not-explored" ] || explored=false
[ ! -e "$world/empty-analysis" ] || empty=true
[ ! -e "$world/empty-analysis-of" ] || ! grep -qxF -- "${flag[full-resource-name]:-}" "$world/empty-analysis-of" || empty=true
[ "$scope" != organizations/100 ] || org_scope=true
[ "${flag[expand-groups]:-}${flag[output-group-edges]:-}" != truetrue ] || [ "${OPERATOR_MINTERS_GROUP_STUB:-}" = drop ] || expand_groups=true
[ "${flag[expand-roles]:-}" != true ] || expand_roles=true
[ "${flag[analyze-service-account-impersonation]:-}" != true ] || impersonation=true
exec jq -n --arg scope "$scope" --arg res "${flag[full-resource-name]:-}" --arg perms "${flag[permissions]:-}" \
  --arg project "$project" --arg number "$number" \
  --arg org_res "//cloudresourcemanager.googleapis.com/organizations/100" --argjson org_scope "$org_scope" \
  --argjson expand_groups "$expand_groups" --argjson expand_roles "$expand_roles" \
  --argjson impersonation "$impersonation" --argjson explored "$explored" --argjson empty "$empty" \
  --slurpfile iam "$world/iam.json" --slurpfile roles "$world/roles.json" --slurpfile groups "$world/groups.json" '
  def results($res; $asked):
    ($res | (match("/projects/(?<p>[^/]+)"; null).captures[0].string // "")
     | "//cloudresourcemanager.googleapis.com/projects/" + if . == $number or . == "_" then $project else . end) as $owner_res
    | [ $iam[0][]
        | select(.attached == $res or .attached == $owner_res or (.attached == $org_res and $org_scope))
        | . as $b
        | ([($roles[0][$b.role] // [])[] | select(type == "string" and $asked[.])]) as $held
        | select(($held | length) > 0 and ($empty | not))
        | ([$b.members[] | select(startswith("group:")) | . as $g | ($groups[0][$g] // [])[] | {sourceNode: $g, targetNode: .}]) as $edges
        | {
            attachedResourceFullName: $b.attached,
            iamBinding: ({role: $b.role, members: $b.members} + (if $b.condition then {condition: $b.condition} else {} end)),
            accessControlLists: [{
              resources: [{fullResourceName: $res}],
              accesses: (if $expand_roles then [$held[] | {permission: .}] else [{role: $b.role}] end)
            }],
            identityList: (if $expand_groups
              then {identities: ([$b.members[], $edges[].targetNode] | unique | map({name: .})), groupEdges: $edges}
              else {identities: ($b.members | map({name: .}))} end),
            fullyExplored: true
          } ];
  def sa_res: match("^serviceAccount:(?<e>[^@]+@(?<p>[a-z0-9-]+)\\.iam\\.gserviceaccount\\.com)$"; null).captures
    | "//iam.googleapis.com/projects/" + .[1].string + "/serviceAccounts/" + .[0].string;
  def accounts($rs): [$rs[] | .identityList.identities[].name | sa_res] | unique;
  {"iam.serviceAccounts.actAs": true, "iam.serviceAccounts.signBlob": true, "iam.serviceAccounts.signJwt": true,
   "iam.serviceAccounts.getAccessToken": true, "iam.serviceAccounts.getOpenIdToken": true, "iam.serviceAccounts.implicitDelegation": true} as $impersonate
  | def derive($todo; $done):
      if ($todo | length) == 0 then []
      else $todo[0] as $r | results($r; $impersonate) as $rs
        | [{analysisQuery: {resourceSelector: {fullResourceName: $r}}, analysisResults: $rs, fullyExplored: true}]
          + derive((($todo[1:] + accounts($rs)) | unique) - $done - [$r]; $done + [$r])
      end;
  results($res; reduce ($perms | split(",")[]) as $p ({}; . + {($p): true})) as $main
  | {mainAnalysis: {analysisQuery: {scope: $scope, resourceSelector: {fullResourceName: $res}},
                    analysisResults: $main, fullyExplored: $explored},
     fullyExplored: $explored}
    + (if $impersonation then {serviceAccountImpersonationAnalysis: derive(accounts($main); [])} else {} end)'
@@
EOF

# --- Fake kubectl: the cluster is the one the kubeconfig get-credentials wrote names.
# shaped_answer NAME: when the world holds garbage-NAME, empty-NAME, object-NAME or emptylist-NAME,
# answers the call with exit 0 but not as kubectl writes the API server's answer (a List or an
# object, or for the reviews one document per review): an error page, an empty body, `{}`, or a
# List with no item, as a proxy between kubectl and the API server can (row cu). jq reads an empty
# body as no value and `{}` as an object whose .items[]? is nothing, so a program over either
# prints nothing or an empty list and exits 0; only a check of the answer's shape tells them from
# an empty list, and only a witness that every cluster holds tells an empty List from a whole one.
# Each branch it serves calls it first, so its command is matched once. ---
fake kubectl <<'EOF'
kubeconfig=""
args=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --kubeconfig) kubeconfig="$2"; shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
[ -n "$kubeconfig" ] || { echo "fake kubectl: called without --kubeconfig, so it would reach the caller's own cluster" >&2; exit 2; }
read -r _ cluster <"$kubeconfig"
dir="$world/clusters/$cluster"
[ -d "$dir" ] || { echo "fake kubectl: no cluster $cluster" >&2; exit 2; }
# record_read: each call's Kubernetes read, as the auditor's ClusterRole must grant it, one line
# `step|verb|apiGroup|resource|nonResourceURL` appended to the world's kubectl-calls.tsv, which the
# test holds to reads.json (verify_kubectl_reads); the step is the source file that makes the call.
# The shell matches the call and appends the line, so no process starts.
record_read() {
  local step resource
  emit() {
    printf '%s|%s|%s|%s|%s\n' "$1" "$2" "$3" "$4" "${5:-}" >>"$world/kubectl-calls.tsv"
  }
  case "${args[*]}" in
    "create -f - -o json") emit reviews.sh create authorization.k8s.io subjectaccessreviews ;;
    "get serviceaccounts --all-namespaces -o json")
      if [ "$cluster" = operator-cluster ]; then step=step-rbac.sh; else step=step-workload-identity.sh; fi
      emit "$step" list "" serviceaccounts
      ;;
    # broker-uid.sh's read of the broker's ServiceAccount by its name, which a field selector makes
    # a list.
    "get serviceaccounts -n "*" --field-selector metadata.name="*" -o json") emit broker-uid.sh list "" serviceaccounts ;;
    "get clusterrolebindings,rolebindings --all-namespaces -o json")
      emit reviews.sh list rbac.authorization.k8s.io clusterrolebindings
      emit reviews.sh list rbac.authorization.k8s.io rolebindings
      ;;
    "get roles,clusterroles --all-namespaces -o json")
      emit reviews.sh list rbac.authorization.k8s.io roles
      emit reviews.sh list rbac.authorization.k8s.io clusterroles
      ;;
    "get namespace "*" -o name") emit step-workload-identity.sh get "" namespaces ;;
    "get pods --all-namespaces -o json") emit node-escape.sh list "" pods ;;
    "get pods -n "*" -o json") emit broker-fence.sh list "" pods ;;
    "get service -n "*" -o json") emit admission-backends.sh get "" services ;;
    "get mutatingwebhookconfigurations,validatingwebhookconfigurations -o json")
      emit admission-backends.sh list admissionregistration.k8s.io mutatingwebhookconfigurations
      emit admission-backends.sh list admissionregistration.k8s.io validatingwebhookconfigurations
      ;;
    "get customresourcedefinitions -o json") emit admission-backends.sh list apiextensions.k8s.io customresourcedefinitions ;;
    "get workloadallowlists.auto.gke.io -o json") emit admission-backends.sh list auto.gke.io workloadallowlists ;;
    "get validatingadmissionpolicies.admissionregistration.k8s.io,validatingadmissionpolicybindings.admissionregistration.k8s.io -o json")
      # broker-fence.sh's read; param_rights (admission-backends.sh) makes the same call when the
      # discovery lists these two alone, and the same two list rights serve both.
      emit broker-fence.sh list admissionregistration.k8s.io validatingadmissionpolicies
      emit broker-fence.sh list admissionregistration.k8s.io validatingadmissionpolicybindings
      ;;
    "get "*"admissionpolicies"*" -o json")
      for resource in ${args[1]//,/ }; do emit admission-backends.sh list admissionregistration.k8s.io "${resource%%.*}"; done
      ;;
    "get --raw /metrics") emit reviews.sh get "" "" /metrics ;;
    # A discovery document, as a ClusterRole's nonResourceURLs grants it: /api/* or /apis/*.
    "get --raw /apis/"*) emit admission-backends.sh get "" "" "/apis/*" ;;
    "get --raw /api/"*) emit admission-backends.sh get "" "" "/api/*" ;;
    "api-resources --namespaced=true --verbs=create -o name" | "api-resources --namespaced=false -o name" | "api-resources --api-group=admissionregistration.k8s.io -o name")
      emit reviews.sh get "" "" /api
      emit reviews.sh get "" "" /apis
      emit reviews.sh get "" "" /apis/*
      ;;
    # A call this recorder does not map is recorded as one, so no call goes unchecked.
    *) emit UNMAPPED "${args[*]}" "" "" "" ;;
  esac
}
record_read
forbidden() {
  echo "Error from server (Forbidden): $1 is forbidden: User \"reader@example-project.iam.gserviceaccount.com\" cannot $2 at the cluster scope: requires one of [\"$3\"] permission(s)." >&2
  exit 1
}
[ ! -e "$dir/token-secret-data" ] || . "$fake_dir/kubectl-token-secret-data"
shaped_answer() {
  [ ! -e "$dir/garbage-$1" ] || { echo "<html>502 Bad Gateway</html>"; exit 0; }
  [ ! -e "$dir/empty-$1" ] || exit 0
  [ ! -e "$dir/object-$1" ] || { echo '{}'; exit 0; }
  [ ! -e "$dir/emptylist-$1" ] || { echo '{"apiVersion":"v1","kind":"List","items":[]}'; exit 0; }
}
case "${args[*]}" in
  "create -f - -o json") . "$fake_dir/kubectl-create-reviews" ;;
  "get serviceaccounts --all-namespaces -o json") . "$fake_dir/kubectl-get-serviceaccounts-all" ;;
  "get serviceaccounts -n "*" --field-selector metadata.name="*" -o json") . "$fake_dir/kubectl-get-serviceaccounts-one" ;;
  "get clusterrolebindings,rolebindings --all-namespaces -o json") . "$fake_dir/kubectl-get-bindings" ;;
  "get secrets -n "*" --field-selector type=kubernetes.io/service-account-token "*) . "$fake_dir/kubectl-get-secrets" ;;
  "get service -n "*" -o json") . "$fake_dir/kubectl-get-service" ;;
  "get mutatingwebhookconfigurations,validatingwebhookconfigurations -o json") . "$fake_dir/kubectl-get-webhooks" ;;
  "get customresourcedefinitions -o json") . "$fake_dir/kubectl-get-crds" ;;
  "get workloadallowlists.auto.gke.io -o json") . "$fake_dir/kubectl-get-allowlists" ;;
  "get "*admissionpolic*" -o json") . "$fake_dir/kubectl-get-policies" ;;
  "get pods -n "*" -o json") . "$fake_dir/kubectl-get-pods" ;;
  "get pods --all-namespaces -o json") . "$fake_dir/kubectl-get-pods-all" ;;
  "get --raw /metrics") . "$fake_dir/kubectl-get-metrics" ;;
  "get --raw "*) . "$fake_dir/kubectl-get-raw" ;;
  "get roles,clusterroles --all-namespaces -o json") . "$fake_dir/kubectl-get-roles" ;;
  "get namespace "*" -o name") . "$fake_dir/kubectl-get-namespace" ;;
  "api-resources --namespaced=true --verbs=create -o name") . "$fake_dir/kubectl-api-resources-namespaced" ;;
  "api-resources --namespaced=false -o name") . "$fake_dir/kubectl-api-resources-cluster" ;;
  "api-resources --api-group=admissionregistration.k8s.io -o name") . "$fake_dir/kubectl-api-resources-admission" ;;
  *) echo "fake kubectl: unexpected call: kubectl ${args[*]}" >&2; exit 2 ;;
esac
EOF

branches <<'EOF'
# A world marked token-secret-data gives each token Secret data, as a real API server holds it;
# every call then looks under the run's work directories ($TMPDIR/operator-token-minters.*) for
# that data, and records where it finds it (row cp). The data's base64 is worked out in that world
# alone: every other call of this fake would start a base64 for nothing.
@@ kubectl-token-secret-data
secret_data_b64="$(printf '%s' SECRET-DATA-CANARY-7f3a | base64)"
for work in "${TMPDIR:-/tmp}"/operator-token-minters.*/; do
  [ -d "$work" ] || continue
  found="$(grep -rlF -e "$secret_data_b64" -e SECRET-DATA-CANARY-7f3a "$work" 2>/dev/null || true)"
  [ -z "$found" ] || printf '%s\n' "$found" >>"$dir/secret-data-in-work"
done
@@

# kubectl create, given a List, creates each object on its own and prints one JSON document per
# object it made, never a List (kubectl 1.35.9's create.go), so this answers so. Each call takes
# a number of its own, since a review may be asked by several calls at once (REVIEW_WORKERS):
# two calls that took the same number would write one file over the other.
# With one worker (the harness's default) the first call is the step's reviews and each later
# one a follow_becomes round, which is what the markers below name; a row that sets
# REVIEW_WORKERS itself uses none of them (its items mark review-record-cpus, below).
# A world marked
#   review-answers-reversed answers the reviews in the reverse of the order asked (row ct);
#   review-follow-refused answers every review of a follow round refused, the witness's too, and
#   review-follow-nostatus answers a follow round's reviews with no status (row cy);
#   review-witness-copied answers the witness's reviews with copies of the first other review,
#   and review-repeated answers the last review with a copy of the first, keeping the count (row cy).
# Its number, with no process: the call appends a line no other call holds (its pid and the
# time) to review-calls, in one write to a file opened for append, which no other write splits,
# and takes the place of the first line equal to it. So calls that run at once take 1, 2, 3, …
# in the order they append, and review-calls holds a line a call. No lock, whose taking and release
# (mkdir and rmdir) would be two processes a call, and no claim file a number, which would outlive
# row cz's reset: the reset removes review-calls, so its next run numbers from 1.
# A world marked review-record-cpus (rows cy and cz, whose items run review's four calls at once
# with their process pinned to one CPU: the pool counts one slot for each part, and the pin keeps
# the four calls on one core while they still overlap) gets this call's own Cpus_allowed_list in
# review-call-<n>.cpus, beside its request, for the row to hold each call to one CPU. The shell
# reads it from /proc/self/status, so no process starts, in one read (mapfile): `read` takes a
# line at a time and seeks back after each, /proc makes the file anew at each seek, and SigQ,
# the signals queued for the user across all its processes, comes before the line, so a count
# one digit shorter at the next read moved the line under it and a call wrote no CPU (row cy,
# with all 24 parts at once, on 2026-11-28). It is written before any answer or refusal, so every
# call has one; and the fake prints, and exits, as it does without it.
# A world a row reads them from, one marked review-record-requests (row bu's handed-off item),
# review-record-cpus (rows cy and cz: want_one_cpu_calls, and row cz's batch pick and count),
# or review-refuse-holding or review-short-holding (holding, below), keeps this call's request,
# review-call-<n>.json, and each review asked, one a line (verb, group, resource, subresource,
# namespace, name, and the subject), in this call's own file, which a row reads as
# review-requests-*.tsv: calls that run at once must not write one file between them. Any other
# world writes neither, and the answer's jq reads the request on its stdin: two processes and a
# parse of the whole request fewer a call.
# A world marked review-refuse-holding or review-short-holding (a subject, as the record's
# last field writes it) refuses, or answers one review short, the one call that asks about
# that subject, whichever batch that is (row cz's later-batch items). The subjects reach grep
# through a process substitution, never `cut | grep -q`: this fake runs under pipefail, grep
# stops at its first match (the marked subject is its batch's first line), and cut's next write
# then fails the pipeline with SIGPIPE, so the call that holds the subject read as one that does
# not and answered in full (row cz's later-refused item's run so passed its step under load
# on 2026-11-26).
# A review is allowed by the first grant, in grants.json's order, whose subject is its user or
# one of its groups and whose rule covers its attributes. The grants are indexed once a call by
# the subject they name (a ServiceAccount as its user name system:serviceaccount:<ns>:<name>, a
# Group by its name, any other kind as a user name), each by its place in grants.json, so a
# review reads only its own subjects' grants, in that order. Where no grant names a Group, a
# review whose user is a string reads the grants listed under its user alone, with no test of its
# groups or attributes and no unique (a quarter of this jq's CPU in the base world), and gets the
# answer the index or the walk below gives it: no grant is then listed under a group; a user's
# list holds each grant's place once, in grants.json's order; the walk reads the groups for a
# Group grant alone, so it matches the grants listed under the user, in that order; and covers
# runs on the same grants in the same order, so a review whose attributes are no object fails on
# the same grant with the same error. Otherwise a review whose user is no string, whose groups
# are no list of strings or whose attributes are no object, or grants that are no list of
# objects each with an object or no subject, are matched by walking every grant in grants.json's
# order, as the rule above reads, so every input is answered, or fails, by that rule.
# A review a grant answers is allowed, its reason the binding's as the RBAC authorizer writes it
# (k8s.io/kubernetes plugin/pkg/auth/authorizer/rbac, the bindings' describers): from the grant's
# binding_name and role_name when it has them, which name the binding and role the bindings' and
# roles' lists hold too, so a row cannot give the reason a third name; else its binding text. A
# grant with `error` answers its review with that evaluation error and no verdict, as an
# authorizer that failed to decide does (rows ne and nu).
@@ kubectl-create-reviews
shaped_answer reviews
[ ! -e "$dir/refuse-sar" ] || forbidden subjectaccessreviews.authorization.k8s.io 'create resource "subjectaccessreviews" in API group "authorization.k8s.io"' container.subjectAccessReviews.create
claim="$BASHPID $EPOCHREALTIME"
printf '%s\n' "$claim" >>"$dir/review-calls"
mapfile -t taken <"$dir/review-calls"
calls=0
while [ "${taken[calls]}" != "$claim" ]; do calls=$((calls + 1)); done
calls=$((calls + 1))
if [ -e "$dir/review-record-cpus" ]; then
  cpus=""
  mapfile -t lines </proc/self/status
  for line in "${lines[@]}"; do
    [[ "$line" != Cpus_allowed_list:$'\t'* ]] || cpus="${line#*$'\t'}"
  done
  printf '%s\n' "$cpus" >"$dir/review-call-$calls.cpus"
fi
request=()
if [ -e "$dir/review-record-requests" ] || [ -e "$dir/review-record-cpus" ] ||
  [ -e "$dir/review-refuse-holding" ] || [ -e "$dir/review-short-holding" ]; then
  tee "$dir/review-call-$calls.json" |
    jq -r '.items[] | .spec as $s | ($s.resourceAttributes // {})
      | [.verb, (.group // ""), .resource, (.subresource // ""), (.namespace // ""), (.name // ""),
         ($s.user // "group:" + ((($s.groups // []) | join(","))))] | @tsv' \
      >"$dir/review-requests-$calls.tsv" 2>/dev/null || true
  request=("$dir/review-call-$calls.json")
fi
holding() { [ -s "$dir/$1" ] && grep -qxF -- "$(cat "$dir/$1")" < <(cut -f7 "$dir/review-requests-$calls.tsv"); }
! holding review-refuse-holding ||
  forbidden subjectaccessreviews.authorization.k8s.io 'create resource "subjectaccessreviews" in API group "authorization.k8s.io"' container.subjectAccessReviews.create
short=off
! holding review-short-holding || short=on
masters=on reversed=off copied=off repeated=off follow_refused=off follow_nostatus=off
[ ! -e "$dir/no-masters" ] || masters=off
[ ! -e "$dir/review-answers-reversed" ] || reversed=on
[ ! -e "$dir/review-witness-copied" ] || copied=on
[ ! -e "$dir/review-repeated" ] || repeated=on
[ ! -e "$dir/review-follow-refused" ] || follow_refused=on
[ ! -e "$dir/review-follow-nostatus" ] || follow_nostatus=on
jq --slurpfile grants "$dir/grants.json" --arg masters "$masters" \
  --arg reversed "$reversed" --arg copied "$copied" \
  --arg repeated "$repeated" --argjson call "$calls" --arg short "$short" \
  --arg follow_refused "$follow_refused" --arg follow_nostatus "$follow_nostatus" '
  $grants[0] as $all
  | (if ($all | type) == "array" and all($all[]; type == "object" and (.subject | type == "object" or type == "null")) then
       reduce range(0; $all | length) as $i ({user: {}, group: {}};
         $all[$i].subject as $sub
         | if $sub.kind == "ServiceAccount" then .user["system:serviceaccount:\($sub.namespace):\($sub.name)"] += [$i]
           elif ($sub.name | type) != "string" then .
           elif $sub.kind == "Group" then .group[$sub.name] += [$i]
           else .user[$sub.name] += [$i] end)
     else null end) as $index
  | ($index != null and all($all[]; .subject.kind != "Group")) as $nogroups
  | def answer:
    .spec as $s | ($s.resourceAttributes // {}) as $a
    | ($s.user // "") as $user | ($s.groups // []) as $groups
    | def covers:
        (.verb == "*" or .verb == ($a.verb // "")) and (.group == "*" or .group == ($a.group // ""))
        and (.resource == "*" or .resource == ($a.resource // "")) and (.subresource == "*" or .subresource == ($a.subresource // ""))
        and (.namespace == null or .namespace == ($a.namespace // ""))
        and (.name == null or .name == ($a.name // ""));
      (if $nogroups and ($user | type) == "string" then
         [ ($index.user[$user] // empty)[] | $all[.] | select(covers) ]
       elif $index != null and ($user | type) == "string" and ($a | type) == "object"
          and ($groups | type) == "array" and all($groups[]; type == "string") then
         [ (($index.user[$user] // []) + ([$groups[] | $index.group[.] // []] | add // []) | unique[])
           | $all[.] | select(covers) ]
       else
         [ $grants[0][]
           | select(
               (if .subject.kind == "ServiceAccount" then $user == "system:serviceaccount:\(.subject.namespace):\(.subject.name)"
                elif .subject.kind == "Group" then (.subject.name as $name | any($groups[]; . == $name))
                else $user == .subject.name end)
               and covers) ]
       end) as $matched
    | [ $matched[] | select(.error | not)
        | if .binding_name then
            (if .binding then error("a grant names binding_name and binding both: the reason is its binding'"'"'s, never a second text") else . end)
            | "\(if .namespace == null then "ClusterRoleBinding \(.binding_name | tojson)" else "RoleBinding \("\(.binding_name)/\(.namespace)" | tojson)" end) of \(.role_kind // "ClusterRole") \(.role_name | tojson) to \(.subject.kind) \(if .subject.kind == "ServiceAccount" then "\(.subject.name)/\(.subject.namespace)" else .subject.name end | tojson)"
          else .binding end ] as $by
    | ([ $matched[] | .error // empty ] | first) as $error
    | (($masters == "on" and any($groups[]; . == "system:masters"))) as $master
    | . + {status: (if $master then {allowed: true, reason: "RBAC: allowed by ClusterRoleBinding \"cluster-admin\" of ClusterRole \"cluster-admin\" to Group \"system:masters\""}
                    elif ($by | length) > 0 then {allowed: true, reason: "RBAC: allowed by \($by[0])"}
                    elif $error then {allowed: false, evaluationError: $error}
                    else {allowed: false} end)};
  def witness: (.spec.user // "") == "" and (.spec.groups // []) == ["system:masters"];
  [.items[] | answer]
  | (if $reversed == "on" then reverse else . end)
  | (if $copied == "on" then (map(select(witness | not)) | first) as $other | map(if witness then $other else . end) else . end)
  | (if $repeated == "on" then .[-1] = .[0] else . end)
  | (if $call > 1 and $follow_refused == "on" then map(.status = {allowed: false}) else . end)
  | (if $call > 1 and $follow_nostatus == "on" then map(del(.status)) else . end)
  | (if $short == "on" then .[:-1] else . end)
  | .[]' "${request[@]}"
@@

# Each ServiceAccount's uid is its world entry's uid (sa_uid), else uid-<namespace>-<name>.
@@ kubectl-get-serviceaccounts-all
shaped_answer serviceaccounts
[ ! -e "$dir/refuse-list" ] || forbidden serviceaccounts 'list resource "serviceaccounts" in API group ""' container.serviceAccounts.list
jq '{apiVersion: "v1", kind: "List", items: [.[] | {apiVersion: "v1", kind: "ServiceAccount", metadata: ({namespace: .namespace, name: .name, uid: (.uid // "uid-\(.namespace)-\(.name)")} + (if .gsa then {annotations: {"iam.gke.io/gcp-service-account": .gsa}} else {} end))} + (if .secrets then {secrets: .secrets} else {} end)]}' "$dir/serviceaccounts.json"
@@

# One namespace's ServiceAccounts of one name, as kubectl 1.35.9 answered this list on
# 2026-11-28: a List (its metadata an empty resourceVersion) of each match, its metadata
# creationTimestamp, name, namespace, resourceVersion and uid (the entry's uid, else
# uid-<namespace>-<name>, as above), with example values for the rest, and the Google service
# account annotation as above when the entry names one; no match, a missing namespace included,
# is an empty items. A world marked refuse-serviceaccount-read refuses it.
@@ kubectl-get-serviceaccounts-one
shaped_answer serviceaccount
[ ! -e "$dir/refuse-serviceaccount-read" ] || forbidden serviceaccounts 'list resource "serviceaccounts" in API group ""' container.serviceAccounts.list
jq --arg ns "${args[3]}" --arg n "${args[5]#metadata.name=}" '{apiVersion: "v1", kind: "List", metadata: {resourceVersion: ""},
  items: [.[] | select(.namespace == $ns and .name == $n) | {apiVersion: "v1", kind: "ServiceAccount",
    metadata: ({creationTimestamp: "2026-11-17T12:00:00Z", name: .name, namespace: .namespace, resourceVersion: "1001",
                uid: (.uid // "uid-\(.namespace)-\(.name)")}
               + (if .gsa then {annotations: {"iam.gke.io/gcp-service-account": .gsa}} else {} end))}]}' "$dir/serviceaccounts.json"
@@

# The built-in cluster-admin binding (unless the world drops it), the bootstrap RoleBinding
# kube-system/system::extension-apiserver-authentication-reader, and one binding of each grant,
# naming its subject: a RoleBinding when the grant names a namespace, to the grant's Role when
# it has role_kind Role, named by the grant's binding_name and role_name when it has them. A
# grant marked unlisted has no binding here, as an authorizer other than RBAC (a webhook) would
# allow it, though the reviews still allow it (row dc). A world marked no-rolebindings answers
# the ClusterRoleBindings alone, as an answer whose RoleBinding half came back empty would (row
# cu).
@@ kubectl-get-bindings
shaped_answer bindings
[ ! -e "$dir/refuse-bindings" ] || forbidden clusterrolebindings.rbac.authorization.k8s.io 'list resource "clusterrolebindings" in API group "rbac.authorization.k8s.io"' container.clusterRoleBindings.list
boot=on rolebindings=on
[ ! -e "$dir/no-bootstrap-binding" ] || boot=off
[ ! -e "$dir/no-rolebindings" ] || rolebindings=off
jq --arg boot "$boot" --arg rolebindings "$rolebindings" '{apiVersion: "v1", kind: "List", items: (
  [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRoleBinding",
    metadata: {name: "cluster-admin", labels: {"kubernetes.io/bootstrapping": "rbac-defaults"}},
    roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "cluster-admin"},
    subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "system:masters"}]} | select($boot == "on")]
  + [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding",
      metadata: {namespace: "kube-system", name: "system::extension-apiserver-authentication-reader",
                 labels: {"kubernetes.io/bootstrapping": "rbac-defaults"}},
      roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: "extension-apiserver-authentication-reader"},
      subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: "system:kube-scheduler"}]}]
  + [to_entries[] | .key as $i | .value as $g | select($g.unlisted != true) | {
      apiVersion: "rbac.authorization.k8s.io/v1",
      kind: (if $g.namespace == null then "ClusterRoleBinding" else "RoleBinding" end),
      metadata: ({name: ($g.binding_name // "planted-\($i)")} + (if $g.namespace == null then {} else {namespace: $g.namespace} end)),
      roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: ($g.role_kind // "ClusterRole"), name: ($g.role_name // "planted-\($i)")},
      subjects: [$g.subject | if .kind == "ServiceAccount" then . else . + {apiGroup: "rbac.authorization.k8s.io"} end]}]
  | map(select($rolebindings == "on" or .kind != "RoleBinding")))}' \
  "$dir/grants.json"
@@

# A namespace's token Secrets: the world's token-secrets.json entries ({namespace, name}) there,
# each with its data in a world marked token-secret-data, as a real API server holds them. The
# fake answers as kubectl does from what the API server sends it (read with kubectl 1.36.4
# against a server that records each request's Accept header): for the default output
# (--server-print=true) kubectl asks for the server-side Table, whose rows carry each Secret's
# name, type, number of data keys and age beside its metadata alone, and prints the header
# NAME TYPE DATA AGE and a row a line. A world marked token-secrets-no-table answers as a
# server or proxy that cannot make the Table does, with the Secrets whole, data included, which
# kubectl prints under NAME and AGE alone (read with kubectl 1.36.4 against a server that
# answers plain JSON whatever the Accept header asks; row cr). --no-headers prints the rows
# alone; no row's run asks for it, but row cr's control does, step-rbac.sh's list as it was
# before that row, so the branch is kept. For -o json, -o name and -o jsonpath kubectl asks for
# plain JSON and gets the Secrets whole, data included. Each response the API server sends is
# recorded, one a line, in token-secret-responses, and each list of the Secrets whole asked for
# with -o in secret-data-asked (row cp). One jq makes the response and, for the default output,
# kubectl's rows: its first line is the response, each later line a row.
@@ kubectl-get-secrets
[ ! -e "$dir/refuse-token-secrets" ] || forbidden secrets 'list resource "secrets" in API group ""' container.secrets.list
data=""
[ ! -e "$dir/token-secret-data" ] || data="$secret_data_b64"
case "${args[*]:6}" in
  "--server-print=true" | "--server-print=true --no-headers")
    if [ -e "$dir/token-secrets-no-table" ]; then sent=list header="NAME   AGE"; else sent=table header="NAME   TYPE   DATA   AGE"; fi ;;
  *) sent=list-alone ;;
esac
world_input "$dir/token-secrets.json" '[]'
answer="$(jq -r -c --arg ns "${args[3]}" --arg data "$data" --arg sent "$sent" '{apiVersion: "v1", kind: "List", items: [.[] | select(.namespace == $ns)
    | {apiVersion: "v1", kind: "Secret", type: "kubernetes.io/service-account-token", metadata: {namespace: .namespace, name: .name}}
    + (if $data == "" then {} else {data: {token: $data}} end)]}
  | if $sent == "table" then
      {apiVersion: "meta.k8s.io/v1", kind: "Table",
        columnDefinitions: [{name: "Name", type: "string"}, {name: "Type", type: "string"}, {name: "Data", type: "string"}, {name: "Age", type: "string"}],
        rows: [.items[] | {cells: [.metadata.name, .type, ((.data // {}) | length), "1d"],
          object: {apiVersion: "meta.k8s.io/v1", kind: "PartialObjectMetadata", metadata: .metadata}}]}
      | ., (.rows[].cells | map(tostring) | join("   "))
    elif $sent == "list" then ., (.items[] | "\(.metadata.name)   1d")
    else . end')"
response="${answer%%$'\n'*}" rows=""
[ "$response" = "$answer" ] || rows="${answer#*$'\n'}"
case "${args[*]:6}" in
  "--server-print=true" | "--server-print=true --no-headers")
    printf '%s\n' "$response" >>"$dir/token-secret-responses"
    if [ -z "$rows" ]; then
      echo "No resources found in ${args[3]} namespace." >&2
    else
      [ "${args[7]:-}" = --no-headers ] || printf '%s\n' "$header"
      printf '%s\n' "$rows"
    fi
    ;;
  "-o json" | "-o name" | "-o jsonpath="*)
    printf '%s\n' "$response" >>"$dir/token-secret-responses"
    printf '%s\n' "kubectl ${args[*]}" >>"$dir/secret-data-asked"
    case "${args[7]}" in
      json) jq . <<<"$response" ;;
      name) jq -r '.items[] | "secret/\(.metadata.name)"' <<<"$response" ;;
      'jsonpath={range .items[*]}{.metadata.name}{"\n"}{end}') jq -r '.items[].metadata.name' <<<"$response" ;;
      *) echo "fake kubectl: unexpected output: ${args[7]}" >&2; exit 2 ;;
    esac
    ;;
  *) echo "fake kubectl: unexpected list of token Secrets: ${args[*]}" >&2; exit 2 ;;
esac
@@

# One Service: the world's services.json entry for <namespace>/<name>, or a ClusterIP Service
# whose selector picks pods labelled app=<name>.
@@ kubectl-get-service
shaped_answer service
world_input "$dir/services.json" '{}'
jq --arg key "${args[3]}/${args[4]}" --arg name "${args[4]}" \
  '.[$key] // {spec: {type: "ClusterIP", selector: {app: $name}}} | {apiVersion: "v1", kind: "Service"} + .'
@@

# The cluster's webhook configurations: the world's webhooks.json (each a configuration object), or none.
@@ kubectl-get-webhooks
shaped_answer webhooks
[ ! -e "$dir/refuse-webhooks" ] || forbidden mutatingwebhookconfigurations.admissionregistration.k8s.io 'list resource "mutatingwebhookconfigurations" in API group "admissionregistration.k8s.io"' container.mutatingWebhookConfigurations.list
world_input "$dir/webhooks.json" '[]'
jq '{apiVersion: "v1", kind: "List", items: .}'
@@

# The cluster's CRDs: the world's crds.json (each a CustomResourceDefinition), or none.
@@ kubectl-get-crds
shaped_answer crds
[ ! -e "$dir/refuse-crds" ] || forbidden customresourcedefinitions.apiextensions.k8s.io 'list resource "customresourcedefinitions" in API group "apiextensions.k8s.io"' container.customResourceDefinitions.list
world_input "$dir/crds.json" '[]'
jq '{apiVersion: "v1", kind: "List", items: .}'
@@

# Autopilot's installed workload allowlists: the world's allowlists.json (names), or none.
@@ kubectl-get-allowlists
shaped_answer allowlists
[ ! -e "$dir/refuse-allowlists" ] || forbidden workloadallowlists.auto.gke.io 'list resource "workloadallowlists" in API group "auto.gke.io"' container.thirdPartyObjects.list
world_input "$dir/allowlists.json" '[]'
jq '{apiVersion: "v1", kind: "List", items: [.[] | {apiVersion: "auto.gke.io/v1", kind: "WorkloadAllowlist", metadata: {name: .}}]}'
@@

# The cluster's admission policies and their bindings: the world's admission-policies.json, or none.
@@ kubectl-get-policies
shaped_answer policies
[ ! -e "$dir/refuse-policies" ] || forbidden validatingadmissionpolicies.admissionregistration.k8s.io 'list resource "validatingadmissionpolicies" in API group "admissionregistration.k8s.io"' container.thirdPartyObjects.list
world_input "$dir/admission-policies.json" '[]'
jq '{apiVersion: "v1", kind: "List", items: .}'
@@

# A namespace's pods: the world's pods.json entries (each a Pod) there, or none.
@@ kubectl-get-pods
shaped_answer pods
[ ! -e "$dir/refuse-pods" ] || forbidden pods 'list resource "pods" in API group ""' container.pods.list
world_input "$dir/pods.json" '[]'
jq --arg ns "${args[3]}" '{apiVersion: "v1", kind: "List", items: [.[] | select(.metadata.namespace == $ns)]}'
@@

# Every pod of the cluster: the world's pods.json entries, or none.
@@ kubectl-get-pods-all
shaped_answer pods
[ ! -e "$dir/refuse-pods" ] || forbidden pods 'list resource "pods" in API group ""' container.pods.list
world_input "$dir/pods.json" '[]'
jq '{apiVersion: "v1", kind: "List", items: .}'
@@

# The API server's metrics, the seats of global-default among them: 40, as on the operator's
# real cluster, or the world's global-default-seats (its line, read by the shell). A world marked
# metrics-refused refuses the read, and metrics-without-seats answers metrics that hold no
# global-default seats (row cz).
@@ kubectl-get-metrics
if [ -e "$dir/metrics-refused" ]; then
  echo 'Error from server (Forbidden): forbidden: User "ci" cannot get path "/metrics"' >&2
  exit 1
fi
echo '# TYPE apiserver_flowcontrol_nominal_limit_seats gauge'
echo 'apiserver_flowcontrol_nominal_limit_seats{priority_level="workload-low"} 46'
if [ ! -e "$dir/metrics-without-seats" ]; then
  seats=40
  [ ! -e "$dir/global-default-seats" ] || read -r seats <"$dir/global-default-seats"
  echo "apiserver_flowcontrol_nominal_limit_seats{priority_level=\"global-default\"} $seats"
fi
@@

# Discovery of one group version: the world's raw.json, keyed by path, or the API server's 404.
@@ kubectl-get-raw
jq -e --arg p "${args[2]}" '.[$p] // error("no such path")' "$dir/raw.json" 2>/dev/null ||
  { echo "Error from server (NotFound): the server could not find the requested resource" >&2; exit 1; }
@@

# The built-in cluster-admin role, the bootstrap Role kube-system/extension-apiserver-
# authentication-reader, and one role of each grant (its role_name, or planted-<its index>, as the
# bindings' list names it), holding the grant as a rule, limited by name when the grant names one:
# a Role in the grant's namespace when it has role_kind Role, else a ClusterRole. A world marked
# no-roles answers the ClusterRoles alone, as an answer whose Role half came back empty would (row
# cu).
@@ kubectl-get-roles
shaped_answer roles
[ ! -e "$dir/refuse-roles" ] || forbidden roles.rbac.authorization.k8s.io 'list resource "roles" in API group "rbac.authorization.k8s.io"' container.roles.list
roles=on
[ ! -e "$dir/no-roles" ] || roles=off
jq --arg roles "$roles" '{apiVersion: "v1", kind: "List", items: (
  [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "ClusterRole",
    metadata: {name: "cluster-admin", labels: {"kubernetes.io/bootstrapping": "rbac-defaults"}},
    rules: [{apiGroups: ["*"], resources: ["*"], verbs: ["*"]}]},
   {apiVersion: "rbac.authorization.k8s.io/v1", kind: "Role",
    metadata: {namespace: "kube-system", name: "extension-apiserver-authentication-reader",
               labels: {"kubernetes.io/bootstrapping": "rbac-defaults"}},
    rules: [{apiGroups: [""], resources: ["configmaps"], resourceNames: ["extension-apiserver-authentication"], verbs: ["get", "list", "watch"]}]}]
  + [to_entries[] | .key as $i | .value as $g | {
      apiVersion: "rbac.authorization.k8s.io/v1", kind: ($g.role_kind // "ClusterRole"),
      metadata: ({name: ($g.role_name // "planted-\($i)")} + (if ($g.role_kind // "") == "Role" then {namespace: $g.namespace} else {} end)),
      rules: [{apiGroups: [$g.group], verbs: [$g.verb],
               resources: [if $g.resource == "*" or ($g.subresource // "") == "" then $g.resource else "\($g.resource)/\($g.subresource)" end]}
              + (if $g.name then {resourceNames: [$g.name]} else {} end)]}]
  | map(select($roles == "on" or .kind != "Role")))}' "$dir/grants.json"
@@

# One namespace, or NotFound when the world's namespaces file does not list it.
@@ kubectl-get-namespace
namespace="${args[2]}"
if grep -qxF -- "$namespace" "$dir/namespaces"; then
  echo "namespace/$namespace"
else
  echo "Error from server (NotFound): namespaces \"$namespace\" not found" >&2
  exit 1
fi
@@

# The cluster's discovery: Kubernetes' own namespaced, creatable resources, and each of
# api-resources' lines, a custom resource the world plants.
@@ kubectl-api-resources-namespaced
printf '%s\n' bindings configmaps endpoints events limitranges persistentvolumeclaims pods podtemplates \
  replicationcontrollers resourcequotas secrets serviceaccounts services controllerrevisions.apps daemonsets.apps \
  deployments.apps replicasets.apps statefulsets.apps localsubjectaccessreviews.authorization.k8s.io \
  horizontalpodautoscalers.autoscaling cronjobs.batch jobs.batch leases.coordination.k8s.io \
  endpointslices.discovery.k8s.io events.events.k8s.io ingresses.networking.k8s.io networkpolicies.networking.k8s.io \
  poddisruptionbudgets.policy rolebindings.rbac.authorization.k8s.io roles.rbac.authorization.k8s.io \
  csistoragecapacities.storage.k8s.io
[ ! -e "$dir/api-resources" ] || cat "$dir/api-resources"
if [ -e "$dir/refuse-api-resources" ]; then
  echo "error: unable to retrieve the complete list of server APIs: agents.x-k8s.io/v1alpha1: the server is currently unable to handle the request" >&2
  exit 1
fi
@@

# The cluster's cluster-scoped discovery: Kubernetes' own, and each of cluster-resources' lines,
# a cluster-scoped custom resource the world plants (row ce).
@@ kubectl-api-resources-cluster
printf '%s\n' componentstatuses namespaces nodes persistentvolumes mutatingwebhookconfigurations.admissionregistration.k8s.io \
  validatingadmissionpolicies.admissionregistration.k8s.io validatingadmissionpolicybindings.admissionregistration.k8s.io \
  validatingwebhookconfigurations.admissionregistration.k8s.io customresourcedefinitions.apiextensions.k8s.io \
  apiservices.apiregistration.k8s.io tokenreviews.authentication.k8s.io subjectaccessreviews.authorization.k8s.io \
  certificatesigningrequests.certificates.k8s.io ingressclasses.networking.k8s.io runtimeclasses.node.k8s.io \
  clusterrolebindings.rbac.authorization.k8s.io clusterroles.rbac.authorization.k8s.io priorityclasses.scheduling.k8s.io \
  csidrivers.storage.k8s.io csinodes.storage.k8s.io storageclasses.storage.k8s.io volumeattachments.storage.k8s.io
[ ! -e "$dir/cluster-resources" ] || cat "$dir/cluster-resources"
if [ -e "$dir/refuse-cluster-resources" ]; then
  echo "error: unable to retrieve the complete list of server APIs: example.io/v1: the server is currently unable to handle the request" >&2
  exit 1
fi
@@

# The admission resources a GKE cluster of 1.30 or later serves, or the world's admission-resources.
@@ kubectl-api-resources-admission
if [ -e "$dir/refuse-admission-resources" ]; then
  echo "error: unable to retrieve the complete list of server APIs: admissionregistration.k8s.io/v1: the server is currently unable to handle the request" >&2
  exit 1
fi
if [ -e "$dir/admission-resources" ]; then
  cat "$dir/admission-resources"
else
  printf '%s.admissionregistration.k8s.io\n' mutatingwebhookconfigurations validatingadmissionpolicies \
    validatingadmissionpolicybindings validatingwebhookconfigurations
fi
@@
EOF

# --- Fake curl: the GKE Hub API's GET projects/<p>/locations/-/memberships, as v1 answers it
# (ListMembershipsResponse: resources, nextPageToken, unreachable), one membership a page, the
# unreachable locations on the first page alone; and GET projects/<p>/locations/-/scopes
# (ListScopesResponse: scopes, nextPageToken) from the world's scopes.json, one scope a page. The
# bearer token and the page token must come in through the configuration curl reads on stdin
# (-K -), never on the command line. Each page token holds a backslash and then a double quote,
# so a script that writes it into that configuration unescaped reads back another token, which
# this fake refuses. ---
fake curl <<'EOF'
# The configuration, read whole by the shell with no process; its trailing line breaks are kept, and
# no test below reads them.
IFS= read -r -d '' config || true
url="" token=""
for ((i = 1; i <= $#; i++)); do
  arg="${!i}"
  case "$arg" in
    --data-urlencode)
      i=$((i + 1))
      kv="${!i}"
      [ "${kv%%=*}" != pageToken ] || { echo "fake curl: the page token is on the command line" >&2; exit 2; }
      ;;
    --max-time | -K) i=$((i + 1)) ;;
    -*) ;;
    *) url="$arg" ;;
  esac
done
[[ "$*" != *example-access-token* ]] || { echo "fake curl: the access token is on the command line" >&2; exit 2; }
# The scheme is held apart from the fake token so no line of this file reads as a credential.
scheme=Bearer
[[ "$config" == *"header = \"Authorization: $scheme example-access-token\""* ]] || { echo "fake curl: no bearer token on stdin" >&2; exit 2; }
# A page token, as curl reads a quoted configuration value: \" is a double quote and \\ a backslash.
# The shell keeps each line of the configuration that starts `data-urlencode = "pageToken=` (more
# than one joined by line breaks) and reads the token back from them.
page_line=""
while IFS= read -r line; do
  case "$line" in
    'data-urlencode = "pageToken='*) if [ -n "$page_line" ]; then page_line+=$'\n'; fi; page_line+="$line" ;;
  esac
done <<<"$config"
if [ -n "$page_line" ]; then
  quoted="${page_line#data-urlencode = \"pageToken=}"
  [ "${quoted: -1}" = '"' ] || { echo "fake curl: the page token's configuration line does not end its quote: $page_line" >&2; exit 2; }
  # Each \" and \\ is the one character it escapes, read left to right.
  rest="${quoted%\"}" read_token=""
  while [[ "$rest" == *\\* ]]; do
    read_token+="${rest%%\\*}" rest="${rest#*\\}"
    case "$rest" in '"'* | '\'*) read_token+="${rest:0:1}" rest="${rest:1}" ;; *) read_token+='\' ;; esac
  done
  read_token+="$rest"
  token="${read_token#p\\\"}"
  [[ "$read_token" == p\\\"* && "$token" =~ ^[0-9]+$ ]] || { echo "fake curl: the page token read back as $read_token, which this fake never sent" >&2; exit 2; }
fi
fleet_project="$(jq -r .project "$world/fleet.json")"
deny() {
  printf '{"error": {"code": 403, "message": "Permission %s denied on %s", "status": "PERMISSION_DENIED"}}\n' "'$1'" "'$2'"
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit 22
}
project_of="${url#https://gkehub.googleapis.com/v1/projects/}"
# A world marked fleet-service-disabled answers each GKE Hub listing of the pool project, its
# memberships and its scopes, as Google answers a disabled service: 403 with SERVICE_DISABLED.
disabled() {
  jq -nc --arg project "$1" --arg service "$2" '{error: {code: 403, status: "PERMISSION_DENIED",
    details: [{reason: "SERVICE_DISABLED", metadata: {consumer: ("projects/" + $project), service: $service}}]}}'
  echo "curl: (22) The requested URL returned error: 403" >&2
  exit 22
}
if [ "$url" = "https://gkehub.googleapis.com/v1/projects/$fleet_project/locations/-/scopes" ]; then
  [ ! -e "$world/fleet-service-disabled" ] || disabled "$fleet_project" gkehub.googleapis.com
  [ ! -e "$world/refuse-scopes" ] || deny gkehub.scopes.list "projects/$fleet_project/locations/-/scopes"
  world_input "$world/scopes.json" '[]'
  jq --argjson at "${token:-0}" '. as $s | {scopes: [$s[$at] // empty]} + (if $at + 1 < ($s | length) then {nextPageToken: "p\\\"\($at + 1)"} else {} end)'
  exit 0
fi
if [ "$url" = "https://gkehub.googleapis.com/v1/projects/$fleet_project/locations/-/memberships" ]; then
  [ ! -e "$world/fleet-service-disabled" ] || disabled "$fleet_project" gkehub.googleapis.com
  [ ! -e "$world/fleet-service-disabled-other-service" ] || disabled "$fleet_project" other.googleapis.com
  [ ! -e "$world/fleet-service-disabled-other-project" ] || disabled other-project gkehub.googleapis.com
fi
if [ "$url" != "https://gkehub.googleapis.com/v1/projects/$fleet_project/locations/-/memberships" ] || [ -e "$world/refuse-fleet" ]; then
  deny gkehub.memberships.list "projects/${project_of%%/*}/locations/-/memberships"
fi
jq --argjson at "${token:-0}" '
  . as $w
  | ($w.memberships | length) as $n
  | {resources: [$w.memberships[$at] // empty | {
       name: "projects/\($w.project)/locations/\(.location)/memberships/\(.id)",
       uniqueId: "uid-\(.id)", state: {code: "READY"},
       endpoint: (if .gke then {gkeCluster: {resourceLink: "//container.googleapis.com/projects/\(.gke.project)/locations/\(.gke.location)/clusters/\(.gke.cluster)"}}
                  else {kubernetesMetadata: {kubernetesApiServerVersion: "v1.33.0"}} end)}]}
  + (if $at + 1 < $n then {nextPageToken: "p\\\"\($at + 1)"} else {} end)
  + (if $at == 0 and (($w.unreachable // []) | length) > 0 then {unreachable: $w.unreachable} else {} end)' "$world/fleet.json"
EOF
