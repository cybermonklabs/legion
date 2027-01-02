# Deploying the Legion daemon on a shared box

This runbook covers a shared-box deployment: the daemon, its tmux server and every pane it
launches run on one machine.
Every pane runs as the daemon's own Unix user, which gives no filesystem boundary between the
daemon and its panes, unless `runtime.tmux.pane_user` names a user of the panes' own
([Running panes as their own user](#running-panes-as-their-own-user)).
Kubernetes deployments get a pod boundary instead.

Install `legion` and `legiond` from the same release beside each other.
The launcher `legion start` replaces itself with `legiond`; a supervisor tracks that same process.

The daemon gets GitHub App installation tokens from the secrets broker; the App private keys
stay in the broker.
This runbook's daemon holds no App private key.
Configure each App with `app_id` and `token_command`, as [the App section](#the-legion-implementer-and-legion-reviewer-apps) shows.

`secrets` and `agent-secrets` are two CLIs over two stores, and a name can exist in both.
`secrets` is secretsd, shipped from `sjawhar/forward`: it reads its agent tier from local sops
files and its human tier through the local secretsd daemon, which asks for a YubiKey touch.
`agent-secrets` reads the secrets broker, which is backed by a cloud Secret Manager and releases
installation tokens for `github-app` secrets.
The App configuration below uses `agent-secrets`; `provider_keys` can still read secretsd keys.

## Rebuilt role resources

Every project uses the rebuilt role prompts, per-role skill rows, task agents and controller input policy.
The loader refuses `projects.<KEY>.role_profile` as an unknown key of the project: remove it from each project before you upgrade.

The project's Dispatch issue board is the controller's durable work list.
The controller keeps each person's request on one issue of its project, which carries the label `person-request`: an issue filed for new work, or the existing issue the request is about, with a task in that issue's plan or an ask on it where the request needs one.
It closes a request by closing an issue filed for it, or by taking the label off an existing issue once no request there remains open.
The controller reads the board, open requests, asks and plan tasks directly from Dispatch. The label finds requests, not all of the project's work.
The plugin does not add request records to model requests, including after compaction, restart or recovery from a stuck tool.
To recover a controller's stuck call, it cancels the call without exiting the process.

Both tmux and Kubernetes launches carry `LEGION_ROLE_PROFILE=rebuilt`, including roles running on Claude Code.
The operator-controller secret response retains `roleProfile: rebuilt` for existing clients.
Existing launch records retain their historical profile; every new launch records `rebuilt`.
A role an issue's plan defines keeps its own prompt between shared guidance.
Alerts never reach the controller.
Set `LEGION_ALERT_TOPIC` to a Google Pub/Sub topic's full name or `LEGION_ALERT_SNS_TOPIC_ARN` to a standard Amazon Simple Notification Service topic's ARN.
If both variables are unset, the daemon logs each alert as undelivered.

Each of Legion's roles also gets its repository's role file, `.legion/roles/<role>.md`, where that file exists.
The file's front matter selects the mode. With `mode: overlay` or no `mode`, the file follows the whole role text.
With `mode: replace`, issue roles keep `roles/pod.md` and `roles/common.md`. Architects also keep the operations part, which includes the root goal-check instructions. Task and wake messages supply the instructions for each step.
The controller keeps `roles/common.md` and its headless or terminal launch part. The repository file follows the parts Legion keeps.
Legion's text for a role is its files joined whole, in a fixed order, with one blank line between two of them: the daemon reads no heading in them.
The daemon ignores `role_prompt_files` in `legion.yaml` and warns; use the repository's built-in role file instead.
The controller also gets the skills of its project's default repository, from that repository's `.omp/skills/` and `.claude/skills/`, read at the commit its role file is read at.
[Guides for your repository](https://cybermonklabs.github.io/legion/legion/repository-guides/#a-file-for-each-of-legions-roles) says which file each role reads and what a failed read does.
When it needs to read a role file from GitHub, the daemon uses the implement App's read-only token, which needs `contents: read`.
A role that runs on Claude Code and resumes its session keeps the prompt of the launch that began that session, so it takes a changed role file, or a changed `mode`, only at its next fresh session, as it does any other changed part of its prompt; an Oh My Pi role takes it at its next launch.


## How the daemon launcher gets tokens

Start the daemon inside an `agent-secrets` session, so every `token_command` it runs inherits that session:

```sh
export AGENT_SECRETS_URL=<the broker URL>
agent-secrets register --wait 10 --exec -- legion start …
```

The `agent-secrets` helper must be running, with the machine login a person approves through `agent-secrets machine login` ([Log a machine in](site/src/content/docs/broker/guides/log-a-machine-in.md)).
That login must be allowed to request both Apps' broker secrets.
A daemon started from a plain shell is no session: each `token_command` then fails with `NOT_A_SESSION` ([Troubleshooting](site/src/content/docs/broker/guides/troubleshooting.md)).

## The `legion-implementer` and `legion-reviewer` Apps

The `sjawhar` account owns both Apps.
The secrets broker holds them as `github-app` secrets, which release installation tokens and never the App's private key:
`LEGION_IMPLEMENT_APP` (agent tier) and `LEGION_REVIEW_APP` (human tier: each new grant waits for a person's approval in Dispatch).
A caller asks the broker for a profile of such a secret, never for the secret itself: the broker's profiles file (`BROKER_PROFILES_FILE`, [the airlock](site/src/content/docs/broker/concepts.md#the-airlock)) names each profile, its source secret, its accounts, its permissions and who may ask for it, and the broker refuses a `github-app` secret that no profile names.
Each role's `token_command` names two profiles of its App's secret: the profile of the secret's own name for the write token, and a read profile for the read token: `LEGION_IMPLEMENT_APP_READ` for the implement App, and `LEGION_REVIEW_APP_READ` for the review App.
The review App's command names `--ttl 12h`, because a human-tier request that names no lifetime gets 15 minutes, and the daemon renews a lease about 40 minutes after it mints one:
without the flag every renewal would wait for a person, and with it the approver reads the twelve hours on the card and decides them for that one profile and target.
The broker reuses a live grant or joins a waiting request only for the same profile, target and session.
The command inherits the daemon's session environment, such as `OMP_SESSION_ID` or `ENVOY_SESSION_ID`.
A daemon with a human-tier App on `token_command` needs a decision for the untargeted release it reads at boot and for each write and read profile it uses per owner and lifetime.
If a request for another owner overlaps a pending request of the same session and profile, the broker returns `REQUEST_PENDING`.
`agent-secrets` waits up to `--wait` before it asks again, and the daemon retries if the client exits 75 or stops on that refusal.
If the enrollment reaches its pending-request cap for a secret, the command exits with `PENDING_REQUEST_LIMIT`. The daemon treats that refusal as temporary and retries.
A daemon that holds no App key uses both Apps through `token_command`, as the live proofs do for the implement App (`scripts/e2e/lib/github-apps.sh`, `app_token_command`):

```yaml
github_apps:
  implement:
    app_id: "5341240"
    token_command: "P=LEGION_IMPLEMENT_APP; [ -z \"$LEGION_GITHUB_READ_ONLY\" ] || P=LEGION_IMPLEMENT_APP_READ; set --; [ -z \"$LEGION_GITHUB_OWNER\" ] || set -- --target \"$LEGION_GITHUB_OWNER\"; agent-secrets \"$P\" --reason=legion-daemon-github-app-token \"$@\" -- printenv \"$P\""
  review:
    app_id: "5341243"
    token_command: "P=LEGION_REVIEW_APP; [ -z \"$LEGION_GITHUB_READ_ONLY\" ] || P=LEGION_REVIEW_APP_READ; set --; [ -z \"$LEGION_GITHUB_OWNER\" ] || set -- --target \"$LEGION_GITHUB_OWNER\"; agent-secrets \"$P\" --ttl 12h --reason=legion-daemon-github-app-token \"$@\" -- printenv \"$P\""
```

The broker's profiles file declares the four profiles those commands name.
Each is `"value": "installations"`, the release the daemon reads, and has no `proxy` block, since the daemon hands its tokens to the panes' `gh` bundles.
The write profiles hold the role's write set and the read profiles the read set, the sets the daemon asks GitHub for when it mints with a key of its own (`writePermissions` and `readPermissions` in `packages/daemon/internal/appauth`), so a lease holds the same permissions either way.
The accounts are the accounts of each secret's `github-owners` tag the daemon works on:

```json
{"profiles": [
  {
    "name": "LEGION_IMPLEMENT_APP",
    "requesters": ["operator@example.com"],
    "github": {
      "accounts": ["example-org", "example-user"],
      "permissions": {
        "actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write",
        "metadata": "read", "pull_requests": "write", "security_events": "read", "statuses": "read", "workflows": "write"
      },
      "value": "installations"
    }
  },
  {
    "name": "LEGION_IMPLEMENT_APP_READ",
    "source": "LEGION_IMPLEMENT_APP",
    "requesters": ["operator@example.com"],
    "github": {
      "accounts": ["example-org", "example-user"],
      "permissions": {
        "actions": "read", "attestations": "read", "checks": "read", "contents": "read",
        "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"
      },
      "value": "installations"
    }
  },
  {
    "name": "LEGION_REVIEW_APP",
    "requesters": ["operator@example.com"],
    "github": {
      "accounts": ["example-org", "example-user"],
      "permissions": {
        "actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write",
        "metadata": "read", "pull_requests": "write", "security_events": "write", "statuses": "read", "workflows": "write"
      },
      "value": "installations"
    }
  },
  {
    "name": "LEGION_REVIEW_APP_READ",
    "source": "LEGION_REVIEW_APP",
    "requesters": ["operator@example.com"],
    "github": {
      "accounts": ["example-org", "example-user"],
      "permissions": {
        "actions": "read", "attestations": "read", "checks": "read", "contents": "read",
        "issues": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"
      },
      "value": "installations"
    }
  }
]}
```

A profile is never looser than its source: its `requesters` are among the secret's own `requesters` tag, where the secret has one, and a profile of the human-tier `LEGION_REVIEW_APP` is human tier too.

The live proofs take the review App's tokens that way no longer.
They resolve that App's key on the driver, from the operator's `LEGION_E2E_REVIEW_APP_KEY_COMMAND`, into a key file of the run's own, and give the App a `private_key_command` that reads it, while the implement App keeps the `token_command` above (`scripts/e2e/lib/github-apps.sh`, `write_github_apps`).

The daemon runs the command with `sh -c` whenever it needs a lease: at boot, and again once fewer
than 20 minutes remain on a lease it holds.
At boot it runs each App's command once to read the App's login, and the proof of the App's key
takes the installations that run released, unless the run started more than five minutes before.
An App that sets `app_operations_url` reads its login and lists its installations for that proof
through Cipher instead.
A login read that fails after the release, and is tried again, reads under the same token until
fewer than 20 minutes remain on it, and an App whose login was read is not read again.
The command's environment is the daemon's, less the NATS seeds and every variable whose name starts
`LEGION_GITHUB_`, with three variables the daemon sets:
`LEGION_GITHUB_OWNER`, the account whose installation token the daemon wants (empty for every
installation the command may release, which the boot's read of the App's login asks for);
`LEGION_GITHUB_READ_ONLY`, `1` for a read-only token and empty otherwise;
`LEGION_GITHUB_ROLE`, the role whose gh files the token is for: a role of Legion's by its name
(`implementer`, `merger`, `architect`, `planner`, `tester`, `reviewer`, `controller`, `sub-owner`
or `acceptance`), and a role of an issue's plan by its type, including a role the plan read from a
repository file: `implementer` for `implementation`, and `architect` for `design`, `planning`,
`testing` and `review`.
It is empty for a call that is no role's: a read-only token, the read of every installation and of
the App's login, and a token the daemon asks for its own reads and writes.
A role of the plan with any other type (or no type) gets no token from a `token_command`: its gh
files fail, naming the role.
Two roles told different `LEGION_GITHUB_ROLE` values never share a token, so a command may give
them two releases of one App; roles told the same value share one.
The command maps an owner onto `--target "$LEGION_GITHUB_OWNER"` and the read-only flag onto the
read profile. It names no repository, so each token reaches every repository its App's installation
on that owner holds.
Its stdout must be the broker's release of a profile whose `value` is `installations`,
`{"installations":{"<account login>":{"installation_id":<id>,"token":"ghs_…","expires_at":"<RFC 3339>"}}}`,
and the daemon takes the owner's entry, matched without regard to case.
When `agent-secrets` exits 1 and reports `TARGET_REFUSED`, the daemon checks the cached list from the last release of every installation.
If that list omits the owner, the daemon treats the target refusal as a missing installation.
A launch that needs a token is held if the App has no installation for that owner, the broker cannot serve its profile, or the broker returns `PROFILE_REFUSED`, `UNKNOWN_SECRET` or `SERVED_ONLY_AS_PROFILES`.
The claim stays launching without a charge, records the refusal as `lastStartFailure`, and retries once a minute.
Usage errors (exit 2) and requests denied by a person or policy (exit 77) count against the usual launch budget.
Their diagnostic text cannot turn them into a broker refusal, even if it quotes a broker code.
A command that fails with none of those answers in its stderr cannot be told apart from a broker out of reach, so its launch waits instead, as a launch under GitHub's own trouble does: it is tried again after the launch backoff, which doubles at each wait in a row up to about a minute, or, where it is longer, after the wait GitHub's rate limit asked for: the `Retry-After` of the daemon's own reads, or the `; retry after <N>s` that the broker's refusal of a rate-limited token request ends with, and a minute where an older broker names none.
A held or waiting launch is charged nothing.
A launch without a valid start obligation has a one-hour limit counted from its first credential hold or wait.
This includes an operator's spawn, the project controller, and relaunches without a new start obligation, such as after a process dies, a plugin refresh, a pod update or a displacement.
The claim fails on the first attempt at or after the hour that still gets a credential refusal or wait; GitHub's `Retry-After` can delay that attempt.
The hour is kept in the daemon's memory, so a daemon restart starts it again at the relaunch's first hold or wait.
The launch of a start's work goes on waiting, and the deadline of that work tells its owner and the controller.
With no key, the daemon reads each App's bot login from GraphQL's `viewer` under one of its
tokens, refuses a token whose `GET /apps/<slug>` names an id other than `app_id`, and reads whether
the App is installed on a repository from that owner's installation's repository list.
It reads `viewer` for each token, and `GET /apps/<slug>` once for each role, slug and `app_id`
while it runs: after an answer names `app_id`, a later token of that role and slug is not checked
again.
A read-only token holds what the read profile names, cut to what the App's installation holds:
the broker asks GitHub for each permission the installation holds at the level it holds it, leaves
out one it holds none of, and `agent-secrets` names each one left out on its stderr.
The read profiles above name the daemon's own read set, `contents`, `metadata`, `pull_requests`,
`issues`, `actions`, `checks`, `statuses` and `attestations`, each at `read` (`readPermissions` in
`packages/daemon/internal/appauth`), which a configured key asks for too, cut the same way to what
the installation is granted before each mint, so a controller reads the same through either.
The daemon passes the command's stderr through as it runs, with every GitHub token in it redacted,
so `agent-secrets`' line naming the pending request appears in the daemon's log while the review
App waits for its grant.
A run is not cut off by the boot's 15-second attempt: the boot waits for it, logging that it waits,
and the next attempt joins the same run, so a grant that waits on a person's approval is one
request; `agent-secrets`' exit 75 (still waiting when its own wait ended) is retried, and so is
the broker's `REQUEST_PENDING` (another owner's request of the same profile still waiting).
`legion config check` never runs it, and `installations` cannot be set beside it, since
the release names every installation.

Both Apps are public GitHub Apps, so any GitHub account can install them.
What such an install gives depends on where the daemon gets its tokens.
A daemon that gets its tokens from the secrets broker through `token_command`, as this runbook configures it, is bounded by the broker: the broker releases a token only for the accounts the profile names, each an account of the secret's `github-owners` tag, so an install by any other account gives nothing.
A daemon that mints with its own App key counts every installation and keeps no list of owners.
An account that installs the implement App gets a directory with that App's write token in the gh bundle of each role that acts as that App (the implementer, the merger and each role of an issue's plan of type `implementation`).
An install of the review App gives each other such role that App's token and gives the controller its read-only token.
A daemon keeps each App's installation list for five minutes.
With an App key the list is `GET /app/installations`, read again at once for an owner a mint needs and the list lacks.
On `token_command` it is the owners the command released when last asked for every installation, timed from the start of that run,
and an owner the broker answers it has no installation on leaves the list at once.
So a pane holds the directory of a new installation that no pane's issue repository is on, and loses the directory of an uninstall, within about six minutes.
The one exception is the account that holds the pane's own issue repository: that directory cannot be left out, and its token is that owner's cached lease, which stays in use until its expiry is no more than `refreshWindow` (20 minutes, `internal/appauth`) away.
Until then every bundle built for the pane succeeds and the refresh keeps writing all of its directories, that one holding a token GitHub would no longer mint.
The first build that mints that owner for real fails, naming the owner; from then every bundle built for the pane fails, no refresh writes any of its directories, and the pane keeps its last tokens until they expire.
The controller's default owner is refused once `ControllerCredential` reads the installations without it: within about six minutes, when the kept list ends.
The account's name is among the owners that each later launch of that App's roles is told in its `Legion addressing` line.

Each App needs its own `app_id` and exactly one credential source, and this runbook's is `token_command`.
See [Rotating broker-held App keys](#rotating-broker-held-app-keys) for the rotation procedure.

## What a pane's `gh`, `git` and `jj` are

A tmux pane's `PATH` leads with the state directory's `bin/`: its `legion`
launcher, its `gh`, a script that runs `legion gh`, its `git`, a script that runs `legion git`, and
its `jj`, a script that runs `legion jj` (below).
The pane's own command exports that `PATH`: `bin/` first, then the `PATH` of
`runtime.tmux.pane_env` where the file sets one and the daemon's own otherwise, with `bin/` taken
out of the rest so that it leads once.
The daemon's own `PATH`, and a `runtime.tmux.pane_env` `PATH` where the file sets one, must lead
with `bin/` as well: boot and `legion config check` refuse either when it leads with anything
else, naming the entry that leads and every directory before `bin/` that holds a `gh`, a `git` or
a `jj`; set `PATH` in the daemon's own unit or shell, and run the check under that same
environment.
First and not merely present: a launch prefix that runs `mise x` keeps only the first entry of a
pane's `PATH` ahead of the directories mise prepends, and `PI_SHELL_PREFIX` covers the agent's
bash tool alone, so a `gh`, `git` or `jj` before `bin/` answers in the wrappers' place.
The directory itself need not exist yet: a deployment's first boot passes this check and then
writes the wrappers.
The daemon resolves at boot a
jj of 0.38 or later — the jj bound it refuses to boot below (`resolveTools`, naming
`LEGION_JJ_PATH`, its own override for the jj it runs) — and the real `gh` (`LEGION_GH_PATH`, or the
first `gh` on its `PATH` past `bin/`, refused when that is a script), which every pane is told as `LEGION_GH_PATH`. A pane's GitHub identity is
a set of files that binary reads, one directory per GitHub owner the role's App is installed on,
one more per owner a configured rename moved a repository away from while the project serves the
name it moved to, and one for the issue's own recorded owner, less each, save the one the issue's
repository routes to, whose lease GitHub definitively refuses: the
daemon writes gh's own `hosts.yml` (an App installation token, user `x-access-token`) and
`config.yml` under `<state_dir>/secrets/<claim>-gh/<dir>` (0700, files 0600; 02750 and 0640 under
a pane user, so that user's group reads them) when it opens the
pane — in every directory the role's App token on that owner's installation, asked for with the
role's own permissions, the implement App's write set or the review App's review set, and in no
directory a token narrowed to reading, the one directory with another owner's token being that
of an owner a rename moved a repository away from where the App is not installed on it, which
holds the token of the owner the repository moved to (each token asks for what the App's
installation on that owner is granted of the set, and a permission it is granted none of is left
out, named in a warn record of the daemon's log) — names the directory the issue's repository
routes to as `GH_CONFIG_DIR`, its recorded owner's or, for a repository a configured rename
moved, that of the owner it moved to,
and the bundle's root as `LEGION_GH_OWNERS_DIR`, with `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` set
empty so nothing outranks the files, and rewrites each directory's `hosts.yml` in place every
minute from its cached leases (the log lines `tmux runtime: github credential written` and `github
credential refreshed`, with the claim, role, App, `expiresAt` and the directories written); a pane
it adopted after a restart is refreshed for the repository its claim's issue works, read from the
daemon's own state, never one read from the pane's directory. Each token reaches every repository
its owner's installation holds. The bundle's root also holds one file
of its own, `renames.txt`, the configured renames the project's pairs resolve to, which both
wrappers route a repository a rename moved by and read from there and from nowhere else
(`ghconfig.PairsFile`). `legion gh` runs the real gh with the token from
the one directory every repository the command targets is routed to: its
owner's, or for a repository a configured rename moved, the directory of the owner it moved to,
each repository routed on its own and an owner the command names alone routed to its own
directory, the targets read as gh reads them, with pflag's rules, from the real gh's own help of
each command down to its leaf (`-R`/`--repo` before or after the command, a repository or owner
argument, before `--` or as a clone's or fork's first after it, a `github.com` URL argument — for a
`pr` command only a pull request's, since gh reads any other as a branch of the command's own
repository — every one of a slot gh's usage takes several of, a `repos/<owner>/…` endpoint of
`gh api` or a search endpoint's `q`, a search
query's plain `repo:`/`owner:`, the options naming a repository, an owner, a team or an issue by
URL). The command's own repository counts too whenever gh resolves it, because no argument names
it, and for `repo set-default`, which reads every remote's network, whatever names it: `GH_REPO`
for a command that reads it (`gh api`'s `{owner}` and `:owner` placeholders among them), and
otherwise every `github.com` remote and `gh-resolved` setting of the working directory, read with
gh's own URL parser, whatever the scheme. One working directory counts `origin` alone: one whose
only `gh-resolved` line gh reads is `remote.origin.gh-resolved base`, on an `origin` whose fetch
URL gh keeps as `github.com` and is not ssh, for a command of the 14 groups gh resolves through
that marker (`agent-task`, `api`, `browse`, `cache`, `discussion`, `issue`, `label`, `org`, `pr`,
`release`, `repo`, `ruleset`, `run` and `workflow`, as gh's `pkg/cmd/root/root.go` builds them;
`repo set-default` only with `--view` or `--unset`), because gh itself acts on `origin` there. A
command naming no owner, in a directory whose remotes name none, runs at the issue owner's. A
command whose last `--help` is true, and `gh --version` and `gh -h`, each alone, only print.
Of them, `gh --version` alone runs no leak check: gh prints its version whatever aliases and extensions it has, and the guard only holds the check it finds to the manifest digest told.
`gh help` runs as `gh --help`, and `gh help <command>` as `gh <command> --help`, so gh's own help answers whatever extensions are installed. It fails closed: a
command it cannot read for certain (an option the leaf's
help does not list or names a repository with in a way it does not know, a subcommand gh does not
know, a first word gh's own help does not list, anything before the command but `-R` and
`--help`, an argument the leaf's usage has no place for or names in a way it does not know, a
search qualifier gh or GitHub could read otherwise, a gh alias or an extension, run or named as
`gh help`'s target, whose help it never reads since reading it runs them, `gh copilot` and `gh
extension exec`), one whose repositories route to two directories (two owners' repositories, an
option or a second repository naming one owner while gh acts on another's, a workspace whose
remotes name two but for the marked `origin` above, or a repository a configured rename moved
beside another of the owner it moved from, which run under one directory's token would answer for
the other's with less than GitHub holds and no error; a moved repository named by both of its
names is one directory), one naming an owner the bundle holds no directory for but for the read
below, one naming a
repository a configured rename moved to an owner the bundle holds no directory for, which names
the pair, every command where `PATH`'s first `gh` is not
Legion's wrapper (a script
that execs `legion gh` by its absolute path), and every command under a `GH_HOST` other than
`github.com` or a set `GH_TOKEN` or `GITHUB_TOKEN` are refused with exit 2, naming the argument,
and send nothing.
A read that names only owners the bundle holds no directory for runs, rather than being refused,
with the token of `GH_CONFIG_DIR`, the directory a command naming no owner runs with
(`selectors.dir` in `internal/ghroute`): a call `writesNothing` admits, or `gh api graphql` in the
one form `graphQLQueryRead` reads for certain (`api graphql` typed first, its query given with
`-f query=…` and holding the words `mutation` and `subscription` nowhere, in any case and inside a
string or a comment too, its other fields given with `-f` or with `-F` values that read no file
and none of them with a key that holds `query`, no `-H` naming a method override or
`Content-Length`, and no option but `-f`, `-F`, `-H`, `-q`, `-t`, `--paginate` and `--slurp`, by
either spelling, each value in its own word), where no repository it names is one a configured
rename moves and no `github.com` remote of the working directory was read for it.
The GraphQL rule reads no GraphQL syntax: GitHub's lexer (graphql-ruby's `BLOCK_STRING_REGEXP`)
ends a block string at other quotes than the GraphQL specification does, and a document runs a
mutation or a subscription only through that word, so one that holds neither word writes nothing
however a lexer reads it.
`GH_CONFIG_DIR`'s token reaches its owner's installation and public data. Every other command
naming an owner the bundle does not hold is refused as above.
It refuses the same way, before gh runs: `--editor`/`-e` on any command, because gh runs the
editor after the leak guard has read the call and posts what it wrote; `gh gist edit`, which opens
an editor unless a file is named; `gh gist create` (`gh gist new`), which posts files to a gist and
which the shared public leak check refuses too; `--fill`/`-f`, `--fill-first` or `--fill-verbose` on `gh pr
create` without `--web` unless both `--title` and `--body` or `--body-file` are given, because gh
writes the missing title or body from the clone's commits, which the leak guard never reads;
`--fill`/`-f` or `--fill-first` on `gh pr create` with `--web`, because gh then puts the title and
body it wrote from the commits in the browser's address in place of `--title` and `--body`
(`--fill-verbose` puts only the given text there); `--notes-from-tag` on `gh release create`,
because gh writes the notes from the clone's tag annotation or commit message; `gh agent-task`,
which sends the token to the Copilot API host
GitHub names; `gh alias set` and `gh alias import`, which set aliases that `legion gh` never runs;
`gh auth login`, `logout`, `refresh` and `switch`, which write the gh directory the
daemon alone writes; `gh auth setup-git`, which writes git's global configuration, a file the git
`legion gh` runs never reads; `--recurse-submodules` on any command (`gh pr checkout`'s), which
runs `git submodule update`, whose fetch reads each submodule's own configuration; and any git
flag `gh repo clone`, `gh repo fork` or `gh gist clone` would hand git clone after `--` but a
directory and these, spelled exactly: `--quiet`/`-q`, `--verbose`/`-v`, `--progress`,
`--no-progress`, `--depth`, `--shallow-since`, `--shallow-exclude`, `--single-branch`,
`--no-single-branch`, `--no-tags`, `--branch`/`-b`, `--origin`/`-o`, `--filter`, `--sparse`,
`--no-checkout`/`-n`, `--bare` and `--mirror`. A clone's other flags set its configuration
(`-c`/`--config`, which git also takes abbreviated, and a URL-scoped `sslVerify=false` given so
sent the token to a proxy), its hooks (`--template`), its submodules or where its objects come
from (`--reference`, `--separate-git-dir`, `--upload-pack`). It refuses as well a gh directory
whose `hosts.yml` or `config.yml` is no regular file
(a named pipe, a symbolic link, a directory) or is larger than any the daemon writes, which it
reads without following a link or waiting on a pipe, or names `api_host` or `http_unix_socket`
anywhere gh would read it as a key, a list's items among them; a `config.yml` that is not one YAML
document with a mapping of settings at its top, that holds an anchor, an alias of an anchor, a merge
key, a tag or one key twice, that holds a `hosts` block, or that sets any gh alias but gh's own
default, `co: pr checkout`, which is refused on every call, `legion gh auth git-credential` among
them, with what to remove from the file; and a working directory
whose repository configuration sets an `http` ssl or proxy key, generic or for a URL, but an
`sslVerify` that is true, or a credential helper other than `legion git-credential`, since git
reads it before the command line and a URL-scoped `sslVerify=false` there beats every entry the
command line forces; or any include (`include.path`, `includeIf.<condition>.path`, whatever its
condition and whether or not its file is there), or `extensions.worktreeConfig` on, since a git
gh runs later, after a checkout or in another worktree (`pr checkout --worktree`, `pr merge
--delete-branch`), would read a configuration the check did not. Every worktree shares
`extensions.worktreeConfig`, and a sparse checkout keeps its settings (`core.sparseCheckout`) in
its `config.worktree`, so unsetting the extension from any worktree drops them: the refusal says
to run gh from a directory in no git repository, with `-R <owner>/<repo>` (for `gh api`, in the
endpoint), and to unset the extension only if no worktree of the repository keeps settings in its
`config.worktree`. With no `git` on `PATH` that check reads nothing, since gh then runs no git
either.
`legion gh` starts the real gh for a command's help only the first time:
it keeps each help in the role's own state volume, under `/var/run/legion/state/legion-gh/help`, one file for each command path and each set of values of the `GH_*`, `CLICOLOR`, `CLICOLOR_FORCE`, `NO_COLOR`, `TERM` and `COLORTERM` variables gh is handed, which nothing removes.
Where that volume is missing or the role's user cannot write it, as in a tmux pane, it keeps them in `$XDG_STATE_HOME/legion-gh/help` instead, or in `$HOME/.local/state/legion-gh/help` where `XDG_STATE_HOME` is unset or relative, and where the volume is there it never reads a copy under either.
It writes each copy as a file of mode 0600 in a directory of mode 0700, and reads a copy only where neither it nor its directory is a link and the role's user owns both, with no permission for their group or for others.
In an issue pod every role runs as one user, but `legion launcher role-init` binds each role's state volume inside that role's own mount namespace alone, so no other role of the pod sees its copies or can change what its `legion gh` parses.
Under tmux one user runs every role and the copies are in that user's state home (`$XDG_STATE_HOME`, else `$HOME/.local/state`), so there another role is not kept out.
It reads the help from gh again when one of these changes: the gh binary, the file the `LEGION_GH_PATH` path's links end at (its path, device, inode, size, modification time, change time or mode); `config.yml` or `hosts.yml` in `GH_CONFIG_DIR` (gh lists its aliases in its help, and prints no help when either file does not parse); gh's extensions directory; or one of those variables.
Where the links end at a file not named `gh`, such as the `mise` binary a mise shim links to, which picks the gh it runs on each run, it keeps nothing and reads every help from gh.
`legion gh` reads `config.yml` once for a call, and every gh it starts for that call runs under a temporary directory that holds what it judged, for a help read as for the relay below.
The leak guard's own visibility reads, the shared check's fork-parent lookup and `gh api rate_limit` read no help at all.
In `legion gh` and `legion leak-check`, the leak guard runs its own two visibility reads with the real gh itself, with the gh directory `legion gh` routes the read's repository to and the environment `legion gh` would hand gh for it, so a guarded call starts one `legion gh`, not two, and so does the shared check's own visibility read, which `legion gh` answers with the guard's read; where the first `gh` on `PATH` is not the Legion wrapper, and outside these two commands, the guard runs `gh` from `PATH`, and `legion gh` still answers the guard's two visibility reads when such a guard sends them to it.
`legion gh` answers the shared check's fork-parent lookup itself as well: a call that is exactly `gh api --hostname github.com repos/<owner>/<name> --jq '[.full_name, .fork, .parent.full_name, .parent.visibility] | @tsv'`, for a repository name GitHub can serve, with `GH_HOST=github.com` and no `GH_ENTERPRISE_TOKEN`, `GITHUB_ENTERPRISE_TOKEN` or `PUBLIC_LEAK_CHECK_VISIBILITY_READ` set, runs the real gh once with that argv and the gh directory `legion gh` routes the repository to, through the relay below as the guard's reads go, with no leak guard, and gives the caller gh's standard output, standard error and exit status unchanged.
The lookup passes gh's standard error to the caller.
It stops that gh, and every process gh started, 15 seconds after the call started, inside the 20 seconds the check gives each of its two tries, and then exits 1 with one line on standard error naming the bound.
Every other call, one that differs from it by one word or by one of those variables among them, is guarded as before; a lookup under `LEGION_GH_RUN_BY_REAL_GH` is refused, exit 2, and starts no gh.
`legion gh` refuses `gh run watch` and `gh pr checks --watch`, exit 2, before the leak guard runs and without running the watch: each reads GitHub again and again until a run or a head's checks finish, and Envoy's GitHub topics announce that end (`notifications.github.<owner>.<repo>.workflow.<file>.completed`, or `….ci.workflow_run.completed` where the listener publishes CI copies, for a run; `….pr.<n>.checks` for a head's checks), which the refusal names with the one read to make after it; a help call, `gh pr checks --watch=false` and `gh pr checks --watch --web` run as before.

For each routed child environment, `legion gh` starts an HTTP relay on a Unix socket under literal `/tmp`, never `$TMPDIR`.
Role-init mounts a private `/tmp` for each pod role, so other roles cannot replace its socket, configuration or credential link.
Mode 0700 alone would not isolate these files because every pod role runs as the same user.
In a shared-box tmux deployment, `/tmp` has no per-role mount boundary.
The child's `GH_CONFIG_DIR` names a temporary configuration with `http_unix_socket`; its `hosts.yml` links to the routed credential file, so no second file holds the token.
`LEGION_GH_ROUTED_DIR` tells Legion's own child commands which bundle directory to read.
The relay uses the proxy and trust store allowed in that child's environment and sends requests upstream over TLS.
The guard's gh reads use the same path; requests to other hosts pass through without REST caching.
Wrapper-context cancellation does not cancel outstanding requests or their TLS-record probes, so gh cannot receive EOF from that cancellation before a forwarded signal arrives.
Closing gh's connection or explicitly closing the relay still cancels both; gh's own exit status remains authoritative, including a signal trap's custom status.
The temporary directory is removed when the call ends, including after a handled signal.

Eligible REST GET answers from `api.github.com` are kept under `os.UserCacheDir()/legion-gh`, with mode 0700.
In a pod this is `/legion/scratch/cache/legion-gh`, on the issue volume and shared by its sessions.
In tmux it is under the pane's own cache directory (`$XDG_CACHE_HOME`, else `$HOME/.cache`), even where there is no issue volume: the operator's, a `pane_env` value, or under a pane user that user's home's.
Each key separates the exact Authorization value's SHA-256, HTTP method, authority, request path and query, Accept, Accept-Encoding and X-GitHub-Api-Version.
Each entry is sealed with AES-256-GCM under a token-derived key and holds no token or unsealed answer.
Authenticated data includes the clear version, storage time and nonce, followed by the complete 64-character entry key.
A changed entry, including one renamed to another URL or content-encoding key, is removed and treated as a miss.
The version-2 envelope keeps the same 37-byte overhead and rejects older entries as nonfatal misses.
Mixed versions can discard each other's cache entries.
The new reader never falls back to the older, unbound format.

The cache stores only 200 answers with an ETag or Last-Modified validator.
It does not store GraphQL, GET /rate_limit, writes, responses with Set-Cookie, requests with Cookie or X-GitHub-OTP, ambiguous Authorization headers, or requests or responses with Cache-Control: no-store.
A caller's own If-None-Match or If-Modified-Since passes through unchanged and does not change the cache.
Otherwise a repeated read sends the stored ETag, or Last-Modified when no ETag exists.
On a 304, gh receives the stored 200, headers and body rather than the 304.
An answered non-304 replaces the entry when eligible, or removes it; an unanswered request leaves it unchanged.
Entries expire 60 minutes after storage, regardless of later use.
A complete cached answer is at most 8 MiB, including its body, serialized headers and trailers, and metadata framing; only its fixed 37-byte authenticated envelope is outside that bound.
The body stays compressed where GitHub sends compressed bytes, and metadata has a separate 1 MiB limit within the answer bound.
Stored entries together are limited to 256 MiB, with least-recently-used entries removed first when a store exceeds that limit.
Trimming skips foreign, non-private and non-regular entries without removing them.
Those files do not count toward the owned cache entries' byte limit or prevent unrelated stores.
A larger answer still streams to gh in full and is not stored.
A marker records that a cache write is in progress.
After an interrupted write, the next store sees the marker, removes abandoned temporary files and recounts stored bytes under the cache lock.
Before waiting for storage, the relay flushes every completed eligible response so gh receives its final buffered bytes.
Within one call, an eligible response registers pending publication for its exact cache key before gh receives any response bytes.
A later eligible lookup waits for every pending publisher of that key, then reads the stored entry.
Already-running cold reads still send separate upstream requests.
Other keys, identities, caller validators and exempt paths do not wait for that publication.
Each wait ends with its request's context, without canceling the original store.
Publishers release their registrations on completion, failure or abort, including answers that exceed the capture bound.
Once an eligible body has fully streamed, its cache store uses a separate five-second deadline, independent of gh's hangup or relay shutdown.
This lets concurrent pod cache writers finish without waiting forever on a stuck lock.
The call waits for that store before its final counts and temporary-directory cleanup; a missed deadline counts as a cache error.
Upstream work, cache invalidation and last-use updates still end with the request's context.
Cache read or write errors do not fail the GitHub call.
Beside the entries, `.reads` records the finished objects the pod read, which the `first` and `repeated` counts of the `legion_gh_calls` line below come from: the SHA-256 of each exact request path, and no token or answer.
It keeps the 32,768 most recently read paths, a megabyte, and drops the least recently read first; no path expires by age, since a finished object never changes.
The record lasts only as long as the cache directory: in an issue pod the volume's cache trimmer can delete `legion-gh` with the ETag cache's entries, and each read after that counts as `first` again.
It is written whole under the cache lock, with its own five-second deadline, and a record that is not a whole list of digests is replaced.
Its write sets the cache's write marker as a store does, so a `legion gh` killed during that write leaves the marker, and the next store removes the write's temporary file; a marker already there stays for that store.

`legion gh` refuses no REST call for the number of calls its session has made, and keeps no allowance: Legion sets no limit on an agent's GitHub calls.
The relay and bundle-authenticated curl reads send every request upstream and count it on the call's `legion_gh_calls` line below.
A session that spends too much of its App installation's hourly GitHub rate is fixed by removing the polling it repeats, as the ETag cache above and the refusal of `gh run watch` and `gh pr checks --watch` do for the reads they cover, never by a limit on the agent.
`github_session_rest_budget` in `legion.yaml` changes nothing ([No limit on a session's GitHub REST calls](#no-limit-on-a-sessions-github-rest-calls)).

GitHub's API takes no idempotency key, so the relay keys each comment a session posts on a repository of an owner its gh bundle holds a directory for: a REST `POST /repos/{owner}/{repo}/issues/{n}/comments`, and a GraphQL `addComment` of the variable `$input`, under no alias, as `gh pr comment` and `gh issue comment` send it.
An owner is ours where the gh bundle the daemon writes for the session's role, `LEGION_GH_OWNERS_DIR`, holds a directory for it, read by the rule `legion gh` routes every call with (`ghroute.DirFor`: the owner's directory, lower-cased, read through any link, as a pod's Secret volume shows each owner as a link into its `..data`), so the owners keyed and the owners routed cannot differ.
A REST post names its owner in its path, and a GraphQL `addComment`, which names a subject alone, takes the owner the call itself routes to.
A comment on any other repository is relayed byte for byte as the agent wrote it, so a comment approved for an outside reader goes out exactly as approved (`legion gh` refuses a call naming an owner it holds no bundle for).
A `gh api graphql` call that names no repository runs with `GH_CONFIG_DIR`, the default owner's directory, and is keyed under that owner, whose token reaches that owner's installation.
A REST post on the old owner of a repository a configured rename moved, whose path names an owner the bundle holds no directory for, goes out unkeyed: it fails safe, as the comment is posted as written, as before this change, and only a lost answer can make it twice.
The key is the SHA-256 of the session, the issue (the REST path, or GraphQL's subject) and the comment's text, and each attempt of a key gets an id of 16 random hex digits: the relay ends the text with the hidden marker `<!-- legion-key: <id> -->`.
The marker holds that random id alone, and GitHub does not render it, but it shows in the comment's raw markdown, which anyone who can read the repository can read.
A text the marker would take past GitHub's bound of 65,536 characters is left unkeyed and posted as the agent wrote it, since a marked one GitHub takes today would be refused.
Before it sends a comment, the relay journals the attempt under the session, in `<state home>/legion-gh/writes/<session>.json`, and it marks the attempt answered once gh has an answer that says what GitHub did with it.
That answer is a 2xx, or a GraphQL 200 whose `data.addComment` is not null, which says GitHub made the comment; or a 4xx, or a GraphQL 200 whose `data.addComment` is null and whose every error carries a `type` (`FORBIDDEN`, `NOT_FOUND`), which says GitHub made none, so the next run of that comment posts at once and reads no list.
A 5xx, an answer that was lost and a GraphQL 200 whose errors carry no `type`, which is GitHub's own timeout, say nothing, and the attempt stays open.
A comment whose earlier attempt, made within 15 minutes, has no answer keeps that attempt's id and looks for the comment that attempt made before it posts: it waits until the latest send is 15 seconds old, reads the comments GitHub has, and reads again every 5 seconds until that send is 3 minutes old.
That bound is borrowed: the 79 seconds it is taken from is the lag this deployment measured on GitHub's list of a workflow's runs after a dispatch, and nobody has measured the lag of an issue's comments.
The read is the REST `?since=` list, or the subject's comments for GraphQL, a page of 20 at a time, back to the attempt's **first** send less a minute for GitHub's own clock, so a run that was cut short leaves the comment that first send made inside the next run's reading.
Where one carries its marker, the relay answers gh with that comment and sends nothing again; those reads count on the call's `legion_gh_calls` line.
Where none does, the relay posts under the same attempt and stamps that send, so the settle and the bound of the next run count from it.
A run whose gh goes away while the relay looks sends nothing and stamps nothing.
A comment posted again after an answered one is a deliberate second post: it goes through, with an id of its own, so a run of it again after a lost answer never takes the first post's comment for its own.
While a call sends an attempt, it holds a lock on that attempt, `<id>.sending` beside the journal, which the kernel gives back if the call is killed. A run of the same comment takes an earlier attempt only where no call holds it, so two posts of the same text that run at the same moment are two posts, each with an id of its own, and GitHub makes two comments.
A call opens and locks that file, and the next call's journal sweep removes it once no call holds it, both only under the journal directory's lock, so the file a call locks is always the one the next call finds.
A GraphQL `addComment` whose answer selects more than `commentEdge { node { … } }` with `id`, `url`, `body`, `createdAt` or `databaseId` is posted unkeyed, as the agent wrote it: its answer cannot be rebuilt, so a key could only hold a run of it again for nothing.
A read of the comments that did not reach GitHub, that GitHub answered with a 5xx, or whose GraphQL answer holds an error with no `type` (GitHub's own timeout) is no answer, and the relay reads again in the same way until the bound of its look. GitHub's refusal of a read ends the look at once: a 4xx, or a GraphQL answer whose every error carries a `type`, as GitHub answers its GraphQL rate limit (`RATE_LIMITED`) with a 200. A comment whose journal could not be written goes out unkeyed, and one whose earlier attempt could not be read for within the bound, or whose read GitHub refused, is posted again; the relay reports each on standard error.
With `LEGION_GH_KEYED_EVENTS=1` in the call's environment (off by default), the relay does not read every 5 seconds. It runs `legion events wait` once, from the attempt's first send less a minute until the latest send is 3 minutes old, for a `created` comment whose body holds the attempt's marker (`--match kind=comment --match action=created --contains body=<marker>`), on the comment's Envoy subject: `notifications.github.<owner>.<repo>.*.<n>.comment` for a REST post; for a GraphQL `addComment`, which names no issue, `notifications.github.<owner>.<repo>.*.*.comment` where the call names a repository, and `notifications.github.<owner>.*.*.*.comment` where it does not (an edge listener refuses that subject, so such a wait fails).
An event whose comment body ends with the marker makes the relay read the comments once, when the event comes or when the send is 15 seconds old, whichever is later; the relay takes no other event as the comment's.
Where that read finds no comment with the marker, or no such event comes by the bound, the relay reads once at the bound, and posts again where that read finds none. The relay starts `legion events wait` only where its own binary has that command. Where it has none, where the wait fails, as where an edge listener refuses its subject, and where the call gives no subject to wait on, the relay reports a failure on standard error and reads every 5 seconds from 15 seconds after the send until the bound, exactly as with `LEGION_GH_KEYED_EVENTS` unset, so it posts again only where that loop would.
After a wait that ran, a read that is no answer is made again 5 seconds after it ends, past the bound where it must, until the look's reads and the 5-second gaps between them have taken as long as the 5-second loop had left when the look started (165 seconds for a look that starts within 15 seconds of the send, none for one that starts after the bound), so it makes no more reads than that loop would make from the same start.
An owner or repository spelled in another case than GitHub's own name, whose subject matches no event, and a comment whose body the event cut short before its marker, get the read at the bound alone.

The relay keys a workflow dispatch (`POST /repos/{owner}/{repo}/actions/workflows/{id}/dispatches`, as `gh workflow run` sends it) the same way, by the session, the repository, the workflow, the ref and the inputs, where the workflow at that ref declares a `request_id` input under `on.workflow_dispatch.inputs` as a string (its `type` left out or `string`) and its top-level `run-name` carries `inputs.request_id`, since the relay finds the run by its title.
GitHub refuses a dispatch that carries an input its workflow does not declare, so the relay first reads the workflow's file at the ref (`GET /repos/{owner}/{repo}/contents/{path}?ref=`, and once before that `GET /repos/{owner}/{repo}/actions/workflows/{id}` for the file's path, which the journal keeps) and keeps what it read in the journal for 15 minutes, so a later dispatch at that ref reads nothing again.
A workflow that declares no `request_id`, declares it of another type (a `choice` or a `number`, which GitHub would refuse the relay's id for, with a 422 that names `request_id`), or whose `run-name` does not carry it, is dispatched as it was, with no key; so is a dispatch whose inputs name a `request_id` of their own, and one whose workflow could not be read, which the relay reports on standard error.
For a keyed dispatch, the relay sends the attempt's id as the input `request_id`, and the workflow's `run-name` puts it in its run's title:

```yaml
run-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}
```

A run-name that is empty gives the run GitHub's own title, so a run of any other start keeps its title.
A keyed dispatch also asks GitHub for the run it starts.
In API version 2022-11-28, the version gh sends and the one GitHub takes for a request that names none, a dispatch answers with its run only where its body sets `return_run_details` to `true`, and with 204 where it does not, so the relay sets it.
Version 2026-03-10 removed the parameter and answers every dispatch with its run, so a request in that version goes without it.
gh gets GitHub's answer, the run's `workflow_run_id`, `run_url` and `html_url`, as GitHub wrote it, and the relay reads no list of runs for a dispatch GitHub answered.
For a GitHub Actions run, use `workflow_run.path` for the workflow file and the run's name for its title.
A dispatch whose earlier attempt, made within 15 minutes, has no answer and is held by no call keeps that attempt's id and looks for the run that attempt made, and does not dispatch it again, since that attempt's send may have started the run: it waits until the latest send is 15 seconds old, lists the workflow's runs of the event `workflow_dispatch` at the ref created since the attempt's first send less a minute for GitHub's own clock, 20 runs a page, and lists again every 5 seconds until the latest send is 3 minutes old, since GitHub's list has lagged a run it had made by as much as 79 seconds.
It answers gh with the lowest run whose title holds the id, as GitHub answers a dispatch that asked for its run (the run's `workflow_run_id`, `run_url` and `html_url`).
Where no run holds the id by then, or the list cannot be read by then or GitHub refuses its read, gh gets a 502 whose message says that the outcome is unknown and a run may have started, names the attempt's key, and says to check `gh run list --workflow <w> --event workflow_dispatch` (`<w>` the workflow dispatched) for a run whose title holds the key before dispatching again.
That answer settles the attempt, so the same dispatch made after it goes out at once, under an id of its own, and lists nothing.
With `LEGION_GH_KEYED_EVENTS=1`, a dispatch's look waits in the same way, on `notifications.github.<owner>.<repo>.workflow.<file>.requested`, for a `workflow_dispatch` run at the ref whose title holds the id (`--match kind=workflow --match event=workflow_dispatch --match head_branch=<ref> --contains display_title=<id>`). Envoy's workflow event carries no run title yet, so such a look lists the runs once, at the bound.
The relay keeps a lost dispatch from going out again only where a run of it finds the journaled attempt.
A session with no journal, one with no session id or whose state home is not an absolute path, sends its dispatches unkeyed, as written. Where the journal cannot be opened or written, or the attempt's lock cannot be taken, the relay reports it on standard error and sends the dispatch unkeyed, with nothing journaled.
Where the journal cannot be read or does not parse, the relay reports it on standard error with the journal's path and starts it empty, so the attempts it held are lost; this holds for comments too.
A run of such a dispatch again after a lost answer, a run whose journal started empty, and a run of any dispatch more than 15 minutes after its lost send find no attempt to look for and dispatch, so each can start a second run.
An answer below 500 settles a keyed dispatch, since GitHub starts no run of a dispatch it refuses: the same command again dispatches at once, under an id of its own, and lists nothing.
A dispatch after an answered one gets an id of its own, and so does one that runs while an identical dispatch is being sent: that call holds the lock on its attempt, so two identical dispatches at the same moment are two dispatches, each with its own `request_id`, and GitHub starts two runs.
A 422 to a keyed dispatch may be the key's fault, which GitHub answers where a workflow no longer declares `request_id` at the ref and the kept read has gone stale, or the agent's own, such as a value an input does not take. The relay reads the workflow's file at the ref again and keeps that read. Where the workflow still declares `request_id`, the 422 is the agent's own, and gh gets it as GitHub wrote it, with nothing sent again. Where it no longer does, or the file cannot be read, the relay sends the agent's own body once, unkeyed, and GitHub either takes it or answers the agent's own fault.
Before that send, the relay marks the attempt answered, so nothing it records holds a later identical dispatch, which goes out at once. That send carries no `request_id`, so no look could tell its run from another agent's, and the relay never answers gh with a run it found by listing. An identical dispatch made while that send is in flight finds the new read, which takes no key, and goes out as written with nothing journaled: the relay records no keyed attempt for a send that carried no key.
Where that send's answer is lost, or GitHub answers it with a 5xx, the call fails with the relay's own answer, a 502 for a lost answer and GitHub's status for a 5xx. Its message says that the outcome is unknown and a run may have started, to check `gh run list --workflow <w> --event workflow_dispatch` (`<w>` the workflow dispatched) before dispatching again, and carries GitHub's 422 message. Where the relay's new read showed the workflow without `request_id`, the message also says that the workflow would need to declare it, as a string input carried in its `run-name`, to have its dispatches keyed; where that read failed, it says nothing of it, since the workflow may declare it already and the 422 be the agent's own.
The `release.yaml`, `docs-pages.yaml` and `test-target.yaml` dispatches declare `request_id` and carry it in their run names.
To build test images, run `gh workflow run release.yaml --ref main -f source_commit=<full-commit-sha>` with a commit descended from the latest published daemon release on `main`.
The workflow checks rollback compatibility against that release. A refusal stops publication of all test images in the run.
For a commit that lacks that release, add `-f rollback_target=legion-v<version>` with the newest published daemon release that the commit contains. The workflow then checks against that release, and the publisher's summary names it.
Such a check does not cover the latest release, so do not deploy the worker image of such a run as a daemon.
The release workflow builds the worker, Listener, merge window, intake receiver and NATS hub images from that commit without registry write permission.
It builds the loadtest image only if the selected commit contains `packages/envoy/docker/loadtest.Dockerfile`.
It builds the PostgreSQL fixture only if the selected commit contains `bazel/images/postgres/BUILD.bazel`.
After the build succeeds, the "Publish the Envoy Listener release" workflow on `main` pushes only `test-<full commit SHA>` tags.
Before writing to the registry, the publisher stages every required image locally and checks its digest against the archive index.
The publisher uploads from those staged copies, including each required architecture of the loadtest image and PostgreSQL fixture.
The PostgreSQL fixture uses `ghcr.io/cybermonklabs/legion/postgres-fixture`, separate from the NATS hub's `ci` package.
Find the `Publish test images · build <run-id>` run for the build and use the image digest in its summary.

To test a change of Dispatch alone, add `-f images=dispatch`.
The run then builds and publishes Dispatch's two images alone: `envoy`, the server's, and `envoy-merge-window`, the merge window worker's.
It skips every other image and the daemon's rollback check, so it needs no `rollback_target`.
It does not check that Dispatch's own database can take the build or go back from it.

To publish the load test's image alone, add `-f images=loadtest`.
The run then builds and publishes `ghcr.io/cybermonklabs/legion/loadtest` for both architectures, and fails if the selected commit has no `packages/envoy/docker/loadtest.Dockerfile`.
That image holds no daemon, so the run skips the daemon's rollback check and takes a commit that the check would refuse.

After each manual build of `envoy` and `envoy-merge-window`, the publisher signs both with a statement of the commit that they were built from.
The certificate itself names the commit of `main` that the publisher ran from.
The statement has its own type, so a check for a build of `main` still refuses a test image.
They stay test images: production takes builds of `main` only.
To read which commit a test image was built from:

```bash
gh attestation verify "oci://ghcr.io/cybermonklabs/legion/envoy@<digest>" --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
  --predicate-type https://github.com/cybermonklabs/legion/test-image/v1 \
  --format json --jq '.[].verificationResult.statement.predicate.source.commit'
```

Production releases run only on a push to `main`, one whole run after another.
Within a run, each signer publishes in a queue of its own, so a slow publisher holds up no other signer.
A publishing job whose source a newer public release supersedes skips its versioned writes, and the run succeeds and names that release in the run summary; images tagged only with their commit may already be pushed.
Manual chosen-commit builds neither wait for a release nor replace one.

In a pod, each call writes JSON lines to the `roles` container's log behind its role's prefix, and none of them to the caller.
Each line has `msg: "legion_gh_calls"`, `time`, `started`, `pid`, `final`, `role`, `issue`, `command`, `counted`, `rest`, `graphql`, `other_hosts`, `charged`, `revalidated`, `refused`, `cache_errors` and `seconds`.
`session`, `app_slug`, `owner`, `repository` and `guard` are omitted when empty.
`guard_rest`, `guard_graphql` and `unwritten` are omitted when zero; `visibility_read` appears only when true, on the line of its own that a separate `legion gh` writes for a guard's visibility read, or for the shared check's visibility read or fork-parent lookup, where no counts file names the call that runs the guard.
`rest_paths` is omitted when no route has an outcome, and `status` appears only on the final line.
`counted` is always `true`: the process accounts for requests directly, even when the call sends none.
It does not indicate whether GitHub charged quota.
`charged` records those REST outcomes.
`rest` counts gh's upstream REST attempts; `guard_rest` and `guard_graphql` count the attempts of the guard's own visibility reads, and those of the shared check's visibility read and fork-parent lookup that a separate `legion gh` hands to the call that runs the guard.
`charged` counts answered non-304 REST requests except GET /rate_limit; `revalidated` counts 304 answers; `refused` is always 0, since `legion gh` refuses no call for its number, and stays because readers of the line parse it; `cache_errors` counts cache failures.
These outcome totals and the routes include both caller and guard requests.
Each `rest_paths` value is an object of nonzero `charged`, `revalidated`, `first` and `repeated` counts.
`first` and `repeated` count the answered reads, a 2xx or a 3xx, of a finished object: a job's log (`actions/jobs/{id}/logs`), an attempt's logs (`actions/runs/{id}/attempts/{n}/logs`), an artifact's archive (`actions/artifacts/{id}/zip`) or a blob (`git/blobs/{sha}`).
A run's logs (`actions/runs/{id}/logs`) are not a finished object, since a re-run gives that path the new attempt's logs, so their route counts neither.
A read is `first` where no `legion gh` of the pod had read its exact path, and `repeated` where one had, so `repeated` counts the reads a cache kept for the pod's life would answer.
A read the pod's record could not be checked against counts as a cache error and as neither, so where a finished object's route has more `charged` and `revalidated` than `first` and `repeated`, the rest are refused answers, a 4xx or a 5xx, which no cache would answer, and reads nobody can say were repeated, as is every read of a `legion gh` built before these two counts.
An attempt's logs share the route `actions/runs/*/attempts` with the attempt's own record and its jobs, which neither count.
Repository routes use at most four path segments after the repository, or `repo` for the repository itself.
Routes outside a repository retain a leading `/` and at most two segments, such as `/user/repos`.
Digit-bearing segments become `*`, and each route key is cut at 64 bytes.
After at most 16 named routes, additional routes join `(other)`.
Queries are not route names.
Counts are kept when a line must combine more routes to fit one atomic 4,096-byte write.

The relay observes requests and statuses directly; gh receives no GH_DEBUG, and both output descriptors remain the caller's own, including terminals and verbose calls.
An answer from gh's own `--cache` sends no request and counts nothing.
The container log is the standard error of the nearest role `legion worker-shim` whose second argument is `worker-shim`, where that descriptor is a pipe; tmux writes to its terminal and emits no JSON line there.
`guard` is `none`, `whole` or `refused`.
In-process reads join the enclosing call's counts; a separate guard process hands its unreported counts through a file under the state home's `legion-gh` (`$XDG_STATE_HOME/legion-gh`, or `$HOME/.local/state/legion-gh` where that variable is unset or relative), or writes its own line.
The `legion gh` that answers the shared check's own visibility read or its fork-parent lookup is such a separate process.
`legion gh auth git-credential` and the direct `legion git-credential` helper write a container line only when they make or are refused a fork read.
A call that runs longer writes a line every 50 seconds while gh runs, with `final: false`; the last line has `final: true` and its exit `status`.
Each line counts only what no earlier successful line carried, so their sum counts each request once.
`unwritten` counts earlier lines the log did not take within two seconds.

The direct child relay writes quota receipts for GitHub's actual responses, not cache or
keyed-write answers. `msg: "legion_gh_quota_response"` carries
`source: "response"`, `resource`, `status` and `observed_timestamp_seconds`, with the measured
`used`, `remaining`, `limit` and `reset_timestamp_seconds` together. A refusal uses
`msg: "github_quota_refusal"` instead, adds `class` (`primary` or `secondary`) and may carry
GitHub's request ID as `request_id`. A refusal with incomplete budget headers omits the whole tuple.
An ordinary permission denial is not a rate-limit refusal. For an HTTP 200 GraphQL response,
the relay checks the top-level `errors` array for GitHub's `RATE_LIMITED` type or its explicit
secondary-limit wording. A served reply does not count as a refusal even when GitHub sends
`Retry-After` or reports no remaining points. The relay checks the response as it is read,
without a second request or a replay copy, and passes identity and gzip bodies on unchanged.
The free `/rate_limit` endpoint supplies no budget tuple. Neither GitHub's 304 nor the cached
200 served in its place supplies a receipt.

The `installation` field comes from the lease in the selected `hosts.yml` under the worker shim's
launch-time bundle root. It is omitted if the actual authorization does not match that lease, gh
was given a caller's token, or Legion cannot read the binding or the shim's root. The receipt does
not carry the credential, body, path, repository, or arbitrary headers. The secrets broker's
airlock path does not use these direct-relay receipts.

The pod's `roles` container log is the collection point. A collector strips the role prefix
before parsing these JSON objects. To publish response quota gauges, group receipts with a tuple by
installation, resource and exact reset value; keep the highest `used / limit` with its original
tuple and observation time, and track the latest observation separately. Keep a bounded slot for
each retained reset; do not use the reset, request ID or command's process ID as a metric label.
Count each `github_quota_refusal` entry separately from gauge samples. Leave unidentified calls
and missing periods unknown. Legion neither sends these logs to a metrics service nor serves a
scrape from this short-lived command.

The relay inspects bodies as it forwards them. It does not wait for the rest of a refusal before
forwarding the bytes already received. If a body cannot be inspected, the relay reports any
valid budget or refusal evidence from the headers and emits `msg: "legion_gh_quota_gap"` with
`source: "response"` and `uninspected: 1`. The gap includes response status, resource,
observation time, and the installation when known. A gap by itself does not prove a refusal.
The relay does not wait for log space. A gap with `unwritten` counts receipts the pipe did not
take, if the log is reachable when the command ends. A killed command or unavailable log can
leave no gap record. Host panes have no shim pipe; neither plain `gh`, the guard's curl fallback,
nor the permanent daemon's own GitHub client is covered here.

Under a set `GH_TOKEN` or `GITHUB_TOKEN`, `legion gh` runs these calls and refuses every other one:
the leak guard's own two visibility reads, each exactly for the repository `PUBLIC_LEAK_CHECK_VISIBILITY_READ` names, with that token;
the shared check's own visibility read, which `legion gh` answers itself with the guard's read;
the shared check's fork-parent lookup, which `legion gh` runs with that token;
the exact `gh api rate_limit`;
and `gh auth git-credential`, which answers from the bundle.
Without such a token, the leak guard's own REST read of a repository whose owner the bundle holds no directory for is refused before any gh runs, with the refusal that names that owner, which `legion gh` prints as
`legion gh: the role's GitHub App is not installed on "<owner>": <LEGION_GH_OWNERS_DIR> holds no gh directory for it`, exit 2, where the read reaches it,
and the guard then reads that repository's visibility with an unauthenticated `git ls-remote`, which makes no API request:
its exit 0 alone reads public, and any other outcome refuses the write as a setup error naming both reads.
The guard makes no unauthenticated REST read of it, because GitHub allows 60 of those an hour to one address.
The shared check's own visibility read of such a repository, which `legion gh` answers with the guard's read, reads it the same way, so the check counts a public one's advertised commits as published.
The shared check's fork-parent lookup of such a repository prints that refusal, exits 1 and starts no gh: the check reads that as a failed lookup, counts nothing of a fork parent as held, and reads the payload as it would with no parent.
The refusal of a repository a configured rename moved to an owner the bundle holds no directory for names the pair around that line, and stays a setup error.
Where GitHub refuses the guard's REST visibility read for a spent rate limit, the guard waits for the reset GitHub names, at most 2 minutes, and reads again, but only where that wait and the reads after it end before the deadline the guard runs under; otherwise it reads the visibility another way at once, through GraphQL for a spent core limit.
A caller with a bound of its own gives `legion gh` that deadline in `LEGION_GH_DEADLINE`, in Unix milliseconds (one that is unset, does not parse or has passed is no deadline, and gh is never handed it), and the capability report's `github` row gives it the end of its own 8 s.
Where the real gh of a call whose output is the caller's, or the leak guard's own gh read, fails with `net/http: TLS handshake timeout`, `legion gh` writes one record line on its standard error, `legion-gh: tls handshake timeout recorded: host=<host> event=handshake_timeout …`, naming the host alone with a fresh Go and a `curl` handshake's phases to it (each probe bounded at 5 s), the process's CPU, gh's CPU for the call's real gh alone (the guard's read's record has none), and the cgroup's CPU quota, usage and process count, at most once a minute and, for the guard's read, once the call is over, changing neither the call's status nor what the guard allows; a role's command's standard error stays in the role's transcript and does not reach Cloud Logging.
The leak guard's own gh read is recorded the same way, with `event=guard_bound`, where the guard's 8 s bound, and not a shorter one a caller's deadline made, stops it before GitHub sent any answer, since the real gh prints its timeout only at net/http's 10 s.
That read goes on to `curl` after either event, so a record of it, a `guard_bound` one among them, can follow a call that succeeded.
Outside a terminal, gh's standard error reaches the caller through a pipe `legion gh` copies on at once, so where gh's standard output and standard error are one file, a line gh writes to its standard error can come out in another order against its standard output.
The real gh runs with `GH_PATH`
naming the pane's wrapper, so the git gh runs itself (a clone, the fetch of a fork's parent, `pr
checkout`) authenticates through the helper gh names after it, `legion gh auth git-credential`,
which answers as `legion git-credential` does, with `credential.useHttpPath` on for `github.com`;
and with gh's update check, prompts and telemetry off and its editor a program that fails
(`/bin/false`), whatever the caller names. Its environment is built from an allowlist of the
caller's (`ghChildEnviron` and `ghChildKeeps`, `packages/daemon/cmd/legion/gh_child.go`): the paths,
the terminal, the locale, the proxy variables, gh's state directories, `GH_REPO`, how gh prints,
git's identity, and Legion's wrapper variables, each kept for a read gh or go-gh makes of it. No
trust store, editor, browser or pager variable of the caller's reaches gh: a proxy sees only the
TLS tunnel gh opens through it, and cannot read the token. A deployment whose proxy inspects TLS
with a CA of its own must install that CA in the system's trust store, which gh, git and curl read
by default; naming it in `SSL_CERT_FILE` or `SSL_CERT_DIR` reaches a pane, but not the gh `legion
gh` runs, and gh's requests then fail certificate verification. Inside an `agent-secrets` command,
whose `HTTPS_PROXY` and `https_proxy` name the secrets broker's airlock proxy in place of any proxy
the caller had there, what gh keeps depends on whose token it sends (`leakguard.TokenChildKeeps`
says why). With its directory's token, Legion's installation token in a pod, gh keeps no proxy
variable that names the airlock and no `ALL_PROXY`, so it connects to GitHub directly; the
guard's curl read and `legion git-credential`'s fork read do the same. With the caller's own
`GH_TOKEN` or `GITHUB_TOKEN`, which under `agent-secrets GH_TOKEN` is the airlock's placeholder,
gh keeps the airlock's proxy, which alone puts the real token in its place: that read works where
the machine's trust store holds the airlock's roots and fails verifying the airlock where it does
not. The airlock is known by its URL's user, `agent-secrets` alone or `agent-secrets+` and the
caller's session, machine and invocation (`cipheraddr.NamesAirlockProxy`), a convention and no
proof: any proxy URL with such a user is left out the same way. Two limits
follow. A deployment whose only route to GitHub is a proxy has none for a read with a directory's
token inside such a command, for one of two causes: `agent-secrets` replaced a proxy named in
`HTTPS_PROXY` or `https_proxy` with the airlock's, and the guard itself leaves out a proxy named
in `ALL_PROXY` or `all_proxy`, which `agent-secrets` does not touch. Such a read fails to connect.
And where the machine's trust store does hold the airlock's roots, a read with a directory's token
still leaves the airlock out, which would read that token, rather than take the route that works.
The git gh runs reads no global
or system configuration file (`GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`), takes of
the caller's `GIT_CONFIG_*` pairs only those the runtime sets for every role or for a reviewer,
and gets `http.sslVerify=true` and submodule recursion off (`submodule.recurse=false`,
`fetch.recurseSubmodules=false`, `push.recurseSubmodules=no`): git's default fetch recurses on
demand into a submodule whose gitlink the fetched commits move, with that submodule's own
configuration, which no check reads.
With the global and system files out, a clone of a Git LFS repository through `legion gh` gets no
`filter.lfs` (git-lfs registers it there) and leaves pointer files; no Legion caller clones one.
The saved help its tests read is the image's gh's,
with that gh's whole command reference, every argument and every repository-naming option of
which the wrapper's tables know.
Use the regeneration script in `packages/daemon/cmd/legion/testdata` when the GitHub CLI pin changes.
The shared clone's `credential.helper` is `!legion git-credential` with `credential.useHttpPath`
on, so a pane's `git` and `jj git push` read the hosts.yml of the owner of the repository in the
path git asks about — of the owner a configured rename moved that repository to where a pair
names it — and nothing else, but for a repository of an owner the bundle holds no directory
for. The helper reads such a repository from GitHub once, with the token of the directory
`GH_CONFIG_DIR` names where that is a directory of the bundle. Where GitHub answers that it is a
fork, the helper answers the token it would answer for the fork's `parent`, or else for its
`source`, where the bundle holds that owner's directory. That repository is usually the base of
the fork's pull requests, whose token GitHub takes for a maintainer's commit to the branch of such
a pull request from a fork in a personal account, and GitHub decides which branch of the fork
that token may update. Every other repository of such an owner gets nothing.
Every provision, a pane's and a pod's, also writes `remote.origin.gh-resolved base`, gh's own
default-repository marker, into the clone's own configuration where that configuration holds no
`gh-resolved` line, so a worker who adds an `upstream` remote keeps gh's choice, and `legion gh`'s,
on the issue's repository; a marker a person set, or one a renamed remote carries, stays.

In a pod, the sweep that knives runs after each write to a fork's shared ledger (`knives ledger
sweep`) pushes this machine's own ref, `refs/knives/<machine>`, to the fork's ledger repository
with plain git, from a directory that is no clone. The git configuration entries every role is
given (`gitConfigPairs`) name
`!legion git-credential` there too, so it answers that push as it answers the shared clone's, and
no person's token is used.

Oh My Pi holds a pane's `PATH` when `omp_invocation` runs it through mise. `mise x` rewrites the
`PATH` of the program it starts: it puts the tool's own directories and each `_.path` entry of the
mise config it reads ahead of the rest, and such an entry, a dotfiles `shims` directory for example,
can hold a `gh`, `git` or `jj` of its own. So the daemon has `mise x` start `/bin/sh` in place of
`omp`, and that shell puts the first entry of the `PATH` the launch ran under, the state directory's
`bin/`, back in front, then execs the tool's own `bin/omp`, so the process mise started is Oh My Pi
itself (`keepPathHead`, `packages/daemon/internal/omplaunch`). The rest of the `PATH` stays as mise
made it, with `bin/` in it a second time where mise left the daemon's own. Every boot probe runs Oh
My Pi the same way. So does `legion controller start`, whose launch `PATH` begins with the `bin/` of
its own state directory, and whose mise reads the operator's own config, since the controller keeps
the operator's `HOME` and `XDG_CONFIG_HOME`. `LEGION_OMP_PATH` names `omp` directly, with nothing
between the launch and Oh My Pi, so Oh My Pi holds the launch's `PATH` unchanged.

The `git` in `bin/` runs `legion git --after <state_dir>/bin` (`packages/daemon/cmd/legion/git.go`).
The daemon writes it at boot, unless the first `git` on the daemon's own `PATH` is the worker
image's wrapper, `/opt/legion/bin/git`, which hands a commit to `legion git` itself. In that case
the daemon writes no `git` and removes one that an earlier boot wrote.
For a `git commit`, `legion git` adds two trailers: `Omp-Session`, with the session id that the
`dispatch` command acts as, and `Legion-Role`, with the pane's `LEGION_ROLE`. It adds each line
only when its value is valid, and only when git alone would accept the commit's message and the
two lines change nothing else.
It adds none when the commit's caller asks git for an isolated configuration, as hermetic tests
do: `GIT_CONFIG_NOSYSTEM` set to a value git reads as true, or `GIT_CONFIG_GLOBAL=/dev/null`.
It then runs the next `git` on `PATH` after `bin/`, a host's own git wrapper included, and it runs
every other command through that `git` unchanged.
Where a host's git wrapper runs `bin/git` again, as a wrapper that searches `PATH` for the next
`git` can, that second run goes on past each `git` the first runs ran, a script or a compiled
program, and adds nothing, so the loop ends. Where the `git` programs on `PATH` only run one
another and `bin/git`, it stops them with exit 127 and says so.
The trailers need git 2.32 or later, the first git with `git commit --trailer`.
`legion git` reads the version of one `git`: the first `git` on `PATH` after `bin/` that is a
compiled program and not a script. When that `git` is older than 2.32, the commit gets neither
line.
A host's git wrapper script can run a different `git`, and `legion git` does not read the version
of that `git`. When that different `git` is older than 2.32, it refuses the two `--trailer`
options with its unknown-option error, so the commit fails, although the same commit succeeds
without `bin/git`.
Every `git` command of a pane runs through `legion git`, so `git` can die of a signal that its
caller ignores.
The Go runtime puts its own handler over an ignore that the caller set, for each signal that it
handles except SIGHUP and SIGINT.
It does not handle SIGTSTP, SIGTTIN or SIGTTOU.
The exec sets each handled signal back to its default action.
So `git` dies of an ignored SIGTERM, SIGPIPE or SIGQUIT, for example, but an ignored SIGHUP,
SIGINT, SIGTSTP, SIGTTIN or SIGTTOU stays ignored.
`legion controller start` writes the same `git` into the `bin/` of its own state directory, by the
same rule, for the operator's controller.
The two lines record which session and which role made a commit, and they guard nothing.

A release older than the first one that writes `bin/git` leaves `<state_dir>/bin/git` in place,
and that file names a `legion` that has no `git` command, so every `git` command in a pane fails.
So before you start the older daemon, remove `<state_dir>/bin/git`. Before you run an older
`legion controller start`, remove the `bin/git` of its state directory too.

The `jj` in `bin/` runs `legion jj --after <state_dir>/bin` (`packages/daemon/cmd/legion/jj.go`).
The daemon writes it at boot, unless the first `jj` on the daemon's own `PATH` is the worker
image's wrapper, `/opt/legion/bin/jj`, which expands each command as jj does and hands each one
that it expands into a `jj git push` to `legion jj` itself. In that case the daemon writes no
`jj` and removes one that an earlier boot wrote.
`legion jj` runs the next `jj` on `PATH` after `bin/`, a host's own jj wrapper included.
It reads a command as jj 0.45, 0.46 and 0.48 do (`packages/daemon/cmd/legion/jj_expand.go`): an
alias's words in place of its command word, an alias of an alias the same way, and
`ui.default-command` in front of a command that names no command, or that an alias of options
alone leaves with none, each read from the configuration of the working directory, as jj reads
them.
A command word is a command's first word that is no option and no option's value.
These commands make no read of the aliases: one whose command word is a built-in jj command,
`jj git push` among them; `-h`, `--help`, `-V`, `--version` or a cluster of short flags that
starts with `-h` or `-V`, with no command word; any command while `COMPLETE` is set for shell
completion; any command of a process with no table, such as the controller; and a command that
comes back into `bin/jj` with the words `legion jj` ran it with (below).
Any other command, a bare `jj` included, first costs one `jj config list` process (below).
A push that the step runs on costs one read of the push's configuration as well, unless the read
of the aliases expanded it and it names no `-R` (below).
Every command that jj does not run as a `jj git push` runs through that `jj` with the role's own
words, byte for byte.
Where `legion jj` cannot expand a command, it prints one line,
`legion jj: could not expand <what>: <why>; the command runs as written`, and the command runs
with the role's own words and no step: an alias that is no list of strings, a table-form alias
with `enabled = false`, a cycle of aliases, a `ui.default-command` that is neither a string nor a
list of strings, a command word that is no bare name where the configuration names an alias by a
quoted name, and a read that fails or prints what is no name and JSON value.
That read, the read of a push's configuration (below), and each read of the worker image's
wrapper, print what jj prints on standard error but the warnings that jj prints on every command,
such as `Cannot define an alias that overrides the built-in command`, and jj's note of a key that
a read names and no configuration sets (`No matching config key for`), which only a read prints.
A read of the aliases or of `ui.default-command` that fails leaves out jj's error too, and the
line after it says that the read failed.
So a warning that jj prints once, such as `Your repo appears to have been copied`, prints once
where the read is the command that takes it, and a warning that jj prints on every command prints
as often as jj alone prints it for the command that runs after the read.
In a pod, jj itself prints each warning of its aliases, such as
`Cannot define an alias that overrides the built-in command`, twice for each command, and three
times for one with a `-R`: the wrapper puts its `--config` on every line it runs, and jj expands a
line, loading its aliases and printing their warnings, once, again for a `--config`, and a third
time for a `-R` (its `warn_if_args_mismatch`).
jj's other warnings of every command come from no such expansion: a deprecated setting's prints
once for each command, and that of a `trunk()` that does not resolve once for each load of the
workspace, in a pod as in a pane.
The expansion has four limits.
An alias that a `[[--scope]]` defines for `jj config` alone is expanded as the worker image's
wrapper expands it, so its push runs with the step where jj alone refuses it.
A table-form alias with `enabled = false` runs as written, in a pod as in a pane: jj 0.45.1-sami
pushes it with no step, and jj 0.46.0 and jj 0.48.0, which the worker image pins as 0.48.0-sami,
refuse it with exit 2 and push nothing.
jj 0.38 refuses every table-form alias, that one included; the pane expands one without
`enabled = false`, so its push runs with the step there.
jj 0.38 refuses an alias of options alone used twice, which the pane expands, so the step runs and
jj 0.38 then refuses the expanded line for its option given twice or, for an option it takes
twice, pushes it; and it refuses an alias of options alone that leaves no command word, which the
pane and the worker image's wrapper expand with `ui.default-command` in front, so where that is a
push, it runs with the step.
Before a `jj git push`, and before a command that jj expands into one, `legion jj` runs the push
step on the push as jj expands it.
In a pane, the step's first command reads the configuration of the repository that the push
loads, `jj --ignore-working-copy --color=never config list -T '""'` with the push's own `-R`
arguments and the `--config` and `--config-file` arguments that jj keeps for the push: it takes
no snapshot, adds no operation, and prints what jj prints once there, such as
`Your repo appears to have been copied`.
The step's other reads print nothing of what jj prints on standard error, so without that read
the first of them would take such a warning from the role.
In a pod, the worker image's wrapper's read of `git.executable-path`, with the same arguments, is
that command.
A push that the read of the aliases expanded makes no such read unless it names `-R`: the read of
the aliases loaded the same repository.
A read of the push's configuration that fails stops the push with jj's error and exit status, as
jj alone fails on the same configuration.
The step decides from reads with `--ignore-working-copy`.
Where the push takes a snapshot of its own, the step first compares what git did in the
workspace with what jj last imported, with reads that import nothing: git's `HEAD`
(`git rev-parse HEAD`) with the first parent of `@` (`jj log -r 'first_parent(@)'`), to which jj
sets git's `HEAD` after each of its commands, and git's local branches
(`git for-each-ref refs/heads`) with jj's `@git` bookmarks (`jj bookmark list --all-remotes`).
It compares no other ref of git's, such as a tag or a remote-tracking branch.
An unborn `HEAD` where the first parent of `@` is the root commit counts as equal, and a
conflicted `@git` bookmark as a difference.
A workspace whose root (`jj workspace root`) holds no `.git`, such as an issue workspace under jj
0.38, which colocates none, has no git working tree and compares nothing.
Each git read runs the first `git` on `PATH`, the worker image's wrapper in a pod and `bin/git` in
a pane, with `-C` and the workspace's root; one that fails, but for an unborn `HEAD`, counts as a
difference, since the snapshot that follows is the one the push takes anyway.
Where git moved neither `HEAD` nor a local branch and the step's first run finds nothing of the
push to change, no commit and no word, or where the push itself carries `--ignore-working-copy`,
every jj command of the step runs with `--ignore-working-copy`, so it takes no snapshot, and where
it found nothing to change it adds no operation; a role's own `--ignore-working-copy` goes to the
real push alone, and the step then compares nothing.
Otherwise the step takes the one snapshot of the working copy that the push would take itself,
with the push's own `-R` and `--quiet` arguments and the `--config` and `--config-file` arguments
that jj keeps for the push, and passes on what that snapshot prints but the warnings that jj
prints on every command, which the push prints itself.
It takes that snapshot before its first read where git moved `HEAD` or a local branch, so that
read sees what git did, and otherwise before it changes a commit or a word of the push, after
which it reads what the push sends again and acts on no commit id it read before the snapshot.
Each of its other commands runs with `--ignore-working-copy`, and so does the real push, which
then takes no second snapshot: every id the step reads after its snapshot, `@` and each
descendant of `@` included, stays valid through the push, a warning that a snapshot prints, such
as jj's `Refused to snapshot some files`, is printed once, and a write that another process makes
after the step's snapshot stays in the working copy for the next jj command.
Those ids stay valid unless another jj command, such as a `jj st` in the same workspace, rewrites
those commits between the step's read and the real push.
The daemon tells every workflow role's pane `LEGION_ROLE_IDENTITIES`, the git identity of each
role of the issue as one JSON object (contract entry `20261125161436`).
The step reads what the push sends from a dry run of the same push, and reads the author and the
first `Legion-Role` trailer of each of those commits.
jj keeps each of `--config` and `--config-file` only from the deepest of the three places of the
command line that holds one, in front of `git push`, between its two words and after them, so
every command of the step carries only those.
The dry run's own `--config ui.quiet=false` goes at the end of the place that holds the push's
kept `--config`, or, where the push has none, right in front of the dry run's own flags, which go
in front of a `--`; so jj keeps both and reads it after each `--config-file` there or in front of
it; only a `--config-file` at a deeper place that sets `ui.quiet = true` silences the dry run,
which the step then cannot read.
Where a commit's author is not the identity that the table gives the trailer's role, the step
runs `jj metaedit` for each such role, under that role's identity, which sets the author.
It prints one line for each commit it rewrote,
`legion jj: <role>: <old commit id> -> <new commit id>`, and then runs the push with the role's
own arguments, but for a revision argument whose meaning the rewrite changed, and with
`--ignore-working-copy` in front of them where the step took its snapshot.
Before it rewrites anything, the step has jj resolve each argument of `--change`, `--named` and
`--revisions` to the whole set of commits it names, and reads which of its mutable commits that no
remote bookmark holds are hidden and which is the working-copy commit; a hidden commit whose change
has one visible commit stands for that commit, and for `@` where that commit is the working-copy
commit.
The set the push must send is that set with each commit the step rewrote or rebased, and each
hidden one that stands for another, replaced by the commit that stands for it.
Where the step rewrote nothing, every argument reaches the push as written, but for one that names
a hidden commit standing for another, which gets that set as below.
Where it rewrote something, every argument is held to its set, whether or not its own commits
moved: one reaches the push as written only where jj, resolving it again after the rewrite,
resolves it to that set, such as `@`, a bookmark or a change id of a rewritten commit.
Any other argument can name other commits once the step has rewritten some, as a change offset
`<change>/<n>`, `latest(...)`, `mine()` or `author(...)` can, even through another argument's
rewrite, so the push gets the set as ids joined by ` | `, `@` for the working-copy commit, while
that word is under 100,000 bytes.
Where it would not be, the push gets the primary form, `(<the argument as written>) [~ (<the old
ids>)] [~ (<the ids it now names and must not>)] [| <the new ids>] [| <the ids it must send and no
longer names>]`, with each empty part left out, where that word is under 100,000 bytes and jj,
resolving it once more, finds that it names the set.
Else a `--change` or `--revisions` argument becomes as many words of that same option as keep each
under 100,000 bytes, each with a part of the ids, since `jj git push` pushes the union of a
repeated option; `--named` names one commit.
Each argument that gets the ids, in one word or several, gets one `legion jj:` line that says so;
an argument that named no commit before the step gets `none()`, and its line says that.
No word the step writes passes 100,000 bytes, but for a role's own argument that is that long
already, so none passes Linux's 131,072-byte limit on one argument.
Only where the push would then pass Linux's 2,097,152-byte limit on a command's arguments and
environment together, with each revision argument counted at the larger of its own word and the
ids of its whole set, does the step decide, before any rewrite other than the fill of an empty
author that a dry run refused, and, where no such fill ran, before its snapshot, to set no other
author:
it prints one `legion jj: could not set the author:` line that names the argument, the count and
the limit, and the push runs as written, but where that fill ran, after which each revision
argument is held to its set as above and the push carries `--ignore-working-copy`.
The step's own `jj metaedit` runs in as many parts as keep each command under that limit, each
naming its commits by the ids the step followed them to after the part before it.
Each of the step's reads of a list of commit or change ids runs once for each part of the list
under 100,000 bytes, so a push of thousands of commits still runs.
It changes no commit that a remote bookmark holds and no immutable commit.
It sets the author of no commit that has no `Legion-Role` trailer or whose role has no identity in
the table.
jj rebases such a commit when it sits above a commit that the step rewrote, which gives it a new
commit id and the step's identity as committer, and it keeps its author.
A commit with an empty author whose trailer names a role of the table gets that role's author
too, and `jj git push` still refuses one with no such trailer.
The step adds no refusal of its own.
A jj command of the step that fails stops the push with jj's error and exit status, but for a dry
run that it cannot read (below), a read of a revision argument that jj refuses, and a rewrite
that jj refuses because its commit exists already, where that commit stands for one the push
names (below).
An argument whose set jj refuses to read goes to the push as written; one whose set the step has
read and that jj then refuses to read again goes as its ids, with its one printed line.
Where it cannot read the dry run, it prints one line, and the push runs as written, but where a
metaedit of the step ran first, such as the fill of an empty author, after which each revision
argument is held to its set as above, and with `--ignore-working-copy` where the step took its
snapshot.
A commit that the push reaches only through git's `HEAD` or a local branch that git moved in a
colocated workspace, which no jj command has imported yet, such as one that a `git commit`, a
`git commit --amend` or a `git rebase` made, is no exception: the step takes its snapshot before
its first read, which imports git's `HEAD` and refs in jj's own order and keeps the working copy
current, and the step reads that commit and sets its author by the rules above, as for any other.
A commit that only another ref of git's names, such as a tag, is outside that comparison: the step
takes no snapshot for it, and the commit keeps the author that jj alone leaves it.
`jj git import` is not that step: with `--ignore-working-copy` it imports no commit that git made
on jj's detached `HEAD`, and after a `git rebase` of the branch under `@` it rewrites `@` and
leaves the working copy that every role shares stale.
jj prints a commit id short, as its first 12 hex digits, and the step never has jj resolve such an
id over the whole repository, hidden commits included: it matches the id against the commits of
the repository's bookmarks and tags and of the push's revision arguments, or, for jj's refusal of
a commit with no author, against the mutable commits that no remote holds.
Two commits of that set whose ids start the same, another issue's under tmux included, make a dry
run that the step cannot read.
A commit's timestamps are whole seconds, so a rewrite in the same second as an earlier rewrite of
the same commit asks jj for a commit that exists already, which jj refuses.
In a retry of a refused push that names a hidden commit of a divergent change, which the first
push's rewrite replaced, the step takes the commit that the rewrite made, and the push sends it.
In any other case, such as a retry after a `jj undo` or a `jj op restore` in the same second, the
push stops with jj's error and exit status before the real push runs, and sends nothing.
A process with no table runs no step, such as a controller or a pane of an earlier release.
Where a host's jj wrapper runs `bin/jj` again, `legion jj` follows the loop rule of `legion git`
above to choose the `jj` it runs, and a command that comes back with the words `legion jj` ran it
with runs at once, with no second read of the aliases, no second line and no second step.
A push that a jj command starts, such as `jj util exec -- jj git push`, is a push of its own and
runs the step.
Every `jj` command of a pane starts one `legion` process first.
Measured in a gVisor pod, `jj --version` through `bin/jj` took 408 to 755 ms, and the real `jj`
took 95 to 161 ms.
Any command but those that make no read of the aliases (above), a bare `jj` included, also starts
one `jj --ignore-working-copy --color=never config list --include-defaults` through the next
`jj`, in the working directory and with none of the command's own options, which reads every
alias and `ui.default-command`, takes no snapshot and reads no commit.
Measured on a scratch clone of cybermonklabs/legion in an issue's pod, 15 runs each, that read
took 40 to 88 ms (median 56 ms) under jj 0.45.1-sami and 70 to 187 ms (median 115 ms) under jj
0.38.0; whole jj commands in that clone took 2.2 to 4.9 s with or without `bin/jj`, so the read is
inside their spread.
A push that the step runs on also starts the read of its configuration before the step (above),
`jj --ignore-working-copy --color=never config list -T '""'` with the push's `-R`, `--config` and
`--config-file` arguments, unless the read of the aliases expanded it and it names no `-R`; that
read takes no snapshot and reads no commit.
Measured on 2026-11-23 on a shallow scratch clone of cybermonklabs/legion in an issue's pod, 15
runs each, that read alone took 38 to 70 ms (median 47 ms) under jj 0.45.1-sami and 78 to 129 ms
(median 96 ms) under jj 0.38.0.
`legion controller start` writes the same `jj` into the `bin/` of its own state directory, by the
same rule, for the operator's controller.

A release older than the first one that writes `bin/jj` leaves `<state_dir>/bin/jj` in place,
and that file runs a `legion jj` command that the older `legion` does not have, so every `jj`
command in a pane fails until the operator deletes it.
So before you start the older daemon, remove `<state_dir>/bin/jj`. Before you run an older
`legion controller start`, remove the `bin/jj` of its state directory too.

No leak guard runs in a `git push` or a `jj git push`, in a pane or in a pod.
What a pane does run the guard in is `legion gh`, the same binary, which resolves the shared
public leak check from the pane's own `PUBLIC_LEAK_CHECK`.
The daemon resolves the shared check once per launch in its own
environment, so every pane of this deployment runs the check the machine the daemon runs on
holds, found where the daemon finds it.
A pane inherits the operator's `PUBLIC_LEAK_CHECK`, `PATH` and configuration home, which name
whatever check that shell was set up with, and the runtime writes the daemon's answer over that
name on every pane.
It looks in the three places the check itself names — the machine's
own `PUBLIC_LEAK_CHECK`, a `public-leak-check.sh` on its `PATH`, or the pointer file under its
configuration home — and tells the pane where it is
(`resolveLeakCheck` and `panePairs`, `packages/daemon/internal/runtime/tmux`).
An operator who points one pane at another copy still wins: `runtime.tmux.pane_env` and a spec's
own `Env` are told after the resolved one, and the last value of a name is what the pane holds.
Legion installs no check on a shared box.
The pinned install is a pod's: the daemon reads the check at the tag the worker image carries and
pushes it to the pod's launcher, which installs it ([Worker image](kubernetes/worker-image.md#worker-image)).
So a box that writes to public repositories carries the check through the check's own installer,
run on the machine the daemon runs on.
A daemon that resolves none tells that pane no `PUBLIC_LEAK_CHECK`.
What a pane's `legion gh` writes then meet is the deployment's leak check setting, which a tmux
daemon reads from its process environment as a Kubernetes daemon does:
`LEGION_LEAK_CHECK_REPOSITORY` and `LEGION_LEAK_CHECK_MANIFEST_SHA256`, or the `leak_check` block
of `legion.yaml` ([Worker image](kubernetes/worker-image.md#worker-image)).
With the setting, every pane is told the check's manifest digest as
`LEGION_LEAK_CHECKER_MANIFEST_SHA256`, the daemon logs one line per launch naming a pane it
resolved no check for, and every write that pane's `legion gh` makes to a public repository is
refused with a setup error naming the missing check.
A pane that resolves a check whose manifest digest is anything but that one — another program, a
launcher script edited beside an unchanged program, a missing README or must-pass lines — has
every call of its `legion gh` refused, reads included, with a setup error naming the digest told
and the digest found, so the check the machine's installer put there must be the tag the setting
names, whole.

Under a checker digest, `legion gh` writes the files it hashed into a new 0700 directory before it runs the check, and removes that directory when the call ends. A role pod puts that directory under `/var/run/legion/private`, a memory-backed path only that role's mount namespace reaches. A tmux pane has no such mount: its fallback is a 0700 directory under `/tmp`. That fallback keeps other Unix users out and is removed on every normal call exit, but it does not isolate same-user panes and it is not the `/var/run/legion/private` boundary.
Each run of the check, for a gh call and a text, has that directory as its `TMPDIR` (`sharedRun.env`, `packages/daemon/internal/leakguard/check.go`): the check writes its rule files and the payload's parts under `TMPDIR`, and gitleaks reads them by path, so under the role's own `TMPDIR`, on the issue scratch every role of the pod can write, another role could change what gitleaks reads. With no digest told the check runs where it was found and keeps the role's `TMPDIR`.
Where the check runs for a gh call, `legion gh` first copies these files the call names into a 0700 `gh-files-*` directory under the same base (`keepGhFiles`, `packages/daemon/internal/leakguard/gh.go`): a `--body-file`, `--notes-file`, `--input`, `--from-file`, `--field name=@file`, `--env-file` or `--recover`, the key file of `gh repo deploy-key add`, `gh ssh-key add` and `gh gpg-key add`, and each release asset of `gh release create` and `gh release upload`. The check reads those copies in place of the caller's files, though it reads no file of a `gh secret` call, and gh sends them: an asset by its copy's path, which keeps the file's name and its `#label`, and any other file as `/dev/fd/3` onward, so a file changed after the scan does not reach GitHub. A path that is not a regular file, such as a named pipe, `<(…)`, `/dev/null`, a device or a directory, is refused (exit 2), and so are files other than release assets that hold more than 64 MiB together, the bound of the check's own read of a call. Release assets count toward the same 64 MiB, because the base is memory: an asset that does not fit in what is left of them is refused (exit 2) before the check runs, naming the asset, its size and the bound, though the check itself reads an asset of any size. Send such an asset in a `gh release upload` call of its own, or upload one over 64 MiB from outside the role, such as from a release workflow. `gh gist create` (and `gh gist new`) is refused at the route, as the shared check refuses it. For a call with no release asset the directory is removed before gh runs, which reads the copies through open descriptors; for a call with one it is removed when gh exits.
A broken setup on the machine is told to the pane all the same, as the path it is broken at: a
stale `PUBLIC_LEAK_CHECK`, a `PUBLIC_LEAK_CHECK` or pointer file naming a directory or a file with
no execute bit, a pointer file that names nothing or cannot be read, or, where nothing else names
a check, a `public-leak-check.sh` on `PATH` that is a dangling link or has no execute bit. Its
public writes through `legion gh` are then refused under either setting, and the daemon logs a line
per launch.
With no setting, the daemon logs once at boot that the deployment leak check is not configured, and
a pane's `legion gh` with no check named anywhere clears the call with nothing read.

The daemon's `POST /legion/v1/reviews/submit` route runs the same shared check over its final
review body, footer included, and over each inline comment body before it creates a GitHub review
(`checkReviewText`, `packages/daemon/internal/api/review_submit.go`). It checks each text as the
body of a `gh pr review` of the repository the daemon serves now, a configured rename included,
and checks again on an elapsed retry that creates a review; a replay or a recovery of a review
already posted makes no GitHub write and runs no check. A refusal answers
`422 REVIEW_TEXT_REFUSED` and a check that cannot run answers `503 REVIEW_TEXT_CHECK_FAILED`; each
names `body` or `comments[<index>].body` and makes no GitHub write. The route takes the daemon's
resolved `leak_check` setting: with it, a check the daemon does not find, or a check of another
digest, refuses the review; with none, a daemon that resolves no check skips it, as a pane's
`legion gh` does. The checker's environment holds none of the daemon's credentials. Other daemon
GitHub writes run no check.

The real gh is a compiled program, so when the first `gh` on the daemon's `PATH` past `bin/`
is a script (a `gh` wrapper of the box's own, as the devbox's login `PATH` heads with, or asdf's
shim), boot refuses it, naming it and `LEGION_GH_PATH` (`RefuseScriptGH`): run as the real gh, a
wrapper would answer in place of the role's App token. Set `LEGION_GH_PATH` to the real gh's
install path (`mise which gh` or `asdf which gh` prints it). The check reads scripts only: mise's
shim is compiled and passes, and where mise has no gh for the directory it runs the next `gh` on
`PATH`, which in a pane is the pane's own `legion gh`, so a shims directory is no real gh either.
`legion gh` refuses such a gh itself too: a `LEGION_GH_PATH` that is not an absolute path, that is
the pane's wrapper, or that is another `legion gh` wrapper script, exits 2 before anything runs, and
every real gh it runs carries `LEGION_GH_RUN_BY_REAL_GH`, under which a `legion gh` that gh leads
back to exits 2 and runs nothing.
The leak guard blanks that variable for every child it runs but the real gh of its own visibility
read, which carries it again. Its help read of the real gh runs in a process group of its own, which a read past
its timeout stops whole, and a SIGINT, SIGTERM or SIGHUP that comes before the real gh starts stops
that group and the leak guard's children whole.

The daemon runs tmux itself: the tmux `LEGION_TMUX_PATH` names in the daemon's own environment,
which must be an absolute executable and is refused naming the variable when it is anything
else, and otherwise the first `tmux` on the daemon's `PATH` past the launcher directory, which
holds the wrappers and no tmux.
It is resolved to one absolute path, which every command of the runtime and every pane's own
marker command names, so a pane marks its window with the very tmux whose server the daemon
drives whatever its own `PATH` leads with.
The client runs under the pane environment, which is the operator's own less the names Legion
owns, so a mise shim reads the operator's mise configuration as its global config, as it does in
the operator's own shell.
Where a shim's configuration home is not the operator's, a shim started from a directory under the operator's home reads that file as an untrusted configuration of a parent directory and refuses (`scrub the private tmux server's environment: … not trusted`); the runtime moves no configuration home itself.
Point `LEGION_TMUX_PATH` at a real tmux binary (`mise which tmux` prints an install path) where
the machine's first `tmux` is a wrapper the daemon should not run, as the live proofs do with
`real_bin_path` (`scripts/e2e/docs/lib/rig.md`).

The private server reads no tmux configuration file: the command that starts it carries
`-f /dev/null`, so the server's start does not run, or wait for, the operator's `~/.tmux.conf`
or its plugins. An operator who attaches with `tmux -L legion-<project> attach` gets tmux's
default keys and options. `source-file` in that client is not local to the client: tmux runs the
file's commands on the daemon's server, so the file's options, key bindings and plugins then
apply to that server and to the daemon's sessions and windows.

In a pod, a role that you put into `acp_roles` moves with its first start in a pod whose launcher runs its program, sends the agent's reports to Dispatch itself, and has an image with the command `dispatch task start`.
A pod keeps the launcher of the image that it was made from, so a start in an older pod runs the agent through the worker shim, and it does not count as a failed launch.
This holds also for a role that already ran through such an older launcher.
The daemon logs each such pod once for each of its roles.

A role in `acp_roles` has only the pane of its launcher on the daemon's tmux server.
When its agent runs plain `tmux`, a server of the agent's own starts below the launcher, and it ends with the agent.
To see those sessions, list the sockets on that machine with `ls "${TMPDIR:-/tmp}"/legion-launcher-*/tmux-*/default`, and attach with `tmux -S <socket> attach`.
`tmux -S <socket> list-panes -a -F '#{pane_current_path}'` prints the working directory of each pane, which most often is the issue's workspace.
With `pane_user`, run these commands as that user.

A role that you put into `acp_roles` goes on in its conversation, and so does a role that you take out again, in tmux and in a pod.
A Claude Code role that goes back to the old way resumes its conversation from the transcript that the launcher's run left in the role's Claude Code directory, in the folder of its workspace.
It starts a new conversation, and the daemon reports once that the old one is lost, only when neither the disk nor the session database holds that transcript.
A transcript with nothing of the conversation, for example an empty one, counts as missing, because Claude Code ends when it is told to resume it.
When the session database or a folder cannot be read, the daemon keeps the conversation and tries the start again.

A role that a plan or a repository defines follows the built-in role of its type: `design` the architect, `planning` the planner, `implementation` the implementer, `testing` the tester and `review` the reviewer.
Where that role is in `acp_roles`, the role's agent has the same program, skills and way to get its task.
Where that program is Claude Code and the pod's launcher is too old for it, the role's agent runs on Oh My Pi, and it moves in a new conversation with its first task in a newer pod.
The retro that Dispatch adds follows the implementer.
A retro that a plan defines follows the role of its type.
A role of a type that the deployment defines runs on Oh My Pi.

On Kubernetes, every role in `acp_roles` but the controller needs `runtime.kubernetes.agent_secrets.exchange_audience`.
The daemon registers the key of each agent process with the secrets broker, and Dispatch then gives the task only to the process with that key.
Until the broker has confirmed the key, the agent hears of no task. The daemon tries the registration again by itself.
The architect's agent registers a plan, takes a task of another issue and asks for the close of its issue with `dispatch plan register`, `dispatch task take` and `dispatch issue close`.
`dispatch read --issue` shows it why an issue does not start.
Each of the first three commands signs its request to the daemon with the key of the agent's own process, and the daemon finds the agent by that key.
Under tmux the launcher in the agent's pane makes that key at each start and keeps it in the agent's own Claude Code directory.

`acp_roles` takes `controller` only with `controller: daemon`, because a controller that a person starts runs in that person's own Oh My Pi.
Such a controller reads the state and acts on agents with the `legion controller` commands.
The daemon records its session itself and sends it the start message through Envoy, again and again until the session takes it.

## The full run of `main`

GitHub runs no full suite.
Its `ci` job runs on pull requests and on the merge bot's staging pushes, and the `Main cache` workflow runs on pushes to `main`; [Running tests with Bazel](testing/running-tests-with-bazel.md) says what each one selects.

The deployment's full-suite publisher (agent-infra `cluster-grants/merge-bot-full`) runs `bazel test //...` at every test size with the deployment's build service.
The newest `main` commit, if it has no run, uses only a slot that no other run waits for; four hours after the last launch of a `main` run that may use cached test results and that created a Job or is still being created, it joins the queue unless a `main` run already waits there.
When no earlier run of `main` with no cached test results is outstanding, it queues another if none that started in the last 5 days reached a Bazel verdict, unless one started in the last 12 hours or three started in the last 72 hours.
That run leaves out the targets tagged `ci-excluded`.
The merge train can ask it to run a group of pull requests at a `refs/train/check/<group>` ref.
It writes a record of each run to the deployment's private storage.
It sends an alert to the deployment's Slack alerts for each run of `main` that does not pass, and for each record it cannot store; a group run sends no alert, and the train reads the group's record itself.
It posts no commit status on GitHub.

## Run exact Bazel test labels at a fixed commit

`test-target.yaml` runs only the requested main-repository Bazel test rules on `ubuntu-24.04`, with the isolated Docker daemon that CI uses.
The workflow must be available on the repository's default branch before it can be dispatched.
Obtain any approval required for the intended proof before starting it.
Preparing the workflow, passing its helper fixtures or passing workflow lint is not a hosted Docker proof.

Choose the workflow ref independently from `tested_sha`.
The workflow ref supplies runner logic; `tested_sha` must be the full 40-character lowercase commit SHA of the public source to test, not a branch or tag.
The workflow checkout and its helper remain outside the tested workspace; the tested checkout supplies its unmodified setup action and isolated Docker lifecycle.
The runner verifies the actual tested `HEAD` before setup, before testing and when it collects evidence.
It refuses changes to tracked tested inputs.
The tested checkout supplies `.bazelrc`, `--config=ci`, module files, toolchain and tool pins, downloader and sandbox configuration, platform identity and the requested targets' BUILD declarations, environment and tags.
The runner does not rewrite those inputs or add a test configuration to make a target pass.

For an approved run, replace both placeholders and each example label:

```sh
gh workflow run test-target.yaml --ref <workflow-ref> \
  -f tested_sha=<full40-lowercase-tested-commit> \
  -f labels='//example:proof_test //example/other:regression_test'
```

Leave `request_id` unset when using Legion's workflow relay so that the relay supplies the key and finds the run by its title.
The input accepts whitespace-separated explicit `//package:target` labels, including `//:target`, but no patterns, queries, flags, test suites or aliases.
An invalid request fails without a whole-suite fallback.

For tests that compare the tested tree against another commit, add `-f base_sha=<full40-lowercase-base-commit>`.
Choose the strict ancestor of `tested_sha` that the test should compare against.
For a tested merge commit, the caller can explicitly choose either parent.
The workflow stages the base files named by the tested tree and passes their snapshots and commit to Bazel's repository rules.
The request and verdict record `base_sha` when supplied.
The collector refuses to certify a result if Bazel's canonical command line does not name that comparison commit.
Runs without it keep the default Bazel configuration.
The only test invocation is `bazel test --config=ci --nocache_test_results --remote_download_minimal '--remote_download_regex=.*testlogs/.*/test[.](log|xml|outputs(/.*|_manifest/.*))$' --jobs=64`, with the comparison inputs when supplied and the requested labels as array arguments.
Each label is first checked with an exact-label Bazel query.

A case that the test itself declares as skipped is part of the verdict: each attempt line prints `skipped=<n>`, `proof.json` records `skipped_cases` for each label, and a run that passes names the labels with declared skips.
The certified count is the cases that ran.
The collector still refuses a report whose cases were all skipped, a report that declares failures, errors or disabled cases, a skip count that does not match the cases, and a skip or a test case outside a suite.
A skip of a case that a `required_cases_check` declares required fails the target itself.

The hosted runner builds the requested inputs and runs each test locally.
The setup restores no Bazel repository cache: Bazel downloads the external repositories that the labels need.

The `trust` job checks the tested commit's repository provenance.
It asks GitHub whether the tested commit is the head of a branch of this repository or is on `main`.
The job fails unless GitHub provides valid branch results and, where there are no matching branches, a known comparison status against `main`.
The `without-cache` job runs `test-target-run.yaml` on a separate runner for both repository and fork commits.

Every requested test still runs: Bazel reuses no test result, and the evidence collector refuses one that the BEP marks or counts as cached.

Download the `test-target-<run-id>-<attempt>` artifact from the run.
It retains the request key, exact labels, both full actual commit SHAs, the Bazel argument array, full console log, JSON Build Event Protocol (BEP), exit code and each attempt's XML and log.
The evidence collector runs after failures and step timeouts, and artifact upload runs even when collection fails.
For a valid request, `proof.json` lists the commits, labels, evidence level, report provenance, reported case counts and refusal reasons.
The collecting step's log has an `attempt` line for each result of each requested label: run, shard, attempt, status, execution strategy, whether the result came from a local or a remote cache, and a case count.
In `target-exit` mode that count is the number of cases in the test's own XML report, not a certified count of Go cases; `go-cases` mode counts the Go cases that it verified.
A `missing` line counts the declared runs and shards that have no result; one that Bazel announced and then aborted has an `attempt` line with `status=UNKNOWN` instead.
Where Bazel's exit code is missing or a signal ended Bazel, its events are not trusted, so each label then has only `missing <label> results=UNKNOWN`.
Where Bazel itself exited with a nonzero code, such as 8 for an orderly interruption, the lines still show the results that its events hold, and each line says `request=refused`.
`request=` says whether the collector accepted the whole request; a refused request certifies no case count.
`UNKNOWN` stands for a value that is absent or outside the known set, and proves nothing: an accepted result can have `strategy=UNKNOWN`, which does not show that its test was confined.
`strategy=linux-sandbox` alone does not show that a test had no network.
At least four facts more are needed: neither cache flag is `yes` or `UNKNOWN`, the target has no `requires-network` tag, the options that Bazel used set `--nosandbox_default_allow_network`, and they do not set `--java_debug`.
Read those options in the tested commit's `.bazelrc` and in what the job's setup writes to `~/.bazelrc`, which Bazel reads after it.
`--java_debug`, or the `--test_arg=--wrapper_script_flag=--debug` that it stands for, gives every sandboxed test the network, also one tagged `block-network`.
Otherwise a `block-network` tag overrides both that default and a `requires-network` tag, but it closes nothing unless the line also has `strategy=linux-sandbox` and `no` for both cache flags.
A test without a network can still connect to a socket file of the host, so the sandbox must block those too, as `.github/actions/setup-bazel/sandbox.bazelrc` does.
The `trust` job uploads `test-target-trust-<run-id>-<attempt>`, with the raw request in `inputs.json`, also when it refuses the request; its log says why.
The trust artifact's `cache.json` records the tested commit, its repository provenance and that the shared cache is disabled.
Every requested label needs a passing summary, every declared run and shard needs its result, and every attempt needs its XML and log.
Attempts for each observed run and shard start at 1 and are contiguous; different runs or shards may have different retry counts.
An explicit summary configuration must match its results; an omitted or default summary configuration remains supported.
The stream needs one `buildFinished` identity with a matching successful terminal payload; later tool-log events may close the stream.
Missing, incompatible, aborted, incomplete, remote, reused or unrequested results fail the whole request.
Only after every label, declared attempt, run, shard and report passes validation does the collector publish case counts and mode-appropriate completeness.
Any refusal leaves `cases` empty, per-report case counts null and completeness unknown, with no certified Go-event references.
Every available confined XML and log is then retained as an UNVERIFIED diagnostic, including reports copied before a later label or attempt failed; its bytes prove no attempt or case ran.
Requested targets' regular files under `test.outputs`, and Bazel's output archive, manifest and annotations, are copied as bytes and never extracted.
The BEP names `test.outputs__outputs.zip`, `test.outputs_manifest__MANIFEST`, `test.outputs_manifest__ANNOTATIONS` and `test.outputs_manifest__ANNOTATIONS.pb`, along with shorthand and slash-prefixed forms, use that same confined diagnostic-copy path.
`diagnostics` records each retained path, byte count, SHA-256 and only the configuration, run, shard and attempt identity actually observed.
An interrupted stream uses the confined requested-target fallback, without inventing missing identity.
All diagnostic files remain `UNVERIFIED`; `diagnostic_errors` reports missing, unsafe, conflicting or unreadable files separately from the evidence verdict.
Neither retained diagnostics nor their absence can certify cases or clear a test failure.
An unreadable XML encoding, malformed BEP event, decoder recursion failure or invalid consumed BEP scalar is a refusal, not permission to omit the proof or the remaining available diagnostics.
Run and shard coverage is checked against the observed attempts, without allocating the declared run/shard product.
`proof.json` distinguishes an observed client exit (`termination: exited`, with `exit_code`) from interruption; neither a failed client nor an incomplete event stream certifies cases.
The default `evidence=target-exit` proves target exit only.
A Bazel-generated wrapper report counts no native cases and leaves nested case completeness unknown, including when it wraps a nested suite that skipped.
Single-shell targets remain supported.
For Go case-level proof, add `-f evidence=go-cases` to the dispatch.
That level requires each attempt's BEP-bound Go test events and native XML to agree, with no missing, failed or unfinished case; a case the events show as skipped must be the case the XML declares as skipped.
Every XML testcase must belong to a suite whose producer, top-level test identity and classname match the bound Go producer.
The tested rule must be a direct `go_test`, or a shell or service test with one direct data dependency on a `ci-inner` Go test producer.
A configured provider query selects that producer's internal `GoArchive.direct` entry by exact target label and name, and uses its effective importpath.
Choosing `go-cases` does not establish provenance by itself.
Required named-case inventories remain the tested targets' responsibility; this command does not invent an expected inventory for an arbitrary target.

## What a pane's Dispatch credential is

No pane holds the daemon's own Dispatch credential: the daemon's own Dispatch calls present the
token it trades at the secrets broker under `dispatch_token_broker`, which a daemon that
configures `dispatch_url` must set.
An Oh My Pi pane and a launcher pane (a role in `acp_roles`, on any agent program) hold a credential of their own session.
A Claude Code pane that the worker shim runs holds the shared bearer `dispatch_token_file` names.

An Oh My Pi pane trades at the secrets broker for a Dispatch token of the Oh My Pi session it
runs, proved with a key of its own (`packages/daemon/internal/runtime/tmux/paneidentity.go`).
Before the pane opens, its launch:

- makes the key and writes it as `key.pem` into the pane's own agent-secrets directory,
  `<state_dir>/secrets/<claim token>-agent_secrets`, beside `registration.json`, the record of
  the registration below; the directory is 0700 and the files 0600, or 02750 and 0640 in the
  pane user's group under a pane user;
- takes the session the pane runs: for a fresh pane a new Oh My Pi session id, which Oh My Pi is
  started with as `--session-id <id>`, and for a resumed pane the id of the session it resumes,
  which the claim recorded with its session file;
- registers that session, the key's RFC 7638 thumbprint and the launch's generation at the
  broker's `POST /v1/oauth/exchange/pane-sessions`, presenting the box's machine identity
  (`packages/daemon/internal/cipher/pane.go`). A registration the broker refuses fails the
  launch: no pane falls back to the shared bearer.

The pane is then told `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY=pane`,
`AGENT_SECRETS_PANE_REGISTRAR` (the machine identity the broker answered at the registration),
`AGENT_SECRETS_KEY_DIR` (its agent-secrets directory) and `DISPATCH_TOKEN_BROKER=1`, and no
`DISPATCH_TOKEN_FILE` and nothing of the box's machine identity. Its `dispatch` command and
plugins trade under the subject token type `urn:envoy:params:oauth:token-type:pane-session`,
naming that registrar and the session and proving the key (`pane-identity.ts`,
`packages/cipher-client/src`). The broker admits the trade only under a live registration of that
machine, session and key, and mints a token of that session which names the person and the
project of the machine's exchange entry and never `legion-status`, so Dispatch reads each write
as that role's own session and never as the daemon's
(`docs/site/src/content/docs/broker/operate.md`, `BROKER_PANE_REGISTRARS`).
While the pane runs, the daemon writes the registration again every 6 hours; after a restart it
takes up, from `registration.json`, the registration of each pane it adopts that still runs its
recorded process; and when the pane ends, it releases the registration. After a restart, the
registration of an adopted pane that ended, or of a launcher pane whose launcher reports that its
agent ended, is not written again: the daemon releases it once and removes `registration.json`.
One it could not release lapses 24 hours after its last
write. The claim's prune removes the directory with the claim's other secret files.

A launcher pane runs the launcher, which starts the agent program (Oh My Pi, Claude Code or Codex) over the Agent Client Protocol.
The program chooses the ID of its conversation itself, after the pane opens, so the daemon registers that conversation at the broker only when the agent names it to the daemon.
Before the pane opens, its launch:

- takes the registrar, the machine identity under which the broker keeps this daemon's registrations: the daemon learns it at boot, when it registers a session and a key made for that alone and releases them at once, and keeps the machine the broker answered until it stops; if the broker gave no answer at boot, the first launcher pane learns it in the same way;

- makes a key of that launch and writes it as `key.pem` into `launch-<generation>` in the pane's agent-secrets directory, with the modes above, and removes the keys of the claim's earlier launches.

The pane is then told the same variables as an Oh My Pi pane, with `AGENT_SECRETS_KEY_DIR` naming the launch's directory, and no `DISPATCH_TOKEN_FILE`.
When the launcher reports the agent's conversation and the daemon records it, the daemon registers that conversation, the launch key's thumbprint and the launch's generation, writes `registration.json` with the pane's process and the registrar, and from then on keeps, takes up and releases the registration as for an Oh My Pi pane.
A launcher pane of a later generation has a key of its own and registers its conversation again.
The agent's `dispatch` command asks the launcher for its session and trades for it, and the launcher sends the reports and waits that the agent saved with a token of the session that saved each one (`paneDispatch`, `packages/daemon/cmd/legion/launcher.go`).
So Dispatch reads a launcher pane's reads and writes as that agent's own session, as the task of the run requires.
Until the daemon has registered the conversation, the broker refuses the agent's trades.
A launcher pane that opened without a key, under a daemon with no `dispatch_token_broker`, presents the token of `dispatch_token_file` instead.

So under `dispatch_token_broker` the daemon's own environment must name the broker
(`AGENT_SECRETS_URL`) and the box's machine identity (`AGENT_SECRETS_MACHINE_IDENTITY` and that
kind's variables): the daemon's own trade needs them, and the boot refuses to start without
either. The broker must list that machine identity in `BROKER_PANE_REGISTRARS`,
and the identity's exchange entry must name a person and give no job list. List it before you run
the daemon under tmux with `dispatch_token_broker: true`: until the list names it, the broker
refuses every registration `403 PANE_REGISTRAR_NOT_LISTED` and no Oh My Pi pane starts.
At boot the daemon asks the broker for its registrar, and a daemon that the broker does not list refuses to start with an error that names `BROKER_PANE_REGISTRARS`.
Any other answer at boot, or none, does not stop the boot, and each launch that the broker then refuses fails. The
panes' Oh My Pi must take `--session-id`. The boot does not check it: a fresh pane whose Oh My Pi
does not take it fails at its launch with Oh My Pi's own error.

A Claude Code pane that the worker shim runs presents the shared bearer. The daemon reads `dispatch_token_file` once at
boot (`readBoot`, `packages/daemon/internal/daemon/bootreads.go`) and writes the value to
`<state_dir>/secrets/dispatch-token`, a 0600 file in a 0700 directory (0640 in a 02750 directory
of the pane user's group under a pane user), with `WriteDispatchTokenFile`
(`packages/daemon/internal/runtime/secretfiles.go`, called from `prepareTmux` in
`packages/daemon/internal/daemon/daemon_tmux.go`). It then tells each Claude Code pane
`DISPATCH_TOKEN_FILE` naming that file (`panePairs`,
`packages/daemon/internal/runtime/tmux/spawn.go`). The value never enters tmux's argv or a pane's
environment. So every Claude Code pane holds the same bearer, neither the daemon's credential nor
one of its own.

What keeps a pane from the box's machine identity is the Unix user it runs as. Under a pane user
a pane reads only what that user may read, so keep the machine identity's token file
(`AGENT_SECRETS_MACHINE_TOKEN_FILE`) readable by the daemon's user alone: the boot's check of
which of the daemon's keys the pane user reads
([Running panes as their own user](#running-panes-as-their-own-user)) refuses the boot when the
pane user can read that file. Each pane has a Dispatch session and a key of its own, but that is
no access boundary between panes: the panes of one pane user share trust. They share its group,
so each can read every other pane's `key.pem` and `registration.json`, and with them trade under
another pane's session. Without a pane user
every pane runs as the daemon's own Unix user, can read the machine identity's token file and
`/proc/<the daemon's pid>/environ`, and can trade that identity for the daemon's own session,
`legion-daemon:<project>`: there is no boundary between a pane and the daemon. Where the machine
identity is `metadata`, the metadata server answers every process of the machine, so a pane can
ask it for the machine's identity token under a pane user too.

The Envoy listener bearer reaches every pane, of either harness, as the shared Dispatch bearer
reaches a Claude Code pane: as a file. It is a launch secret, `ENVOY_TOKEN`
(`launchSecrets`, `packages/daemon/internal/daemon/launchsecrets.go`), and the tmux runtime writes
every launch secret to a 0600 file of its own under `<state_dir>/secrets` and tells the pane the
matching `<NAME>_FILE` pointer, here `ENVOY_TOKEN_FILE` (`secretFiles`, `WriteSecretFiles` and
`panePairs`, `packages/daemon/internal/runtime/tmux/spawn.go`).

The leak guard runs no rule file of the deployment's: `private_name_rules_file` in `legion.yaml`
and `LEGION_PRIVATE_NAME_RULES_FILE` in the daemon's environment change nothing, and the daemon
reads no file they name; boot and `legion config check` warn once of each.

When `dispatch_token_file` holds one of the deployment's shared agent tokens
(`DISPATCH_AGENT_TOKEN`), Dispatch matches the bearer against them (`MatchesSharedAgentToken`,
`packages/envoy/internal/dispatch/auth/agent_token.go`) and reads no person, no service and no
project from it. Whatever the bearer, the acting session is the one the request body names
(`BearerSessionActor`, `packages/envoy/internal/dispatch/api/core/server.go`). Dispatch takes any other
bearer as a service token or a personal token (`OptionalActor`, the same file), and every Claude
Code pane's session then carries that token's service or owner as well. A personal token acts for its owner,
so Dispatch refuses it the routes only the daemon writes (a step record, its rating, its
experiment and its commits, a plan, an issue's role holders) whatever session the body names
(`isIssueDaemon`, `packages/envoy/internal/dispatch/api/core/issue_role_holders.go`): the daemon writes
them with its own traded token, never with the file's. Nor may a personal token name a session
that now acts for another person: when a secrets-broker token proves a session, Dispatch records whose it is
(`session_owners`), and a request that names one in its body's `actor`, its `session` parameter or,
under the person scope, a follower or subscriber route's path is `403 ACTOR_SESSION_MISMATCH` (`refuseSessionOfAnotherPerson`, `server.go`). The owner's own
token names it from any machine. No personal token may name a Legion daemon's session, its owner's included.
The shared token and a service token name no person, so this rule
does not judge them. `dispatch whoami` in a Claude Code pane tells a shared
token from the other bearers: for a shared agent token it answers
`Session <id> runs under the shared token: no owner, …`
(`packages/envoy-client/src/dispatch-commands/session.ts`).
A person's own session on the same box trades the person's sign-in
(`agent-secrets login`), or, on a machine with no identity of its own, a Dispatch sign-in the
person approved for chosen scopes (`dispatch login --device --scope`); a personal token minted
from Dispatch's Settings → Agent tokens serves only where neither does
(`docs/site/src/content/docs/dispatch/for-agents.md`).

The agent-secrets helper holds a credential of its own: the machine login a person approves for
`agent-secrets machine login`. The helper spends that credential on the broker's own routes
(`packages/envoy/internal/cipher/helper/broker.go`) and asks the broker for no Dispatch token. The
broker can exchange such a login's access token for one,
and nothing on this box does that at this release.
`dispatch://INFRA-267` is where the daemon and its workers get Dispatch tokens of their own, a dev
box session writing under an approved machine login included, and `dispatch://INFRA-264` is where
Dispatch accepts a broker token.

A job entry of the broker is how such a token names its writer's own account and no person.
`BROKER_EXCHANGE_JOB_ACCOUNTS` lists a pod's Kubernetes service account,
`BROKER_EXCHANGE_JOB_WORKFLOWS` a GitHub Actions workflow of one repository on one ref, and
`BROKER_VM_EXCHANGE_JOB_ACCOUNTS` a machine's Google service account, each with its projects (one
project key, or `public` and at most 16 private project keys) and, where it fixes one, a session;
an entry of the first may fix several.
The token the exchange mints for that identity names it as its service and no person, so Dispatch
records a daemon's or a workflow's write under its session and its own account, and under no
person. The token holds no OAuth scope, so a route that needs one refuses it with
`403 OAUTH_SCOPE_REQUIRED` before Dispatch's project check runs. A token whose entry names one
project writes that project. The project check judges its write to another project as it judges
a person's `named` token's for the same project: it writes another project's objects as a token
that names no project does, and an object of a private project that the entry does not name gets
the answer of an object that does not exist. A write that belongs to the deployment, such as a
project create, is refused `403 PROJECT_SCOPE_DEPLOYMENT`. A token whose entry names
`public` writes wherever a token that names no project may, and in the private projects the entry
lists; an object of a private project that it does not list gets the answer of an object that does
not exist. A GitHub Actions job trades its run's token with
`AGENT_SECRETS_MACHINE_IDENTITY=github-actions` and sends its requests with `dispatch api`
(`packages/envoy-client/README.md`, "The `dispatch` command"). A machine's token that names a
service under the project scope `person`, of a machine nobody has signed in on and no job entry
lists, still reads and is refused every write `403 SIGN_IN_REQUIRED`.

## Roles beyond Legion's own

`legion.yaml` defines no role.
The loader refuses a file that sets `roles`, so the daemon does not boot and `legion config check` exits 1, with the message `roles was replaced by the roles an issue's plan defines, each a plan_role block of its plan, and by a repository's role files, .legion/roles/<role>.md, each of which adds to or replaces one of Legion's roles in that repository's work or, for a name none of Legion's, defines a role of its own: remove roles from legion.yaml`.

Legion still starts with `role_prompt_files` in `legion.yaml` and logs one warning per start.
Legion ignores the setting's value and opens none of the files it lists.
If the rest of the configuration passes, `legion config check --config legion.yaml`
prints the warning after `Config OK` and exits successfully.
Remove `role_prompt_files` from the file you pass to `legion start --config` (`./legion.yaml` by default).

To keep reviewer instructions, put them in the Markdown file `.legion/roles/reviewer.md` on the default branch
of the repository listed for the issue in Dispatch, Legion's issue tracker.
For `planner`, `implementer` or `tester`, use that role's name instead of `reviewer`.
By default, the file adds to Legion's instructions when a new agent starts.
The default keeps all of Legion's text for the role.
`mode: replace` replaces the built-in role's own prompt files in full. The daemon does not select sections by heading.
The [retained prompt parts](#rebuilt-role-resources) depend on the role.
To use `mode: replace`, put these lines at the top of the file:

```yaml
---
mode: replace
---
```

In either case, the file takes priority except for how the agent receives tasks, reports results and uses `legion` commands.
See the [repository guide](site/src/content/docs/legion/repository-guides.md#a-file-for-each-of-legions-roles).

For a testing role called `prober` on one issue, edit that issue's `plan.md` in Dispatch.
Copy the block below and replace the sample sentence with the test instructions.

```markdown
:::plan_role{#prober type="testing"}
Test each parser that the change modifies.
:::
```

Add `prober` to `steps` in the task's opening line. For example,
`:::plan_task{#a steps="implementer prober"}` runs `prober` in task `a` after the agent that writes the change.
Keep existing steps such as `tester`.
Have the issue's architect (the Legion agent that owns it) run `register_plan` on the revised plan.
See the [issue plan guide](site/src/content/docs/legion/concepts.md#the-plan-of-an-issue).

A role beyond Legion's own comes from an issue's plan: a `plan_role` block names the role, its type and, where it names one, its model, and the block's text is the role's prompt ([Concepts](site/src/content/docs/legion/concepts.md), "The plan of an issue").
It also comes from a role file of the issue's repository (below).
A role's name is a word of `a-z`, `0-9` and `-` that starts with a letter, at most 32 characters.
A plan cannot reuse a Legion role name or a reserved name such as `sub-owner` or `acceptance`.
A repository's role file, `.legion/roles/<role>.md`, adds to or replaces the text of one of Legion's roles in that repository's work ("Rebuilt role resources", above).

A role file for a name none of Legion's defines a role of its own, which a step of the plan of an issue in that repository may name.
Its YAML front matter names the role's `type`, any word of the role grammar, and may name its `model`, which must be one `models` lists; the text after the front matter is the role's prompt, and a file with none defines no role. A file holds at most 64 KiB.
A file with `mode` in its front matter defines no role: `mode` applies to overrides of built-in roles.
`register_plan` reads such a file for each role a step of the plan names that neither Legion nor the plan defines, from the issue's repository, every file of one give at one commit of its default branch, after it judged the plan's own causes: it lists `.legion/roles` once at that commit and reads only the files the listing holds, so a name with no file costs no read and a listed file over 64 KiB is refused unread. A symlink listed there is read as a file, and where GitHub lists 1,000 entries, the most it lists of a directory, a name the listing lacks is read directly.
Legion records the role with that plan version, so later readers take it as a role of the plan.
A later version keeps that definition while the plan in force still holds the role from a file.
To change the role's model, define the same role in a `plan_role` block in the new version, subject to the same restrictions as any role change on a running task.
A file that defines no role, such as one of more than 64 KiB, one that is not UTF-8 text or holds a NUL byte, or one with no front matter, no type, an empty type, a type outside the role grammar or no prompt, refuses the plan with `409 PLAN_REFUSED`, naming the file, the commit and what is wrong, beside the plan's other reasons in one answer.
A read that fails is answered `502 REPOSITORY_READ_FAILED`, naming the file.
A retry can reuse a file kept at the branch head that the daemon resolved for the registration.
If the daemon cannot resolve the head or read the file at that commit, the registration fails.
A step that names a role neither Legion, the plan nor a role file of the repository defines refuses the plan, naming the step and the role.
An owner's launch tells it, beside Legion's five step roles, each role the role files of its issue's repository define at the commit its default branch stands at, `<name> (<type>)` and ` with the model <model>` where the file names one, where it names no model or one the deployment lists; a file that defines no role is left out and logged, and a read that fails tells it none and is logged, since `register_plan` reads each file a plan names anyway.

`role_types` lists additional type labels in the deployment's settings. It does not limit the types a plan block or repository role file can name: any label that follows the role grammar is valid.
`worker_backends` and `role_config_files` take Legion's issue roles and the controller, and a hook's `roles` takes the planner, the implementer, the tester, the reviewer and the merger.
The project's `default_steps` and the operator's `legion claims spawn` take Legion's roles, never a role an issue's plan or a repository's file defines; a default step of another role is refused as none of the roles of Legion's a project's default steps may name.

A step of a role an issue's plan defines runs at the phase `step`, at the place the task's steps give it.
It writes no handoff record: it reports its step with `handoff_complete`, the verdict `pass` or `fail` and the commit its workspace stands on, and a fail may name `return_to`, the place of an earlier step of its task.
Such a role runs on Oh My Pi unless `acp_roles` names the built-in role of its type.
The daemon puts `roles/pod.md` first and `roles/common.md` last, with the role's own text from its block or file between them.
For `planning`, `implementation`, `testing` and `review`, the daemon puts the corresponding built-in instructions just before the role's own text.
These instructions apply within the role's existing authority.
The rest of the prompt follows as for Legion's roles: the sentence that says which claim it is, the deployment's `instructions` and each drawn arm's (below, "A role's system prompt is a file").
Where the role names a `model`, which must be one `models` lists, its agent runs that model (`--model <model>`); without one, such a role on Oh My Pi runs its `default` model role (`--model @default`).
The role acts on GitHub as the implement App where its type is `implementation`, and as the review App for another type or none.
Under `runtime: kubernetes` an issue pod is built with a launcher and a role Secret for each agent of the issue's plan in force whose name none of Legion's roles has, the agent of a role the plan defines among them.
The pod also has sixteen free places, each with a launcher and a role Secret of its own.
An agent that the plan names only after the pod was built starts in one of them, and its claim then has the name of the place, such as `place-1`.
An issue pod from a release before the free places runs such an agent once the pod's update round replaces the pod.
The round opens when the agent has to start, not when the plan names it.
Until then a start of the agent waits on its row, and a launch the supervisor makes itself, such as a retry, waits too: it is refused with a wait that names the pod, is charged nothing, and is tried again every minute.
Where a claim of the issue records the pod, either wait opens the pod's update round, which asks each role in the pod to push first and then replaces the pod without a read of its workspace.
Where no claim records the pod, no round opens, and no idle time ends the pod; the start waits until the pod ends.

## Phase workers on Claude Code

`worker_backends` in `legion.yaml` runs a role on another agent harness than Oh My Pi:

```yaml
worker_backends:
  implementer: claude
```

Each key is one of Legion's issue roles (`architect`, `planner`, `implementer`, `tester`, `reviewer`, `merger`) or `controller`.
A role left out runs on Oh My Pi, and so does a controller that a person starts.
Each value is `omp`, `claude`, or `codex`.
Claude Code runs the phase workers under either runtime, and the architect and the controller where `acp_roles` names them.
Its Kubernetes worker image carries the claude-envoy plugin and the pin from which the pod installs and verifies Claude Code at launch.
Codex runs the implementer, and each role that `acp_roles` names, under either runtime.
The loader refuses a role on a harness that cannot run it and names both.

For a Claude Code role the pane's shim runs `legion claude-bridge -- claude -p --input-format stream-json
--output-format stream-json --verbose --replay-user-messages --thinking-display summarized
--permission-mode bypassPermissions --system-prompt-snapshot off --strict-mcp-config …`.
With `--replay-user-messages` Claude Code re-emits each user message it takes,
and the bridge acknowledges an Envoy delivery only after that echo.
The bridge's `LEGION_CLAUDE_INBOX` socket also exposes a watch of the running turn and a stop for the turn that watch named.
Clients can use those lines when `LEGION_CLAUDE_INBOX_STOP` equals `LEGION_CLAUDE_INBOX`.
A stop can withdraw a person's message that was waiting when the stop arrived; it keeps later messages, queued agent deliveries and phase notices.
The stop does not restart Claude Code or replace its session.
With `--thinking-display summarized` it writes the text of its thinking rather than a thinking block with none,
so a worker's thinking reaches the pane and Dispatch's Agents page.
The claim's own Claude Code directory, `<state_dir>/claude/<claim token>`, is the pane's
`CLAUDE_CONFIG_DIR`: it holds the transcript, the MCP configuration the daemon writes (one server,
`legion`, running claude-envoy's `dist/envoy-channel.js` on bun) and that server's phase-reminder
state file, one per session,
and it outlives every launch of the claim. A fresh launch passes `--session-id <new id>` and seeds the transcript.
A relaunch passes `--resume <id>`, read from the transcript the claim registered, so a killed pane comes back as the same Claude Code session.
The bridge holds prompts and deliveries on resume until Claude Code answers `initialize` or the 30-second wait expires.
If a role switches between Oh My Pi and Claude Code, the next launch starts a fresh session.
The same applies when Claude Code would resume a session from another role, because its conversation is the other role's work.
Legion leaves the old transcript in place and sends one `session-forgotten` notice to the issue's architect.

tmux's boot resolves three things from the daemon's environment, and `legion config check`
makes the same refusals:

- `LEGION_CLAUDE_PATH`, the `claude` executable, else the first `claude` on `PATH`.
  Legion does not check its version: it must be 2.1.257 or later, because an earlier one refuses
  `--system-prompt-snapshot` and exits with `error: unknown option`;
- `LEGION_BUN_PATH`, the `bun` the MCP server runs on, else the first `bun` on `PATH`;
- `LEGION_CLAUDE_PLUGIN_DIR`, the absolute path of a built `packages/claude-envoy`: it must hold
  `dist/envoy-channel.js` and each role's generated plugins, Legion's and one for each pinned
  community package, at `legion/roles/<role>/<plugin>/.claude-plugin/plugin.json`
  for `<plugin>` `legion`, `superpowers` and `compound-engineering`.
  Each role loads its own three.
  No checkout holds either: nothing commits them. An operator gets a copy two ways. Unpack the
  published package — `npm pack @sjawhar/claude-envoy` and `tar xzf` it, whose `package/`
  directory is the plugin, built from the commit that release was cut at — or, to run a tree that
  has not been released yet, build one with `bun scripts/build.ts --out <dir>` in that package,
  into a directory outside the checkout, and point `LEGION_CLAUDE_PLUGIN_DIR` at `<dir>`. The
  build leaves the checkout's tracked files as they are, so its next `git pull` fast-forwards.

A missing one refuses the boot, naming every gap in one line. The three are tmux's alone: a pod
resolves nothing. Its bun and its claude-envoy root are the worker image's, at fixed paths
(`/usr/local/bin/bun`, `/opt/legion/claude-envoy`), which the runtime treats as image-owned so no
operator mount can hide them. Its `claude` is not the image's: the image carries Claude Code's pin,
`/opt/legion/claude-code`, and no Claude Code, since its licence grants no redistribution and the
image is public, so the pod's start script installs the pinned release at every launch into the
generation's own directory on the issue's volume, holds it to the lockfile's integrity and the
pinned version, and fails the launch, loudly, when the fetch fails or does not verify. The launch
shapes both runtimes build from those paths — the agent command, the session id and transcript
rules, the MCP document and Claude Code's own variables — are one package,
`packages/daemon/internal/claudelaunch`.

The deployment supplies Claude Code's model route.
Set `model_key_command` to a shell command that prints the current model gateway credential, for example `cat /path/to/key`.
The file or program it names must be available inside the role.
Legion checks the command at launch and resume, and Claude Code runs it again after its cached credential expires.
The cached credential expires after five minutes by default.
Legion supplies the helper and uses the host's destination, proxy and TLS trust for model requests.
For a role in `acp_roles`, the agent's launcher supplies it: it checks the command as the role, and never holds the credential itself.
In a pod that check runs before `runtime.kubernetes.setup` and in a home without the role's own files, so for such a role the command must work without a file that the setup makes or that the role wrote into its home.
The role and repository keep their other settings and hooks.
Put `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env` or `runtime.tmux.pane_env`.
Leave `ANTHROPIC_AUTH_TOKEN` unset in the role's environment when using `model_key_command`: Legion does not remove one that the deployment supplies.

For an environment key, name `ANTHROPIC_API_KEY` in `provider_keys`.
Where `ANTHROPIC_API_KEY` is in the role's environment, Legion sets `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1` for Claude Code.
Claude Code then takes its model address, its proxy and its key from that environment and from no settings file, so the repository's `.claude/settings.json` and `.claude/settings.local.json` cannot send a role's model calls to another address.
It also ignores the variables of a settings file that it counts to a model route, a proxy, certificates, or git's TLS, proxy or configuration (such as `GIT_SSL_CAINFO` and `GIT_CONFIG_GLOBAL`), `AWS_REGION` and `GOOGLE_CLOUD_PROJECT` among them: put one that a role needs in the role's environment.
The same holds for the role's own `settings.json`; the hooks of both still load.
Claude Code leaves its model credentials out of the environment of the commands, hooks and MCP servers it runs, so a test that expects `ANTHROPIC_API_KEY` there does not find it, and a `claude` that the role starts itself is not signed in.
This does not keep the key from the repository's code, which runs as the role and can read what the role can.
A role can supply its own route with `apiKeyHelper` or `ANTHROPIC_AUTH_TOKEN` when the deployment leaves both `model_key_command` and `ANTHROPIC_API_KEY` unset.
`ANTHROPIC_API_KEY` takes precedence when both it and `model_key_command` are configured.

Every Claude bridge launch defaults `CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH` to `65536` so Claude Code can include long Model Context Protocol (MCP) tool descriptions.
A value supplied in the role's environment takes precedence.

A Claude Code launch on a route that Legion holds reports its issue to the model gateway.
On the route of `model_key_command` and on the route of `ANTHROPIC_API_KEY`, also for a role that the pod's launcher runs itself, Legion adds the line `x-litellm-tags: legion-project:<project>,legion-issue:<issue>` to `ANTHROPIC_CUSTOM_HEADERS` in Claude Code's environment when the role's `LEGION_ISSUE` is an issue key.
On these two routes Claude Code reads that variable from its environment and from no settings file, so the repository's settings and the role's own settings cannot change or remove the line.
Legion removes each `x-litellm-tags` line that the role's environment brings, in any letter case, and keeps the role's other lines, so a call on these two routes reports one issue, or none when `LEGION_ISSUE` is not an issue key.
On a role's own route (its `apiKeyHelper` or `ANTHROPIC_AUTH_TOKEN`) Legion adds no line: the role's settings choose where those calls go, and the launch's issue does not go there. Legion does not hold that route, so the role's or the repository's settings can still set an `x-litellm-tags` header there.
On the `ANTHROPIC_API_KEY` route, Claude Code leaves `ANTHROPIC_CUSTOM_HEADERS` out of the environment of its tool shells, as it leaves out its model credentials.
On the `model_key_command` route its tool shells inherit the variable with the line, so an Anthropic SDK client that a role starts in one of them sends the launch's tag. On a role's own route they inherit the role's other lines and no `x-litellm-tags` line.
The gateway writes the tags into the call's spend row, unless the call's body holds its own `tags` list.

### How a harness plugs in

Every harness runs behind `legion worker-shim`, which speaks Oh My Pi's RPC frames to it
(`legion claude-bridge` translates them for Claude Code), so the worker stream and supervision do
not know which harness a process runs. A harness is four pieces in the daemon:

- its row in `runtime.Backends`: the roles it runs, the runtimes that launch it, the daemon prompt
  part its launches are told after their role's parts (Claude Code's is
  `internal/prompts/roles/claude-mechanics.md`);
- a `Launcher` in `internal/runtime/tmux`: the command the shim runs, the extra `-e` pairs of its
  pane, and the marker its pane's command line holds;
- a boot resolver in `internal/daemon/launchers.go`, which finds what its launch needs on the host;
- the Kubernetes runtime's own branch in `internal/runtime/sandbox`, which builds the same launch
  from the worker image's paths instead: the pod's agent command, the files its launcher writes,
  the variables its start command tells the role, and the rule for the session a replacement pod
  resumes.

Boot resolves a launch for each harness `worker_backends` uses (`legion config check` makes
the same refusals), and the tmux runtime refuses a launch on a harness it has no launcher for. A
pane is its recorded process only while its root process's command line, `sh -c` on the whole pane
command, holds a configured harness's marker: `omp`, ` claude-bridge -- `, or ` codex-bridge -- `.
A daemon with no `worker_backends` uses the Oh My Pi launcher.

## Implementer on Codex

Set `worker_backends.implementer: codex` to select Codex for every implementer in a project.
For a limited Kubernetes activation, keep the default Oh My Pi implementer and list fresh issue keys in the daemon's configuration.

```yaml
codex_issues: [EXAMPLE-42]
```

On a listed issue, the built-in implementer uses Codex. Other roles use their configured backends.
Configure the issue before its first Legion admission and give it a microVM placement.
Legion retains that issue's disk from the first role launch, including in a repository that otherwise uses virtual workspaces.
An issue explicitly named under `virtual.issues` cannot also be listed in `codex_issues`.
Other issues use their existing volume configuration.
Keep the key in `codex_issues` for the life of an admitted selected issue.
Removing it blocks future launches and pod replacements until you restore the key.
If Legion admitted the issue without the key, adding it later blocks launches and pod replacements until you remove it.
A release before `codex_issues` refuses the key, and pinning one can delete a selected issue's volume.
Issue and repository authors cannot select this setting. Existing Oh My Pi role overlays still apply to Oh My Pi roles.

Set `LEGION_CODEX_BASE_URL` to the Responses gateway's base URL, including `/v1` when the gateway uses it, and set `LEGION_CODEX_MODEL` to a model it serves.
To tag the gateway's calls, set `LEGION_CODEX_TAGS_COMMAND` to a shell command. Each Codex launch runs it once, in the launch's own environment (`LEGION_ISSUE`, `LEGION_ROLE`, `LEGION_TREE` and `OTEL_RESOURCE_ATTRIBUTES` among it), and Codex sends what it prints as the `x-litellm-tags` header of every Responses request, a fresh launch's and a resume's alike.
A command that fails or prints a control character stops the launch; one that prints nothing, such as `true`, sends no header.
Without the command, or with it set to an empty value, each Codex launch sends `legion-project:<PROJECT>,legion-issue:<KEY>` of its `LEGION_ISSUE`, as Claude Code does on the routes that Legion holds, and no header where `LEGION_ISSUE` is not one issue key, such as a controller's. The runtime alone sets `LEGION_CODEX_TAGS`, which holds the header's value.
The role's configured model takes precedence. `openai/gpt-6.2:xhigh` selects `gpt-6.2` with `xhigh` reasoning effort.
The Codex launcher refuses a different provider prefix or unknown effort.
The Kubernetes worker requires a dedicated projected gateway volume mounted at `/var/run/operator`, with its rotating credential at `token`.
Enable `dispatch_token_broker: true` and configure the role pod's broker exchange identity. The Codex role launch checks that the running pod holds both projections.
Its native provider reloads the token on refresh and after a gateway authentication refusal.

On tmux, the daemon resolves the native CLI through `LEGION_CODEX_PATH` or `PATH`.
Set the tmux pane's `LEGION_CODEX_TOKEN_FILE` to the absolute path of its gateway credential file.
Enable `dispatch_token_broker: true` so the worker can trade credentials under the thread it registers. See [What a pane's Dispatch credential is](#what-a-panes-dispatch-credential-is).
A broker-only tmux daemon configured with Codex and Oh My Pi writes no shared Dispatch token file. Panes that share a Unix account can still read any old copies that account can access.
The daemon resolves the Codex Envoy package through `LEGION_CODEX_PLUGIN_DIR` and the Legion role server under `LEGION_CLAUDE_PLUGIN_DIR`.
A replacement pane resumes the exact native thread recorded by the daemon.
Where `acp_roles` names a role on Codex under tmux, the launcher in the role's pane runs Codex itself over the Agent Client Protocol, with `codex-acp`, as the launcher of a pod does.
Each of Legion's roles can run Codex this way, not only the implementer.
The daemon's machine then needs `codex`, `codex-acp` and `activate-role`, on `PATH` or named by `LEGION_CODEX_PATH`, `LEGION_CODEX_ACP_PATH` and `LEGION_ACTIVATE_ROLE_PATH`, and the skills of each role at `/opt/legion/role-files`.
The worker image of the daemon's release has them: `codex-acp` is `/opt/legion/codex-acp/node_modules/.bin/codex-acp` there, with the change that Legion makes in it, and it needs `node` on the `PATH` of the panes.
An adapter without that change does not keep the launcher's message IDs, and the launcher then refuses the start.
The daemon asks for neither `LEGION_CODEX_PLUGIN_DIR` nor `LEGION_CLAUDE_PLUGIN_DIR` for such a role.
Codex reads the key of the model gateway from `LEGION_CODEX_TOKEN_FILE`, and its home is `agents/<claim>/codex` in the daemon's `state_dir`, so each start links the skills of the role into a directory of that claim alone.
Codex also loads the skills in `.agents/skills` of the home of the panes' user.
Under `dispatch_token_broker` with a secrets broker, the pane signs in with the key of its launch, as every launcher pane does (above), and the daemon registers the conversation that the launcher opened; without one, the agent and the launcher present the token of `dispatch_token_file`.
Messages, and the notice that a task waits, reach such a role only through Envoy's own program beside it, so its pane needs all that [the next section](#a-role-on-oh-my-pi-run-by-the-pods-launcher) names for that program.
Without one of these the daemon does not start the role, and the failure of its claim names them.
A conversation that the daemon's own bridge to Codex began does not move: the role starts a new one and is told so.
Kubernetes loads the CLI and both plugin entries from the worker image and requires a non-virtual microVM issue pod with a kept volume.
An automatic restart never replaces a recorded native thread with a new one. When the prior process has stopped, Legion can resume an exact, saved thread from an interrupted registration or retry an empty launch home.
An explicit fresh-session operation opens a new thread after the previous native process stops.
Nobody can approve a tool call in a worker, so Codex refuses each call that needs an approval, and Legion approves the tools of the worker's role in advance.
The worker's own thread may call `legion`, `dispatch`, `envoy_send`, `envoy_publish`, `envoy_subscribe`, `envoy_unsubscribe`, `envoy_list`, `envoy_inbox`, `envoy_sessions`, `envoy_role_get` and `envoy_whoami`.
The plugin refuses the Envoy tools to a child thread that the worker delegates to.
Legion approves neither `envoy_role_set`, since the plugin claims the worker's role, nor `slack_post`, so Codex refuses both.
Legion reports the number of model calls for Codex steps as unknown because the native protocol does not identify each gateway call and its model.

## A role on Oh My Pi, run by the pod's launcher

`acp_roles` takes `architect`, `planner`, `implementer`, `tester`, `reviewer`, `merger` and `controller`, one of them or several.
Where such a role runs on Oh My Pi, the launcher in the pod, or in the role's tmux pane, runs Oh My Pi itself over the Agent Client Protocol (`omp acp`), and the role reads its task with `dispatch task start`.
The controller has no task and gets its first words as a message.
Where `acp_roles` names `implementer`, `codex_issues` must be empty.
The model, the provider keys, both extensions and the settings files are those of any other Oh My Pi role: `PI_CONFIG_FILES` names the operator's files, then those that `role_config_files` gives the role, then the `config_files` of the project's `memory`.
In a pod whose launcher does not run Oh My Pi, the role runs through the worker shim, as without `acp_roles`, and it moves with its first start in a newer pod.
Oh My Pi must say that it keeps the launcher's message IDs. An older one does not, and the launcher then refuses the start.
Oh My Pi keeps the conversation in the session database (`session_store`), as it does without `acp_roles`, so a new pod goes on with it, and so does a role whose conversation began before you set `acp_roles`.
Under tmux, without a session database, Oh My Pi keeps the conversation in its files in the home of the panes' user, and the role goes on with the one that it had in the worker shim.
Under tmux with `dispatch_token_broker`, the agent and its launcher trade at the secrets broker for a token of the agent's own conversation ([What a pane's Dispatch credential is](#what-a-panes-dispatch-credential-is)); a pane that opened without a key of its own presents the token of `dispatch_token_file`, so the daemon still refuses `acp_roles` under tmux without that file.
Under tmux, the daemon's machine needs `activate-role`, on `PATH` or named by `LEGION_ACTIVATE_ROLE_PATH`, and the skills of each role at `/opt/legion/role-files`.
The worker image of the daemon's release has both: the program is `/opt/legion/bin/activate-role`.
Without the program the daemon refuses to start, and without the skills the role does not start.
The roles of one machine share the home of the panes' user, so each start links the skills of the role into `agents/<claim>/legion/skills` in the daemon's `state_dir`, and Oh My Pi loads the skills and the task agents in that `legion` directory beside those of the home.
A skill of the role stands in for a skill of the same name in the home.
Under tmux, the launcher of an Oh My Pi, Claude Code or Codex role runs Envoy's own program (`envoy-agent`) beside the agent, as a pod's launcher does, where all of these hold:

- The pane has its agent's own login at the secrets broker: the panes' environment sets `AGENT_SECRETS_URL`, the broker's address, and the pane gets `AGENT_SECRETS_MACHINE_IDENTITY=pane` with a registrar (`AGENT_SECRETS_PANE_REGISTRAR`).

- The panes' environment sets `ENVOY_URL`, Envoy's address, `ENVOY_NATS_URL`, the hub's address, and `NATS_AUTH: broker`, and it sets no `ENVOY_NATIVE_NATS_URL`.

- An executable `envoy-agent` stands beside the `legion` binary that runs the launcher; where `legion` is a symbolic link, beside the file that it links to.

- For Claude Code, the commands `envoy` and `dispatch` stand beside it too.

Then `envoy-agent` registers the agent's session, holds its role, delivers its messages, also those sent while the daemon is down, and serves its live view in Dispatch.
Oh My Pi's Envoy plugin gets `ENVOY_INBOUND=off`.
Claude Code gets no plugin of Envoy's (`claude-envoy`): no plugin directory and no `legion` tool server, as in a pod.
It sends with the commands `envoy` and `dispatch`, and the launcher adds their directory at the end of the agent's `PATH` where `PATH` does not hold it.
Its skills for Dispatch and Envoy then come from the role files that `activate-role` installs, as in a pod, so take the role files from the worker image of the same release.
Where one of them is missing, the plugin of Oh My Pi or Claude Code takes the messages as before, a role on Codex does not start, and the launcher's log says why when the program is not beside `legion`.
The release archive holds neither `envoy-agent` nor the `envoy` command that its messages tell the agent to answer with: put both beside `legion`, from the worker image (`/opt/legion/bin/`) of the same release or from `go build` in `packages/envoy` (`./cmd/envoy-agent` and `./cmd/envoy`).
For Claude Code, put `dispatch` beside them too, from the same image or from `./cmd/dispatch` there.
The program joins the agent on a socket in the launcher's own private directory.
The agent runs as the same user as its launcher, so no directory hides that socket from it, and whatever joins it can act for any person.
So the launcher lets join only a process that it started itself beside the agent: it asks the kernel for the process of each connection (`SO_PEERCRED` on Linux, `LOCAL_PEERPID` on macOS), compares the start of that process with the start it saw when it started the program, and closes any other connection at once, the agent's own included.
The launcher logs a refused connection at most once a minute, with the number refused since its last line.
That check has one limit: a process of the same user can still trace or replace `envoy-agent`, as it can each process of the launcher's.
A pod removes that with the roles' own user and namespaces; a pane has neither.
When the daemon stops the role, Oh My Pi gets up to 12 seconds, and never more than `worker_stop_timeout_seconds`, to save what it has not saved yet.
Where neither the database nor, under tmux, a file has the conversation, the role does not start, the next starts are refused, and the claim fails.
The claim keeps the ID of the conversation, and its failure names it.
Legion never replaces the conversation on its own: only `legion claims retry --claim <claim> --fresh-session` starts the role in a new one.
Under tmux there is one exception, as in the worker shim: where the file of a conversation from the worker shim is gone, the role starts in a new one.

## No limit on a session's GitHub REST calls

`legion gh` keeps no REST budget for an agent session ([What a pane's `gh`, `git` and `jj` are](#what-a-panes-gh-git-and-jj-are) says why), so `github_session_rest_budget` in `legion.yaml` changes nothing: the loader accepts it with any value and adds one warning, which the daemon logs at boot and `legion config check` prints after its OK line.
The next release refuses it as an unknown key, so remove it from `legion.yaml`.
The daemon tells no role `LEGION_GH_SESSION_REST_BUDGET`.
A pod made by an earlier release that keeps such a budget (daemon API contract entry `20261205030037`) keeps that release's `legion gh` until the pod is made again, and that `legion gh` still refuses a session's REST calls past its limit.

## The `runtime.tmux` block

`runtime: tmux` (or no `runtime` key) gives every pane the daemon's own environment, less the
names Legion owns, plus what the runtime tells it.
So a pane reads the `ELAN_HOME`, the `XDG_CONFIG_HOME` and every other variable of the shell the
operator started the daemon from, and a name the daemon's environment must not hand a pane is
taken out of that environment rather than out of a pane's.
The mapping form adds the host's own needs:

```yaml
runtime:
  tmux:
    pane_env:                       # plain variables every pane gets, after the runtime's own
      ELAN_HOME: /opt/elan
      DISPATCH_PUBLIC_URL: https://dispatch.example.com
      LEDGER_DSN_FILE: /etc/ledger/dsn   # a _FILE pointer names a file and is allowed
    pi_config_files:                # Oh My Pi overlays, in order, in every pane's PI_CONFIG_FILES
      - /etc/legion-operator/overlay.yml
    take_over: kubernetes           # only while moving a project onto tmux (below)
provider_keys:
  ANTHROPIC_API_KEY: file:/etc/legion/providers/ANTHROPIC_API_KEY
  OPENAI_API_KEY: OPENAI_API_KEY_PROD    # a secretsd key, as before
```

Every variable the runtime sets on a pane, sets to the empty value, or keeps the daemon's own
out of, with the reason Legion needs it.
A name in no row of this table is the pane's as the daemon holds it.

| Variable | The runtime | Why |
| --- | --- | --- |
| `PATH` | sets | The launcher directory first, so the pane's `gh`, `git` and `jj` are the wrappers the daemon writes there, then the operator's own `PATH` (`pane_env`'s, else the daemon's), exported by the pane's own command. |
| `LEGION_TREE` | sets | The tree the pane's issue belongs to. |
| `LEGION_ISSUE` | sets | The issue the pane serves. |
| `LEGION_ISSUE_TRAILER` | sets | The issue key the pane's jj stamps into its commits, where `projects.<KEY>.commit_issue_trailer_repos` names the repository it works. |
| `LEGION_ROLE` | sets | The role the pane runs. |
| `LEGION_ROLE_PROFILE` | sets | `rebuilt` on every launch: the role catalog the daemon records for that launch, so a Claude Code claim whose recorded transcript ran another catalog starts a fresh session. |
| `LEGION_GENERATION` | sets | Which launch of the claim this pane is, so a process of an earlier one is told apart from this one. |
| `LEGION_PROJECT` | sets | The project whose claim the pane holds. |
| `LEGION_ROLE_TYPE` | sets | The type of a custom role in the issue's plan, including one defined by a repository role file, set only where a role of the plan has a type. The agent loads the built-in skill list for that type (`planning` the planner's, `implementation` the implementer's, `testing` the tester's, `review` the reviewer's); another type loads the implementer's Legion skills alone. |
| `LEGION_GENERATED_RETRO` | sets | `1` when Legion generated the retrospective. Oh My Pi uses it to give that worker `skill://legion-retro` without giving it to ordinary review workers. |
| `LEGION_DAEMON_URL` | sets | Where the pane's plugin calls this daemon. |
| `LEGION_STATE_DIR` | sets | The directory the pane writes its own files under: the daemon's state directory, or `<state_dir>/panes` under a pane user, which is the one of the two the pane user may write. |
| `LEGION_WORKSPACE` | sets | The pane's own jj workspace, the directory its agent works in. |
| `LEGION_BOOT_TOKEN_FILE` | sets | The file holding the claim's boot token, by which the pane's shim says hello on the worker stream. |
| `LEGION_GH_OWNERS_DIR` | sets | The root of the launch's gh bundle, one directory per GitHub owner. |
| `LEGION_GH_PATH` | sets | The real gh the pane's `legion gh` wrapper runs, resolved by the daemon so that no wrapper answers in its place. |
| `LEGION_LEAK_CHECKER_MANIFEST_SHA256` | sets | The deployment's leak-check manifest digest, which a pane's `legion gh` holds the installed check to. |
| `LEGION_CONTROLLER` | sets | `1` on the controller's own pane, which the plugin classifies the session by. |
| `GH_CONFIG_DIR` | sets | The bundle directory of the owner the launch's repository routes to, so the pane's gh acts as the role's App. |
| `GIT_TERMINAL_PROMPT` | sets | `0`: a git in a pane must fail rather than wait at a prompt for a credential, since nobody is there to answer it. |
| `ENVOY_URL` | sets | The Envoy address the pane's client dials. |
| `ENVOY_NATS_URL` | sets | The NATS address the pane's Envoy client dials. |
| `ENVOY_NATIVE_NATS_URL` | sets | The NATS address the pane's Envoy client dials when the Envoy listener puts its session on the native path; told only where the file names `native_nats_urls`. |
| `DISPATCH_URL` | sets | The deployment's Dispatch, where the pane's own Dispatch client talks; told only where the file names `dispatch_url`. |
| `DISPATCH_TOKEN_FILE` | sets | The file holding the shared Dispatch bearer `dispatch_token_file` names, `<state_dir>/secrets/dispatch-token`, which boot writes once; told only where the file names `dispatch_url`, and never to an Oh My Pi pane or a launcher pane under `dispatch_token_broker`, which trades for a token of its own session ([What a pane's Dispatch credential is](#what-a-panes-dispatch-credential-is)). |
| `DISPATCH_TOKEN_BROKER` | sets | `1` on an Oh My Pi pane or a launcher pane under `dispatch_token_broker`: the pane's `dispatch` reads no bearer and trades at the secrets broker for a token of its own session. |
| `AGENT_SECRETS_URL` | sets | On an Oh My Pi pane or a launcher pane under `dispatch_token_broker`, the secrets broker the daemon registers the pane's session at, as the daemon's own environment names it. |
| `AGENT_SECRETS_MACHINE_IDENTITY` | sets | `pane` on an Oh My Pi pane or a launcher pane under `dispatch_token_broker`: the pane trades only the registration its daemon wrote for its session and key, and holds nothing of the box's machine identity. |
| `AGENT_SECRETS_PANE_REGISTRAR` | sets | On the same pane, the machine identity under which the broker keeps the daemon's registrations, which the pane's trade names. |
| `AGENT_SECRETS_KEY_DIR` | sets | On the same pane, the directory whose `key.pem` the pane's trades prove: an Oh My Pi pane's own agent-secrets directory, `<state_dir>/secrets/<claim token>-agent_secrets`, and a launcher pane's `launch-<generation>` in it. |
| `ENVOY_TOKEN_FILE` | sets | The file holding the Envoy listener's bearer, which the pane's Envoy client presents, written for that launch alone; told only where the file names `envoy_token_file`. |
| `LEGION_GIT_BASE_URL` | sets | The deployment's git base URL, told only where the file names `git_base_url`: the pane's leak guard reads it beside `LEGION_GIT_ORIGIN_CA_FILE` to trust the origin's CA bundle for that base alone. |
| `LEGION_GIT_ORIGIN_CA_FILE` | sets | The file holding the git origin's CA bundle, written for that launch alone; told only where the file names `git_ca_file`, which the pane's leak guard trusts for `git_base_url` alone. |
| `NATS_NKEY_SEED_FILE` | sets | The file holding the pane NATS nkey seed, the NATS user the pane's Envoy client connects as, written for that launch alone; told only where `nats_nkey_seed_file`, or else the daemon's own `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`, names a seed. |
| `LEGION_ROLE_IDENTITIES` | sets | The git identity of each of the issue's roles, as one JSON object, from which the push step of `legion jj` sets the author of a commit it pushes, by the role the commit's first `Legion-Role` trailer names; the controller's pane has none. |
| `PI_CONFIG_FILES` | sets | The Oh My Pi overlays the pane loads, in order: on an Oh My Pi pane the daemon's own settings file, then `pi_config_files`, the pane's own role's, and each arm its unit was drawn into. A `PI_CONFIG_FILES` in an `.env` file, such as the checkout's or the operator's own `~/.env`, names no overlay: Oh My Pi reads it only where the list is empty. |
| `PI_SHELL_PREFIX` | sets | What the agent's bash tool runs before each of its commands, built by the runtime from the launcher directory: it turns `set -e`, `set -u` and `set -o pipefail` off and puts the launcher directory first on `PATH` again, since the agent's shell replays the `PATH` the operator's rc file left. |
| `PERSON_SIGNIN_TRADE` | sets | `off` on every pane: with no pane user, a pane inherits the operator's `HOME` and `XDG_STATE_HOME`, where a person's sign-in record lives, and would otherwise act in Dispatch as that person, and under a pane user, which gives a pane that user's `HOME` and none of the daemon's `XDG_*`, the runtime sets `off` all the same. |
| `PUBLIC_LEAK_CHECK` | sets | Where the machine's shared public leak check is, resolved by the daemon once per launch in its own environment, so every pane runs the check the daemon's machine holds and not whatever the operator's shell names. |
| `OTEL_RESOURCE_ATTRIBUTES` | sets | The operator's own attributes, the value `pane_env` gives it, which the runtime finishes with this launch's `legion.issue`, `legion.role`, `legion.repository` and `legion.arms`; a value in the daemon's own environment reaches no pane. |
| `CLAUDE_CONFIG_DIR` | sets | A Claude Code pane's own configuration directory under the state directory: its transcripts, its MCP configuration and its bridge state. |
| `CLAUDE_CODE_DISABLE_CRON` | sets | `1` on a Claude Code pane: a scheduled prompt would start a turn no task of the daemon's asked for. |
| `OMP_SESSION_EXCLUSIVE` | sets | `1` on a pane that resumes a recorded Oh My Pi session, which holds that Oh My Pi to the session it was told to resume. |
| `OMP_SESSION_STORAGE` | sets | `sql`, only on a pane of a runtime given a session database, so its Oh My Pi keeps its session as a row of that database, as a pod's does. This release's daemon gives the runtime none, whatever `session_store` says, so no pane is told it yet. |
| `OMP_SESSION_SQL_DSN_FILE` | sets | Only beside `OMP_SESSION_STORAGE`: the file holding the session database's URL, never the URL itself, which is a credential. No pane is told it yet, for the same reason. |
| `JJ_USER` | sets | The git identity the launch's role commits as, which jj reads over every configuration scope. |
| `JJ_EMAIL` | sets | The same identity's address for jj. |
| `GIT_AUTHOR_NAME` | sets | The same identity for a plain `git commit`'s author. |
| `GIT_AUTHOR_EMAIL` | sets | The same identity's address for a plain `git commit`'s author. |
| `GIT_COMMITTER_NAME` | sets | The same identity for a plain `git commit`'s committer. |
| `GIT_COMMITTER_EMAIL` | sets | The same identity's address for a plain `git commit`'s committer. |
| `LEGION_REVIEW_HEAD` | sets | On a reviewer's pane, the head of the issue's pull request the daemon records, the commit the reviewer reads in the issue's shared workspace; empty where the daemon records no head. |
| `LEGION_REVIEW_BASE` | sets | The exact base commit observed for the recorded pull request head, when known. |
| `LEGION_REVIEW_BASE_REF` | sets | The recorded pull request's base branch name. It does not supply a base commit. |
| `LEGION_REVIEW_GIT` | sets | On a reviewer's pane, the compiled git the daemon put the two commits into the shared object store with, which the optional `legion review-read` runs; empty where the daemon records no head. |
| `LEGION_REVIEW_FETCH_REPOSITORY` | sets | The repository the worker uses for on-demand review fetches when a deployment Git origin is absent. It can differ from the repository named in the issue after a rename. |
| `LEGION_STALL_ARCHITECT_AFTER` | sets | How many delivered reminders in a row change nothing before the pane's plugin tells the architect; told only where the daemon's own environment holds it. |
| `LEGION_STALL_CALL_BOUND_MS` | sets | The native per-call deadline for a claimed Oh My Pi controller. The daemon forwards it when set in its environment. |
| `LEGION_STALL_CALL_GRACE_MS` | sets | Forwarded when set in the daemon environment. |
| `LEGION_STALL_REMINDER_MS` | sets | How long after a settle that earned a reminder the pane's plugin delivers it; told only where the daemon's own environment holds it. |
| `LEGION_STALL_RESUME_MS` | sets | How long after a resume the pane's plugin waits before it asks the daemon whether the claim owes work; told only where the daemon's own environment holds it. |
| `LEGION_STALL_STEP_MS` | sets | Forwarded when set in the daemon environment. |
| `HOME` | sets | Under a pane user, that user's home, where the pane keeps its Oh My Pi profile and sessions: the daemon's own home is the daemon user's, which the pane user cannot write. |
| `USER` | sets | Under a pane user, that user's name: the pane's processes run as that account, and the daemon's own name would tell them they run as the daemon's user. |
| `LOGNAME` | sets | Under a pane user, the same name, for a program that reads `LOGNAME` rather than `USER`. |
| `SUDO_*` | sets | Under a pane user, the `sudo` that the pane's own command runs to become that user sets these, not Legion: sudo 1.9.16p2, Debian 13's, sets `SUDO_COMMAND`, `SUDO_USER`, `SUDO_UID`, `SUDO_GID` and `SUDO_HOME`, and a later sudo may set more, such as `SUDO_TTY`. |
| `GH_TOKEN` | empties | A token in the daemon's own environment would outrank the bundle's `hosts.yml`, and the pane's gh would act as whoever that token is. |
| `GITHUB_TOKEN` | empties | The same, for gh's other token variable. |
| `GH_HOST` | empties | A host in the daemon's own environment would send the pane's gh to another GitHub than the bundle's files name. |
| a credential-shaped name | removes | A name ending `_TOKEN`, `_KEY`, `_SECRET`, `_SEED`, `_PASSWORD`, `_PAT`, `_GRANT` or `_CREDENTIALS`, or holding `PRIVATE_KEY`, and the `_FILE` pointer of such a name: the operator's own credentials are not the pane's, and a provider key exported in the daemon's shell must reach Oh My Pi as `provider_keys` and not by inheritance. |
| a value holding a URL with a password | removes | A value holding a URL with a password anywhere in it, whatever its name: a password in its userinfo (`scheme://user:password@…`, wherever libpq, pgx or Go's `net/url` end the userinfo), or a `password` or `sslpassword` query parameter libpq and pgx read (`scheme://host/db?password=…`, after the `?` or an `&`); each `scheme://` in the value starts a URL that runs to the value's end, and the daemon's database URL is one either way, as is a NATS URL with credentials. The secrets broker's airlock proxy is no exception: `HTTPS_PROXY`, `https_proxy`, `HTTP_PROXY` or `http_proxy` naming it carries the grant as its password, and tmux's command line would show it to every process of the host. The proxy username is `agent-secrets` or includes caller fields as `agent-secrets+<session>+<machine>+<invocation>`, as `agent-secrets NAME -- command` sets it. The daemon writes each such variable to the provider-env directory beside the provider keys, and every pane's shim exports it into its agent's environment alone, so the agent's git and gh still send their placeholder through the airlock; GitHub answers the placeholder 401 anywhere else. `pane_env` refuses it as any other such value. Where the daemon's environment holds that proxy, every pane gets the host of its `ANTHROPIC_BASE_URL` (`pane_env`'s, else the daemon's) added to `NO_PROXY` and `no_proxy`, since the airlock opens no tunnel to a model endpoint its grant does not name. |
| `LEGION_*` | removes | Every name Legion sets itself, the daemon's own settings among them: an inherited one would tell a pane it is another claim, or point it at another deployment's state. |
| `PGHOST` | removes | The database host the daemon's connection reads; a pane that inherited the `PG*` set would reach the deployment's database as the daemon does. |
| `PGPORT` | removes | The database port of that connection. |
| `PGDATABASE` | removes | The database name of that connection. |
| `PGUSER` | removes | The login that connection authenticates as. |
| `PGPASSWORD` | removes | That login's password. |
| `PGPASSFILE` | removes | The file that connection reads the password from. |
| `PGAPPNAME` | removes | The `application_name` that connection reports. |
| `PGCONNECT_TIMEOUT` | removes | How long that connection may take to open. |
| `PGSSLMODE` | removes | Whether that connection requires TLS. |
| `PGSSLKEY` | removes | The client key that connection authenticates with. |
| `PGSSLCERT` | removes | The client certificate that connection sends. |
| `PGSSLCERTMODE` | removes | Whether that connection sends a client certificate at all. |
| `PGSSLSNI` | removes | Whether that connection sends the host name in SNI. |
| `PGSSLROOTCERT` | removes | The authority that connection checks the server against. |
| `PGSSLPASSWORD` | removes | The passphrase of that connection's client key. |
| `PGSSLNEGOTIATION` | removes | How that connection negotiates TLS. |
| `PGTARGETSESSIONATTRS` | removes | Which server of a list that connection accepts. |
| `PGSERVICE` | removes | The service entry that connection takes its settings from. |
| `PGSERVICEFILE` | removes | The file holding that service entry. |
| `PGTZ` | removes | The time zone that connection sets on its session. |
| `PGOPTIONS` | removes | The command-line options that connection sends the server. |
| `PGMINPROTOCOLVERSION` | removes | The lowest protocol version that connection accepts. |
| `PGMAXPROTOCOLVERSION` | removes | The highest protocol version that connection asks for. |
| `PGCHANNELBINDING` | removes | Whether that connection requires channel binding. |
| `PGREQUIREAUTH` | removes | Which authentication methods that connection accepts. |
| `OMP_CONFIG_ROOT` | removes | Where Oh My Pi keeps its configuration root, under which a file session lives: the runtime places a pane's sessions, and a resume must find the session where the agent left it. |
| `PI_CONFIG_DIR` | removes | The same, for the agent's configuration directory. |
| `PI_CODING_AGENT_DIR` | removes | The same, for the agent directory a file session lives under. |
| `OMP_SESSION_STORAGE` | removes | Which store Oh My Pi keeps the session in. |
| `OMP_SESSION_SQL_DSN` | removes | The session database's URL, which is also a credential. |
| `OMP_SESSION_SQL_DSN_FILE` | removes | The file holding that URL. |
| `DISPATCH_HOST` | removes | A name of the agent session the daemon was started from; a pane told it would act as that session. |
| `DISPATCH_SESSION_ID` | removes | The same: an inherited one has already emptied a pane's own session id. |
| `DISPATCH_SESSION_TITLE` | removes | The same, for that session's title. |
| `ENVOY_SESSION_ID` | removes | The same: it outranks a Claude Code pane's own id. |
| `ENVOY_SESSION_ROLE` | removes | The same, for that session's role. |
| `ENVOY_SESSION_ROLE_SESSION` | removes | The same, for the session that role is held by. |
| `ENVOY_ROLE_TOPICS` | removes | The same, for the topics that session is subscribed to. |
| `OMP_SESSION_ID` | removes | The same, for Oh My Pi's own session id. |
| `PI_SESSION_ID` | removes | The same, for the agent's session id. |
| `PI_SESSION_FILE` | removes | The same, for the file that session is kept in. |
| `AGENT_SECRETS_MACHINE_IDENTITY` | removes | The daemon's own value: the kind of machine identity the box proves at the secrets broker. Under `dispatch_token_broker` the daemon trades that identity for a token of the session `legion-daemon:<project>`, so a pane told it could trade it for that token; an Oh My Pi pane is told `pane` in its place (above). Its token file, `AGENT_SECRETS_MACHINE_TOKEN_FILE`, is a credential-shaped name. |
| `AGENT_SECRETS_MACHINE_AUDIENCE` | removes | The audience that identity is proved for. |
| `AGENT_SECRETS_POOL_ACCOUNT` | removes | The account a pool identity is proved as. |
| `AGENT_SECRETS_POOL_AUDIENCE` | removes | The audience a pool identity is proved for. |
| `GIT_CONFIG_COUNT` | removes | A pane has its own Git credentials; it does not inherit the daemon's numbered Git configuration. |
| `GIT_CONFIG_KEY_*` | removes | The numbered keys that count names. |
| `GIT_CONFIG_VALUE_*` | removes | The numbered values beside them. |
| `GIT_CONFIG_PARAMETERS` | removes | The other form of the same thing. |
| `TMUX` | removes | The daemon's own client names its private server here, which no pane may drive. |
| `TMUX_PANE` | removes | tmux tells each pane its own. |
| `TMPDIR` | removes | Under a pane user, a `TMPDIR` the daemon was given names a directory of the daemon's user, where every `mktemp` in the pane would fail. |
| `MAIL` | removes | Under a pane user, the daemon user's own mailbox. |
| `DBUS_SESSION_BUS_ADDRESS` | removes | Under a pane user, the daemon user's own session bus, which the pane user cannot use. |
| `SSH_AUTH_SOCK` | removes | Under a pane user, the key agent of whoever started the daemon, which the pane user cannot use. |
| `XDG_*` | removes | Under a pane user, the daemon's own XDG base directories, `XDG_RUNTIME_DIR` among them, are the daemon user's, which the pane user neither reads nor writes. |

- **`pane_env`** refuses every name the runtime sets on a pane itself (its own `LEGION_*` names,
  the gh variables, `PI_CONFIG_FILES`, `LEGION_CONTROLLER`), the
  variables it sets on every Claude Code pane
  (`CLAUDE_CONFIG_DIR`, `CLAUDE_CODE_DISABLE_CRON`), the one it sets to `1` on every pane that
  resumes a recorded Oh My Pi session (`OMP_SESSION_EXCLUSIVE`, which holds that Oh My Pi to the
  session it resumes), the git
  identity a launch sets (`JJ_USER`, `GIT_AUTHOR_NAME`, …), the identities of the issue's roles that
  every workflow launch sets for the push step (`LEGION_ROLE_IDENTITIES`), the catalog every launch
  sets (`LEGION_ROLE_PROFILE`), the step type a launch of a custom plan role sets (`LEGION_ROLE_TYPE`),
  the mark on a generated retrospective (`LEGION_GENERATED_RETRO`), the daemon's git base URL (`LEGION_GIT_BASE_URL`), the pointers to
  the secrets every launch gets as a file of its own (`ENVOY_TOKEN_FILE`,
  `LEGION_GIT_ORIGIN_CA_FILE`, `NATS_NKEY_SEED_FILE`), the variables that place
  the session a resume reads (`OMP_SESSION_STORAGE`, `OMP_SESSION_SQL_DSN`,
  `OMP_SESSION_SQL_DSN_FILE`, `OMP_CONFIG_ROOT`, `PI_CODING_AGENT_DIR`, `PI_CONFIG_DIR`), a provider key or its
  `_FILE` pointer, any credential-shaped name (`…_TOKEN`, `…_KEY`, `…_SECRET`, `…_SEED`,
  `…_PASSWORD`, `…_PAT`, `…_GRANT`, `…_CREDENTIALS`, `PRIVATE_KEY`), and any value holding a URL
  with a password in its userinfo (`scheme://user:password@…`, wherever libpq, pgx or Go's
  `net/url` end it) or its query (`?password=…` or `?sslpassword=…`, which libpq and pgx read).
  Every process of the host can read tmux's command line, so a secret reaches a pane as a file.
  The loader refuses these at load
  and the runtime again at boot, naming the variable and never its value. A launch whose own
  variable or secret pointer collides with a `pane_env` name is refused.
  Under `dispatch_token_broker` the runtime also sets the broker variables on each Oh My Pi pane and launcher pane
  (`AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_PANE_REGISTRAR`,
  `AGENT_SECRETS_KEY_DIR`, `DISPATCH_TOKEN_BROKER`), so `pane_env` may not name them either: the
  boot and `legion config check` refuse them as every other name the runtime sets.
  `PATH` and the four `XDG_*` directories are the operator's to set here; a `PATH` set here
  reaches the pane only inside the `PATH` the pane's own command exports, behind the launcher
  directory, and boot holds it to [the daemon's own rule](#what-a-panes-gh-git-and-jj-are).
  A deployment with no `pane_user` keeps its panes' plugins, profile, sessions and `envoy.json`
  in `<state_dir>/home` by setting `XDG_CONFIG_HOME: <state_dir>/home/.config`,
  `XDG_CACHE_HOME: <state_dir>/home/.cache`, `XDG_DATA_HOME: <state_dir>/home/.local/share` and
  `XDG_STATE_HOME: <state_dir>/home/.local/state`; a pane user may not write there (the boot makes
  no `home` in the `0710` state directory), so under one leave the four unset or point them at
  directories provisioned for that user.
  `OTEL_RESOURCE_ATTRIBUTES` is the one composed name `pane_env` accepts: the runtime composes
  `PI_CONFIG_FILES` from `pi_config_files` and so refuses that name in the list above, while the
  attributes are the operator's to begin and the runtime's to finish.
  The operator sets the attributes this deployment's spend is billed
  under, and each pane carries them with its own `legion.issue` and `legion.role` after them,
  so a pane's own attributes name the issue it serves. A pane of an issue carries
  `legion.repository` after its role: the repository of the launch's task, or the issue's for a
  launch without a task, as `owner/name` in lower case (`legion.repository=acme/widgets` once
  decoded), under GitHub's current name where a configured rename moved it. A pane of a unit drawn into arms of the
  project's experiments carries `legion.arms` after those, one `<experiment>:<variant>` for each
  arm it runs in (`legion.arms=memory:memory` once decoded), so each model call says which arm's
  files it ran with. The agent keeps the last value a key is
  given, so the daemon's pairs come last. A spend row names an issue, a role, a repository or an
  arm only where the spend collector keeps that key. A deployment's collector may keep a fixed list of
  attributes; include all four in that list to group spend by them. A controller pane serves no issue and carries the
  role alone, and the boot gate's probe runs no role, so it carries the operator's value with its
  trailing commas and whitespace dropped and nothing added.
  The loader reads this one value for its content as well as its name: it
  refuses a member the agent's OpenTelemetry detector would throw on — one that is no single
  `key=value`, one with an empty key, one whose key or value does not percent-decode or is longer
  than 255 characters once decoded, and one naming `legion.issue`, `legion.role`,
  `legion.repository` or `legion.arms`, which the runtime writes itself — and names that member and what is wrong with it, never the rest of the
  value. One such member costs the pane every attribute of the variable, the operator's own among
  them, because the detector's caller catches the throw with an empty hand.
- **`pi_config_files`** paths resolve against `legion.yaml`'s directory and may not hold `:`.
  The boot plugin check reads the configured overlays and variables. See `role_config_files` for the launch order.
- **`role_config_files`**, a top-level key beside the block, gives one role's panes overlays no
  other role's get (`role_config_files: {implementer: [/etc/legion-operator/fallback.yml]}`, the
  controller's pane under `controller: daemon` too). On an Oh My Pi pane the runtime
  lists the daemon's own settings file first, then `pi_config_files`, then the role's own files,
  then any experiment overlays. The daemon's file sets `tools.intentTracing` to `true`, and
  `task.crossInstance` and `tools.textToolCalls` to `false`; a configured file that names one of
  these keys wins.
  Each configured
  path must be absolute; boot and `legion config check` refuse one the host does not hold
  as a file a pane can read, naming the role and the path, and a pane of a role the key
  leaves out is told what it was told without it.
  Under a pane user that read is made as that
  user, through its own helper, so an overlay the daemon reads and the pane user cannot refuses
  the boot.
  After the plugin gate passes, the boot gate runs
  `omp config get retry.modelFallback --json` under each named role's list and on each of its files
  alone, and refuses the boot when Oh My Pi exits non-zero (`boot gate: role_config_files.<role>:
  the <role>'s Oh My Pi would not start: Oh My Pi refuses <file>: error: …`), rather than letting
  every launch of that role fail.
  Every pane runs as one Unix user, the daemon's own or the pane user, so each
  role can read every role's overlay file; only loading is per role, so never put a secret in one.
- **A resumed pane keeps its launch directory.** Every Oh My Pi resume a pane makes carries
  `--resume-in-cwd` after `--resume=<file>`, whether the claim recorded the file or only the
  session's id, so the session runs in the directory the pane starts it in, an issue role's issue
  workspace, and not in the directory it was saved in while that directory still exists. The flag picks the
  directory alone: it grants no permission and adds no mount or command filter. A fresh pane
  carries no such flag. An Oh My Pi that does not take the flag stops at it, so after the plugin
  gate passes, the boot gate reads one `--help` of the configured invocation, under the pane
  environment, and refuses the boot where that help lists no `--resume-in-cwd` or could not be
  read (`boot gate: the configured Oh My Pi invocation <invocation>, version <version>, does not
  take --resume-in-cwd …`, or `boot gate: the daemon could not read whether …`). The refusal
  names the version, or that it could not be read, and the invocation as the daemon shows it
  with `omp_launch_prefix`: the prefix's program and how many arguments follow, never an
  argument. The boot gate, with each of its checks, runs only where a role that the daemon
  launches runs on Oh My Pi. Install an
  Oh My Pi that takes the flag (the cybermonklabs/oh-my-pi releases from
  `v18.18.6-sami.20261203-024609`; the one this release's `.omp-pin` names takes it) and point
  `omp_invocation` or `LEGION_OMP_PATH` at it.
- **A role's system prompt is a file.** Each launch's composed system prompt — the role's prompt
  files, the sentence that says which claim it is, an owner's `plan_guidance` where the deployment
  sets one, the deployment's `instructions`, then each drawn arm's — is written to
  `<state_dir>/secrets/<claim token>-system-prompt.md`, kept beside the
  claim's other secret files and pruned with them, and Oh My Pi is passed that file's path as
  `--append-system-prompt <path>`, Claude Code as `--append-system-prompt-file <path>`, so no
  prompt travels as one argument and none is bounded by the 131,072 bytes Linux allows one.
  A Claude Code role reads the text of each launch, also in a conversation that goes on, because
  Legion starts it with `--system-prompt-snapshot off` (the pod's launcher: `snapshot: false`).
  Without that, newer versions of Claude Code keep the system prompt of the conversation's first
  request and send it until a compaction, whatever text a later launch gives them.
- **An edited instructions file needs no restart.** The daemon reads the deployment's
  `instructions` and each declared arm's `instructions` at boot, and again before every launch,
  into its own copy under the state directory, so the next launch carries the edit. A role already
  running keeps the prompt it launched with until its next launch, and an edit replaces no pod.
  A file an edit leaves missing, unreadable or blank, which boot refuses, stops no launch of a
  running daemon: each launch carries the text the daemon last read, and the daemon logs one WARN
  line for each refusal, naming the file and the refusal (`legion daemon launches with the
  instructions it last read: …`; a copy it cannot replace is the same line at ERROR), then one INFO
  line once the file reads again (`legion daemon read an edited instructions file: …`, or
  `legion daemon reads an instructions file again …` when it holds the text the daemon kept). Under
  Kubernetes the daemon must read the file from a directory mount: the kubelet never refreshes a
  file mounted by `subPath`. Naming another file, or a file for the first time, is a change of
  `legion.yaml`, which still needs a restart.
- **`projects.<KEY>.memory`**, the project's own block, is one of the things that append to a
  pane's `PI_CONFIG_FILES`
  (`memory: {mode: random, config_files: [/etc/legion-memory/memory.yml], instructions: /etc/legion-daemon/memory-instructions.md}`).
  The block **is** the experiment named `memory` (`projects.<KEY>.experiments` below): the daemon
  reads it as an experiment of unit `tree` whose arms are `memory`, carrying the block's
  `config_files` and `instructions`, and `none`, carrying neither, at equal weight, with
  `on_variant: memory`.
  A project writes the block **or** `experiments.memory`, never both: the two are one experiment
  spelled twice, and a project that writes both is refused.
  The block itself is accepted and refused in no new way, so a file that passed before passes
  now, unchanged: every rule below is the rule it has always had.
  `mode` is `off`, `on` or `random`: `off` gives no tree a memory group and is what a project with
  no block gets, `on` gives every new tree one, and `random` draws a fair coin for each new tree.
  `config_files` are the Oh My Pi overlays a memory-group tree's panes name, and `instructions` the
  one markdown file the daemon reads at boot, and again at each launch, and appends to their
  prompt; both are absolute paths.
  The draw is made once, when the tree's lifecycle row is first created, and is kept on the tree's
  root issue record with the mode it was drawn under and the time of the draw.
  A re-admission, a new generation and the next epoch after a cleanup keep it, and a child its root
  hands over as a tree of its own takes the answer of the tree it leaves at the hand-over: that
  tree's draw verbatim where it had one, and no draw at all where that tree had been opened with
  none.
  A tree first opened before this release has no group and runs without memory, nothing draws for
  it later, and a change of mode reaches only the trees opened after it.
  A child out of a tree the daemon never opened has run under nothing and the hand-over gives it
  nothing, so its own first open draws it like any other new tree.
  Every role of a memory-group tree names the memory overlays after `pi_config_files` and the
  role's own, and before any other experiment's arms, since the block's experiment comes first
  among the project's declared experiments, and ends its system prompt with the memory
  instructions, after the deployment's own.
  The controller and every role of a no-memory tree get neither, and a block with no
  `instructions` appends nothing.
  The launch follows the record, not the mode:
  a tree the daemon drew into the memory group keeps its overlays and its instructions while the
  block still names them, whatever the mode is now, so `mode: off` gives every new tree no arm and
  takes memory from no tree already running with it.
  Taking the files away is removing them from the block.
  The loader refuses a `mode` that is no word of the three, and a mode other than `off` that names
  no `config_files`.
  It refuses a block that names `config_files` while `worker_backends` puts an issue role on
  Claude Code, which reads no `PI_CONFIG_FILES`, whatever the mode, since a drawn tree's role
  would be given overlays Claude Code never reads.
  Boot refuses an overlay no pane could read, naming the key and the file, as it does one of
  `role_config_files`, and an `instructions` file it cannot read or that holds nothing; neither
  reads the mode either.
  `legion config check` makes every one of these refusals and starts nothing.
- **`projects.<KEY>.experiments`**, the project's own mapping, declares the experiments it draws
  its trees and its issues into, by the name each draw records
  (`experiments: {plan-length: {mode: random, unit: issue, variants: [{name: long, config_files: [/etc/legion-experiments/plan-length.yml]}, {name: control}]}}`).
  An experiment's name is 1 to 32 characters of `a-z`, `0-9` and `-`, and the project names it
  once.
  `mode` is `off`, `on`, `random` or `hash`, and `off` is the default.
  `off` gives every new unit no arm, and the daemon records that unit at the empty arm, with the
  mode `off` and the instant.
  The record keeps that arm as `""`, and `legion state --json` shows `""` too.
  The plain `legion state` line prints it as `none`.
  `on` gives every new unit the arm `on_variant` names, and `random` draws among the arms by their
  weights.
  `hash` requires `unit: issue` and assigns each issue to an arm by its exact issue key.
  It uses the GrowthBook v2 hash with the experiment name as the seed and compares its bucket to exact cumulative weight ratios.
  Set `starts_at` to a future UTC timestamp with whole seconds.
  Confirm both the daemon and any independent client use the same declaration before that time.
  Do not backdate the cutoff: the daemon does not redraw already recorded issues.
  Issues created in Dispatch before that time keep the ordinary text and are outside the trial.
  Load both declarations before the handoff, with primary `ends_at` equal to holdback `starts_at`.
  End the holdback after two weeks and start the dated `mode: on` shipment declaration at that end.
  Before applying the configuration, deploy a daemon that accepts both hash mode and a dated `mode: on` with one variant.
  Remove the hash declarations and the dated shipment declaration before rolling back to an older daemon.
  `unit` is `tree`, the default, which draws once for a whole tree and gives every issue of it the
  same arm, or `issue`, which draws for each issue on its own.
  `roles` lists the issue roles whose launches load the experiment's arms, each once, and it may
  name only Legion's six. Where the block names none, every issue role loads them, each role an
  issue's plan defines included. A pane of a role the list leaves out loads none of this experiment's overlays
  or instructions while its unit keeps the arm it drew.
  List at least two variants unless the declaration is `off` or is a dated `mode: on` rollout.
  Each arm takes a `name` (the same characters, named once in its experiment), a `weight` (a whole
  number above zero, `1` where the arm names none), `config_files`, the Oh My Pi overlays a pane
  of a unit drawn into it names, `instructions`, one markdown file the daemon reads at boot, and
  again at each launch, and appends to that pane's prompt, and `plan`, how the issues drawn into it
  are done (below).
  Both file keys are absolute paths, and neither is required: the arm that names no file at all is
  the control the others are measured against.
  **The order a pane's `PI_CONFIG_FILES` names them in** is, on an Oh My Pi pane, the daemon's
  own settings file, then the operator's files (`runtime.tmux.pi_config_files`), then the pane's
  own role's (`role_config_files`), then the
  files of each arm the pane's unit was drawn into, in the order the project's file declares the
  experiments, so an arm's file outranks them all.
  The `memory` block's own arm comes first among them, since the block's experiment comes before
  the `experiments` mapping's own.
  The system prompt ends with each such arm's `instructions` in that same order, after the
  deployment's own.
  The draw is made once, when the unit is opened — a tree's when its lifecycle row is first
  created, an issue's when the daemon first records that issue — and is recorded with the arm, its
  `plan` where it names one, the mode in force and the instant.
  The launch follows the record, not the mode: a unit drawn into an arm keeps that arm's files
  while the project's file still names the arm, whatever the mode is now, and taking the files
  away is taking the arm out of the file.
  The controller runs in no tree and no issue, so it is in no experiment and gets no arm's files.
  The loader refuses an unknown `mode` or `unit`, hash mode without `unit: issue`, and a block
  that lists no variant, a single variant outside the exceptions above, a `mode: on` that names no
  `on_variant`, an `on_variant` that is no arm of its experiment, a name or an arm name outside
  those characters, a name or an arm name written twice, a `weight` that is not a whole number
  above zero, and an arm that names `config_files` while `worker_backends` puts an issue role on
  Claude Code, which reads no `PI_CONFIG_FILES`.
  Boot refuses an arm's overlay no pane could read and an arm's `instructions` file it cannot read
  or that holds nothing.
  `legion config check` makes every one of these refusals and starts nothing.
  `legion config reference --json` prints every key of the block with its default and what it
  does.
  Under `runtime: kubernetes`, an arm's newly declared overlay file reaches a role at its next launch if its pod's mounts hold the file, and else at the issue's next pod.
- **An arm's `plan`** says how the issues drawn into it are done: `owner`, `default` or
  `owner-alone`.
  An issue of `owner` takes the plan its owner gives with `register_plan`.
  An issue of `default` normally runs the project's `default_steps`.
  An issue of `owner-alone` is done by its owner alone, as both its implementer and its acceptance.
  Once Legion has selected the arm's plan for a `default` or `owner-alone` issue, its owner can
  change only the text of its work task: `implementer`, or `default` in a plan moved into Dispatch
  from an earlier daemon's record.
  `register_plan` answers a version of that plan that changes more with `409 PLAN_REFUSED`; where
  Dispatch refuses it, the answer gives Dispatch's reason.
  The first step passes over an earlier plan without implementation work. If that would drop
  unmerged work, it keeps the plan instead. In either case the `plan-not-taken` notice explains the choice.
  The draw records the arm's `plan` beside the arm, and the issue keeps it for its whole life,
  whatever the file says later.
  An experiment that names `plan` in one arm names it in every arm and is `unit: issue`, and at
  most one experiment of a project sets it.
  The loader refuses a `plan` that is not one of those three words, an arm that names no `plan`
  beside one that does, an experiment that sets `plan` at `unit: tree`, and a second experiment of
  one project that sets `plan`; `legion config check` makes each of these refusals.
- **`projects.<KEY>.commit_issue_trailer_repos`**, the project's own list, names the repositories
  whose commits carry their issue key
  (`commit_issue_trailer_repos: [acme/widgets]`).
  A pane working one of them is told that key, and its jj appends a `Dispatch: <KEY>` line to
  every commit the pane makes in its own workspace, after the `Omp-Session:` and `Legion-Role:`
  lines every pane's commits carry, so a squash landing that branch carries the issue key in its
  message. A `git commit` gets the session and role lines from the pane's `git`, and no issue line.
  A pane stamps the commit when its launch's repository is one of the names.
  The daemon compares the list with nothing at boot, so a misspelled name stamps no commit and no
  line says so: compare the list with the repositories `legion state` lists.
  A pane of a repository the key does not name is told no key and its commits carry the session
  and role lines alone, as does a commit the pane's shell makes in any other jj repository.
  The variable the pane is told is the runtime's own, so a spec, a `pane_env` and a
  `runtime.kubernetes.pod.env` are each refused for setting it.
  The loader refuses a name that is no `owner/name`, and a repository the list names twice,
  compared without case and through `repository_renames`.
- **`prepush_repositories`** is retired: no push runs the trusted-list step, and the daemon hands no
  pod the list. A `legion.yaml` that still sets it loads with one warning, whatever its value, and
  the daemon reads nothing from it; remove the key.
- **`take_over: kubernetes`** lets this daemon take over the claims a daemon running the project
  under `runtime: kubernetes` recorded on the same store ([Moving a project onto
  tmux](#moving-a-project-onto-tmux)). `kubernetes` is the only accepted value. Without the key, a
  claim whose recorded process is a pod is refused, naming the claim and the key, and the boot does
  not start: two daemons must never drive one store's claims at once.
  With or without the key, the store's hold makes a second daemon of the project on the same database wait at least 90 seconds for the first to stop, and then stop.
- **`provider_keys`** values of the form `file:/abs/path` are read once at boot, as the daemon,
  into the same daemon-held 0600 files a secretsd key lands in. The file is read by the rules every
  other secret file the daemon reads follows: one that cannot be read, is not a regular file, holds
  nothing, or is readable by its group or others refuses the boot, naming the entry and the file.
  Kubernetes refuses the form: a file on the daemon's disk reaches no pod.
  Under tmux the loader, and so `legion config check`, refuses with the reason `pane_env` gives a
  key named for a variable that places the session a resume reads, one the runtime tells a Claude
  Code pane or a resumed Oh My Pi pane after the operator's variables, a launch secret's pointer,
  `LEGION_ROLE_IDENTITIES`, `LEGION_ROLE_PROFILE`, `LEGION_ROLE_TYPE`, `LEGION_GENERATED_RETRO` or `LEGION_GIT_BASE_URL`; the
  boot refuses those
  again, and also a key named for a variable every pane carries and a key whose `_FILE` pointer
  every pane carries.
  The shim exports every provider key into the environment of the agent it starts (Oh My Pi, or
  `legion claude-bridge` on a Claude Code pane), where it acts as the pane variable of that name.
  The variable must be upper case (upper-case letters, digits and underscores, not starting with
  a digit), as every provider's variable is: one with a lowercase letter refuses the load as
  `provider_keys entry <n>: its key (the variable OMP reads) must be an upper-case environment
  variable name …`, so rename it, and the `models.yml` or overlay that reads it, to upper case.
  The daemon treats a variable as token-shaped if it contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes.
  Both checks ignore case.
  For a token-shaped variable, the loader uses `the variable of entry <n>` or `provider_keys entry <n>` instead of the variable name.
  At boot, refusals to read a key from a file or secretsd, refusals to write the key's file, and human-tier warnings use `provider_keys entry <n>` for a token-shaped variable and `provider_keys.<VAR>` otherwise.
  Entry numbers start at 1.
  A write or removal error uses `[the variable name]` for a token-shaped filename in the provider keys directory.
- **`controller: daemon`** works under tmux too: the daemon launches the controller in a pane of
  its own window, `controller`, working in `<state_dir>/controller`, told `LEGION_CONTROLLER=1`,
  and supervises it like a root architect. It needs
  `dispatch_url`. A project with no GitHub owner to mint for runs it with gh acting as nobody, its
  gh directory empty.
- **The daemon replaces its own controller's session** under `controller: daemon`, under either
  runtime. After two launches of one session in a row end before the session finishes a turn — a
  death the daemon charges, before or after ready, or a retirement at the registration deadline —
  the next launch starts a fresh session. `controller_session_max_age_hours` (72 by default, `0`
  off) is how old the session may grow, read from its ID, or counted from its first registration
  where its ID tells no time, as with Claude Code, before a launch the daemon makes of it
  starts a fresh session instead of resuming it: every launch of the controller that no
  operator's request raised, a death's, a launch failure's, a pod update's or displacement's, a
  stale-plugin refresh's, the keeper's start or retry, and the boot relaunch of an unfinished
  launch among them. The daemon stops no live controller for its age. The operator's retry of a
  controller held for failed launches keeps the session. Each replacement writes one Warn line
  naming the claim, the old session and the
  reason, and the fresh session's ready one line naming both sessions; the fresh session's first
  prompt names the old session and the reason and says that messages sent to the old session may
  be lost. The old session's transcript stays in the session store. A session that never finished
  a turn, the controller's first or a fresh one, is not replaced: the keeper retries it with its
  waits, and one Error line says so and names, as `oldSession`, the session a fresh one replaced.

### What the tmux server's own environment holds

The daemon keeps its private tmux server's two environment tables, the global one and the
session's, holding exactly the pane environment.
A server the daemon forks itself starts under that environment, since every tmux client the
daemon runs carries it (with the daemon account's own `HOME`, `USER` and `LOGNAME` under a pane
user).
Once at boot, before any pane opens, the daemon settles a server that already stands, one an
earlier daemon or an operator forked, and finds nothing to settle where none stands: it removes
from both tables every name that is no longer part of that environment, and writes into the
global table, with
`set-environment -g NAME VALUE`, each name of it that the table is missing or holds another value
for; a name the session's table holds at another value is unset there, so that the global value
applies.
It then reads both tables again and refuses a name it set that is missing, holds another value,
or was removed and stayed.
Those values reach tmux's command line, where every process of the host can read them, so they
pass the rule a `pane_env` value passes: no credential-shaped name and no value holding a URL
with a password reaches a pane at all, and so none reaches the command line.
A refusal of the scrub names names alone and never a value.

### What a pane inherits, and what the operator provisions

A pane reads the operator's own configuration home, so a few things a pane uses are the
operator's to provision on the machine rather than Legion's to write.

- A deployment with no `dispatch_url` tells a pane no Dispatch URL and no token, and the pane's
  Envoy client reads the `envoy.json` of the profile and `XDG_CONFIG_HOME` it inherits, which are
  the operator's own.

- A daemon with no GitHub Apps writes a pane no gh bundle and tells it no gh variable, and the
  pane does not inherit the operator's own `GH_CONFIG_DIR`, which the runtime keeps out of every
  pane.
  The pane's `gh` is still the `legion gh` wrapper its `PATH` leads with, which prints its usage
  for a lone `--help` and refuses every other call with exit 2, naming `LEGION_GH_PATH` as unset;
  a gh the pane runs by another path reads gh's default configuration directory.

- `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` are set empty on every pane that has a gh bundle, so
  that a token in the operator's shell outranks none of the bundle's files; while either token is
  set in a pane by anything else, `legion gh` refuses every call with exit 2 but the few that
  [What a pane's `gh`, `git` and `jj` are](#what-a-panes-gh-git-and-jj-are) lists under a set
  token: the leak guard's and the shared check's own reads, the exact `gh api rate_limit` and
  `gh auth git-credential`.

- `PI_SHELL_PREFIX` is the runtime's own, built from the launcher directory, and not from
  `omp_launch_prefix`, which wraps the Oh My Pi command itself; it covers the agent's bash tool
  alone: a Claude Code pane and Oh My Pi's own plugins read `PATH` itself.

- `PUBLIC_LEAK_CHECK` is resolved by the daemon once per launch, in the daemon's own environment,
  and told to the pane, so every pane runs the check the daemon's machine holds; a pane resolving
  for itself would read its own `PATH` and configuration home, `pane_env`'s where it sets them and
  the pane user's under a pane user, which need name no check of that machine's.

### Running panes as their own user

`runtime.tmux.pane_user: legion-pane` runs every pane, and every act on a pane's own state, as
that Unix user instead of the daemon's own.

Without it, a pane runs as the daemon's Unix user and can read every key the daemon reads: the
database URL in its `legion.yaml` or `LEGION_POSTGRES_DSN`, its database password file, its own
NATS credential, its operator token and, under `dispatch_token_broker`, its machine identity's
token file, which trades for the daemon's own Dispatch session, from the files themselves or from
`/proc/<the daemon's pid>/environ`
([What a pane's Dispatch credential is](#what-a-panes-dispatch-credential-is)).
The daemon logs one warning at every boot that says so and names this key.

The switch is one sudo rule, which the operator writes and the daemon never installs:

```sudoers
legion ALL=(legion-pane) NOPASSWD:SETENV: /usr/local/bin/legion worker-shim *, /usr/local/bin/legion pane-host *
```

`legion` is the daemon's own Unix user, `legion-pane` the pane user, and the path names the
`legion` binary installed beside `legiond`.
Write it in a file of its own under `/etc/sudoers.d`, mode 0440, and check it with `visudo -c`.
Leave I/O logging off for the rule, with no `log_input`, `log_output` or I/O plugin applying to it: the end of a helper that does not stop needs sudo to run the helper in sudo's own session, as the paragraphs on each act's bound below say.
`NOPASSWD` is needed because nobody is at a terminal to type a password, and `SETENV` because the
daemon runs the helper with `sudo -n -E -H -u <pane user>`: the environment it keeps is the one
the daemon computed for that user, and a rule without `SETENV` refuses the call.
That environment is the one a pane gets: the daemon's own less what Legion owns and less the
daemon account's names, with the pane user's `HOME`, `USER` and `LOGNAME`, and
`runtime.tmux.pane_env` over it, so every helper is told the `pane_env` `PATH` and finds the
tools a pane finds.
`-E` keeps that environment only as far as sudo and the dynamic linker let it through, and the
boot and `legion config check` refuse, naming each name that did not arrive, whether the daemon's
own environment or `pane_env` gave it.
sudo applies its `env_delete` and `env_check` lists to what `-E` keeps, its built-in lists among
them, so it drops a name though no rule of the operator's names it: the built-in `env_delete`
list holds `PYTHONPATH`, `TERMINFO` and others, and `sudo -V`, run as root, prints both lists.
A `Defaults` line for the daemon's user lets such a name through:
`Defaults:legion env_delete -= "PYTHONPATH"` for a name an `env_delete` list dropped (one name, or
several in one quoted list), and `Defaults:legion env_check -= "<name>"` for one `env_check`
dropped, a list whose names, such as `LANG` or `TZ`, sudo drops only for a value it deems unsafe.
Taking the name out of the daemon's own environment, or out of `pane_env`, works whatever dropped
it.
The dynamic linker drops `TMPDIR`, `LD_LIBRARY_PATH`, `LD_PRELOAD` and a few more names from the
environment of every set-user-ID program, sudo among them, before sudo reads it, so no `Defaults`
line lets those through and no pane under a pane user can be given one: taking the name out is
the only remedy.
The rule admits `worker-shim` and `pane-host` and nothing else: a pane runs `worker-shim` or `pane-host launcher`, and every helper runs `pane-host <op>`,
so the daemon can act as the pane user for its panes and for nothing else on the host.
With a rule that lacks `pane-host`, sudo refuses every helper, and the daemon does not boot.

The group is the other half.
The pane user has a group of its own, and every file and directory a pane reads is given that group.
The daemon's user is a member of it, and no other user may be: that group can read every file and directory a pane uses, the pane's boot token, launch secrets, provider keys, gh bundle, Dispatch token and broker key among them, so another member would read them too.
`getent group legion-pane` must list the daemon's user alone (`legion-pane:x:<gid>:legion`), and `getent passwd | awk -F: '$4 == <gid> { print $1 }'` must print `legion-pane` alone, since the first does not list a user whose own group it is.
To set it up:

1. `useradd --system --user-group --home-dir /var/lib/legion-pane --create-home --shell /usr/sbin/nologin legion-pane`,
   which makes the account and its own group.

2. `usermod -aG legion-pane legion`, which puts the daemon's user in it.

3. Install Legion's two Oh My Pi plugins, the `pi-envoy` and `pi-legion` directories of the
   daemon's release, into the pane user's own Oh My Pi profile, as that user:
   `sudo -u legion-pane -H <omp> plugin install <dir>/pi-envoy`, then the same for `pi-legion`,
   where `<omp>` is the Oh My Pi the daemon runs, with `env OMP_PROFILE=<profile>` before `<omp>`
   where the daemon's environment or `pane_env` sets a profile.
   Install from directories the pane user can read and that stay where they are: the install
   links each directory into the profile.
   The boot gate verifies the plugins of that profile, under the pane user's `HOME`, as that user;
   until they load, the boot warns and every launch fails with the gate's reason.

4. Restart the daemon.
   A process keeps the groups it was started with, so a daemon started before the `usermod` is
   not in the group however long it runs; boot refuses such a daemon, naming the group and this
   step.

5. `legion config check --config legion.yaml`, run as the daemon's user and under the daemon's
   own environment, which makes every refusal below that the boot makes before it writes
   anything, before anything is started: all but a symlink in `state_dir`'s own path, which the
   boot meets only as it makes its directories.
   It does not run the boot gate, so it passes a pane user's profile that holds no plugin.

The process limit is the operator's too.
Every pane is a process of the daemon's own tmux server, which the daemon starts, and a process starts in the cgroup of the process that forked it (cgroups(7)), so a pane runs in the daemon's own cgroup unless something of the host's moves it out: nothing Legion runs does.
A pane that forks without end can then fill the process limit it shares with the daemon, that cgroup's `pids.max` where one is set or the host's `kernel.pid_max`, and from then on every fork and every new thread of the daemon's fails, the sudo of each act as the pane user and each tmux command among them.
The daemon is a Go program, whose runtime starts threads as it starts and while it runs, and `pids.max` counts threads: under such a full limit a start can end with `runtime: failed to create new OS thread` and `fatal error: newosproc`, naming no step, and a running daemon that needs a new thread ends the same way.
Where a start gets as far as one of its forks, the first that fails names its own step.
`legion start` first loads the configuration, which runs a GitHub App's `private_key_command`, or `secrets get` for its `private_key_secret`, and a failed one names that setting.
The boot then forks `mise where <tool>`, where a role runs on Oh My Pi and `omp_invocation` names a mise tool with `LEGION_OMP_PATH` unset, and `jj --version`, where `projects` holds the daemon's own `project`: a failed `mise where` names that tool, and a failed read of jj's version names `LEGION_JJ_PATH`.
The boot probe's sudo comes next: where the daemon's own fork of sudo fails, or sudo's fork of the helper fails and sudo exits 1, the boot names the sudo rule; a helper that starts but cannot start a thread exits 2, which the boot reads as a helper a pane ended, and warns.
None of what a start names needs a change: the fix is the limit below.
Give the pane user a process limit of its own, below the one it shares with the daemon, so that a pane that reaches it fails its own forks and not the daemon's; the daemon sets no such limit itself.
One is an `nproc` limit for that user in `/etc/security/limits.conf` or a file of `/etc/security/limits.d`, which `pam_limits` applies to every helper and pane sudo starts as that user.
Set both its soft and its hard limit for the pane user by name (`legion-pane soft nproc <n>` and `legion-pane hard nproc <n>`), since another line can match that user too, such as a `* soft nproc` default a distribution ships.
That limit applies only where sudo opens a PAM session that loads `pam_limits.so`: not under `Defaults !pam_session`, not with a sudo built without PAM, and not where the PAM stack of sudo has no `pam_limits.so` line.
On Debian 13, whose `/etc/pam.d/sudo` holds `session required pam_limits.so`, a process started through `sudo -n -E -u legion-pane` read `Max processes 40 40` in `/proc/self/limits` with an `nproc` limit of 40 for that user in a file of `/etc/security/limits.d`.
Without such a line, the pane user's limit is what the host's other limits files give it, and otherwise the limit the daemon's own process has, which is that host's value and no rule: on the measured host, where the daemon's user was root in a container and no other limits line matched, such a process read `Max processes` as `unlimited`.
So after the change, read `Max processes` in `/proc/<pid>/limits` of a pane's process, one of those `ps -u legion-pane` lists.
The limit is `RLIMIT_NPROC`, which counts every task of that user's uid on the host, threads among them (getrlimit(2)): those of its panes, and those of the helpers the daemon runs as that user, such as a provision's git and jj, the gate's Oh My Pi and a codegraph build.
Where the daemon runs in a container with no user namespace of its own, that host is the node, so a process of another workload that runs as the same uid counts too.
Give the pane user a uid that nothing else on the host uses.
Where other tasks of that uid already hold more than the limit, sudo cannot start the helper and exits 1, and the boot refuses, naming the sudo rule, which needs no change.
In builds Jobs on Debian 13, sudo exited 1 where the pane user's uid held 41 tasks under an `nproc` limit of 40, and a uid whose limit other processes on the node had filled could run nothing through sudo, which printed `sudo: unable to execute` with `Resource temporarily unavailable`.
A pane alone cannot pass its own limit: with the pane user's tasks at 34 to 40 of 40, the helper exited 2, which the boot reads as a helper a pane ended, and warns.
A Go build or an Oh My Pi session starts many tasks.
Set `<n>` above what the panes and those helpers start together, and below the daemon cgroup's `pids.max` by at least what the daemon's own tasks take there: that cgroup also holds the daemon's threads, its tmux server and the sudo of each pane and helper, which runs as root, so those count toward `pids.max` and not toward the pane user's `nproc`.
A systemd scope or a cgroup whose `pids.max` holds the pane user's processes alone does the same, where the host places the pane user's processes in it.
Once the panes fill the pane user's own `nproc` limit, the daemon's own forks go on, and every helper it runs as that user fails as it starts: the helper is the daemon's own Go binary, whose runtime starts a thread before it does anything else, and that limit counts threads.
On the Debian 13 host above, with the pane user's 6 processes running under an `nproc` limit of 6, a Go program started through `sudo -n -E -u legion-pane` printed `runtime: failed to create new OS thread` and `fatal error: newosproc` and exited 2, while `id`, which starts no thread, ran and exited 0.
So the boot probe's self-test ends before it answers, which the boot reads as a helper a pane ended: it warns and goes on, and each launch and every act as the pane user fails until the panes' processes end.

State the daemon made before the key was set belongs to the daemon's user, and the pane user's
helper may not write it.
Boot and `legion config check` refuse such a deployment: a shared clone or an issue's workspace
that is, with every directory between it and `repos/github.com` or `workspaces`, a directory of
the daemon's user with no setgid bit, reached through no symlink, and whose `.git` or `.jj` is a
directory of the daemon's user.
Under a pane user every directory the daemon makes in those two trees has the setgid bit, so no
pane can make such a clone, move one in, or clear the bit of one.
The refusal names the one command that puts it right, which is run as root while the daemon is
stopped:
`chown -R legion-pane: <state_dir>/repos/github.com/* <state_dir>/workspaces/*`.
The command names what lies below those two directories and never one of them: each is a
directory the daemon makes and gives its mode and its group at every boot, which it could do no
longer were it the pane user's, and a `repos/github.com` of that user's is an entry the next boot
renames aside, stranding every clone under it.
The command follows no symlink, and neither do the boot and the check: where an earlier daemon
keeps a clone behind a symlink, on another disk say, run the same `chown -R` on the directory the
symlink names.
The daemon re-owns nothing itself: a walk of every clone at each boot is a walk of the whole
volume, and one stopped partway leaves a tree half of each user's.
Nothing a pane could have left there is refused.
A symlink, a file or a directory of another user's that the walk meets there, and a directory of
the daemon's with no setgid bit at a clone's own name that holds no `.git` or `.jj` of its user's,
is left where it stands: the boot logs one line naming it and reads nothing a symlink leads to,
and the check passes it with no word.
A directory of the pane user's is its helper's own, and one of the daemon's with the setgid bit is
the layout the daemon makes under a pane user or one a pane moved; both are passed with no word,
and nothing below them is read.

A pane an earlier daemon left running as the daemon's own user is no pane of the pane user's:
a daemon without the key starts its panes as its own user, and they go on, with the claims that
hold them, across a restart that sets the key.
The first orphan reconciliation of a boot under the key reads, from the kernel, the Unix user each
such pane's worker shim runs as (`/proc/<pid>/status` of the shim, below the pane's sudo where
sudo stays the pane's own process), and stops each pane whose shim runs as another user than the
pane user, through the stop every claim's stop takes, which kills only the process the claim
recorded.
Once that process has ended, the claim resumes as the pane user on the session it recorded, which
the daemon carries into the pane user's own sessions directory, since that user cannot read the
daemon user's, and is charged nothing.
Until a pane is read to run as the pane user, or is replaced, the daemon holds its shim's hello,
so the shim redials and the worker stream accepts no connection from that pane, and reports the
pane's process uncertain rather than alive.
The hold covers the worker stream alone: an agent that registered before the restart keeps its
registration secret and its boot token, which the daemon's HTTP routes still accept, so the hold
does not revoke what that agent can call over HTTP.
A pane whose user cannot be read, and a stop that fails, are logged and read again at the next
reconciliation, every minute, and the pane stays held and uncertain meanwhile.
A pane the daemon launches as the pane user is never read again, and one read to run as the pane
user is kept across every later restart, whose first reconciliation reads it again.

Nothing a pane leaves in a directory the pane user writes, of the state directory or of that user's own home, stops a boot.
These are the steps of the boot that read such a directory, and none of them stops the boot over what it finds there:

- The making of the state directory's own directories (`paneuser.PrepareStateDir`) renames aside what a pane left at `panes/credentials` or `repos/github.com`, one line each, as the next paragraph says.
  A pane that puts an entry back at the name while the boot makes its directory has that entry renamed aside in turn, with a line of its own, for up to eight attempts.
  A directory still not made after them is one more line naming it, and the boot goes on without it, so what needs it, a provision's credential or a clone, fails when it runs, naming it.

- The read for a clone an earlier daemon made, in `repos/github.com` and `workspaces` (`refuseWhatThePaneUserDoesNotOwn`), refuses only what no pane can make, as the paragraph above says, and passes everything else.

- The boot gate runs Oh My Pi as the pane user over the Oh My Pi profile under that user's `HOME`, the profile every pane loads and can write: the check of each role's overlays, then the plugin verification.
  The overlays' check runs Oh My Pi once for each overlay file it reads alone and once for each whole `PI_CONFIG_FILES` value of a role, each run under the bound of `run` in the list of acts below, two minutes, and a run that never answers does not stop the next.
  The plugin verification then makes one attempt of the load probe, with no wait for a transient failure to pass, under the bound of `gate` there.
  So the whole gate takes no longer than the sum of the `run` bounds of every overlay run and the `gate` bound, and of the end of each helper a pane stopped, even where a pane hangs the probe.
  The end of a stopped helper is the two seconds of an orderly stop and one more second for the helper to exit, then the end op (`end`), at most its minute and, where a pane stopped the end's own helper too, six seconds more for that helper's stop and kill, then the two seconds the daemon gives its own sudo and one more second where it kills that sudo: at most 72 seconds.
  Where it refuses or reaches one of those bounds, the boot logs one warning that gives the gate's reason, and goes on.
  Each launch then runs the whole gate again as the pane user before its pane starts, the same way and under the same bounds.
  Launches that ask while a run of the gate is in flight wait together for the one run that starts once it ends, so launches that ask at once, as every claim does on a boot that relaunches them all, start two runs between them at most, and each takes the answer of a run that began after it asked.
  A launch it refuses starts nothing and fails with the gate's reason, as a launch the runtime refuses fails, so the claim keeps that reason as its last start failure.
  Once the profile loads Legion's plugins again, the next launch passes, with no restart.

- The fix-up of every shared clone's git credential helper, which runs as the pane user (`configure-credential`), follows no symlink and takes for a clone only a directory `<owner>/<repo>` below `repos/github.com` whose `.git` is a directory and whose `<owner>/<repo>` names a repository.
  It passes over every other entry there, and every clone git cannot configure, such as an empty `.git` or a broken `.git/config`, with one line naming it and why, and configures the rest.
  A fix-up that fails whole, its helper refused or ended at its bound, is one line with the reason, which names the clones the helper said it had not reached, and the boot goes on.
  The fix-up runs under a deadline of its own, two minutes, which no other step of the boot shares: the boot makes the budget of the steps after it, supervision's opening first, once the fix-up has returned.
  So a pane that stops the fix-up's helper, or holds git on a clone it owns, such as through a `.git/config` that includes a FIFO, costs each boot that deadline and the end of the helper, and no more.
  A clone left unconfigured keeps the helper it had until its repository's next provision writes it again, and one that git still cannot configure fails that provision alone.

- The backfill of a record written before records carried their repository reads the clones' names below `repos/github.com` as the fix-up does, passes over the same entries with one line each, and fills the record from the clones beside them.
  It reads nothing inside a clone, so an empty `.git` or a broken `.git/config` is a clone to it.

- The boot's read of whether the host's Oh My Pi falls back to another model (`retry.modelFallback`, run as the pane user through `run` after supervision opens) runs under a deadline of its own, one minute, apart from the boot's budget.
  The boot makes a fresh budget for the steps after it — recording the boot and starting supervision among them — once the read returns; where the read fails or reaches its bound, the boot logs one warning, reports the `model-fallback` capability unread, and goes on, so a pane that stops the read's helper or hangs the profile stops no boot even with no `dispatch_url`.

Each of these steps that passes over or renames aside entries names the first ten of them with a line each, and counts the rest in one more line, whose `unnamed_entries` says how many: a pane that fills a directory with names adds no more lines than that to a boot's log, and the step still passes over or renames aside every one of them.
The read for an earlier daemon's clone counts each of its two directories on its own, and the fix-up counts the clones it rewrote, with or without a pane user, apart from the entries it passed over.
A path or a reason a pane or its helper wrote is logged cut to its first 4 KiB, and the line's `cut_bytes` says how many bytes were cut.
An error a helper answered reaches the daemon cut where the daemon reads it: an error within 4 KiB is whole, and a longer one keeps at most 4 KiB, its start and its end with ` [<n> bytes cut] ` between them, the count of the bytes left out, so the line that logs it says how many bytes were cut.

`legion config check` makes the second of these reads as the boot does and writes nothing, and it makes none of the other five, the gate and the model-fallback read among them, so it passes every state directory the boot goes on over.
A step added to the boot that reads a directory the pane user writes joins this list and stops no boot over what it finds there.
With no pane user none of this changes: every entry there is the daemon's own, the fix-up and the backfill stop the boot over one they cannot read, and the gate's refusal stops the boot, as they always have.

What each path becomes under a pane user.
The state directory is `0710` and the group's: the pane user passes through it to the paths it is
told and cannot list it.
`secrets/` and `bin/` are `02750`.
The files in `secrets/` are `0640`, so a pane reads its boot token, its launch secrets, its system
prompt, its provider keys, its gh bundle and, under `dispatch_token_broker`, its agent-secrets
directory (`02750` too); the scripts in `bin/`, the `legion` launcher and the
`gh`, `git` and `jj` wrappers, are `0750`, so a pane runs them.
`claude/`, `panes/` and the layout directories above the shared clones and the workspaces are
`02770`, which the pane user writes in; each shared clone and each workspace is made by the pane
user's own helper and belongs to it.
The worker stream socket is `0660` and the group's.
Every such directory is setgid, so a file the pane user makes in one keeps the group and the
daemon reads it back.
`<state_dir>/prompts/` stays `0700`: the daemon composes there and no pane reads it.
The daemon changes an owner or a mode, and writes a file, only through a directory or a file it
opened itself following no symlink at any step of the path.
At boot, what a pane left where the daemon makes a directory of its own under a directory that
pane writes — a symlink, a file or a directory of the pane user's at `panes/credentials` or
`repos/github.com` — is renamed aside in that same directory as `<name>.pane-<UTC time>`, the
daemon makes its own directory there, and one log line names both paths, so a pane cannot stop a
boot and an operator finds what the pane left, unchanged, under the aside name.
The boot refuses, naming the path, only where a symlink stands at an element of `state_dir`'s own
path or at one of the directories directly in it, which the operator provisions and the pane user
cannot write.
A launch refuses the same way, naming the path, where a symlink stands at a name it is about to
write — a claim's Claude Code directory, an issue's workspace — and that one launch fails.
A file a pane reads — a pane's Claude Code MCP configuration, its gh files, its secret files and
its provider keys — is written into a temporary file made under that open directory and renamed
into place under the same one, so a symlink a pane leaves at the file's own name is refused and
nothing of the daemon's is written where it leads.
A deployment that names no pane user writes as it always did, every symlink of an operator's own
followed.

A pane's `LEGION_STATE_DIR` points to `<state_dir>/panes`, where the pane user can write attribution files.
A pane carries the pane user's `HOME`, `USER` and `LOGNAME`, and none of the daemon account's own
names: `TMPDIR`, `MAIL`, `DBUS_SESSION_BUS_ADDRESS`, `SSH_AUTH_SOCK`, `GOCACHE`, `GOMODCACHE`,
`BUN_INSTALL_CACHE_DIR` and every `XDG_*` are dropped, since each names a resource of the
daemon's user that the pane user cannot use.
`pane_env` may set `MAIL`, `DBUS_SESSION_BUS_ADDRESS`, `SSH_AUTH_SOCK`, `GOCACHE`, `GOMODCACHE`,
`BUN_INSTALL_CACHE_DIR` and any `XDG_*` name for the pane user, but not `TMPDIR`: the dynamic
linker drops `TMPDIR` from the environment of the pane's own `sudo`, a set-user-ID program,
before sudo runs, so no value written there reaches a pane, and the boot and
`legion config check` refuse it as a name sudo dropped.
A pane with no `TMPDIR` makes its temporary files under `/tmp`, and one with none of the three
cache names keeps Go's and bun's caches under the pane user's own home, where each puts them by
default; an operator who shares a cache among panes names it in `pane_env`.
It may set none of `HOME`, `USER` and `LOGNAME` while `pane_user` is set, and the boot and
`legion config check` refuse each as a name the runtime sets on every pane itself: the pane's
own `sudo -H -u` gives its process the account's three whatever `pane_env` says, so a value
written there would reach no pane and would still be what the daemon reads for the directories
the pane keeps its own data in.
The daemon's own tmux clients, and the private server one of them forks, run with the daemon
account's own `HOME`, `USER` and `LOGNAME`: they are the daemon's own processes, and a shell
startup file under the pane user's home would otherwise run as the daemon's user.

A pane's Oh My Pi sessions stand under that `HOME`, so a claim whose panes ran as the daemon's
own user before the key was set records a session file the pane user cannot read.
Under a pane user the daemon refuses a registration that names a session file standing under
none of the directories the pane keeps its own data in — the pane user's `HOME`, the
`XDG_DATA_HOME` the pane is given, and, for a Claude Code claim, that claim's own
`<state_dir>/claude/<claim>` and no other claim's — and one that names no session file at all,
with a 400 that names the file and those directories and records nothing.
"Under" is a prefix by path element, so a home whose name merely begins with the pane's is
outside it.
A pane therefore cannot register a file of the daemon's at all, and a claim that records one, or
that records a session id and no file, recorded it before the key was set.
The next launch of such a claim carries that file into the pane user's own sessions directory,
resumes the copy there and logs one warning naming both paths.
The daemon carries before the pane user looks: it reads its own directories itself, and only
where it carried nothing does the pane user search, of its own directories alone, so no search
reads a directory of the other user's, and neither user can fail a launch by keeping a directory
of its own from the other.
For a claim that records a session id and no file, the daemon looks for `<timestamp>_<id>.jsonl`
in its own panes' sessions directories and carries what it finds there, before the same search.
It carries one kind of file and no other: a regular file with one link, owned by the daemon's
user and reached through no symlink at any step of its path, standing one folder below a
sessions directory this daemon's own panes kept their sessions in — `$HOME/.omp/agent/sessions`
of the daemon's account, or the one under `<state_dir>/home/.local/share/omp`, where they kept
them while the runtime set `XDG_DATA_HOME` itself — and named for the session id the claim recorded
(`<timestamp>_<session id>.jsonl`).
Both directories are read from the daemon's own environment, never from `pane_env`, and one that
stands under the pane user's `HOME` or under the `XDG_DATA_HOME` the pane is given is not one of
them: the pane user writes there, and its own search reads it instead.
A file with a second link is refused: on a host whose `fs.protected_hardlinks` is 0 a user can
link a file it cannot read, such as the daemon's `legion.yaml`, into a directory it writes, and
the daemon would carry that file under a session's name.
The daemon opens nothing else a claim records, whatever the path: the recorded path is the one
the claim's agent registered, and under a pane user that agent is the pane user, so a claim
recorded before the key was set can name any file the daemon reads.
A recorded path the rule turns down is resumed from nowhere and the claim starts a fresh agent,
as a claim whose session this host no longer holds does.
The daemon searches none of its own directories by that claim's id.
A Claude Code claim is carried at no point: its sessions stand under the state directory, which
moved with neither user.
Before the pane user's search for the session a Claude Code claim resumes, the launch gives that
user's group what the claim's panes left under `<state_dir>/claude/<claim>/projects` while they
ran as the daemon's own user: each such directory becomes `02770` and each transcript `0660`, with
no symlink followed and a file with a second link passed over, so the search reads the transcript
and the pane's Claude Code appends to it.

Boot proves the rule works before it starts anything.
It first reads the daemon's own `/proc/self/mountinfo` and its groups, which no pane can change, and no process of the pane user's, and refuses a `/proc` mounted with a `hidepid` that hides that user's processes from the daemon (any but `0` or `off`, unless the daemon's user is in the group its `gid=` names and the value is not `ptraceable`).
Under such a `/proc`, supervision, which reads `/proc/<pid>/stat` of every pane it watches, would read a pane whose entry the daemon cannot see as gone and relaunch its claim, and would fail every check of a pane whose read is refused.
That refusal comes before any helper runs, so it stops the boot and fails `legion config check` whatever a pane does to the helper, one it kills before the helper answers among them.
Next it runs `legion pane-host self-test` through the switch, and refuses a run that sudo refused, quoting sudo's first line of standard error, as well as a uid that is root's, the daemon's own or not the pane user's, and a name of the pane environment that did not arrive.
The self-test's helper then waits for one reply from the daemon, and before the daemon replies it reads that helper's own `/proc/<pid>/stat`, the read supervision makes of every pane it watches.
A read that fails stops no boot, since a pane can make it fail by ending the helper first.
A host that hides the pane user's processes from the daemon while `/proc/self/mountinfo` shows no `hidepid` option, such as one whose Linux security module refuses the read, makes it fail too.
Where the self-test proves the setup, it then asks that user, through `legion pane-host can-read`, which of the daemon's own
keys it can read — the `legion.yaml` that holds `postgres_dsn` or an inline `private_key`, each
of the daemon's own NATS seed and service token files (`nats_daemon_nkey_seed_file` or
`NATS_DAEMON_NKEY_SEED_FILE`, `nats_daemon_service_token_file` or
`NATS_DAEMON_SERVICE_TOKEN_FILE`; the pane seed is every pane's and no key of the daemon's),
`operator_token_file`, either role's `github_apps.<role>.app_operations_token_file`, the machine
identity token file the daemon trades at the secrets broker (`AGENT_SECRETS_MACHINE_TOKEN_FILE` in
its environment: a pane that read it could trade as the daemon), the PostgreSQL service file the
connection names (the DSN's `servicefile`, `PGSERVICEFILE`, else the daemon's `~/.pg_service.conf`), the database password
file (`passfile`, the service's `passfile`, `PGPASSFILE`, else the daemon's `~/.pgpass`), the
client key (`sslkey`, the service's `sslkey`, `PGSSLKEY`, else `~/.postgresql/postgresql.key`),
the Google credentials file the alert route selects when `dispatch_url` and `LEGION_ALERT_TOPIC`
are set (`GOOGLE_APPLICATION_CREDENTIALS`, else the daemon user's
`~/.config/gcloud/application_default_credentials.json`), its selected external account's
`credential_source.file` (including one selected through an impersonated service account's
`source_credentials`, but not a file the AWS provider or another credential type ignores),
the AWS files the Simple Notification Service (SNS) alert route selects when `dispatch_url` and
`LEGION_ALERT_SNS_TOPIC_ARN` are set (`AWS_SHARED_CREDENTIALS_FILE` or `~/.aws/credentials`,
`AWS_CONFIG_FILE` or `~/.aws/config`, and the selected web identity, container authorization,
single sign-on or login token file),
and `/proc/<the daemon's pid>/environ`
— and refuses the boot naming each one it reads, with the `chmod o-rwx,g-rwx` that puts it right.
Only a path the daemon has already read as a regular file is asked about, so a secret pasted
where a path goes is never sent to the pane user's helper: the helper reads the paths from the
request the daemon writes on its input, and such a secret is no file and in no request.
The Google credential library ignores `CLOUDSDK_CONFIG` and `XDG_CONFIG_HOME` for that default.
An explicit `GOOGLE_APPLICATION_CREDENTIALS` selects only that path, even when it is missing.
With no selected credential file, metadata authentication adds no file to this probe.
The same call checks that the pane user can read each `pi_config_files`, `role_config_files` and
experiment-arm overlay, which replaces the daemon's own read of them.

A pane runs as the pane user, so it can kill or stop the probe's helper before the helper answers or finishes.
That proves no fault of the setup, and it stops no boot: the boot logs one warning that names the op that did not answer or finish and how it ended, or the read of the helper's `/proc/<pid>/stat` that failed, and goes on.
A fault the helper already answered — another uid, a dropped variable, a key of the daemon's that user reads or an overlay it cannot — still refuses the boot, `legion config check` and any launch that ran the probe, even when a pane stops or kills the helper after it wrote its line.
So does a `/proc` mounted with a hiding `hidepid`, which is no answer of the helper's: each run of the probe, the boot's, `legion config check`'s and each launch's alike, reads the daemon's own mount before it runs the helper, so a pane that kills the helper before it answers makes no warning of it.
An answer with no fault whose helper a pane then stopped or killed before it finished does not prove the setup either: the boot warns and goes on, and each launch runs the probe again until every op answers whole with no fault and finishes, and the read of the self-test helper's `/proc/<pid>/stat` succeeds.
Each launch under the pane user then runs the probe again before its pane starts, under the probe's own bound, and is refused with the probe's reason until a run answers with no fault, finishes and reads that `/proc/<pid>/stat`, so no pane starts on a setup that no probe has proven.
A run that answers a fault refuses its launch, naming the fault, as the boot would have refused.
Once a run has answered with no fault, finished and read that `/proc/<pid>/stat`, no later launch runs the probe again: what it proves is the sudo rule, this host's `/proc` and the modes of the daemon's own keys, none of which a pane can change.
Launches that ask while a run is in flight wait together for the one run that starts once it ends, as they do for the boot gate.
`legion config check` reads the probe by the same rule: it refuses where the daemon's own `/proc` hides the pane user's processes, where sudo refused the rule or where the probe answered a fault, whatever the helper did after its line, and prints the boot's warning where a helper of the probe ended, or the read of its `/proc/<pid>/stat` failed, without proving the setup.

The daemon tells sudo's refusal from a pane's end of the helper by how the process it started ended.
That process is sudo, whose real and saved uids are root's or the daemon's user's, so no process of the pane user's can signal it.
sudo exits 1 where it refuses to run the helper, a rule without `NOPASSWD` or `SETENV` among the reasons, before any process of the pane user's runs.
Otherwise it exits with the helper's own status, or, where a signal ended the helper, sends itself that signal (sudo(8), "EXIT VALUE").
So a helper a pane killed is a sudo that died of a signal, and a helper a pane stopped runs to the probe's bound.
A helper a pane sent `SIGQUIT`, `SIGABRT` or another signal on which the Go runtime prints its stack exits 2, and the helper catches `SIGINT` and `SIGTERM` and answers all the same.
The helper exits 1 only where it refuses its own request, which the daemon writes on a pipe of its own.
The self-test and the can-read start no process of their own, and a helper's output is a pipe the daemon's user made, which no other user can open through `/proc/<pid>/fd/1`, so no process of the pane user's but one that may trace the helper can put a line on what those two answer.
A pane that may trace the helper's process, where `kernel.yama.ptrace_scope` lets one process trace another of its user's, can make it exit or answer as it likes, a fault among the answers, so set `kernel.yama.ptrace_scope` to 1 or more on a host that runs panes as their own user.

What no key of the daemon's protects, and what this check cannot see:

- A `pg_hba.conf` line that admits the daemon's role by `trust` lets the pane user connect to the
  deployment's database as that role with no password at all, and so does a `peer` line whose
  `map=` lets the pane user's Unix name connect as that role.
  A `peer` line with no map admits only the Unix user whose name is the role's own, so it keeps
  the pane user out where the daemon's role is named for the daemon's Unix user.
  Admit the daemon's role by `scram-sha-256` with a password, or by `peer` where no map lets a
  Unix user other than the daemon's connect as that role.

- The files a `private_key_command` or a `token_command` reads are the command's own, and the
  daemon cannot name them: it runs the command and reads its output.
  Keep each such file, and the agent-secrets session the command uses, unreadable to the pane
  user.

- A key the deployment keeps somewhere the daemon never reads as a path is not asked about.

Two more things change under a pane user.
The boot gate's whole plugin verification runs inside the helper, whose input is the daemon's
request, so a launch prefix that asks a question at a terminal cannot be answered and the gate
fails rather than hanging; `omp_launch_prefix` must ask nothing.
A pane under a pane user cannot reach the daemon's private tmux server, so its session registers
with no tmux place and, on Claude Code, no window title; nothing else of the session changes.

Every act the daemon makes as the pane user waits on a helper of that user's, which a pane can stop with SIGSTOP or keep writing a line that never ends, so each act runs under a bound the daemon sets: its own, or its caller's deadline where that comes first.
The bound rides in the helper's request, and a helper that is not stopped ends itself and every child it started when the bound passes.
At the bound the daemon closes the helper's input, which is how a helper is told to stop, and reads what it answers in the time an orderly stop takes, two seconds.
The daemon starts each helper's sudo in a session of its own, whose id is the pid of that sudo, so the helper and everything it starts are in that session unless they leave it, and no other process can join it.
That holds only while sudo runs its command in that session itself: under a sudoers rule with I/O logging (`log_input`, `log_output` or an I/O plugin) sudo runs its command under a monitor in a session of its own, which the daemon cannot name, so the rule must leave I/O logging off.
A helper still there after that stop is ended with every process of the pane user's in its session: the daemon runs `legion pane-host end` as the pane user, through the same sudo rule, which sends each such process SIGTERM and SIGCONT, so that a stopped helper goes on and stops in order, and kills whatever is left two seconds later.
The end names the session by the pid of the sudo the daemon started, which the daemon has not yet reaped, and never by a pid a helper wrote, so it signals no process that was not started for that act.
The codegraph build a provision starts leaves the session on purpose, and no end reaches it.
The end's helper is the pane user's too, so a pane can stop it or have it fail as it can the helper it ends.
However the end goes, the daemon sends the sudo it started SIGCONT, kills it where it has not exited two seconds later, and reaps it, so no process of the daemon's is left stopped; what of the pane user's the end did not reach can outlive the act.
The act then fails with a reason that names the helper's op and its bound, and the store lock and the checkout place it held are let go when the act returns, whether or not its helper was ended.
An act's wait for the store lock of its repository is spent within that act's own bound, so an act queued behind a stopped helper waits no longer than its bound either, and one that gives up takes the lock from nobody.
A provision, the preparation of a review's commits and the removal of a workspace also take the lock of the repository's shared clone, an exclusive `flock` of the clone's `.git` directory, which a pane's shim holds while it adds the working copy of a task to the clone.
With no pane user the daemon takes that lock itself, after the store lock.
Under a pane user the clone and its `.git` directory are the pane user's, so a pane can hold that lock for as long as it likes, and the daemon takes no lock on a file of the pane user's.
The helper takes that lock as the owner of the clone, after the store lock, and it waits for the lock only within the act's bound.
So an act on a clone that a pane keeps locked fails at its bound with a reason that names that lock, and no thread of the daemon's stays to wait for the lock.
The acts, the op each sends and its bound:

- The outbox's provision or removal of a workspace, its preparation of a review's commits, and a launch's read of whether its workspace needs a provision (`workspace`, with `prepare-review` the review preparation's act): four hours, which holds the 3 h 20 min the daemon's own process lets the first provision of a repository run (22 commands under the slow-command budget of five minutes each, the clone under 30 minutes and the checkout under an hour) and the act's waits for the store lock, the lock of the shared clone and a checkout place.

- The outbox's start of a provisioned workspace's codegraph build (`warm-codegraph`): one minute, since the act ends once the build has started and the build itself runs on in a session of its own.

- The boot's fix-up of every shared clone's credential helper (`configure-credential`): ten minutes.
  The fix-up's own deadline, two minutes, comes first, and no other step of the boot shares it, so a fix-up its helper holds costs the boot those two minutes and the helper's end.

- Each run of the boot gate's whole plugin verification, the boot's and each launch's (`gate`): `slow_command_timeout_seconds` and one minute, six minutes at the default, a deadline the daemon sets for the one attempt of the load probe that each run makes.
  It holds that load probe under the probe budget, sudo's start, the manifest reads and the stop of the probe's process group; the boot logs a run it ends there and goes on, and a launch it ends there fails, naming that bound.
  The op's own bound, one hour, comes first only where `slow_command_timeout_seconds` is 59 minutes or more.

- The boot's proof of the sudo rule and its question of which of the daemon's files the pane user reads (`self-test` and `can-read`), and each launch's run of both again where the boot's ended before it answered or finished or could not read its self-test helper's `/proc/<pid>/stat`: one minute each, or `slow_command_timeout_seconds` where that is less, the self-test helper's wait for the daemon's reply among it.
  A launch whose run of the probe one of these bounds ends fails, naming the op and that bound, and the next launch runs the probe again.

- Each command of the boot's model-fallback read and each role overlays' check (`run`, at the boot and at each launch): two minutes, which holds the minute each such command is given of its own.
  The boot's model-fallback read shares no budget with the steps after it: the boot makes a fresh budget for them once the read returns; where the read fails or reaches its bound, the boot warns, reports the capability unread, and goes on.

- A launch's search for the session it resumes (`find-session`): two minutes.

- A launch's carry of a session into the pane user's own sessions directory (`carry-session`): ten minutes.

- The end of a helper that did not stop (`end`): one minute.

A new act the daemon makes as the pane user is a new op of `legion pane-host` with a bound of its own (`paneuser.Bounds`), and this list names it.

Every request the daemon sends on the worker stream waits on a process of the pane user's too, though none is an act of a helper: under a pane user the pane's own shim, through which each request is answered, and the Oh My Pi it runs, which answers some of them, are that user's.

What a helper logs during an act reaches the daemon's log as the act's own lines: a provision's and a review preparation's as warnings, and the boot gate's as the gate logs them where there is no pane user.
No process of the pane user's can write on a helper's output through `/proc/<pid>/fd/1`: that output is a pipe the daemon's user made, which the kernel opens for no other user.
What the helper writes there carries what a process it starts for its act prints, though, such as a git hook or a configured program of a clone a pane writes, or a plugin the gate's Oh My Pi loads, and a process that may trace the helper writes there as it likes.
So the daemon relays the first 100 lines of one act, each cut to its first 4 KiB with the line's `cut_bytes` naming the bytes cut, and once the act is over logs one warning whose `dropped_lines` says how many more it dropped.
A provision or review preparation the daemon makes in its own process, with no pane user, logs its lines within the same bound.
A path a helper answers that the daemon logs, such as the copy a carry wrote or why a workspace needs a provision, is cut the same way, and a launch's warning of what its session search skipped names the first ten entries and counts the rest in `unnamed_entries`.
The error each act of the list answers (`workspace`, `warm-codegraph`, `configure-credential`, `gate`, `self-test`, `can-read`, `run`, `find-session`, `carry-session` and `end`) reaches the daemon cut: an error within 4 KiB is whole, and a longer one keeps at most 4 KiB, its start and its end with ` [<n> bytes cut] ` between them, the count of the bytes left out, so a pane that writes a long manifest version, path or reason makes no long line.
Either way, a URL's credentials and its query in such an error are taken out.
An error keeps its end because a failed `jj` command ends its error with what to do about a git lock.
What a pane's own shim sends on the worker stream is cut the same way: a refusal of a request, the reason a prompt ran no turn or failed and its error's provider, model and code, a malformed frame's error, the delivery id that a turn's start, a prompt's result or an unawaited refusal (one replayed from an earlier connection, or one of a prompt whose wait ran out) names, a tool step's name and call id, the provider and model a message answered with, the command a response names, and each model a launch's totals name.
A shim cuts the reason of its own refusal to the same 4 KiB with the same mark, so the daemon's log and the claim's record carry that reason as the shim cut it, naming the shim's count; a shim of an earlier release marks its cut on a line of its own, and the daemon then keeps the two ends of that answer in turn.
A refusal's code and request id, and each value of an extension's failure, are logged cut to their first 4 KiB, with the line's `cut_bytes` naming the bytes cut; and totals that the daemon refuses quote at most the first 64 bytes of a model's name.

`legion controller start` keeps a state directory of its own (`$XDG_STATE_HOME/legion` by
default).
Under a pane user it must not be the daemon's state directory: the controller writes its own
secrets there as the operator, owner-only, and the two deployments would then fight over the
modes of one tree.

## How workspaces are provisioned on the host

Each repository has one shared jj clone at `<state_dir>/repos/github.com/<owner>/<repo>`, and each
issue a jj workspace of it at `<state_dir>/workspaces/<owner>/<repo>/<issue, lowercased>`, on the
bookmark `legion/<ISSUE>`. The first provision of a repository clones it with the implement App's
installation token, handed to git through a one-shot 0600 credential helper under the state
directory. Every launch first makes sure its issue's workspace is there: a claim resumed,
relaunched or recovered, as well as a new one, is provisioned when its directory is missing, when
its checkout never finished (it holds no sparse pattern, read with `jj sparse list
--ignore-working-copy`; a workspace an agent narrowed keeps its patterns), or when its checkout
finished and the checkout marker below is still on it, checking out `legion/<ISSUE>` when GitHub
has it. A launch waits for a provision or removal of the same issue that is under way.

Where `legion.yaml` sets `git_base_url`, the clone, its fetches and the fetch of a review's
recorded commits reach `<git_base_url>/<owner>/<repo>` in place of GitHub, and `git_ca_file` names
the one bundle git trusts for that base alone.

Provisions of different issues run side by side. Everything a provision does to the shared clone
runs under the clone's one store lock: a fetch of the default branch and the issue's branch alone,
the workspace's registration with no files (`jj workspace add --sparse-patterns empty`), its
bookmark, and the clone's git configuration. The checkout of the working copy (`jj sparse reset`
in the new workspace) writes only that workspace and runs with the lock released; at most 16
checkouts run at once, and a provision waiting on its repository's store lock holds no place
among them.
If the issue has no local bookmark and origin has no issue branch, the workspace starts on the default branch without creating a local issue bookmark.

Right after `jj workspace add` registers a fresh workspace, before any later step of
the provision, `Provision` writes `.jj/legion-checkout` without following a link, and removes it
once a `jj sparse reset` succeeds. A daemon stopped between the checkout's end and that removal
leaves the marker on a whole workspace; the next launch provisions that workspace before its pane
starts, and the provision removes the marker and nothing else, so no pane works beside a marker.
A workspace whose provision failed or was cut short anywhere between that add and its checkout's
end holds no sparse pattern and keeps that marker; no pane starts before `Provision` returns, so
its next provision takes the workspace away under the store lock (deleting `legion/<KEY>` if
it points at the unfinished working-copy commit, renaming the directory aside to
`<dir>.removing`, forgetting the workspace in the shared clone and removing its git worktree
entry — logged as `workspace-reset` on Kubernetes), adds it again from nothing
(`workspace-registration`), and, with the lock released, deletes `<dir>.removing` without
following a link (`workspace-delete`) before checking out (`jj sparse reset`). A workspace with no
sparse patterns and no marker (one whose patterns an agent cleared, or one an earlier release
registered) keeps its untracked files and gets no marker. A removal takes the issue's turn and
holds the store lock only for its jj commands on the clone and the move of the workspace aside to
`<dir>.removing`; the directory is deleted after the lock is released. A `<dir>.removing` a crash
left (from a removal, or a provision stopped after its `workspace-reset` renamed the directory
aside) is deleted by the issue's next provision or removal before either takes the lock.

A store may be made before the daemon's first boot, with the same jj the daemon uses, as the
daemon's user: a colocated `jj git clone https://github.com/<owner>/<repo>` into the clone path,
then `jj -R <clone> --ignore-working-copy config set --repo git.abandon-unreachable-commits false`.
A directory there without `.jj` is removed and cloned again; one without `.git` is not a store.
Boot rewrites every store's credential helper to `legion git-credential`.

The reviewer's pane, and the pane of each role of type `review` that the issue's plan defines, starts in the ordinary writable issue workspace that `LEGION_WORKSPACE` names.
Fresh and resumed review roles use the same workspace launch path as other issue roles.
A resume uses the backend's ordinary session-resume path, with no reviewer-specific directory or flag check.
A review role can inspect and edit tracked and untracked files, build, run tests and debug with normal tools.

The recorded head names the pull request selected for the review role. A native task uses its confirmed placement. A retained phase review can use the architect's recorded `assign_review` target.
A claim whose agent runs a step of another role is given no head.
While no pull request is recorded, a role of type `review` that the issue's plan defines is given no head at its own step before its task's implementer step, when its agent runs no step, and for an issue with no plan rows or no record.
Its own step after that implementer step is refused a launch with no pull request, as a built-in reviewer is in every state.
When the agent runs no step, including after its review step in accepting, merging or retro, it is given the issue pull request's head and base.
Dispatch confirms the base observed for a native task's exact head. A retained phase review reads the base with the recorded head from GitHub.
Before it starts the review role, the daemon fills missing commits in the issue's object store with the existing read credential.
It fetches each commit by its full ID, never by a branch, so the last head of a merged pull request whose branch was deleted is still read.
The fetch does not change shared refs, the index or the working tree.
Under `runtime.tmux.pane_user`, that preparation runs as the pane user through the helper's `prepare-review` act, because the shared clone and its object store belong to that user.
The daemon keeps the store lock and read token, which the helper asks for over its own pipe.
The daemon process removes retired reviewer clones itself when their issue workspace is removed; they are not pane-user state and their removal uses no helper act.
On tmux, preparation and verified reads use the same compiled Git executable.
If the daemon's workspace Git is a wrapper, the review uses the first compiled Git on the daemon's absolute `PATH` entries.
If none is available, the review role's launch stops and names `LEGION_GIT_PATH`.

`LEGION_REVIEW_HEAD` names the recorded head, and `LEGION_REVIEW_BASE` names the exact base commit when it is known.
For a task review, confirmation keeps the observed base or its absence for retries of the same launch.
The current launcher checks the recorded snapshots and fetches missing snapshots with depth one without walking the range at startup.
The reviewer can read recorded files with `git show "$LEGION_REVIEW_HEAD:<path>"`.
When an exact base is available, `git show "$LEGION_REVIEW_BASE:<path>"` reads its repository rules.
Ordinary `git diff "$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD"` also needs enough history to find the merge base.
A base branch name alone does not establish an exact review range.
For each build, test or debug run, it records the command, output, source commit and tracked or untracked local edits.
Output from a locally edited checkout is not evidence from the untouched recorded commit.
Shared writes require coordination, and a kept session does not preserve uncommitted files or running jobs.

The optional `legion review-read` helper reads recorded files, paths and diffs.
`legion review-read file --base <path>` and `legion review-read ls --base` read the recorded base.
The helper verifies the Git objects it reads without loading workspace Git configuration or running repository programs.
When Dispatch records a comparison, `legion review-read diff` uses its unique merge base or a proved preceding review revision.
The reader verifies the required snapshots, trees and changed blobs locally. It can fetch missing snapshots without moving refs or editing the worktree.
If Dispatch cannot prove the requested range, the reader returns the reason. A retained launch without comparison evidence uses the verified on-demand history reader.

The reviewer uses the runtime's normal Git path and configuration, without a reviewer-only shim or command filter.
Ordinary Git configuration can select external diff commands and text conversions.
Ordinary Git and jj commands in issue pods and tmux workspaces use Git's maintenance defaults unless Git configuration overrides them.
Issue-pod setup suppresses automatic maintenance for the commands it starts.
When a clone retains evidence of prior issue-pod provisioning, setup can remove the exact old pair of local maintenance settings once.
When the clone keeps only its default-branch fetch rule, that evidence includes the retained Jujutsu operation that initialized the issue clone and a creation record from its checkout.
A clone with only that fetch rule and no retained initialization operation keeps its maintenance settings.
An intentional `gc.auto=0` plus `maintenance.auto=false` on a positively identified old issue clone is indistinguishable from the old provisioning settings.
In issue pods, reviewers have no separate contract-floor launch or delivery wait; a below-floor pod is kept for every role.
A role of type `review` that the issue's plan defines starts, and receives tasks and held messages, only in a pod whose role-init prepares its recorded review commits; a pod made before that support waits for its normal update round.
The ordinary credential routing and commit trailers remain unchanged.
The `ready_for_update` signal reads the remote bookmark without taking a Jujutsu snapshot of the working copy.

Before the daemon sends a review task or a conflict notice to the reviewer, it compares the recorded head with the head the review process received.
If the head moved, the daemon starts a new process in the same session before sending the message.
The daemon also compares the head when a review role's own turn ends.
A replacement process uses the daemon's recorded head, which can lag GitHub after a push.
The claim's row keeps the head each launch was given
(`claims.review_launch_head`), so a daemon that restarts goes on sending a live review role its tasks
in the pane it found while the head has not moved; only a pane an earlier release launched, whose
row records no head, is started again at its next task. The task or message goes to the new pane
once it is ready, and the old pane is sent nothing. A relaunch whose launch still gives the
review role another head is not raised a second time for that head: the task waits, with one error
line, until the record holds another head.

When Dispatch moves an admitted issue onto another repository, the daemon corrects its record
and replaces nothing here, because
a pane runs in no pod: each pane goes on in the workspace of the repository the issue left until
its next launch, which provisions the new repository's workspace.
Whatever that pane never pushed stays in the old workspace directory.

## Moving a project onto tmux

A tmux daemon can take over the store of a daemon that ran the project under `runtime: kubernetes`,
when its `legion.yaml` sets `runtime.tmux.take_over: kubernetes`.
Without that key it refuses every claim whose recorded process is a pod, and does not start.
The store's hold refuses a second live daemon of the project on the same database, whatever its runtime: its boot waits at least 90 seconds for the first daemon to let the project go, and then stops.
The instance lock of `legion start` is still a file on each machine, claim records are written by whichever daemon wrote last, and an issue pod, which outlives its daemon, is outside the hold and still the operator's to stop (step 1), so the order matters:

1. Stop the Kubernetes daemon. Its issue pods outlive it: push every issue's unpushed work, the
   issue's working copy and each task's, then
   delete the project's Sandboxes (`kubectl -n <namespace> delete sandbox -l
   'legion.dev/project=<project>'`), which takes each pod and each pod's disk, and wait until none
   of the project's Sandboxes or pods is left. A pod still running beside the tmux daemon is a
   second agent on the same claim and branch.
2. Put each claim's session file where its pane's Oh My Pi keeps sessions, in a folder one level
   down, under its recorded file name (`<timestamp>_<session id>.jsonl`): either at the recorded
   path itself, or in one of the two sessions directories a launch searches.
   The first is the pane's own, read from the environment the pane inherits:
   `<HOME>/.omp/agent/sessions`, or `<HOME>/.omp/profiles/<profile>/agent/sessions` when the
   daemon's environment or `pane_env` sets `OMP_PROFILE` or `PI_PROFILE`, or
   `$XDG_DATA_HOME/omp[/profiles/<profile>]/sessions` when that directory already exists.
   The second, searched after it, is `<state_dir>/home/.local/share/omp[/profiles/<profile>]/sessions`, the sessions directory of a pane whose `XDG_DATA_HOME` is `<state_dir>/home/.local/share`, again only when it already exists; a session found there is resumed where it is, and the launch warns, naming that directory.
   A profile named only inside `omp_launch_prefix` is not read in either.
   Under `runtime.tmux.pane_user`, put the file in the pane user's own sessions directory alone,
   the first of the two with `<HOME>` the pane user's home and `$XDG_DATA_HOME` only what
   `pane_env` sets, as a file that user owns, in a folder that user can read: its agent reads the
   file and writes on to it.
   A pod's recorded path stands under none of the directories a pane under a pane user keeps its
   own data in, so the launch carries the file from there only where it stands one folder below a
   sessions directory of the daemon's own panes, and the search after that reads the pane user's
   own directory alone
   ([Running panes as their own user](#running-panes-as-their-own-user)): a file at the recorded
   path, or under `<state_dir>/home/.local/share/omp[/profiles/<profile>]/sessions`, is found
   nowhere, and its claim starts a fresh agent.
   A session the Kubernetes runtime kept in its session database
   (`runtime.kubernetes.session_store`) is not carried: no command writes its row out as a file,
   so its claim starts a fresh agent from the issue's pushed branch and committed handoffs.
3. Set `runtime.tmux.take_over: kubernetes` and boot the tmux daemon with the same Postgres.
   Each claim whose recorded process is a pod is reported gone, displaced, and relaunched in a
   pane, charged nothing, on its session when step 2 put its file in a place it names for this
   deployment, searched by file name or session id.
   A session found nowhere starts a fresh agent, uncharged, which registers a session of its own;
   the loss is posted on the issue and told to its architect, to the controller and to the new
   agent in its own prompt.
   That holds whether or not `take_over` is set — a session no store holds is gone whichever
   runtime last wrote it — so what this key buys is the takeover of the other runtime's locators:
   a claim whose pod this daemon cannot see is resumed without waiting that process out.
   Each workspace is provisioned before its first launch.
4. Retry what failed to launch meanwhile, once the cause is gone: `legion claims retry --failed`,
   with the daemon's own release of `legion`
   (an architect relaunches on its session, or on a new one once supervise's `forgetSession` has
   dropped it; a phase worker whose issue is held for its own role retries that phase).
5. Remove `take_over` once every running claim has relaunched in a pane and no claim still needs to resume a session the Kubernetes daemon ended.
   After that, the tmux daemon refuses to resume a session using a locator from the other runtime.
   A tmux daemon pointed at a store a Kubernetes daemon still drives waits at least 90 seconds for that daemon's hold and then stops, with or without `take_over`.

`legion project release` does not serve this move. It releases a project's pods for a move between
Kubernetes clusters, and no test boots a daemon of the tmux runtime after a release, so take step 1
by hand as it says.

## Rotating broker-held App keys

Rotate the keys in the broker's `github-app` secrets, not on the daemon's machine:

1. In each GitHub App's settings, generate a new private key and leave the old key active.

2. Update the matching broker secret, `LEGION_IMPLEMENT_APP` or `LEGION_REVIEW_APP`, as [Store the App key](site/src/content/docs/broker/guides/github-app-for-a-dev-box.md) shows:
   its value is the JSON document `{"app_id": …, "private_key": "<the new PEM>"}`, set with `agent-secrets secret set <NAME> < app-key.json`, never the bare PEM.
   Keep the secret's `github-app` type and its GitHub owners.

3. Open a registered shell of your own (`agent-secrets register --wait 10 --exec -- sh`; the daemon's session cannot be entered from another terminal), then run each role's `token_command` from [the App section](#the-legion-implementer-and-legion-reviewer-apps) there, with `LEGION_GITHUB_OWNER`, `LEGION_GITHUB_READ_ONLY` and `LEGION_GITHUB_ROLE` unset, and confirm it prints the installations' tokens (`LEGION_REVIEW_APP` waits for a person's approval).
   Then confirm a fresh worker pane's `gh auth status` succeeds with account `x-access-token`.
   The daemon needs no restart: `token_command` gets fresh tokens as its cached leases near expiry.

4. Only then revoke the old private keys in GitHub App settings.
   Revoking them before the broker can mint with the new keys would break token refresh and,
   once existing tokens expire, the panes' `gh` and `jj git push` credentials.

## Saying when the daemon is serving

`GET /readyz`, at the API port legion.yaml's `port` names (13370 by default, `defaultPort` in
`packages/daemon/internal/config/config.go`), is the daemon saying whether it serves. It carries no
token and reads no database, and what a caller sees follows the daemon's life:

- While the boot runs, no answer at all. The daemon binds its port early in the boot but serves
  HTTP only once the boot is done, so a request waits in the kernel's queue until the caller's own
  timeout runs out.

- `200 {"status":"ok"}` once the daemon serves: its runtime built, its launcher acceptor installed
  and its API serving. `503 {"status":"starting","waitingFor":"the daemon to serve"}` answers only a
  request that reaches the instant between the server starting and the latch being set.

- `503 {"status":"stopping"}` from the moment the daemon's stop begins, on a connection the server
  still holds through its drain. A new connection gets no answer, because the drain closes the
  listener at once.

It reports nothing beyond that boot's own progress, so the answer is the same under any load and
while every connection of the pool is busy. `/healthz` answers 200 on every request the API takes,
the drain's included, and says nothing about the boot, so a start script or a supervisor on this box
waits on `/readyz` instead, with a bound on each try, since a try during the boot gets no answer:
`until curl -fsS --max-time 2 http://127.0.0.1:13370/readyz; do sleep 1; done`.

A Kubernetes deployment declares it as the daemon container's readiness probe. Those manifests are
in another repository, not this one.

## Serving on a socket the harness holds

`legion start` binds legion.yaml's `bind` and `port` for its API. With `LEGION_LISTEN_FD=<n>` in
its environment, it serves the API on descriptor `<n>` instead, a listening TCP socket it inherited
from whatever started it, and binds nothing. A test harness opens that socket on port 0, so the
kernel chooses the port, and holds it until the daemon serves on it; no other program can take the
port in between. A shared-box deployment leaves the variable unset.

- The file's `bind` and `port` must name the socket's address: `bind` an IP literal equal to the
  socket's IP (`0.0.0.0` matches only a socket on every IPv4 interface, and a host name matches
  nothing), `port` its port. The registry entry, the default `daemon_url` and `legion state` dial
  them. A socket they do not name, or a descriptor that is not a listening TCP socket, refuses the
  start before it takes the team or opens the store, naming `LEGION_LISTEN_FD` and the setting:
  `legion start: legion.yaml: port=8081 does not match LEGION_LISTEN_FD=3, a socket listening on 127.0.0.1:8080`.
- The daemon takes the socket over before it runs anything, the configuration's token commands
  included, and serves on a close-on-exec copy, then unsets the variable: no process it starts, its
  panes and tmux server among them, holds the socket or inherits the variable.
- The boot line `legion daemon started` names the address the daemon serves on, as it does when it
  binds.
- `legion config check` binds nothing and never reads the variable.
