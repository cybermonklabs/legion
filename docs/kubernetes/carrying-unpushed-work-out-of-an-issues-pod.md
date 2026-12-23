# Carrying unpushed work out of an issue's pod

A running issue pod holds the issue's own working copy and, beside it, one working copy for each task that has a branch of its own.
Each can hold work that its branch on GitHub lacks: commits no role pushed, and edits not yet in a commit.
To keep that work when the pod must go (step 2 of [Rolling back the upgrade](../rollbacks/sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade)), copy the clone's objects and each working copy's files out of the pod with `tar`, rebuild each copy's work in a throwaway container, and push each resulting bundle to that copy's branch from a clone of your own.
No command saves every issue pod's work at once: before a project moves, use this procedure for each pod.
Run no `git` or `jj` in the pod, and bring no credential into it, for two reasons.

- **The shell can read every role's credentials.**
  `kubectl exec -c roles` runs as user 1000, the launcher's own user, outside every role's namespaces, so it can read everything under `/var/run/legion/roles/`.
  The pod's `fsGroup` opens the mode-0440 mounts to it:
  each role's gh files (`<role>/gh`) and launcher token (`<role>/launcher`), the providers Secret at `/var/run/legion/providers` (the provider keys, the `legion-pane` NATS nkey seed when the daemon has one and, under `postgres`, the session database's URL, the login to every conversation of the deployment), the projected ServiceAccount token at `/var/run/legion/agent-secrets-token` when the pod is enrolled with the secrets broker, the broker's exchange token at `/var/run/legion/agent-secrets-exchange/token` where `agent_secrets.exchange_audience` is set, the Workload Identity pool's projected token at `/var/run/legion/roles/workload-identity/token` in a microVM pod with the metadata endpoint, and the session writer token at `/var/run/legion/roles/session-writer/token` where `session_database.writer_audience` is set.
  It reads the rest as their owner: each running generation's `<role>/private/g<generation>/` files, which the launcher writes owner-only (the boot token, the Envoy and Dispatch bearers, a spec's secrets and, under `cloudsql-iam`, the session database's URL file and socket), each role's `<role>/agent-secrets/` key directory and each role's home under `.homes/`, whose files a role writes as user 1000 outside its namespaces.
  It reads each agent's environment through `/proc/<pid>/environ` too, and whatever the operator's `runtime.kubernetes.pod.volume_mounts` mount.
  Where the pods' ServiceAccount is federated to a cloud identity, it can act as that identity, as every role can.
  Under `cloudsql-iam` with `impersonate_service_account`, that identity can also impersonate the service account, so the shell and every role can act as that account: they can sign in to the session database as it, and use every other role that it holds.
  Under `writer_audience`, the shell reads the session writer token, because the token is in the container's namespaces, outside every role's.
  With it, the shell can impersonate the account and write the project's session database.
  So whoever may exec into a Legion pod may write its project's session database.
  A deployment that sets the member must therefore grant `pods/exec` on Legion pods to no agent identity, but for one it may choose: its project's own controller pod, into its own project's issue pods alone, never into the daemon's pod or a repository cache pod, which hold credentials that the controller's pod does not.
  Where that pod runs as the issue pods' account, an admission policy must also refuse the exec to every other pod of the account, by the pod name in the caller's bound token.
  The controller then holds every role's credentials in those issue pods.
  No role reads the token: role-init covers `/var/run/legion/roles/` in each role's namespaces.

- **The clone's configuration is every role's to write.**
  The clone's `.git/config`, its hooks, a legacy jj configuration file and the workspace's `.jj/repo` pointer are on the issue's disk, which every role writes ([Trust model](trust-model-the-provisioning-token.md#trust-model-the-provisioning-token)), and the shell's git is given none of the overrides a role's git is.
  That configuration can name programs git and jj start
  — a working-copy filter, a signing program, a promisor remote's `uploadpack`, a pager — and they run as user 1000 with every role's credentials in reach.
  Disabling hooks and fsmonitor is not enough, and the daemon's own guards (`sharedRepository`, `internal/workspace/config.go`) do not cover a command run by hand.
  `tar` reads no configuration.

So the pod runs only `tar`, and every `git` that touches the pod's bytes runs in a throwaway container on your machine with no network and no credential, inside the container's own filesystem.
It reads the two archives from your directory and writes only a git bundle back, and fetching a bundle runs nothing; step 3 fetches it with git's object check.
Find the working copies first (step 0), then run steps 1 to 3 for each copy from an empty directory of its own, run no git on anything but the bundle outside the container, and delete the directory once its push is done:

```sh
pod=<pod> image=<runtime.kubernetes.image>   # the daemon's worker image, by digest
clone=/legion/repos/github.com/<owner>/<repo>
# 0. In the pod, the issue's working copies: the issue's own directory, named for its key, and
#    beside it one for each task with a branch of its own, named <key>.<part>, all lower-cased.
#    Skip a name that ends in .removing: the daemon is deleting that copy.
kubectl -n legion exec "$pod" -c roles -- sh -c 'set -e; cd -P "$1"; test "$(pwd -P)" = "$1"
  for d in "$2" "$2".*; do if test -d "$d"; then echo "$d"; fi; done
  ' sh /legion/workspaces/<owner>/<repo> <issue key lowercased>
# For each copy: K is its branch without legion/, <KEY> for the issue's own copy and
# <KEY>.<part> for a task's, and ws is its directory.
K=<KEY or KEY.part>
ws=/legion/workspaces/<owner>/<repo>/<K lowercased>
# 1. In the pod, tar alone: the clone's refs, worktree records and objects, and the copy's
#    files. Each refuses a directory reached through a symlink; the tree drops every .git and .jj.
#    An exit of 1 after "file changed as we read it" (the agents still write) is not a failure.
kubectl -n legion exec "$pod" -c roles -- sh -c 'set -e; cd -P "$1/.git"
  test "$(pwd -P)" = "$1/.git"
  tar --hard-dereference -cf - refs worktrees $(test -f packed-refs && echo packed-refs) objects
  ' sh "$clone" > "$K-git.tar"
kubectl -n legion exec "$pod" -c roles -- sh -c 'set -e; cd -P "$1"; test "$(pwd -P)" = "$1"
  tar --hard-dereference --ignore-case --exclude=.git --exclude=.jj --exclude=./.codegraph \
  -cf - .' sh "$ws" > "$K-tree.tar"
# 2. In a throwaway container: rebuild the work under configurations git init wrote, and bundle
#    what origin lacks.
docker run --rm -i --network none --cap-drop ALL --security-opt no-new-privileges \
  --user "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD:/w" --entrypoint sh "$image" \
  -s "$K" "$ws" <<'EOF'
set -eu
K=$1 ws=$2 git=/w/$K-git.tar tree=/w/$K-tree.tar
refuse() { echo "refused: $*" >&2; exit 1; }
bad=$(tar -tvf "$git" | awk '$1 !~ /^[-d]/'); test -z "$bad" || refuse "$git holds $bad"
bad=$(tar -tvf "$tree" | awk '$1 !~ /^[-dl]/'); test -z "$bad" || refuse "$tree holds $bad"
cd "$(mktemp -d)"
# Keep the format inside the temporary workspace setup. Only the checkout is used below.
(
  id= packed_refs=
  for g in $(tar -tf "$git" | grep -Ex 'worktrees/[^/]*/gitdir|packed-refs'); do
    if test "$g" = packed-refs; then
      packed_refs=$g
    else
      case $(tar -xOf "$git" "$g") in "$ws/.git" | */"${ws#/legion/}/.git") id=${g%/gitdir} ;; esac
    fi
  done
  test -n "$id" || refuse "no worktree record names $ws"
  base=$(tar -xOf "$git" "$id/HEAD")
  case "$base" in '' | *[!0-9a-f]*) refuse "$id/HEAD is not a commit id" ;; esac
  # Ask Git for the ID width of each format without reading configuration from the pod.
  pod_git=
  for fmt in sha1 sha256; do
    candidate=pod-$fmt.git
    git init -q --bare --object-format="$fmt" "$candidate"
    example=$(git -C "$candidate" hash-object --stdin </dev/null)
    if test "${#base}" -eq "${#example}"; then pod_git=$candidate; break; fi
  done
  test -n "$pod_git" || refuse "$id/HEAD is not a commit id"
  tar -C "$pod_git" --exclude=objects/info -xf "$git" objects refs ${packed_refs:+"$packed_refs"}
  git -C "$pod_git" update-ref refs/rescue-base "$base"
  git init -q --object-format="$fmt" work && cd work
  git fetch -q "../$pod_git" 'refs/jj/*:refs/jj/*' 'refs/heads/*:refs/rescue/*' \
    'refs/remotes/origin/*:refs/remotes/origin/*' refs/rescue-base:refs/rescue-base
  git symbolic-ref HEAD "refs/heads/rescue-$K" && git reset -q "$base"
)
cd work
tar -xf "$tree"
git -c core.excludesFile=/dev/null add -A
git status --short
git diff --cached --quiet ||
  git -c user.name=rescue -c user.email=rescue@invalid commit -q -m "Edits left in $K's workspace"
echo "unpushed commits of other branches, not in the bundle:"
git log --oneline --glob=refs/rescue/ --not --remotes=origin "rescue-$K"
git bundle create "/w/$K.bundle" "rescue-$K" --not --remotes=origin
EOF
# 3. In a clone of your own, fetched from GitHub first: read what the bundle adds, then push it.
git fetch origin
git -c fetch.fsckObjects=true fetch "<dir>/$K.bundle" "rescue-$K:refs/remotes/rescue/$K"
git log --stat --oneline "origin/legion/$K..rescue/$K"
git push origin "refs/remotes/rescue/$K:refs/heads/legion/$K"
```

A working copy's git worktree record (`<clone>/.git/worktrees/<id>/HEAD`, the entry whose `gitdir` names the copy's `.git`, absolute or relative) names the parent of jj's working-copy commit as of jj's last command there, or a commit a role made with `git commit` since;
the files carry everything after it, snapshotted or not.
Step 2 names that commit with a ref of its own in the bare repository, so the fetch reaches it and every unpushed commit below it, bookmarked or not.
The object format selects only how Git makes the temporary checkout. This is an operator procedure; it does not decide whether an issue runs or a pod can be replaced.
The rebuild resets the index to that commit and lays the files over it, so a file the repository tracks stays as the tree holds it even when a `.gitignore` names it, a submodule's gitlink stays, and every new file the tree holds that no `.gitignore` names is added, those over jj's `snapshot.max-new-file-size` included, while a new file a `.gitignore` names stays out of the bundle and remains in `$K-tree.tar`.
`objects/info` stays out of the bare repository, so no alternates file borrows objects from elsewhere.
`git status --short` prints the edits left out of a commit, and the next log the unpushed commits on other branches, which the bundle leaves out (another working copy's branch among them, which that copy's own run carries); none of either and `Refusing to
create empty bundle` together mean nothing below the working copy was left unpushed.
The bundle is as trustworthy as a push of the role's own:
read the log's `--stat` before pushing, and refuse a change under `.github/workflows/` unless the implement App holds `workflows: write`, since your own credential may push a workflow the App could not.
The log fails when the copy's branch, `legion/$K`, was never pushed, as for a task that has pushed nothing yet; read `git log --stat --oneline rescue/$K` then, and the push creates the branch.
`git fetch` refuses the bundle when your clone lacks a commit it builds on, such as one since force-pushed away on GitHub;
drop `--not --remotes=origin` and run step 2 again.
`fetch.fsckObjects` has git check each object of the bundle before it stores any, and a malformed object refuses the fetch (`fatal: fsck error in packed object`); keep the pod then.
Git makes that check of a bundle's objects from 2.46.0 on (`VERIFY_BUNDLE_FSCK`, `bundle.h`), so step 3 needs git 2.46 or later on your machine for it: an earlier git takes the option and fetches the bundle unchecked.
`git push` refuses anything but a fast-forward of GitHub's branch; when it does, push to a branch of another name and merge from there.
The pod's agents run while you copy, so finish steps 1 and 2 while it is still there, and repeat step 1 when step 2 refuses an archive or exits on a git error;
step 2 starts in a fresh directory of the container each run.
