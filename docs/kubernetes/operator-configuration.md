# Operator configuration

The Go coordinator's.
Legion holds no provider or route.
`legion.yaml` lists models in `models`; a role can select one in its plan block or repository file.
Everything a pod's Oh My Pi needs to reach a model is the operator's, and the daemon hands the same pieces to every pod it runs:
each issue's pod (every role of it alike) and the image probe's.

- **`github_session_rest_budget`** changes nothing: `legion gh` refuses no session's REST call for the number of calls the session has made, since Legion sets no limit on an agent's GitHub calls, and its ETag cache still revalidates each eligible read.
  The loader accepts the key with a warning, and the next release refuses it as an unknown key, so remove it from `legion.yaml`.
  [No limit on a session's GitHub REST calls](../deployment.md#no-limit-on-a-sessions-github-rest-calls) says what a pod of an earlier release still refuses.

- **`controller_only_exchange`** changes nothing: it gave the daemon-launched controller alone a broker-traded Dispatch credential while the daemon and the issue pods kept the shared bearer, and under `dispatch_token_broker: true`, which a daemon with a `dispatch_url` needs to boot, every session already trades for a credential of its own ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
  The loader accepts the key with a warning, which boot logs and `legion config check` prints after its OK line, and reads no value from it, so remove it from `legion.yaml`.

- **The project's repositories** come from Dispatch: each issue's repository is the one Dispatch resolves for it (its own, else its nearest ancestor's in its own project, else the project's default repository, which is set in Dispatch);
  `legion.yaml`'s `projects.<KEY>` names none and refuses `repo`.
  The daemon boots for any project, and at boot fills a record without its repository columns (one read each, bounded at 15 s; a failure leaves the record for the refresher);
  it proves each role App's key with GitHub's read of its installations, and a refusal of that read stops the boot naming the App, while an App installed on no account boots with one log line.
  Once the API serves, the daemon prepares each repository its records name, beside the boot, and it prepares a repository again when the first issue on it is admitted and when a launch works a repository the cache set does not hold (no live record names it):
  it checks that both GitHub Apps are installed on it (`GET /repos/{owner}/{repo}/installation` under each App's JWT), reads its name and default branch, and asks Dispatch about its webhook App;
  a repository either App is missing from changes no record, `legion state` prints a `repository <owner/name>: <why>` line for it, and `legion state --json` shows it under `repositories.live` with its `apps`;
  a repository whose installation read fails (any failure but GitHub's answer, an installation or a 404, a read longer than 15 s included;
  each read is bounded on its own, never the check as a whole, so a slow GitHub that answers is served) is shown the same way with its `readError`, and a repository GitHub answered for before keeps that answer;
  each repository whose answer is bad is read again, 30 s doubling to 10 min, until GitHub answers.
  An event of an unrecorded issue on a repository GitHub did not answer for is applied and acknowledged with nothing said on it and nothing kept, and once GitHub answers, the daemon recovers the repository:
  one read of Dispatch's project listing, applied as the boot applies it, to the unrecorded issues on it, under a parent on it, or whose event it applied silently for it during the outage (a labelled root admitted, a child of a live tree recorded under it, parents first, a person's issue left as it is), tried again on a failed listing.
  Each role's gh bundle holds its App's installation-wide token for every installed owner, plus configured rename aliases, except an owner whose mint GitHub definitively refuses.
  A refusal of the issue's default owner fails the bundle ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
  A claim on an issue the workflow does not record, such as an operator's tree, works the repository Dispatch resolves for that issue, read at its first launch and kept while the issue holds its workspace;
  when the issue resolves to none, the launch is refused with `<KEY> names no repository: set the repository of <KEY>, or the default repository of project <PROJECT>, in Dispatch`, and the daemon stays up.
  **Upgrade order:** Dispatch first (it resolves each issue's repository), then set the old `projects.<KEY>.repo` as the project's default repository in Dispatch, then delete the key and start this daemon;
  its first boot fills every record written before the record carried its repository from Dispatch's resolution, and leaves, naming it in the log, each record that Dispatch resolves to none, or to another repository than the one of the issue's pull request, whose launches are refused until it is filled.

- **A repository whose default-branch read GitHub refuses for its rate limit** is served on the default branch the daemon holds for it, from its last read or a record of an issue on it, and is read again once the limit resets;
  the event of an issue on a repository the daemon holds no default branch for is delivered again once GitHub's wait has passed.

- **A project with no live record** boots and serves all the same, and its boot logs one line at info, `workflow: no live record of the project names a repository, so the daemon serves no repository until an issue names one`, with the project.

- **An issue's repository** is the one Dispatch resolves for it, which is any `owner/name` an issue or its parent chain in its own project names, recorded with that repository's default branch as GitHub names it, and the record follows that resolution from then on.
  A later change of it moves the record onto the new repository, its default branch and GitHub's spelling of it, in the pass that reads the change: a live Dispatch event of the issue, the hand-over the outbox completes, or a pass over Dispatch's listing, which makes the single-issue correction for each recorded issue it reads, as a live event of that issue would: the one pass over every recorded issue the daemon makes once its boot is over, or one it owes an issue whose earlier pass GitHub did not answer (below) or found the record moved.
  Each of those passes reads both role Apps' installations on the repository the change names, GitHub's spelling of it and its default branch at that moment, and writes the correction from that read alone.
  That correction is one statement in the fact's own transaction (`record.(*Postgres).CorrectIssueRepository`), so it moves nothing to the backlog, reruns nothing and opens no generation, and the record keeps the repository the issue left and the moment of the correction.
  Under this runtime the daemon then replaces the issue's pod, since the pod holds the clone, the gh directories and the token of the repository the issue has left, and the update round carries that replacement as it carries any other: every role is asked to push its work and answer the round, and the pod is replaced once every role has answered or at the round's bound, with no rescue of what a role left unpushed ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  Under `runtime: tmux` the daemon replaces nothing ([How workspaces are provisioned on the host](../deployment.md#how-workspaces-are-provisioned-on-the-host)).
  The next task of each worker of the issue names the new repository, the repository the issue left and the moment of the correction, and, where the correction left the issue's pull request open on the repository the issue left, that pull request and that repository, and that the daemon applies no GitHub event of it to the issue from then on.
  The record says the same with no key of its own: the issue's `pullRequest.repo` on `GET /legion/v1/state` is the repository the pull request was opened on, which no correction moves, and `repo` beside it is the repository the issue works now.
  The only other writer of a recorded issue's repository is this release's one-time rename pass, which writes a configured rename's `to`, as GitHub spells it, over its `from` once GitHub shows the transfer (`record.(*Postgres).RenameIssueRepository`, beside `CorrectIssueRepository`).
  It is no correction: the pair names one repository, so the record keeps no repository the issue left, and a resolution that still names the `from` after the pass wrote the `to` is no change, corrects nothing and replaces no pod.
  A pass applies its change only while the record holds the repository it held when that pass read the record (a configured rename's two names, or two spellings of one name, are no move): two reads of Dispatch at one sequence cannot be ordered and a correction moves no sequence, so a pass that read the record before another pass moved it, such as a hand-over whose Dispatch read is at a follow's own sequence or an event that arrives after a follow, writes nothing and says nothing rather than put the record back on an older resolution.
  The daemon owes such an issue a pass over Dispatch's listing, asked when the pass that wrote nothing commits, which reads Dispatch and GitHub again; a daemon that stops before the ask loses only the ask, since its next boot's listing finds every recorded issue Dispatch resolves to another repository than its record names and asks for that pass over them.

- **A repository change the daemon cannot apply yet** waits on the record.
  A change onto a repository a role App is not installed on, or onto one GitHub does not have, is not written onto the record: the record keeps the repository it has, the daemon says so on the issue once, and the change waits on the record (`repoChangePending` and `repoChangeReason`, on the issue of `GET /legion/v1/state`, `legion state --json` and a worker's `read_record`).
  A waiting change is read again at the issue's next event or at the daemon's next boot, and applied once both role Apps are installed on the repository, as the issue is told (`Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on <X>.`): installing the App starts no pass by itself.
  Before dispatch://INFRA-4401 (#4493) only a change onto a repository no mapping named waited that long, since a read of Dispatch's repository mapping read a mapped repository's installations again and made a pass over every recorded issue once it served the repository; the daemon reads no mapping since #4493, which widened that wait to every repository a role App is not installed on.
  An admission may take a read kept from an earlier preparation, but a correction never does: it writes a repository Dispatch moved the issue onto, often long after any read kept of it, so a kept read could miss an App uninstalled since or a default branch renamed since.
  The boot's listing reads no GitHub for a recorded issue's change and writes nothing for it, and the boot asks for the listing pass instead, which reads GitHub once the boot is over.
  A read GitHub does not answer, its rate limit included, is no refusal: the correction writes nothing and says nothing, and the daemon owes the issue a pass over Dispatch's listing that reads the repository again, until GitHub answers.
  That pass runs at once unless one already owed covers the issue (one owed for it, or the pass over every recorded issue a boot asks for); otherwise, and after each pass GitHub still does not answer, it comes at the latest at the next run of one backoff all owed passes share, 30 s doubling to 10 min, which starts again at 30 s only once no pass is owed.
  Once GitHub answers, that pass applies the change or leaves it waiting as above, with no event of the issue and no boot.
  A resolution that names no repository at all is said on the issue as a refused change is, and leaves no change waiting.

- **`runtime.kubernetes.pod`** has five keys.
  `env` is variables set in the agent's container.
  `volumes` are each one `secret`, `config_map`, `projected`, `persistent_volume_claim` (a claim of the daemon's namespace, by `name`) or `nfs` (`server` and `path`) source, never an inline `csi` volume ([Network shares](network-shares.md#network-shares));
  a `secret` or `config_map` source may set `default_mode`, the octal mode of every file it projects, such as `0440` in place of Kubernetes' default 0644 ([Configuration](configuration.md#configuration));
  a projected `service_account_token` must last at least 600 s, the least the API server issues, and its `audience` may not still hold a `${…}` placeholder, which nothing expands.
  `volume_mounts` are read-only unless `read_only: false`, and may use `sub_path`.
  `service_account` and `controller_service_account` each have an item of their own below.
  A name or path that collides with Legion's own is refused at load, naming both:
  a variable the runtime, the worker image's `ENV` or every launch sets, a volume name Legion uses, or a mount at, under or above a path Legion mounts, the image owns, or a tool runs from, or `workspace-init`'s state home (`/home/legion/.local/state`, where `workspace-init` keeps the XDG state it provisions the issue under:
  no role's agent keeps its Oh My Pi state there any more
  — every agent's state home is under the issue's scratch on the issue's volume, which the `/legion` mount fence already covers
  — but a mount there would still land on what that init container writes, so it is refused here rather than left to fail in a pod).
  `legion config check` runs the same check.
  `PI_CONFIG_FILES` and `OTEL_RESOURCE_ATTRIBUTES` are composed here rather than refused, and a launch spec may set neither (`Env sets <name>, which the runtime sets itself`).
  A role's own overlays and its unit's arms' follow the operator's in `PI_CONFIG_FILES` (below), and a kept pod's entries replace them all ("What a role started in a kept pod is told", below).
  For `OTEL_RESOURCE_ATTRIBUTES` the operator sets the attributes their deployment's spend is billed under (`acme.project=widgets`), and each launch carries them with its own `legion.issue` and `legion.role` after them, last, since the agent's OpenTelemetry detector assigns last-wins.
  A spend row names an arm (`legion.arms`, below), an issue or a role where the collector keeps it.
  The project controller's pod serves no issue and carries the role alone, and the image probe's container, which runs no role either, keeps the operator's value as the operator wrote it.
  The value is read for its content as well as its name: load refuses a member the agent's detector would throw on — one that does not split on `=` into one key and one value, one with an empty key, one whose key or value does not percent-decode or runs past 255 characters once decoded, and one naming `legion.issue`, `legion.role` or `legion.arms`, which the runtime writes itself — naming that one member by its place among the value's comma-separated members (`its member 2 …`) and what is wrong with it, never a member as written: the member refused fits no grammar of the variable and can be a credential pasted there, and the rest of the value is nobody's business.
  One such member costs the launch every attribute of the variable, the operator's own project attribute among them, because the detector's caller catches the throw with an empty hand, and `legion config check` gives boot's verdict before a restart.
  Like every `pod.env` variable, the attributes reach a role with the start command of its next generation, in no pod specification, so no pod is replaced.
  [`deploy/kubernetes/operator-route/`](../../deploy/kubernetes/operator-route/README.md) is an example of one, the one the Go live harnesses run on:
  a `models.yml` and a settings overlay from a ConfigMap, and a mounted token its key command reads.
  Its README lists what an operator supplies and how `pod` and `provider_keys` compose.

- **`runtime.kubernetes.pod.service_account`** is the pods' ServiceAccount (unset, pods run as the namespace's `default` ServiceAccount).
  It may not still hold a `${…}` placeholder, which nothing expands, as a projected token's `audience` may not, and it must be a ServiceAccount's name, a DNS-1123 subdomain, as `repository_cache.service_account` must ([Configuration](configuration.md#configuration)), or the loader refuses it naming the key (`runtime.kubernetes.pod.service_account is no ServiceAccount's name: …`), and the value too only where it has a key's shape (`runtime.kubernetes.pod.service_account "<value>" is no ServiceAccount's name: …`), rather than the API server refusing every pod.
  Changing it reaches a running pod only by replacing it, which the item **A change of `runtime.kubernetes.pod.service_account`** below describes.

- **`runtime.kubernetes.pod.controller_service_account`** is the fifth key of `runtime.kubernetes.pod`.
  `controller_service_account` is the ServiceAccount the daemon-launched controller's pod runs as in place of `service_account` ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller), "The pod"); unset, that pod runs as `service_account` like every other pod, and every other pod — each issue pod, the image probe's and each repository cache's while `runtime.kubernetes.repository_cache.bucket` is unset — runs as `service_account` whether or not it is set.
  It may neither be blank nor still hold a `${…}` placeholder, as `service_account` may not (`runtime.kubernetes.pod.controller_service_account is an unfilled placeholder: put the ServiceAccount the controller's pod runs as in its place`), and it is refused unless `controller: daemon`, the one setting under which the daemon launches the controller's pod (`runtime.kubernetes.pod.controller_service_account names the ServiceAccount of the pod of the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key`).
  It must be a ServiceAccount's name, a DNS-1123 subdomain, and any other value is refused with the rule that name follows (`runtime.kubernetes.pod.controller_service_account is no ServiceAccount's name: a ServiceAccount is named with lowercase letters, digits, '-' and '.', starting and ending with a letter or digit, in at most 253 characters`), which names the value too only where it has a key's shape (`runtime.kubernetes.pod.controller_service_account "<value>" is no ServiceAccount's name: …`).
  The controller's pod is held to it as the other pods are to `service_account`: a controller pod running as any other account, `service_account` included, is warned of at boot and replaced at the next launch of the controller (`accountDrift`), so setting, changing or dropping it moves the controller's pod, and only that pod, at its next launch, and under the secrets broker that move costs the controller's role its session name as a change of `service_account` costs each role its own (the item below).
  `legion config check` names both accounts on a line of its own when it is set (`controller service account: the controller's pod runs as <account> (runtime.kubernetes.pod.controller_service_account); every other pod runs as <account> (runtime.kubernetes.pod.service_account)`), and while `runtime.kubernetes.repository_cache.bucket` is set it names the cache's account too (`…; every other pod but a repository cache's runs as <account> (runtime.kubernetes.pod.service_account); a repository cache's pod runs as <account> (runtime.kubernetes.repository_cache.service_account)`).

- **A change of `runtime.kubernetes.pod.service_account`** reaches a running pod only by replacing it ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)):
  An update round replaces each issue pod a claim names.
  The next controller launch replaces its pod where `controller_service_account` is unset.
  A cache pass after startup or a new issue pod of that repository replaces its cache pod when the cache serves no stream.
  If `runtime.kubernetes.repository_cache.bucket` is set, the cache uses `runtime.kubernetes.repository_cache.service_account`, so a change to the pod service account leaves it alone ([The repository cache](the-repository-cache.md#the-repository-cache), "The bucket").
  The cache pass does not replace the cache pod of a repository that no live issue record names.
  That pod goes when the cache exceeds its retention period ([The repository cache](the-repository-cache.md#the-repository-cache)).
  An issue pod's disk goes with its pod unless it has a kept checkout volume, which its Sandbox keeps for the issue's next pod.
  Under the secrets broker the replacement also costs each live role its session name, until `BROKER_SESSION_ACCOUNT_PAIRS` pairs the old account with the new:
  the broker refuses that name to the role's pod on the new account (`403 SESSION_HELD`), so the role's grants, pending requests and withheld secrets stay behind, and the setting has to be live on the broker before the change (the `BROKER_SERVICES` item below, and the item **Moving the daemon's pods to another ServiceAccount under the secrets broker**).

- **Dispatch's public dashboard.**
  Every pod reaches Dispatch at `dispatch_url`, usually an in-cluster address nobody outside the cluster can open.
  Set `DISPATCH_PUBLIC_URL` in `runtime.kubernetes.pod.env` to Dispatch's dashboard as people open it, for example `https://dispatch.example.org`:
  every link an agent's `dispatch` command prints, which agents repeat in Slack replies, pull requests and comments, then points there, and a pasted dashboard link on either address resolves.
  Load refuses, naming it, a value that is not an http or https URL with no userinfo, a host that is a DNS name of ASCII letters, digits and hyphens (no `xn--` label, no trailing dot, a last label that is not a number), a dotted-quad IPv4 address or a bracketed IPv6 address, and any port from 1 to 65535:
  a rule narrower than the agents' URL parser, so a value load accepts never turns Dispatch off in an agent.
  It refuses an `@` after the host too, in the path, the query or the fragment: that is where a credential holding a `/`, `?` or `#` written as the user lands, its head read as the host every link would name.
  Percent-encode such a credential's `/`, `?` and `#`, or give the dashboard address with no credential.
  A refused value with an `@`, a `?` or a `#` is named without its userinfo, query and fragment.
  A query or a fragment loads: an agent's links then fall back to `dispatch://` references.
  The controller's `slack_post` refuses a reply linking an address inside the cluster.
  Like every `pod.env` variable, it reaches an agent with the start command of its next generation, so set it in the same restart that installs this release, which relaunches the controller once.
  To hand a later change to a running agent, start its next generation with `legion claims suspend` and then `legion claims resume`, which resumes its session.
  `legion claims stop` is not a second way to do that:
  it ends the agent's process and retires its claim, and for a phase worker no pass the daemon makes on its own starts that claim again, not even the one that refills a slot whose worker holds no task.
  The stop leaves the issue where it stood, in its phase, and the stop frees no slot: an admission slot the issue held stays held, with no worker in it;
  an issue still waiting for a slot leaves the waiting line, because the next admission pass ends the start it was owed, unless a relaunch of that worker queued before the stop is still waiting to run.
  A retired claim is no claim failure, so the stop writes no workflow fact and the issue's architect is not told.
  What starts a stopped phase worker again is the workflow's own next start of its role:
  a backward move into its phase, the admission pass's return of a parent from `awaiting_children` into its phase once no Dispatch child under it is open, the first run of a re-admitted tree (the root's promotion, or the admission pass that finds the tree running when its design gate opened first), or a production check's look after the issue's merge;
  the retry of a held issue is a fifth, and it starts the worker only after something else has held the issue, since the stop holds nothing.
  Each of these brings the worker back in the session the claim kept.

- **The daemon's alert topic.**
  `LEGION_ALERT_TOPIC` in the daemon's environment names a Pub/Sub topic by its full name, `projects/<project>/topics/<topic>`, and the daemon publishes each of its alerts there beside its `legion alert` log line ([Alerts](https://cybermonklabs.github.io/legion/legion/running-legion/#alerts) says what an alert is, what the message carries and what a malformed value does).
  The daemon publishes as its own Google identity, through Application Default Credentials: in the cluster, the Workload Identity principal of the daemon pod's ServiceAccount, which needs `roles/pubsub.publisher` on the topic.
  The daemon never tells the controller an alert or a watched workflow's run.
  With the variable unset, it logs each alert as undelivered (`legion alert has no recipient: no alert topic is set`), so set the variable before upgrading.
  Upgrade the daemon before the worker plugin so the daemon can accept root architect stall reports.
  If you roll back, roll back the worker plugin before the daemon.
  A rollback past the release that records each launch's role profile deletes the queued `architect-escalation` and `stall-stopped` notices, which the release before refuses ([its way back](../rollbacks/20261205230000_launch_profile.md#rolling-back-the-release-that-records-each-launchs-role-profile)).

- **The Legion machine-user sign-in.**
  `legion model-token` is a model `apiKey` command that signs a pod in to Cognito with its projected service-account token and prints the access token;
  the [operator route README](../../deploy/kubernetes/operator-route/README.md) shows the line and what the command does.

- **Each role's model** is the operator's default, unless a role's plan block or repository file names a listed model:
  the `models.yml` and `overlay.yml` they keep in a directory of their own (for example `~/.local/state/legion-model-config`), which `deploy/kubernetes/operator-route/apply.sh --context <kube context> <directory>` writes into the ConfigMap `legion-operator-route` in namespace `legion`, with a server-side apply under its own field manager that forces conflicts:
  it takes the two keys over from any tool that wrote them before and names that tool's field manager on stderr.
  A tool that still declares the ConfigMap acts at its own next apply:
  a forced one writes its copy back, and one without force fails on any key whose value differs and leaves the operator's copy;
  either way, stop it declaring the ConfigMap first.
  To change the model of one of Oh My Pi's model roles (`default`, `review`, `smol` and the rest), edit its line under `modelRoles` in that `overlay.yml` and run the same command again.
  Pods started after that use it; a running pod keeps the files it started with until it restarts, since both are mounted by `subPath`, which the kubelet never refreshes.
  Those lines are Oh My Pi's model roles, not Legion's: every session of Legion's own roles runs on `modelRoles.default`, and `review` is the model of the `@review` subagents, so no line of `overlay.yml` moves one Legion role alone.
  To give one Legion role a model of its own (the reviewer on another model family than the implementer, say), name under that role in `role_config_files` an overlay that sets its own `modelRoles.default`: that role's `PI_CONFIG_FILES` names it after the operator's overlays, so its `default` outranks theirs for that role alone.
  The file must be in an operator mount, and an issue pod made before that mount has drifted: a role's overlays are drift that drains, so the pod opens no update round for it and no launch replaces it, its roles keep running in it on the overlays it holds, and the role stays on its old model until the pod's idle release, when the issue's next pod mounts the file; the controller's pod alone is replaced for it, at the restart where the controller runs and otherwise at its next launch (`role_config_files` and "Rolling it out", below).
  `modelRoles.default` is the model of every Legion role that names none of its own, whose launch names `--model @default`.
  A role runs on the `model` that its plan block or repository file names (`--model <model>`), in place of the `default` line.
  Where the deployment's `plan_guidance` file names the models that its recent issues' reviewer and implementer ran on, measure them again once issues have run on a role's new model, and write that sentence again: Legion reads no model from that file.
  The example overlay also turns `retry.modelFallback` on (a failed model call is retried on another model;
  which model is the repository's `retry.fallbackChains` to name):
  the probe pod reads the effective value under the operator's configuration (`omp config get retry.modelFallback`) onto its OK line's `model-fallback` mark (`unread` when it could not read it:
  the probe pod's log says why), and the daemon reports the `model-fallback` capability open while a deployment's copy turns it off or the probe could not read it
  — a report, not a refusal; a `capabilities.decided.model-fallback: "<reason>"` line in `legion.yaml` records a decision to keep it off ([The deployment's capability report](the-deployments-capability-report.md#the-deployments-capability-report)).

- **`models`**, a top-level `legion.yaml` key, lists the models a role of an owner's plan may name, in the order the owner is told them: `models: [<model>, …]`.
  The listed models are `models` alone.
  Every architect is told them in its `Legion addressing` line, right after the sentence every launch is told and before the design gate steps and the production check (`The models of this deployment, which a role of your plan can name: <m1>, <m2>.`, or `This deployment lists no model, so a role of your plan names none and starts on the default model.`).
  `legion config check` prints them on one line right after the project lines (`models: <m1>, <m2>`, or `models: none` where none is named).
  The served settings carry them as `settings.models`, absent where none is named.
  The daemon reads them when it boots, so a change to `models` takes effect when the daemon restarts.

  - The loader refuses a value that is not a list (`models must be a list of model names, e.g. [anthropic/claude-sonnet-4]; got <v>`).
    `<v>` is a quoted scalar, `a scalar that holds a token's run`, `a mapping`, `an alias` or `null`.
    Thus `models:`, `models: ~` and `models: null` are refused; only an absent key or `models: []` lists no models of its own.
    It refuses a non-string entry (`models[<i>] must be a model's name`) and an empty entry (`models[<i>] is empty`).
    For white space, a leading `-`, or a control or format character, the diagnostic starts `models[<i>] is "<m>", which …`.
    Where the value holds a token-shaped run, it starts `models[<i>] is a name that holds a token's run, which …`, without printing the value.
    A duplicate is `models names <m> twice`, or `models[<i>] names the model models[<first>] names` for a token-shaped value.
    Indices start at 0.
    Boot and `legion config check` apply the same refusals.
    No such value is taken with a warning first: the release before refuses the key itself, and a load that left a bad entry out would list fewer models, so its boot would stop the tasks below.

  `register_plan` refuses a plan that defines a role whose `model` is not listed (`… the deployment does not list; it lists <m1>, <m2>.`, or `… it lists none.`).
  A role of a plan keeps its model with the version that defines it, into each later generation of its issue, so a model you take out of the listed models stops, at the daemon's next boot, each task whose remaining steps name a role of the issue's plan on that model, running or waiting:
  the task stops where it stands, as `stop_task` stops it, a running step's worker is stopped, the issue is held `task-stopped`, and the owner is told once, in a `task-stopped` notice that names the role, with the reason `task <t> of <KEY> was stopped: step <n> names the role <role>, whose model <m> the deployment no longer lists; it lists <m1>, <m2>` (or `it lists none`).
  A root that waits on a person before its first step is stopped when it moves into a step of such a role.
  A parent that waits in `awaiting_children` is stopped when its return out of `awaiting_children` moves its task onto a step of such a role, or at its later move onto one.
  A task of an issue that stands out of the workflow at the boot, in `triage`, `icebox` or `backlog`, is stopped when it moves onto a step of such a role once the issue is back in the workflow.
  The owner's next version of the plan, on a listed model, starts the task again, as listing the model again and setting the root back to `todo` does.
  A rollback past the release that adds `models` removes the key from `legion.yaml` first: the release before refuses it at load (`unknown key models`; [Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  A model that only a role's Oh My Pi overlay names is neither compared nor listed; the step record shows the model that each session ran.

- **The pace of the wakes the daemon causes** is the operator's, as two top-level `legion.yaml` keys:
  `worker_wakes_per_minute` (0 by default) and `worker_wake_burst` (1 by default), a token bucket over the role processes the daemon starts and the tasks and notices it queues to wake a session that already runs (`internal/wakepace`), as [The daemon's Kubernetes request rate](the-daemons-kubernetes-request-rate.md#the-daemons-kubernetes-request-rate) is one over its requests to the API server.
  The rate is a ceiling and not the rate a wave keeps:
  each wake waits its turn and then a random part of up to one interval more, so a long wave sustains about two thirds of the configured rate.
  The rate is per daemon.
  A missing rate or a rate of 0 turns the pacing off: nothing waits for a pacing turn.
  What the pacing holds at any moment is on the state's `wakesWaiting`, which `legion state` prints as its `wakes waiting:` line.

- **The order those wakes go out in** is the daemon's: each paced wake waits in one of two queues in front of that bucket (`Pacer`, `internal/wakepace/pacer.go`).
  The first queue holds the wake of a role that has an Envoy message waiting, the relaunch of a role whose own process died, and the merger's start after an architect signs off an issue.
  The relaunch after an end from outside the pod charges no death, so it waits in the second queue, as the relaunch of a role whose pod was replaced under it does.
  The second holds every other paced wake: a resume by rule, the relaunch of a role whose pod was replaced under it, a stale-plugin relaunch, the catch-up that a start writes in place of a launch, and a later start of the merger in `merging`, such as one for a merge forward or a CI settlement.
  At each turn of the bucket the pacing lets out the wake at the head of the first queue, except that while both queues hold wakes the turn after three first-queue wakes in a row goes to the head of the second, so the second queue keeps one turn in four.
  No two wakes are let out in one turn, so the queues change the order of a wave and never its rate.
  An issue's numeric priority gives no wake a preference.
  A wake carries a message when its `start` row's wake kind is `role_message`, `agent_message` or `followed_topic`, or when the Envoy listener reports such a wake for its claim while the wake waits, whatever the claim's state.
  The daemon stores that mark on the claim (`claims.message_mark_at`) in the transaction that set it, and the mark stands until the role's next turn, so a restart keeps it and the boot places that claim's relaunch in the first queue.
  A start of the daemon's boot (`ruleResume`) writes no mark of its own, whatever its wake kind, since no message raised it (the boot's start of a closed tree's root architect that a project release stopped takes the kind of the retro's wake it restarts, `role_message`), and a mark the claim already holds, or one a listener's report writes while that start waits, still places it in the first queue.
  Envoy keeps a role's message for one hour, and with one queue a wake that was raised behind a restart's backlog could wait longer than that, so the role came back to nothing (dispatch://INFRA-5682).

  - A first-queue wake runs within `k + 2 + floor(k/3)` turns of its latest entry into that queue.
    Count from its join, a later message or sign-off mark, or the return of a kept place.
    The bound holds while it stays in that queue until its let-out.
    `k` counts first-queue let-outs ahead of it during that interval, including returned kept places.
    An older kept place can delay a newer one.
    The log's `joinedAt` names the original join.
    `turnsWaited` counts from that join within one daemon boot, or from the kept place's return after a restart.

  - When the controller or operator suspends or stops a waiting launch, the claim keeps the launch's queue position.
    It saves the queue, the original join's boot ID, sequence and time, and its turn counter.
    After a resume, retry or fresh session, the claim's next launch returns before later joins of that queue.
    A kept first-queue position survives the clearing of a charged death.
    A current first-queue reason, including sign-off, promotes a kept second-queue position.
    A let-out that wins the race with the suspension or stop spends the position.

    The claim stores the kept place until its next let-out, an unpaced launch run, or a ready agent.
    After a daemon restart, it returns ahead of places joined in its queue by later boots; other launches are restored in the existing order of their owed work.
    An operator's direct retry of a launch that still waits runs immediately, without a paced turn.

  - The pacing reads no rank.
    Where shared effective delivery rank orders a queue, the saved sequence orders only launches of equal rank in that queue.
    A launch of higher effective delivery rank goes first there.

- **A waiting wake's due time and the lines that explain it** are the pacing's estimate and the daemon's log.
  A waiting wake holds a place in its queue and no moment of its own, so each `dueAt` of `wakesWaiting` is the pacing's estimate, at the read, of the moment it lets that place out, as the queues stand.
  The estimate counts each turn ahead at the limiter's mean spacing (`Limiter.Pace`): the interval plus the mean of the jitter, which is a uniform draw from zero to one interval, so one and a half intervals at a burst of 1, from the first turn of a fresh limiter on; before dispatch://INFRA-8048 it counted the interval alone, so every `dueAt` of a wave was about a third early and each later read named a later moment.
  A change to the queues can still move it earlier or later, so two reads can name two moments: a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins the first queue while it waits in the second moves it later.
  A returned kept place can also move the estimate.

  - A launch that begins to wait writes `supervise: this launch waits for its turn in the wake pacing`, naming its `queue`, `turnsAhead`, the `due` moment it was given, the `passes` a first-queue join made over waiting second-queue wakes, and both queues' lengths (`messageQueue`, `otherQueue`).
    A launch that wrote its join line and is dropped rather than run writes `supervise: the launch waiting for its turn in the wake pacing was dropped`, once, with the `due` moment it was given and its `cause`.
    The `cause` is the refusal a turn's lifecycle check met, or else the kind of the event whose decision dropped it, such as `request_suspend`, `request_spawn` or `timer:pause`, or else the name of the locked section that dropped it outside an event, such as `EntryGiven`.

  - The line `supervise: wake ran` names the `queue` that a paced wake came from, `message` for the first and `other` for the second, and `turnsWaited`, the turns from its join in this boot to its let-out.
    A wake the first queue let out names its current `reason` (`sign-off`, `message` or `death`) when one stands; a wake of the second queue names none.
    A restored first-queue position whose old reason cleared names no reason.
    Each paced release names `letOutAt`, the let-out moment.
    A supervisor release also names `joinedAt`, the original join time.
    A restored launch also names `keptPlace`.

    For a recorded wait at the latest join, the line names `dueAtJoin`, the due moment that join was given.
    `laterThanDue` measures how much later than that the wake's work started.
    The daemon reads its clock as the work starts rather than at the pacing's let-out.
    Besides the jitter, `passedBy` and `leftAhead` explain the difference.
    They count wakes that went ahead after that join and wakes ahead that gave their place up, respectively.
    For a returned kept place, these four fields describe the wait at its return, not its original join.

    A kept place's return can release immediately yet report `waited=true` and `waitedFor` from the original join, without those four fields.
    `joinedAt` still names the original join; after a daemon restart, `turnsWaited` counts from the return.

    A wake whose work started more than one interval after the moment the limiter reserved for its turn adds `turnLate`, which counts both a turn that came late and a decision that began late after the let-out.
    A waiting launch an operator's retry or task runs before its turn names its `dueAtJoin` and a negative `laterThanDue`.
    A message wake that the pacing lets out more than 45 minutes after its mark writes its `supervise: wake ran` line as a warning, with `lateForMessage`.

  - A `catch-up` that waited names the same wait fields, `laterThanDue` counted to the moment the outbox publishes it.
    It names `letOutAt` but no `joinedAt`, since its notice records no join.

- **The merger's start after an architect's sign-off** is the one start of the merger that its sign-off puts in the first queue.
  The owner's sign-off is recorded on the acceptance's step (`step_starts.sign_off_generation`), and the task's first move into `merging` at that run's generation takes it, also where GitHub already merged the pull request, so that move's start of the merger, and no later one, is marked.
  The outbox stores that mark on the merger's claim, tied to that start's outbox row and the merger's entry it was of (`claims.sign_off_mark_row`, `claims.sign_off_mark_at`, `claims.sign_off_mark_entry`), before it runs the start.
  The mark stands until the merger's session is ready or takes a turn, until a later start row runs against the claim, or until the marked launch fails, its issue leaves the start or the claim retires; an ended mark keeps its row, so a retry of that row marks nothing.
  So a restart keeps the merger in the first queue, and so does a pause: the end of a pause that held the launch, and the start a pause writes for the launch it stopped, which carries the mark on while it stands and while the issue still stands in `merging` on that entry.
  A later start of the merger in `merging`, such as a held merge's retry or a move back into `merging` with no new sign-off, reads no mark.
  A sign-off an earlier release made is read by the upgrade from the store's records alone: owed where they prove it outstanding, nothing where they prove a move into `merging` used it, and unproved where they prove neither (`step_starts.sign_off_unproved`, which names why).
  The merger's start of an unproved sign-off carries no sign-off mark, so the sign-off gives it no priority; a waiting message or a charged death still puts its launch in the first queue, with that reason.
  The daemon names such a start once its move into `merging` commits, at Warn: `workflow: the merger's start has no proved sign-off priority: ...`, with `issue`, `generation`, `claim`, `reason` and `sinceBoot`, the count of such starts since the daemon booted.
  Each boot logs how many unproved sign-offs still stand (`sign-offs an earlier release made that the records prove neither owed nor used; ...`, with `count`, zero included), and a sign-off this release records in the same run ends one.

- **`role_config_files`** gives one role Oh My Pi overlays no other role gets:
  a top-level `legion.yaml` key mapping a role (an issue role, or `controller` under `controller: daemon`) to absolute paths of overlays in the operator's mounts.
  A deployment that wants a model fallback chain only for the roles whose output a machine checks keeps `retry.modelFallback` off in the operator's `overlay.yml` and puts the chain in an overlay of its own, in a ConfigMap of its own (`apply.sh` writes only `legion-operator-route`'s two keys) ([Starting fresh when a session is lost or wedged](starting-fresh-when-a-session-is-lost-or-wedged.md#starting-fresh-when-a-session-is-lost-or-wedged)):

  ```yaml
  # fallback.yml: kubectl -n legion create configmap legion-operator-roles --from-file=fallback.yml
  retry:
    modelFallback: true
    fallbackChains:
      default: [anthropic/claude-opus-5:xhigh]
  ```

  mounted into every pod and named for those roles:

  ```yaml
  runtime:
    kubernetes:
      pod:
        volumes:
          - {name: operator-roles, config_map: {name: legion-operator-roles}}
        volume_mounts:
          - {volume: operator-roles, mount_path: /etc/legion-operator-roles}
  role_config_files:
    implementer: [/etc/legion-operator-roles/fallback.yml]
    tester: [/etc/legion-operator-roles/fallback.yml]
    merger: [/etc/legion-operator-roles/fallback.yml]
  ```

  (beside the block's other volumes and mounts).
  The example mounts the whole ConfigMap as a directory with no `items`, so a kept pod's template does not show which of its files the pod holds:
  a pod made with the settings overlays record tells its roles the recorded files under that mount, and a pod made before the record tells none of them until it is replaced ("A kept pod with no record" below).
  A ConfigMap or Secret volume whose `items` list each file, mounted as a directory or by `sub_path`, is one whose files the template shows ("Which files a kept pod holds" below).

- Both runtimes name a role's own files right after the operator's overlays, so each outranks them, and Legion names no overlay of its own anywhere in the list: it writes none.
  Such a role's `PI_CONFIG_FILES` in a pod its launch builds is therefore the `pod.env` value, then its own files in order, and in a pod a launch keeps it is the entries that pod was made with and holds ("What a role started in a kept pod is told" below);
  the overlays reach the role with its start command, so its pod's containers and volumes are the ones they would be without the key, and a role the key leaves out is told what it would be told without the key.
  The loader refuses, at `legion config check` too, an unknown role, an empty list, a relative path, a path named twice or one `pod.env`'s `PI_CONFIG_FILES` already names, a role `worker_backends` puts on `claude`, and a file under no `volume_mounts` mount (or, under a whole ConfigMap or Secret volume that lists `items`, a file no item writes), since a pod sees only the image and the operator's mounts.
  Whether the ConfigMap holds the key is the cluster's:
  the image probe is passed `--role-config-files <role>=<files>` for each named role and, in its pod, which mounts what every pod mounts, reads each file of that role's `PI_CONFIG_FILES` (an empty entry skipped, as Oh My Pi skips it), then runs `omp config get retry.modelFallback --json` on each of the role's own files alone and on the whole list.
  A file it cannot read, or Oh My Pi exiting non-zero on one, refuses the boot (`the probe pod
  … refused role <role>'s Oh My Pi overlays: <file> cannot be read: …`, or `Oh My Pi refuses
  <file>: error: …` with Oh My Pi's own error line), naming the role and the file, never that role's start;
  a run that never reached an exit of its own (a timeout) is logged, not refused, since every file was already read.
  An image whose `legion` predates the key stops at the unknown flag and is refused as one to rebuild from this daemon's commit.
  The probe reads the ConfigMap as it is at boot, and a pod reads it when it starts;
  a file mounted by `sub_path` is never refreshed in a running pod, so a changed file reaches a role once its pod is replaced.

- **Rolling it out:** a pod created before the operator added the overlay's volume and mount (or moved or dropped a mount around it, or changed that volume's ConfigMap, Secret or `items`) has drifted, its detail `role_config_files.<role> <file> (unset), now volume <name> from ConfigMap <name>
  items [...]`.
  A role's overlays are drift that drains, so an issue pod opens no update round for it and no launch replaces it:
  a role started in it is told the entries that pod was made with and holds ("What a role started in a kept pod is told" below), so a change of the volume's `items` takes no file the pod holds away from it, and the issue's next pod, made after the pod's idle release, mounts the new file ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  The controller's pod, which no round covers, holds the mount as a moved address: at the restart, a running controller whose `role_config_files` names the file is reported `StaleAddress` at the boot's re-adoption and relaunched at once, uncharged, so its running turn is lost and it resumes its session in a new pod, and a controller pod with no role running is replaced at the first launch into it.
  So name a new file for the controller when it is not mid-turn; no issue role loses a turn to it.
  **Who can read the files:** only loading is per role.
  Every role of a pod mounts every operator volume, so each role can read every role's overlay file;
  never put a secret in one (a credential travels in `provider_keys` or a mounted Secret the operator means every role to hold).
  The capability report's `model-fallback` row reads the operator's overlays alone:
  a deployment that turns fallback on only for some roles, as here, reports the row open, and records that with `capabilities.decided.model-fallback: "<reason>"`.

- **What a role started in a kept pod is told.**
  When the daemon makes an issue pod or the controller's pod, it records on the pod template that the pod's Sandbox stores, as the annotation `legion.dev/settings-overlays`, the `PI_CONFIG_FILES` entries of each role of the pod
  — the operator's (`pod.env`), then the role's own (`role_config_files`), in order —
  and one list of the files of every arm the project declares (`settingsOverlaysAnnotation`, `internal/runtime/sandbox/manifest.go`).
  A launch that builds the pod tells its role every entry the configuration names, as it always did, and writes that record;
  a launch that keeps a pod writes none.
  A launch that keeps a pod with a record tells its role the recorded entries, in the recorded order, then the files of its unit's arms, and leaves out each one that the test in "Which files a kept pod holds" (below) leaves out;
  that list replaces the `pod.env` value, so a role told none of them is told an empty `PI_CONFIG_FILES`, or no such variable where `pod.env` sets none.
  It has to be:
  Oh My Pi refuses to start on an entry whose file is not there, so a role told the configuration's current list could name a file its pod was made too early to hold, and would never start.
  Three things follow until the pod is replaced, as an issue pod is at its idle release, when the issue's next pod is made from the configuration as it then reads.
  An entry of `pod.env` or `role_config_files` that the configuration added after the pod was made does not reach the pod, even where the pod holds a file at its path.
  A recorded entry that the operator drops from the configuration keeps reaching it.
  A recorded entry under a mount whose files the template does not show is told even after its key left the ConfigMap or Secret, and Oh My Pi then refuses to start, as it did before the record existed.
  To take a broken overlay out of a kept issue pod before its idle release, have the project's controller replace the pod with `replace_pod`, which replaces it only over a clean read of its workspace ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  The controller's own pod, which no round covers, keeps the entries until a launch replaces it, which its next launch that installs nothing does once the operator's volumes or mounts change ("Turning it on" below).

- **Which files a kept pod holds.**
  A launch reads whether a kept pod holds an entry from that pod's own stored template alone, with no configured volume, item or `sub_path` and no call to the API server:
  the configuration may have changed since the pod was made, and a ConfigMap as the cluster holds it now says nothing of what the kubelet found when it set the pod up (`overlayHolding`, `internal/runtime/sandbox/addresses.go`).
  The entry is read as the path it names, as Oh My Pi opens it, so a doubled slash or a `.` part names the clean path's file; the role is told, or `leftOut` names, the entry as written.
  The deepest mount of the pod at or above the entry decides.
  The pod holds a file there where that mount, as a directory or by `sub_path`, reaches a ConfigMap or Secret that is not optional and whose `items` list the entry's path, a projected volume one of whose sources surely writes the path (such a ConfigMap or Secret, a ServiceAccount token, a trust bundle or a downward API item), a downward API volume with an item at the path, or a `hostPath` of type `File` or `FileOrCreate` mounted whole at the entry itself.
  It holds no file there where the `items` of that ConfigMap or Secret, or every source of that projected volume, write nothing at the path; where the volume mounted whole at the entry itself is no `hostPath`, or a `hostPath` whose type is set to one other than `File` or `FileOrCreate`, which makes the entry a directory or no regular file; and anywhere below a `hostPath` of type `File` or `FileOrCreate`, which is a file itself.
  The template does not show the file at a `hostPath` with no type mounted whole at the entry itself, nor under a ConfigMap or Secret with no `items`, an optional one, a claim, an NFS export, an `emptyDir`, the issue's disk, a `hostPath` of any type but `File` or `FileOrCreate`, or any other source.
  An entry the pod holds is told, one it holds no file at is left out, and one the template does not show is told only where the pod's record holds it.
  An entry under no mount of the pod and no mount of the configuration is a file of the image, which the daemon has no mount to read by, and it is told as written;
  one that the configuration mounts and the pod does not is told only where the pod's record holds it, as any other the template does not show, and left out elsewhere.
  A change of a volume's `items` or source, or of a mount's `sub_path`, since the pod was made takes no file the pod holds away from its roles, since the template is the pod's own.

- **A kept pod with no record.**
  A pod made before the settings overlays record existed carries none, and a launch reads a record that does not decode, or that holds no key for its role, as none, and logs one warning for it (`the settings overlays record of the pod this launch keeps cannot be read for its role; …`).
  A launch keeps such a pod as it keeps any pod whose drift only drains, and tells its role the configuration's current entries that the pod holds, in the configuration's order, then the files of its unit's arms that the pod holds.
  No update round opens over a pod for its missing record, and none for a change of an overlay's mount, its volume or the list of entries alone:
  no reading of drift reads the record, and a role's overlays are drift that drains.
  Such a pod, until it is replaced, tells its role no entry under a mount whose files the template does not show (a ConfigMap or Secret with no `items` or an optional one, a claim, an NFS export, an `emptyDir`), since no record says the pod was made with it.
  Two more limits hold until then.
  An overlay the configuration renamed is told under its new path alone, so the role runs without that overlay unless the pod holds a file at the new path.
  A change of the entries' order reaches the pod.

- **The line a kept launch writes for what it leaves out.**
  A launch that keeps a pod and leaves out any entry writes one warning, once the role's start is sent (`relaunch`, `internal/runtime/sandbox/relaunch.go`):
  `sandbox runtime: the pod this launch keeps cannot be shown to hold these settings overlays, so its role starts without them until the pod is replaced`.
  An entry is left out where the pod is not shown to hold it, whether it is a recorded entry, a configured one of a pod with no record or a file of the unit's arms, and where a launch building a pod now would tell it to the role and the pod's record does not hold it.
  Its fields are `issue`, `role`, `generation`, `pod` (the pod's UID), `leftOut`, `notCarried` and `record`.
  `leftOut` names each entry left out once, as `<source> <file>: <why>`.
  The source is `pod.env PI_CONFIG_FILES`, `role_config_files.<role>`, the key an arm's files stand under (`projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files`, or `memory.config_files` for the `memory` block's arm), or `recorded` for a recorded entry that the configuration no longer names.
  The why is `volume <name> projects no item at it`, `no mount of the pod holds it, while the configuration mounts it`, `the daemon cannot see it and the pod's record does not hold it`, or `not in the pod's record`.
  `notCarried` names each arm of the unit whose files the role is not told in full, as `<experiment>/<arm>`:
  the role runs outside that arm, and its spend attributes do not name it ("Which arm each model call ran in" below).
  `record` is `recorded`, `none` for a pod with no record, or `unreadable`.
  A launch that leaves nothing out writes no such line, and neither does a launch that builds its pod or one that fails before its start;
  a recorded entry that the configuration dropped and the role is still told, and a change of the entries' order, leave nothing out.

- **`projects.<KEY>.memory`** gives every role of a tree the project opens the same Oh My Pi overlays and the same block of prompt text, or gives it none, by one draw made for the whole tree.
  The block **is** the experiment named `memory` (`projects.<KEY>.experiments` below): the daemon reads it as an experiment of unit `tree` whose arms are `memory`, carrying the block's `config_files` and `instructions`, and `none`, carrying neither, at equal weight, with `on_variant: memory`.
  A project writes the block **or** `experiments.memory`, never both:
  the two are one experiment spelled twice, and a project that writes both is refused (`projects.<KEY>.memory and projects.<KEY>.experiments.memory are one experiment written twice: …`).
  The block itself is accepted and refused in no new way — every rule below is the rule it has always had — so a file that passed before passes now, unchanged.
  `mode` is `off`, `on` or `random`: `off` gives no tree a memory group and is what a project with no `memory` block gets, `on` gives every new tree one, and `random` draws a fair coin (`crypto/rand`) for each new tree.
  `config_files` are the overlays a memory-group tree's roles name, absolute paths in the operator's mounts as `role_config_files`' are, and at least one is required while the mode is not `off`.
  `instructions` is optional, and is one markdown file on the daemon's own disk rather than in a mount:
  the daemon reads it at boot, refuses a file it cannot read or that holds nothing, reads it again before every launch, so an edit reaches the next launch with no restart where the file is in a directory mount rather than a `subPath` one (the top-level `instructions` above says why), and puts its text into each memory-group role's system prompt itself, so no pod reads it.

  ```yaml
  # memory.yml: kubectl -n legion create configmap legion-operator-memory --from-file=memory.yml
  runtime:
    kubernetes:
      pod:
        volumes:
          - {name: operator-memory, config_map: {name: legion-operator-memory}}
        volume_mounts:
          - {volume: operator-memory, mount_path: /etc/legion-memory}
  projects:
    WIDGETS:
      memory:
        mode: random
        config_files: [/etc/legion-memory/memory.yml]
        instructions: /etc/legion-daemon/memory-instructions.md
  ```

  (beside the block's other volumes and mounts).
  This mount, as the `role_config_files` example's, is a whole ConfigMap with no `items`, whose files a kept pod's template does not show: a pod made with the record tells its roles the arm's files that the record lists, and a pod made before the record tells none of them ("A kept pod with no record" above).

- **The draw is the tree's, and is made once.**
  It is made when the tree's lifecycle row is first created, in that row's own transaction, on both paths that open a tree — admission's own and the operator's `POST /legion/v1/operator/claims` — and is kept on the tree's root issue record with the mode it was drawn under and the time of the draw.
  A re-admission, a new generation and the next epoch after a cleanup keep it, since none of them creates that row again, and a child its finished root hands over as a tree of its own is settled at the hand-over, with the answer of the tree it leaves: that tree's draw, the draw time included, where it had one.
  Every issue of a tree carries its root's group, so a child is never drawn for.
  A tree first opened before this release has no group and runs without memory, and nothing draws for it later:
  a change of a project's mode, and turning the block on at all, reach only the trees opened after the change, and a child handed over out of such a tree is never drawn for either, since the hand-over gives it that tree's answer whether it is a draw or none.
  A root out of a tree the daemon never opened — one with no lifecycle row, whose work never ran — takes no answer with it, so its own first open draws it like any other new tree.
  The hand-over decides both, in the transaction that records it, so which of the two roots is promoted first changes nothing.
  An operator's spawn whose tree has no issue record reads no random source and records no draw, so a failing random source refuses nothing; the tree runs without memory and no record is invented.

- **What a memory-group role is given.**
  In a pod its launch builds, its `PI_CONFIG_FILES` is the `pod.env` value, then its own files (`role_config_files`), then the project's memory overlays, which outrank both;
  in a pod a launch keeps, it is the entries that pod was made with and holds, then the memory overlays that pod holds ("What a role started in a kept pod is told" above);
  its system prompt, the file its one `--append-system-prompt` names, ends with the memory instructions, after the deployment's own.
  The controller is in no memory group whatever the mode says, since a memory group is a tree's and the controller runs in none;
  a role of a tree drawn `none` is told exactly what it was told before the block existed; and a block with no `instructions` appends nothing.
  The launch follows the record, not the mode:
  a tree the daemon drew into the memory group keeps its overlays and its instructions while the block still names them, whatever the mode is now, so `mode: off` gives every new tree no arm and takes memory from no tree already running with it.
  Taking the files away is removing them from the block.
  The memory overlays take part in everything `role_config_files` takes part in:
  the mount check at load (a file under no `pod.volume_mounts` mount is refused, naming `projects.<KEY>.memory.config_files`), the image probe's per-role value (they are passed for every workflow role and never for the controller, and a file the probe cannot read refuses the boot), the pod drift, and what a kept pod's role is told.

- **Turning it on:** a pod created before the operator added the memory overlay's volume and mount is handled as it is for an overlay of `role_config_files` ("Rolling it out" above), with two differences.
  The drift is reported `memory.config_files <file>`, and it drifts every issue pod of the deployment rather than the memory-group trees' pods alone, since any tree may be drawn into the group;
  the controller's pod never drifts for it, since the controller names these files in no list.
  A `pod.volumes` or `pod.volume_mounts` entry that the operator adds or changes, for that file or for any other reason, is part of the shape of every pod, the controller's pod too (`podShape`, `internal/runtime/sandbox/drift.go`).
  No update round covers the controller's pod (`roundCovers`), so under `controller: daemon` the controller's next launch that installs nothing replaces that pod.
  A daemon boot keeps the pod, and a launch that installs a stale-plugin pair keeps it unless its image moved ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  An entry that moves the mount of a file the controller's own `role_config_files` names is the exception: the boot's re-adoption reports that pod stale and its relaunch replaces it, as any launch into it does (`movedInPod`, `internal/runtime/sandbox/addresses.go`).
  A role of a memory-group tree started into a pod the launch keeps is told each memory overlay that pod holds, by the test its own files take ("Which files a kept pod holds" above), and starts and works without the rest until the pod's idle release, when the issue's next pod mounts them;
  a launch told only some or none of them runs outside the `memory` arm, which its one line names in `notCarried` ("The line a kept launch writes for what it leaves out" above).

- **What is refused, and where the group shows.**
  The loader refuses a `mode` that is no word of the three, a mode other than `off` that names no `config_files`, a block that names `config_files` while `worker_backends` puts an issue role on Claude Code (which reads no `PI_CONFIG_FILES`) whatever the mode, and an overlay under no `pod.volume_mounts` mount, also whatever the mode;
  boot refuses an `instructions` file it cannot read or that holds nothing.
  `legion config check` makes every one of them.
  `mode: off` with `config_files` and `instructions` still set keeps them as written, so a project moved to `on` moves one key — and they are not inert there:
  a tree already drawn into the memory group names them, which is why the mount check and the readability check hold at `off` too.
  A project with no block at all is the pod every deployment built before the block existed.
  Every issue of `GET /legion/v1/state` carries its tree's `memoryGroup` (`memory` or `none`), `memoryDrawMode` and `memoryDrawnAt`, the three absent together while nothing has drawn for the tree (daemon API contract 49);
  `settings` carries the project's block;
  and `legion state` prints one line per declared experiment, the `memory` line among them, counting the issues that hold each arm and naming no issue.
  It counts issues because every issue of the state carries each answer that applies to it, its tree's for a tree experiment and its own for an issue experiment, so one count serves either kind.
  A count of trees would fit a tree experiment alone, and even there it would not count draws:
  a child handed over as a tree of its own takes its old tree's draw verbatim, the draw time included, so two trees hold one draw.

- **`projects.<KEY>.experiments`** declares the experiments the project draws its trees and its issues into, as a mapping of an experiment's name to its block, read and kept in the file's order.
  An experiment's name is 1 to 32 characters of `a-z`, `0-9` and `-`, and the project names it once:
  every draw records it.
  `mode` is `off`, `on`, `random` or `hash`, and a block with no mode gets `off`.
  `off` gives every new unit no arm, and the daemon records that unit at the empty arm, with the mode `off` and the instant.
  The record keeps that arm as `""`, and `legion state --json` shows `""` too.
  The plain `legion state` line prints it as `none`.
  `on` gives every new unit the arm `on_variant` names, and `random` draws among the arms by their weights (`crypto/rand`).
  `unit` is `tree`, the default, which draws once for a whole tree and gives every issue of it the same arm, or `issue`, which draws for each issue of the project on its own.

  - `roles` lists the issue roles whose launches load the experiment's arms, each once, and it may name only Legion's six.
    Where the block names none, every issue role loads them, each role an issue's plan defines included.
    A launch of a role the list leaves out loads none of this experiment's overlays or instructions while its unit keeps the arm it drew (the operator's and the role's own overlays, and other experiments' arms that reach it, still apply), so an experiment can leave the roles that judge the work (the reviewer, the tester, the architect who accepts it) out of what it changes.

  List at least two variants unless the declaration is `off` or is a dated `mode: on` rollout.
  Each arm takes a `name` (the same characters, named once in its experiment), a `weight` (a whole number above zero, `1` where the arm names none), `config_files`, the Oh My Pi overlays a role of a unit drawn into it names, `instructions`, one markdown file on the daemon's own disk, and `plan`, how the issues drawn into it are done (below).
  Neither file key is required:
  the arm that names no file at all is the control the others are measured against.

  ```yaml
  # plan-length.yml: kubectl -n legion create configmap legion-operator-experiments --from-file=plan-length.yml
  runtime:
    kubernetes:
      pod:
        volumes:
          - {name: operator-experiments, config_map: {name: legion-operator-experiments}}
        volume_mounts:
          - {volume: operator-experiments, mount_path: /etc/legion-experiments}
  projects:
    WIDGETS:
      experiments:
        plan-length:
          mode: random
          unit: issue
          variants:
            - {name: long, weight: 1, config_files: [/etc/legion-experiments/plan-length.yml]}
            - {name: control, weight: 1}
  ```

  (beside the block's other volumes and mounts).

- **`mode: hash`** requires `unit: issue` and assigns each issue to an arm by its exact issue key.
  It uses the GrowthBook v2 hash with the experiment name as the seed and compares its bucket to exact cumulative weight ratios.
  Set `starts_at` to a future UTC timestamp with whole seconds.
  Confirm both the daemon and any independent client use the same declaration before that time.
  Do not backdate the cutoff: the daemon does not redraw already recorded issues.
  Issues created in Dispatch before that time keep the ordinary text and are outside the trial.
  Load both declarations before the handoff and set primary `ends_at` to the holdback `starts_at`.
  `ends_at` is exclusive and does not change recorded arms.
  End the holdback after two weeks and start the dated `mode: on` shipment declaration at that end.
  Before applying the configuration, deploy a daemon that accepts both hash mode and a dated `mode: on` with one variant.
  Remove the hash declarations and the dated shipment declaration before rolling back the daemon image.

- **An arm's `plan`: how the issues drawn into it are done.**
  `owner`'s issues take the plan their owner gives with `register_plan`, and `default`'s issues normally run the project's `default_steps`.
  The owner of a `default` issue can edit only the text of a running task; other `register_plan` calls and `stop_task` are answered `409 PLAN_NOT_TAKEN`.
  The first step passes over an earlier plan without implementation work.
  If that would drop unmerged work, it keeps the plan instead.
  The `plan-not-taken` notice explains the choice.
  An experiment that names `plan` in one arm names it in every arm and is `unit: issue`, and at most one experiment of a project sets it;
  the loader refuses an arm that names none beside one that does, such an experiment at `unit: tree`, a second experiment of the project that sets it, a word other than those two, and `owner-alone`, the owner doing the whole issue itself in one step, which this release does not carry out.
  The draw records the arm's `plan` beside the arm, and the issue keeps it for its whole life, whatever the file says later.

- **Which arm each model call ran in.**
  A launch in an arm of a declared experiment carries `legion.arms` in `OTEL_RESOURCE_ATTRIBUTES`, after `legion.issue` and `legion.role`: one `<experiment>:<variant>` for each arm whose every overlay it runs with, comma-joined in the order the project's file declares the experiments (`legion.arms=memory:memory,plan-length:long` once decoded).
  A launch that keeps a pod and is not told every file of an arm names that arm nowhere: it starts with the arm's files that pod holds, some or none, and its one line for what it leaves out names the arm in `notCarried` ("The line a kept launch writes for what it leaves out" above).
  The arm's instructions still end that launch's prompt, since the daemon writes them, so such a launch runs with part of its arm and is named in none.
  A role an experiment's `roles` leaves out names none of its arms, and a launch in no arm carries no such pair.
  So each model call says which arm's files it ran with, where the unit's recorded arm says only what the unit was drawn into.
  The agent's telemetry takes the value up to 255 characters, so load refuses a project whose experiments, each at its longest arm's name and the memory experiment among them, would make it longer.

- **The draw is the unit's, and is made once.**
  A tree experiment is drawn when the tree's lifecycle row is first created, on both paths that open a tree — admission's own and the operator's `POST /legion/v1/operator/claims` — and is recorded against the tree's root key.
  An issue experiment is drawn when the daemon first records the issue, root or child, and is recorded against that issue's own key.
  Each answer is one row of `experiment_assignments` carrying the arm, the arm's `plan` where it names one, the mode in force at the draw and the instant, written once and never updated.
  A re-admission, a new generation and the next epoch after a cleanup keep it, and a child its finished root hands over as a tree of its own is settled at the hand-over with the answers of the tree it leaves:
  for each experiment of unit `tree` that tree held a row for, that row's arm, mode and instant verbatim, marked carried, and no arm at all for each experiment that tree held no tree row for and the child holds no row of its own for, which is an answer and is never drawn for later.
  A unit opened before an experiment was declared holds no row for it and runs in no arm of it.
  For a default draw, `GET /legion/v1/state` and the issue record add `ownerPlanSelected: true` once a first step selects an owner's plan.
  A pending offer does not count.
  The marker is set at selection, before a worker starts, and stays set if later generations take the default steps.
  `legion state` leaves that issue out of the default-plan count, without changing its counts for other experiments.
  An operator's spawn whose tree has no issue record records no answer and runs in no arm; nothing is refused and no record is invented.
  The launch follows the record, not the mode:
  a unit the daemon drew into an arm keeps that arm's overlays and its instructions while the project's file still names the arm, whatever the mode is now, so moving a mode to `off` gives every new unit no arm and takes nothing from a unit already running.
  A unit whose recorded arm the file no longer names runs as a unit in no experiment does, and its row stays, so naming the arm again gives the unit the arm it was drawn into.

- **What a role of a drawn unit is given.**
  In a pod its launch builds, its `PI_CONFIG_FILES` is the `pod.env` value, then its own files (`role_config_files`), then the `config_files` of each arm its unit was drawn into whose experiment reaches its role (`roles`), in the order the project's file declares the experiments, which outrank both;
  in a pod a launch keeps, it is the entries that pod was made with and holds, then the files of those arms that the pod holds ("What a role started in a kept pod is told" above).
  Its system prompt, the file its one `--append-system-prompt` names, ends with each such arm's `instructions`, in that same order, after the deployment's own.
  The daemon reads every declared arm's `instructions` at boot, refuses a file it cannot read or that holds nothing, and keeps its own copy under the state directory, so no pod reads the operator's file; it reads each file into that copy again before every launch, so an edit reaches the next launch with no restart and replaces no pod, where the file is in a directory mount rather than a `subPath` one.
  The controller is in no experiment whatever the modes say, since a unit is a tree or an issue and the controller runs in neither.
  An arm's overlays take part in everything `role_config_files` takes part in:
  the mount check at load (a file under no `pod.volume_mounts` mount is refused, naming `projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files`), the image probe's per-role value, the pod drift, and what a kept pod's role is told.

- **A newly declared overlay file reaches each issue at its next pod.**
  An overlay file feeds pod drift, so the day a project declares an experiment whose arm names `config_files`, every live issue pod of the deployment has drifted.
  A pod's volumes and mounts are fixed when the pod is created, and a role cannot read a file its pod does not mount.
  It is every issue pod, and not the drawn units' pods alone, because any unit may be drawn into any arm;
  the controller's pod never drifts for it, since the controller runs in no experiment.
  A `pod.volumes` or `pod.volume_mounts` entry that the operator adds or changes, for that file or for any other reason, is part of the shape of every pod, the controller's pod too (`podShape`, `internal/runtime/sandbox/drift.go`).
  No update round covers the controller's pod (`roundCovers`), so under `controller: daemon` the controller's next launch that installs nothing replaces that pod.
  A daemon boot keeps the pod, and a launch that installs a stale-plugin pair keeps it unless its image moved ([Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)).
  An entry that moves the mount of a file the controller's own `role_config_files` names is the exception: the boot's re-adoption reports that pod stale and its relaunch replaces it, as any launch into it does (`movedInPod`, `internal/runtime/sandbox/addresses.go`).
  The drift is reported `projects.<KEY>.experiments.<NAME>.variants.<ARM>.config_files <file>`, naming the key the operator wrote, and it is handled as an overlay of `role_config_files` is ("Rolling it out" above):
  a role's overlays are drift that drains, so no update round opens and no launch replaces the pod, and a role started in a kept issue pod is told the arm's files only where that pod holds them, so the pod keeps working without them until its idle release, when the issue's next pod mounts them ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
  Until then a unit drawn into the arm runs in neither arm, as the kept-pod degrade below says.
  An arm that names no file drifts no pod, since nothing new is mounted for it — which is a second reason the control arm names none.

- **The kept-pod degrade: a unit in neither arm.**
  A launch into a pod the daemon keeps tells its role an arm's files only where that pod holds them ("Which files a kept pod holds" above), which can be fewer than the arm names.
  It has to be:
  Oh My Pi refuses to start on an entry that is not there, so a role started against a file its pod does not hold would never register.
  So a pod built before an arm's mount existed starts its role without that arm's files, and a unit recorded in that arm runs in **neither** arm:
  not the control, which names no file, and not the arm it was drawn into, whose file it cannot read.
  A role whose pod holds only some of an arm's files is told those and runs outside that arm too.
  The launch's one line for what it leaves out names each such arm in `notCarried`, as `<experiment>/<arm>`, beside the arm's files it left out in `leftOut` ("The line a kept launch writes for what it leaves out" above).
  Nothing else says that the generation ran outside the arm its record names, so an analysis reads `notCarried` in those lines and counts such a unit out of its exposure.
  The `plan-length` example above mounts a whole ConfigMap with no `items`, whose files a kept pod's template does not show: a pod made with the record tells its roles the arm's files that the record lists, and a pod made before the record tells none of them ("A kept pod with no record" above).

- **Where an arm shows.**
  Every issue of `GET /legion/v1/state` carries `assignments`, one `{experiment, variant, mode, drawnAt}` per answer that applies to it, in the order the project declares the experiments: the `memory` block's experiment first, unless `experiments.memory` declares it instead, then the `experiments` key's own in the file's order, then any the file no longer names (daemon API contract 141, [Rolling back the upgrade](../rollbacks/sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade)).
  From daemon API contract 220 an answer of an experiment that sets how its issues are done also carries `plan`, the group its arm set at the draw, which the issue runs on whatever the file says later; a caller below 220 is served the answers without it.
  `settings.projects.<KEY>.experiments` carries the `experiments` key's declaration itself, and `settings.projects.<KEY>.memory` the block's.
  `legion state` prints one line per declared experiment, counting the issues that hold each arm; every project declares the `memory` experiment — one that writes neither the `memory` block nor `experiments.memory` declares it at mode `off`, and one that writes `experiments.memory` declares it at that key's own mode — so there is always a line, and `memory: none` is what a deployment reads until a tree is drawn.
  `legion config reference --json` prints every key of the block with its default, whether it is required and what it does, and reads no `legion.yaml`, no daemon and no cluster.
  The documentation site's configuration reference page is generated from that output.

- **`runtime.kubernetes.agent_secrets`** enrolls every pod the daemon runs with the secrets broker (the broker design's pod-enrollment plan), so an agent in a pod runs `agent-secrets <SECRET> -- <command>` and gets only that pod generation's grants.
  `url` is the broker's base URL (https, or http to a loopback address;
  an ASCII host), and `token_file` (required, absolute) is where the daemon's own pod mounts its projected ServiceAccount token for the broker's audience, the block's `audience` (below), with an `expirationSeconds` of at most 3600:
  the broker refuses a token that lives longer than an hour from its issue (`TOKEN_TOO_LONG_LIVED`).
  The daemon logs in with that token at boot, on a background context, and again halfway through each credential's life and whenever the broker refuses it, reading the file each time so it presents the kubelet's current token;
  no person approves any of it, a restart included, so the block names no approver and a file that sets `operator` is refused at load naming the key.
  The broker logs the daemon in only while its `BROKER_SERVICE_LOGINS` names the daemon's ServiceAccount for `legion-daemon` (the broker's operate page, "What to run"), and keeps each account's one launcher credential across logins.
  The daemon keeps one key for its process's life, in memory only, and proves it again at each renewal, so a renewal changes only the credential's expiry and an enrollment in flight never waits for one;
  a restart brings a new key, which the next login moves the credential to, so the pods the daemon enrolled before the restart stay its own.
  Each login is logged (`agent-secrets: logged in with the daemon's ServiceAccount
  token`, or `agent-secrets: the token login failed; retrying` with the class the failure was sorted into, the schedule that class takes and the cause), and `GET /legion/v1/state`'s `agentSecretsLogin` reads its `state`:
  `none` before the first login finishes, `issued` while a credential that has not expired is held (a renewal that failed beside it included), or `failed` (daemon API contract 22).
  Pod enrollment fails closed and retries until a login succeeds.
  After a login given no HTTP answer, or a 408, a 429 or a 5xx from the broker or its front door, the daemon waits 2 s before the next, doubling each time to at most 10 s, so it logs in again within about 10 s of the broker serving; after a 429, at least its `Retry-After`, at most 5 minutes; after a 503, at least its `Retry-After`, at most a minute.
  Every other transport failure — a refused or reset connection, a timeout, an unreachable network, a resolver that failed for any other reason — is the broker out of reach too, and takes that same short wait.
  After a login the broker refused (any other 4xx), one a fault on the daemon's own side ended (a TLS handshake that failed or a TLS alert, or a host name that does not resolve), or a token file it could not read, it waits 30 s, doubling each time to at most 5 minutes, because no wait of seconds changes any of those: its trust store, its broker URL or its resolver has to change.
  On both schedules it waits whether or not it still holds a credential, and a successful login resets both waits.
  One line is logged per failed login: its class (`broker-unavailable`, `daemon-side-fault`, `broker-refusal` or `login-not-made`), the schedule that class takes (`short` or `long`), the wait before the next login, and the cause.
  Running the daemon off the cluster (the Stage 4a live proof), `token_file` holds a token the operator mints, at most an hour long, for a ServiceAccount of the proof's own that `BROKER_SERVICE_LOGINS` lists for `legion-daemon` and no running daemon uses, with `kubectl create token <account> -n <namespace> --audience <the broker's audience> --duration 1h`:
  each account holds one credential, so a proof logging in as a running daemon's account would take that daemon's credential.

- A broker that cannot read the discovery document or the key set of the token's issuer answers each route that checks a token of that issuer `503 ISSUER_UNAVAILABLE` with `Retry-After`: the token is not refused, only not checked yet.
  The daemon then sends nothing to the route that answered so before that wait, read as at most a minute, has passed: its token login, a pod's enrollment or its renewal, a session's registration and a release each keep their own route's wait, and a call whose RPC bound ends before the wait is not sent and is retried as any transient failure is, the pod keeping its key.

- A held enrollment can come long after the shim's hello, which carries the pod's projected token as the shim read it then, and that token lives `token_expiry_seconds` from when the kubelet wrote it;
  the broker refuses an expired one as `POD_TOKEN_EXPIRED`, naming its expiry.
  So when the token the daemon holds would expire within the enrollment's RPC bound plus a minute, the daemon first asks the shim to read the file again (the `agent-secrets-token` frame), which the kubelet rewrites before the token expires.
  A token the broker refuses as expired anyway, its clock further ahead than that minute, is dropped with the pod's key kept (the supervisor logs `the broker found the pod token expired; keeping the key for a fresh token`), and the next observation reads a fresh one the same way.
  A shim from a worker image older than that frame forwards it to Oh My Pi, which refuses it;
  the daemon then logs `supervise: agent-secrets: the shim did not read its projected token again; waiting for its next hello` and enrolls on the shim's next hello:
  one its dropped connection redials with, or the claim's next generation, which an operator starts with `legion claims suspend` and then `legion claims resume` once the login reads `issued`.
  `provider_keys` may not name an `AGENT_SECRETS_*` variable;
  `audience` (default `cipher`) and `token_expiry_seconds` (default 3600, at most 3600, the cluster's admission cap) shape the one projected token every pod carries for the broker, alone in its volume beside the operator's middleman token.

- With the block, the worker container mounts that token read-only at `/var/run/legion/agent-secrets-token/token`, a memory-backed key directory at `/var/run/legion/agent-secrets`, and is told `AGENT_SECRETS_URL` and `AGENT_SECRETS_KEY_DIR`;
  the shim generates the pod's key there before it dials, its `hello2` carries the key's thumbprint and the token, and the daemon enrolls the pod under its own won credential once the agent has registered
  — naming the pod UID it recorded at spawn and the role's claim token, which every later generation and replacement pod of the role states again, so the broker files the pod's requests under that claim and the role's next pod reads, cancels and is granted them (the enrollment names no approver;
  each secret's owner and tier tags pick the approver for the pod's later credential requests at request time)
  — hands the enrollment id back to the shim, and revokes it wherever it lets the pod go (a death, the registration deadline, a suspension, a stop, the tree's close).
  That person decides each of those requests on the secrets broker's own page, `<broker>/approve/<record>`, signed in to the broker itself: the agent's output names that page, their Dispatch Inbox links it, and Dispatch decides no secret request at all.
  A broker that is not given its four `BROKER_SIGNIN_*` settings does not start, so a pin move that drops them stops at its first new pod while the old pods go on serving.
  The shim's renewer, `agent-secrets renew --pod-token-file <the projected token>`, sends the pod's current token with every renewal, and the broker refuses a renewal whose token names another pod UID or service account than the enrollment's (`POD_IDENTITY_MISMATCH`, which the renewer retries until the lease ends, as it does every refusal but `POD_TOKEN_REQUIRED` and `ENROLLMENT_NOT_LIVE`).
  While the broker cannot read the issuer of the pod's cluster, it answers the renewal `503 ISSUER_UNAVAILABLE` with `Retry-After`, and the renewer sends its next renewal no sooner than that wait, read as at most a minute.
  The token is not yet required: once any enrollment naming a pod UID has renewed with that pod's token, the broker refuses a renewal without one (`POD_TOKEN_REQUIRED`, on which the renewer stops) from every enrollment naming that pod, whichever machine login made it, so the copied-token gap closes for every pod UID a current-image pod has renewed under.
  A pod on an older worker image never sends one and renews as before, each renewal logged at WARN, so the gap stays open for old-image UIDs until the release that requires the token (the broker's operate page, "The renew token check").
  A renewer that cannot read its token file sends nothing and prints `ERROR: enrollment <id> cannot read its pod token`, which the shim relays into the pod's log.
  Every deploy order keeps every pod renewing:
  an older broker ignores the token, and this one accepts a renewal without it from a pod no enrollment of which has sent one.
  That is liveness, not exposure: a grant lasts until its session ends, so replace every old-image issue pod before or right after the broker deploys (the operate page names the steps).
  The broker ends a pod enrollment only for the launcher credential that made it.
  The daemon's token login keeps its account's one credential across restarts, so it ends every pod it enrolled;
  an enrollment another credential made (a service login a person approved through a code before token logins) is refused `NOT_ENROLLING_CREDENTIAL`, and the daemon logs `supervise: agent-secrets: enrollment revocation refused; its lease ends it once its pod stops renewing`:
  it ends one lease after its pod's renewer stops, or at once when someone revokes that login on Dispatch's machine-login page by its **Credential** id (the broker's operate page, "The renew token check", gives the query that finds it), never by its machine name.

- The session a pod is enrolled under is the one its agent registered, and the daemon holds every name of that session to the first claim of its project that recorded it, whatever that claim's state since: live, suspended, failed or retired.
  A session's names are the keys anything resumes or enrolls it by: its id, which the broker enrolls and a Claude Code relaunch resumes; the base name of its file, which holds the file's path too, since an Oh My Pi relaunch resumes the path and the tmux runtime a file of the same name in another folder; the id an Oh My Pi file name `<timestamp>_<id>.jsonl` gives, by which the tmux runtime resumes any `*_<id>.jsonl`; and the id a Claude Code transcript `<uuid>.jsonl` is named for.
  A registration under a name another claim recorded is refused `409` (`session <name> is recorded for another claim of this daemon; …`) before anything of it is recorded or enrolled, and the daemon's log names the claim that holds it;
  a relaunch whose record names one is refused before anything starts, as a launch failure;
  and with `exchange_audience` set, the pod's session registration, which lets the role trade its pod's token for that session, is made only for a session every name of which the claim holds, the id the runtime chose for a launch included, and is logged at Error and not made otherwise.
  A claim's own earlier session and a session no claim has recorded register as before.

- The daemon's record of held names is the `claim_sessions` table, one row per project, kind and name.
  The migration that made it filled it from every claim's session and the session it last abandoned; an earlier abandoned session is not held.
  At every boot the daemon holds again each name a claim records that no row holds, which a daemon rolled back to a release before the hold leaves: such a daemon runs on the table without writing it.

- At each boot the daemon also finds every claim that records a name it does not hold.
  A name two claims recorded is held for neither, and a name a rolled-back daemon let a claim take from another stays the first claim's: at each boot the daemon logs each at Error with the claims whose current session records it, suspends with the operator's suspend each of them it can, and names at Warn each it leaves as it was, being queued, launching uncertainly, failed or retired.
  A name no row can hold, a session id or a file's name past 255 bytes or a session file that is not a clean path, which only a daemon from before the hold could record, is logged the same way (`a session name this daemon cannot hold`), with no statement to settle it, and every claim whose current session records it is suspended and takes nothing under it until it has a new session.
  A name only an abandoned session records suspends nothing, since nothing resumes or enrolls an abandoned session; the boot logs it at Warn.
  The daemon sends no clean stop of the Envoy session of a claim that records a name it does not hold, when the boot suspends it or its process dies, since the listener's registration under that session id can be the live process of the claim that holds the name.

- A boot suspension that fails for a reason other than the claim's state, such as a stop the runtime refuses, is logged at Error (`… failed; it is left as it is …`) naming the claim, and the boot goes on, so the steps below can run.
  The claim is then contained: its hold refuses every relaunch, resume and new enrollment of it; the enrollment its process holds is revoked once the broker confirms the revocation, the claim keeping it recorded and asking again at each observation until then, and, where the broker refuses the revocation for good, recorded no longer and logged at Error while the process renews it until it stops; and the daemon publishes nothing to its Envoy role, the controller's role among them for the daemon's own controller, and sends that process no task and no compaction; the next boot asks again.
  A stop the runtime refused leaves the process running, and the daemon writes nothing.
  A write the store refused after the stop leaves the process stopped and the claim as the store holds it, in the daemon's memory too, so the claim is not suspended.
  The daemon logs that refusal at Error (`supervise: a claim write the store refused`) and reads the claim again from the store.
  The daemon withholds its messages from a claim's role whatever the claim's state, a retired or failed claim included, since its unheld session may still be a live process the daemon no longer manages; that stays so until the Envoy listener withholds the role itself, which it does not yet do.
  A process that runs on does so under the session until it is stopped, and the listener still gives it the role its session claimed: the daemon could free the role, but the process claims a free role again at its next heartbeat, so a message another session sends to that role reaches the session's subscriber until the session ends.
  Once no process registers the session id, the listener frees the role at the role reaper's first pass after the session's record is gone and the role claim's last renewal is a live window old.
  The record leaves the session bucket at the bucket's maximum age (`ENVOY_SESSION_MAX_AGE`; five minutes on a bucket the listener created with it unset), or reads gone at the gone horizon (`ENVOY_SESSION_GONE_HORIZON`, an hour) where the maximum age is longer, whichever comes first; the renewal lapses one live window (`ENVOY_SESSION_LIVE_WINDOW`, five minutes) after the last one, and the reaper runs every `ENVOY_ROLE_CLAIM_REAP_INTERVAL`, five minutes by default.
  So the role is free at most `max(min(ENVOY_SESSION_MAX_AGE, ENVOY_SESSION_GONE_HORIZON), ENVOY_SESSION_LIVE_WINDOW) + ENVOY_ROLE_CLAIM_REAP_INTERVAL` after the last registration: ten minutes with the defaults, about 65 minutes where the bucket keeps records past the gone horizon, and later when the listener restarts in that time (a claim it restores is kept one live window after its start) or a reaper pass cannot read the claim's holder.
  That bound holds only while no other live process registers the same session id: where the name is held for another claim whose live process runs under that id, as after a rollback, the listener keeps the role with that session while it lives, and the role's messages reach that process.
  The same holds the other way: while the rightful holder's process and a contained claim's process both run under that one session id, both register with Envoy as that one session, so a message the daemon publishes to the rightful holder's role can reach the contained process too, until the contained process stops.
  This is so for every claim the boot names whose session id another claim's live process runs under, whether the boot suspended it or could not.

- The daemon withholds its own messages from the role of a claim that records a session it does not hold only while the claim records that session: a claim recording no session holds what it records, so clearing the session opens the claim's role topic.
  So `legion claims forget-session` of a claim recording a session it does not hold first asks the listener which session holds the claim's role (`GET /v1/roles/<token>`), and is refused `409` while the listener names that session as the holder in any state (live, unresponsive, or gone while its claim still stands), or while the listener gives no answer; the refusal names the claim that holds the session id, when that claim is known.
  `legion claims retry --fresh-session` asks the same: it is refused `409` unless the route suspended the claim first, which it does to a claim running an agent and to one stored working with its process gone; then it answers `200`, the forget's refusal in its `phaseNotRestarted`.
  That suspend stops the claim's process with no clean stop of its session, so a retry of a claim running its agent under a session it does not hold is refused the first time; ask again once the listener frees the role, within the bound above.

- The remedy for a refused forget is to stop the process registered under the session.
  Where that is a process of the claim holding the session id, suspend that claim with `legion claims suspend --claim <token>`, which stops its process through the daemon (a pod or pane stopped by hand is relaunched under the same id).
  Where the claim holding the session is suspended, retired or failed, no process of it runs under the session, and the process under it may be the contained claim's own: only the wait ends it.
  Wait until the listener answers `404` with no holder for the contained claim's role (reason `unclaimed`) or names another session, forget, and resume the contained claim.
  Resume the claim you suspended only once `GET /v1/roles/<contained claim>` names the contained claim's new session: a holder resumed before then can take the contained claim's role from a transcript the two claims share, since a resumed process claims the role its transcript last claimed while it holds none.
  The wait is the bound above, counted from the stopped process's last registration, so the answer of `GET /v1/roles/<token>`, not the clock, says when to forget.
  Stopping the contained claim's pod or pane by hand has the daemon send no clean stop of its session, because the claim records a name it does not hold, so the registration under that id lapses within the bound above.
  A refusal because the listener refuses the lookup itself the same way every time (a wrong bearer's `401` or `403`, a claim record it cannot decode, an answer that does not decode) is a fault no suspend fixes: fix the listener or the daemon's Envoy bearer.
  The daemon's own retries of a claim in a new session, the workflow's and the controller keeper's, meet the same refusals: the keeper logs the wait for the role once at Warn, with the claim to suspend and the bound, and a refused lookup once at Error with the listener's status, and a workflow start logs them as a waiting row and as a failing one.
  A pod-session registration a daemon before the hold wrote for it (`exchange_audience`) is renewed by no daemon after, and the broker keeps it `oauthstore.PodSessionRetention`, 24 hours, past its last write.
  Once the line's statement makes such a claim the holder of its session, Dispatch is shown it as its role's holder at the next boot, or once the claim is suspended and resumed, since the statement writes no claim and the publication follows claim writes.
  Only a boot whose time runs out on the suspensions fails.

- An operator settles what the boot names; each `legion claims` command below also takes `--operator-token-file`.
  For each claim in an Error line's `claims` that is not the rightful holder, the operator gives it a new session with `legion claims forget-session --claim <token> --session <session>`, as its state allows.
  A suspended claim is then resumed with `legion claims resume --claim <token>`; a queued one launches by itself; a failed one is retried with `legion claims retry --claim <token>`, except a failed controller, which the controller keeper retries whatever failed it; and a retired one gets the forget alone, since it was stopped on purpose.
  A resume asked before the forget is refused `409`, naming the forget to run, and the claim stays suspended and is charged nothing: a relaunch that resumed its session would be refused at every try until the claim failed.
  A claim working or launching under a held suspension takes no forget until the suspension lands, at its turn's end or its registration deadline, and a claim launching uncertainly takes none until its launch settles.
  A claim whose suspension failed is still live and takes no forget either: suspend it with `legion claims suspend --claim <token>` once its runtime answers, or stop its pod or pane by hand, then give it a new session or record it as the holder as below.
  A forget of a claim whose session another claim's live process runs under is refused while the listener names that session as the claim's role holder; suspend that other claim first, as the refusal says (above).
  A claim named only in a line's `abandoned` needs nothing: its current session is its own, and nothing resumes or enrolls the abandoned one.
  For each name held for no claim, whether the claims the line names were suspended or left as they were, the operator first checks which of the line's `claims` is the rightful holder, then records it with the statement the line gives (`update claim_sessions set claim = '<token>' where project = E'<project>' and kind = E'<kind>' and name = E'<name>' and claim = '' and '<token>' in (<the line's claims>)`, with `<token>` replaced in both places), then starts that claim as its state asks.
  The line writes each value as an escape string literal (`E'…'`, its backslashes and quotes doubled), which reads the same whatever `standard_conforming_strings` the operator's session sets; a plain literal would read a name with a backslash before a quote differently with that setting off, and could move other names.
  The statement moves only a name held for no claim, and only to one of the line's claims: a token that names none of them answers `UPDATE 0`, and once a run has recorded a holder, a second run, with that token or another, answers `UPDATE 0` too, since a name that names a claim stays that claim's, and that claim's daemon keeps the answer it was given.
  So a first run that names the wrong one of the line's claims is not undone by running the statement again: that claim now holds the name.
  To undo it, in this order: suspend the claim the first run named (`legion claims suspend --claim <wrong token>`); give it a new session with `legion claims forget-session`, while it still holds the name, which also empties its daemon of the hold it was answered with; move the name with `update claim_sessions set claim = '<rightful token>' where project = '<project>' and kind = '<kind>' and name = '<name>' and claim = '<wrong token>'`; then resume the rightful claim, and the wrong one, which starts in its new session.
  Moving the name before the forget leaves the wrong claim's daemon answering the hold it cached, so the wrong claim would resume the session the rightful one resumes.
  A name held for another claim stays that claim's; the line gives no statement for it.

- A session id, and a session file's name, are at most 255 bytes, and a session file is a clean path, as `filepath.Clean` writes it (no `.` part, no `..` part but at the start of a relative path, and no doubled or trailing `/`): a registration of either is refused `400`.
  A claim a daemon from before the hold recorded under such a name takes nothing under it: its relaunch, resume and new enrollment are refused `409`, its process's enrollment is revoked and it is sent no task and no compaction, and the boot names and suspends it (above).

- One claim holds at most 2,048 names, 10 times what the busiest claim in production could hold.
  A registration that would take a claim past it is refused `409` (`this claim holds the most session names one claim may (2048) …`), recording nothing.
  The claim keeps its names, so a claim that records a session still resumes it; a claim that needs a new one after a fresh start starts none until an operator frees the names of its other sessions with `legion claims release-names --claim <token> --operator-token-file <file>`, which the refusal's Warn line gives in its `release` field.

- The release frees every name the claim holds except those of the session it records (its id, every name containing that id, and every part of its recorded file's path) and the session id the claim's live pod-session registration names (the id a launch chose, before its agent registers), and only once the secrets broker answers that no enrollment the daemon's own login launched carries anything for them (`POST /v1/enrollments/carried`).
  An enrollment carries a name while it is live, whatever it holds at that moment, since a live enrollment can still be granted something that the next enrollment of its session id would take; and while it is dormant and still holds a grant or a pending request, until its carry ends.
  While any does, the release is refused `409`, naming each enrollment and when its lease or its carry ends, and frees nothing: run it again after that time.
  An answer longer than the 8 MiB the daemon reads of one (at least one row for each of the 4,096 ids the broker takes, however long they are) is refused `409` as well, saying the broker carries more enrollments than it can list.
  A broker that does not answer refuses it `503`, and it frees nothing either; a broker that refuses the question itself (a `4xx`) refuses it `502`, which a run again answers the same until that refusal is fixed; the daemon logs both as an operator request that failed.
  A broker from before this release has no `POST /v1/enrollments/carried` and answers it `404` or `405`, so the release answers `502` there: roll the broker before the daemon's release is needed, and while the broker rolls a run again may reach a replica that has the route.
  The broker's own rows are the check, so the release needs no time window, broker log line or carry setting: a revoke the daemon missed, a broker outage, a late or failing sweep, and a longer `BROKER_SESSION_CARRY_SECONDS` each show as an enrollment that still carries.
  The carry check asks about enrollments alone, not pod-session registrations (`exchange_audience`): a live registration names the claim's current session, which the release keeps, but one this daemon stopped, or one an earlier daemon of the same login account wrote, is honoured 24 hours after its last write.
  So a daemon with `exchange_audience` set then has the broker release the session ids among the names it frees (`POST /v1/oauth/exchange/pod-sessions/release`), before it frees any, and frees them only once the broker answers `200`: from then on the exchange refuses a trade under any of them that a registration of that login account admitted, although the broker keeps the stopped registration until it lapses.
  A daemon with no `exchange_audience` registers no pod session, so it releases none and makes no such call.
  When the broker answers none of three attempts, a second and then two apart, with a `200`, the release is refused `503`, a `429` and a `404` or `405` from a broker of an older build among them, or `502` when its last answer is a refusal for good (any other `4xx`);
  neither frees anything, and the daemon logs each failed attempt at Warn with its reason (`supervise: the secrets broker did not release a claim's session names; they stay held`).

- The session the claim last abandoned is freed with the rest and marked released on the claim, so the boot holds none of its names again; a claim `forget-session` just gave a new session is freed once the broker's carry of the old one ends, with no second switch.
  The delete of the names and that mark are one transaction: a claim write the database refuses frees nothing, and the release answers `500` with the database's error; run it again.
  A commit whose answer was lost may have freed the names all the same; the machine forgets them from its cache either way, so the claim's next registration of one asks the store, and a run again settles what is left.
  A daemon with no `agent_secrets` block asks no broker: its release frees with no check and says so (`this daemon has no secrets broker configured, so no broker was asked`).
  That is safe only for a daemon that never enrolled a pod with a broker.
  A pod enrolled while `agent_secrets` was on keeps its enrollment after the block is turned off: its own shim renews it for as long as the pod runs, and no daemon revokes it then; once the pod stops, the enrollment carries its grants for `BROKER_SESSION_CARRY_SECONDS` from its lease's lapse.
  No wait an operator can work out covers a pod that still runs, so a daemon that ever enrolled a pod with a broker releases names only with `agent_secrets` on.
  A release with no name to free asks no broker (`it held no name to free, so no broker was asked`), and still marks the abandoned session released: that repairs the mark a release's commit wrote when its answer was lost and the claim's next write erased it.
  Run the release only while the boot names no claim for that claim's names: after a rollback, the next boot holds again any freed name another claim records (`HoldRecordedSessions`).

- A project whose daemon moves to a new database starts with an empty table, so no session recorded in the old one is held; the broker's carry window, `BROKER_SESSION_CARRY_SECONDS` (12 hours by default), bounds what an old session's grants can still reach.
  Another project's daemon is not held to this project's names.
  The broker holds a pod's grants to the pair of its account and the account its daemon logs in as, so a pod of another project's daemon enrolled under the same session id takes none of that session's grants.
  The session name itself is still bound under the pod's account alone (`namePrincipal`), so such a pod is admitted under the name.
  That leaves one gap, which this release does not widen: a pod of another project's daemon that runs as the same account can be registered under the same session id at `POST /v1/oauth/exchange/pod-sessions`, and can then trade under the name, because the name stays bound to the shared account.
  Plan E's t-e-41 (dispatch://INFRA-4424), which this release's broker holds, closes it: the broker binds each session name for good to the registrar that first registered it, which is the daemon's login account.
  The broker refuses another registrar's registration of a bound name, for any pod, whether the holder's registrations of the name are live, lapsed, released or swept (`409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR`, naming the name and the registrar that holds it), so it keeps one project's names from another project's daemon while each daemon logs in as an account of its own.
  Until your broker runs that release with `BROKER_POD_REGISTRARS` set, leave `exchange_audience` unset: without it no pod carries the exchange token a trade needs, and the daemon registers no pod session.

- The broker keys a pod's grants on the account its daemon logs in as, the one `BROKER_SERVICE_LOGINS` names for `legion-daemon` (below), beside the pod's own account.
  So it keeps one project's session grants from another project's pods only while each project's daemon logs in as an account of its own.
  Changing a daemon's login ServiceAccount strands every carried grant of its sessions: the daemon's next enrollment of a session spells the new account, which matches none of the rows enrolled under the old one, so their grants are swept at the carry window's end and the sessions ask again.

- The daemon logs in as the service `legion-daemon`, and its pods run as the ServiceAccount `runtime.kubernetes.pod.service_account` names (`default` when unset, above), the daemon-launched controller's pod as `runtime.kubernetes.pod.controller_service_account` where the file names one.
  A broker configured with that account for `legion-daemon`, such as `BROKER_SERVICES=legion-daemon=system:serviceaccount:legion:<the account the pods run as>`, gives a secret tagged `owner=legion-daemon` to every such pod at once and to no other session (the broker's concepts page, "Owner and tier").
  When the daemon's pods run as several accounts, as they do while a change of `service_account` moves them or where the controller's own is another, the setting names each in a `legion-daemon=` entry of its own.
  The broker refuses to start with a namespace's `default` account in `BROKER_SERVICES`, since every pod there that names no account runs as it, so pods that receive service-owned secrets name a dedicated account.
  The daemon's own ServiceAccount, which logs in, is a different account from its pods', and it is named in `BROKER_SERVICE_LOGINS`, not `BROKER_SERVICES`;
  the broker refuses to start with an account in `BROKER_SERVICE_LOGINS` that is a namespace's `default`, since every pod running as it could then log in as the daemon.
  An account `BROKER_SERVICES` binds may be named in `BROKER_SERVICE_LOGINS` as well, which is a pod of that account logging the service in to enrol itself (`agent-secrets enroll --pod`):
  such a login enrols the one pod whose token made it, and any other pod UID is refused `403 POD_SELF_ENROLL_ONLY`;
  that enrolment states no session name either, `403 POD_SELF_ENROLL_NO_SESSION`, since the pods of one account enrol under one principal, so a name such a pod picked would be a sibling pod's and the enrolment would take that sibling's grants.
  Without the block, pods carry none of this.

- **Turning the block on, changing it, and turning it off.**
  An older worker image is refused at the image probe: the block's pod variables are daemon API contract 8.
  A pod's agent-secrets volumes are fixed when it is created, so turning the block on, or changing its `audience` or `token_expiry_seconds`, reports every running workflow role stale at the restart that brings the change, and each issue pod is replaced with its roles moving into the new one together ([A pod whose address moved](a-pod-whose-address-moved.md#a-pod-whose-address-moved)).
  Turning the block off revokes no enrollment.
  It moves the environment alone (`AGENT_SECRETS_URL`, now unset), so each role's next generation starts in the pod it ran in, which still mounts the broker's token, which the kubelet keeps refreshing, and the role's key directory, holding its last key and enrollment id.
  The pod keeps both until it is replaced, at the latest when its issue closes.
  Its launcher starts the shim without the broker's flags, so nothing Legion runs renews that enrollment, and the daemon, with no broker configured, cannot revoke it (it logs `supervise: agent-secrets: enrollment recorded with no broker configured; its lease ends it`).
  Anything in that role's namespaces that knows the broker's URL can renew it, though:
  the role's key directory is bound there and in no sibling's, the broker's projected token is mounted in the pod, the broker accepts a renewal on the key's proof and that pod's current token, and `agent-secrets renew`, which the image ships, needs only that URL, the key directory and the token file.
  So the enrollment can stay live until the pod is replaced, at the latest when its issue closes, plus one lease (`BROKER_LEASE_SECONDS`).
  To end it at once, anyone signed in to Dispatch revokes the daemon's login on Dispatch's machine-login page (`/credentials/machine`), the row `legion-daemon on <namespace>/<account>` whose **Approved by** reads `No one:` and the daemon's ServiceAccount, which ends every session it enrolled;
  the daemon logs in again with its token under a new credential, which enrolls the pods it launches next, and a pod already running stays without secrets until it is replaced (`docs/site/src/content/docs/broker/guides/revoke-a-session.md`, "End a machine's login").

- **Moving the daemon's pods to another ServiceAccount under the secrets broker.**
  The broker holds each session name for the principal that claimed it, and a pod's principal is the account its projected token proves, so a role whose next pod runs as the new account is refused its own session name (`403 SESSION_HELD`):
  the daemon logs `supervise: agent-secrets: enrollment refused; waiting for the shim's next hello`, the pod runs with no enrollment, and the role's grants, pending requests and withheld secrets stay on the old account's enrollment.
  `BROKER_SESSION_ACCOUNT_PAIRS` pairs two accounts, in whitespace-separated `<account>=<account>` entries such as `system:serviceaccount:legion:legion-worker=system:serviceaccount:legion:<project>-worker`, and either account of a pair takes a session name the other holds:
  the role's next pod on the new account enrolls under its own name, its enrollment takes the grants, pending requests and withheld secrets the old account's enrollments of that name hold where a login of the daemon's own account enrolled them, since a pod's grants follow its account and the account of the login that enrolled it (the broker's concepts page, "Requests and grants"), and the broker logs the take at WARN, `broker: an enrollment took a session name from the account paired with its own`,
  or `broker: the token exchange took a session name from the account paired with its own` where the pod's own token exchange took the name before the pod enrolled, and the enrollment then logs no take of its own.
  So before changing `service_account`, give the broker both settings and redeploy it:
  the new account's `legion-daemon=` entry in `BROKER_SERVICES` (above), without which the broker refuses each pod of that account `403 POD_NOT_LAUNCHED`, and the pair, which its start line then names, `session account pairs state=on pairs=<pairs>`.
  Where `runtime.kubernetes.agent_secrets.exchange_audience` is set (below), the new account also needs an entry of its own in `BROKER_EXCHANGE_ACCOUNTS`, or in `BROKER_EXCHANGE_JOB_ACCOUNTS` where its pods write as a job and for no person, without which the broker refuses the daemon's registration of each of its pods' sessions `403 POD_ACCOUNT_NOT_LISTED`, and refuses each token those pods trade.
  A pair names its accounts by name alone, as the broker holds a session name, and reaches a pod only with a token the broker took where it came in: from an issuer `BROKER_K8S_OIDC_ISSUER` names at an enrollment, and from an issuer the account's own `BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_JOB_ACCOUNTS` entry names at the exchange.
  So on a broker of several clusters, a pod of the new account enrolls under the paired name with a token of any issuer `BROKER_K8S_OIDC_ISSUER` names, while its trade of a token its entry does not take is refused and takes no name.
  A pair works both ways, so moving the pods back needs no change of the setting.
  A pair added after a role's enrollment was refused takes effect at that role's next enrollment, which the daemon makes at the shim's next hello, on a redial of its connection or at the claim's next generation (above):
  the old enrollment's grants and pending requests come across while the broker still keeps them, `BROKER_SESSION_CARRY_SECONDS` (12 hours by default) after that enrollment ended, and its withheld secrets come across at that next enrollment whenever it comes.
  While a pair stands, a pod of either account can claim any session name the other holds, not only its own role's, so where several projects' pods shared the old account, a pod of one project's new account can claim a name the old account holds for another project's role, and takes none of what that role's session holds, which another daemon's login enrolled.
  Two things bound this: the daemon gives each role only its own name, and a name leaves the old account once its role's pod has moved.
  So move the pods' account alone: a daemon whose own login moves to another account in the same change enrols the new pods under another launcher, and they take none of what the old pods held.
  Remove the pairs with the old account once no live pod runs as it.

- **`runtime.kubernetes.agent_secrets.exchange_audience`** gives every enrolled pod an identity the broker's exchange trades for a broker token of a session's own (dispatch://INFRA-840).
  Each pod then also carries a projected token of its ServiceAccount for that audience, an hour long, in a volume of its own (`agent-secrets-exchange`), mounted read-only at `/var/run/legion/agent-secrets-exchange/token` in the container its roles run in, and every role is told `AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_MACHINE_TOKEN_FILE` naming that file, beside the enrollment it already holds.
  The pod's broker clients (`packages/cipher-client`, `packages/envoy/internal/cipherclient`) read those two and trade the token at the broker's `BROKER_EXCHANGE_K8S_AUDIENCE`, which must be this same audience: production's is `legion-broker-exchange` (deployment `shared/broker.ExchangeAudience`).
  A trade of `packages/cipher-client`'s proves the role's own agent-secrets identity, the `key.pem` in the directory `AGENT_SECRETS_KEY_DIR` names, which the role's registration below is bound to (t-e-53), and a trade whose `key.pem` cannot be read fails, naming its path, rather than prove a fresh one.
  The key lives in the block, so a file that sets it and names no broker is refused for the `url` it lacks;
  it may not be empty, and it may not equal `audience`, since the cluster projects one volume per audience and the broker verifies the enrollment's token and the exchange's at different routes.
  Nor may it equal `runtime.kubernetes.sandbox.microvm.metadata.workload_pool` while that `metadata` is set and an issue pod runs in a microVM: the cluster projects one volume per audience, so the broker's token and the pool's would be one ([Pods in microVMs](pods-in-microvms.md#pods-in-microvms) lists this refusal with the loader's others).
  Set, the volume's name, its mount path and the two variables are Legion's: a `runtime.kubernetes.pod.env` that sets either variable, a `runtime.kubernetes.pod.volumes` entry named `agent-secrets-exchange`, or a `volume_mounts` path at, under or above `/var/run/legion/agent-secrets-exchange` is refused at boot and by `legion config check`, naming the entry, and a launch spec that sets either variable is refused as one setting any variable the runtime sets itself.
  Unset, no pod carries the token, no role is told either variable, and the name, the path and both variables stay the operator's (the variables a launch spec's too), so a deployment that never sets it runs exactly as before the key existed.
  The token is a volume of the pod, fixed when the pod is created, so turning the key on, or moving its audience, reads as drift of every enrolled issue pod (`agent-secrets-exchange`), which its update round replaces; until then a role started in such a pod is told no identity, so its sessions keep the credential they had rather than fail every trade on a file that is not there.
  Turning the key off replaces no pod: the next generation of each role is told no identity, though its pod still mounts the token until it is replaced.

  - With the key set, the daemon also registers each role's session for the pod it runs in, which the broker's exchange requires of a pod whose account's exchange entry fixes no session: it posts the pod's own token for the broker's audience (the one the shim's hello carries, or the one the shim reads again), the session name and the thumbprint of the role's own key (the one its shim's hello names) to the broker's `POST /v1/oauth/exchange/pod-sessions`, under its own ServiceAccount token as the bearer, the credential that route's class checks.

  - Every registration is made at or after the role's shim hello, with that hello's thumbprint, and never before it: none is sent for a role whose hello has not arrived or names no thumbprint.

  - A registration's thumbprint is the one its process's first hello names: a later hello of the same process that names another key is logged, and the registration keeps the first key.

  - The registration needs a broker that binds it to the key and orders it by generation: a broker before this release refuses the `thumbprint` and `generation` fields as `400 INVALID_REQUEST`, which the daemon logs and does not write again.
    Set `exchange_audience` only once your daemon, its worker image and its broker run a release that holds three more changes of plan E, as this release does.
    In the daemon and the worker image, t-e-53 makes a role trade with its own key, and t-e-39 has the daemon choose each Oh My Pi role's session id rather than take its agent's report.
    Before t-e-53, a role's own trade is refused.
    The worker image's Oh My Pi must also take `--session-id`: the cybermonklabs/oh-my-pi releases from `v18.18.6-sami.20261117-074351` take it.
    The Oh My Pi that this release's `.omp-pin` names takes it.
    While the key is set, the boot's image probe refuses an image whose Oh My Pi does not take the flag ([The image is probed before it publishes](the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes)).
    In the broker, t-e-41 (dispatch://INFRA-4424) binds each session name registered at `POST /v1/oauth/exchange/pod-sessions` to the daemon that registered it.
    Before t-e-41, any `BROKER_SERVICE_LOGINS` account can register a pod, its own daemon's among them, for another claim's session.
    Set `BROKER_POD_REGISTRARS` on the broker first, with an entry that pairs the daemon's login account with its pods' account: with the list unset, the broker refuses every registration `403 POD_REGISTRAR_NOT_LISTED` (`docs/site/src/content/docs/broker/operate.md`, "What to run").
    The daemon already holds each session id to the claim of its project that first recorded it (t-e-54) and registers no session another of its claims holds.

  - A role whose session id the daemon chose for the launch is registered at its shim's hello, before its agent registers: a Claude Code role's, and an Oh My Pi role's in a pod that carries the exchange identity, which the daemon starts with `--session-id <id>`, with `--resume <id>` when it resumes the role by its recorded file, and with the one word `--resume=<id>` when the claim records the session with no file (t-e-39).
    An Oh My Pi role in a live pod built before that identity names its own session, which is registered when its agent registers, before the daemon answers it.
    A role relaunched into a new pod is registered for the session it resumes at that pod's first hello.

  - The broker honours a registration for 24 hours past its last write, unless a caller that logs in as the daemon's account releases it, and every renewal of a session's broker token is a fresh exchange that checks it, so the daemon writes each live role's registration again every 6 hours, with the same thumbprint, and stops when the role's process ends.

  - When a role's process ends, the daemon waits for that registration's write in flight to be answered, up to the RPC timeout, before its next process writes its own, so the session ends bound to the new process's key.

  - Every write also sends the claim's launch generation, which rises with every launch of the claim and is stored with the claim, so no two processes send the same one and it survives a daemon restart.
    The broker writes a registration that the daemon's account wrote and has not released only when the generation sent is at least the one it holds, and answers the registration it holds, so a late write of an earlier process, one the wait above gave up on, cannot put that process's key back.
    It overwrites a registration the daemon's account released, one another registrar wrote and one that names no registrar, whatever generation each holds, but only of a session name bound to the daemon's account, which the name's first registration binds for good: a name bound to another account it refuses `409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR` and writes nothing, a refusal the daemon logs and does not write again (below).
    An answer at a later generation than the daemon sent ends that registration's writes, and the daemon logs it at error level, naming the pod, the session and both generations: as a later process's registration when the answered generation is at most the claim's current one, and as a registration this daemon never made when it is above it, since no process of the claim reached that generation (another claim of this daemon registered the session id, or another process logged in as the daemon's account wrote it, such as a pod of that account where `BROKER_POD_REGISTRARS` pairs the account with itself, or another daemon of that account).

  - A write that fails, or that the broker refuses for a reason a retry can change, is logged naming the pod and the session and written again at 15 seconds, doubling to 5 minutes, or once the wait a `503` asked for with `Retry-After` has passed, at most a minute, where that is later;
    that includes `403 POD_REGISTRAR_NOT_LISTED`, which a broker answers until the deployment lists the daemon's account as a registrar for its pods' account.

  - Any other refusal is logged and not written again for that process.
    So is an answer that registered another pod or another key than the daemon named: the broker answers the pod uid it read from the token (`pod_uid`) and the key the registration is bound to (`thumbprint`), and the daemon logs the pod, the session and both values and stops writing that registration.

  - Unset, the daemon makes no registration call.

  - The exchange token is the pod's, not a role's: every role reads it at the same path, and every role's session is registered for the same pod, each bound to the key of the role whose registration it is, so the broker refuses a trade for that session proved with any other key.
    Which session a role registers is held to its claim (t-e-54), and in a pod that carries the exchange identity it is the id the daemon chose (t-e-39), never its agent's report.
    A broker of this release binds each session name to the registrar that registered it (t-e-41), so it refuses another registrar's registration of that session, and a broker before it lets any `BROKER_SERVICE_LOGINS` account register a pod, its own daemon's among them, for another claim's session (the gate above).
    [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) says what that closes and what it does not.

- **`runtime.kubernetes.agent_secrets.github`** puts a role's GitHub behind the secrets broker's proxy: a mapping of a role (one of Legion's or `controller`) to the broker's secret names, each a GitHub App secret served behind the proxy, whose grant that role's gh, gh extensions and git reach GitHub under.
  A pod's slot follows the role it is named for: a numbered agent, such as a parallel task's `implementer-2`, follows its role, and any other plan agent keeps its App tokens.
  It needs `runtime.kubernetes.agent_secrets.github_hosts`, the hosts the broker's GitHub kind binds, as the profiles file that defines the kind lists them.
  At each grant the forwarder logs a warning naming any host the grant binds that `github_hosts` does not cover (a `*.` entry covers every name under its domain, as when the forwarder routes), since before a forwarder's first grant a call to that host goes out directly.
  A role it names holds no GitHub token: the daemon mints no App token for it and writes none into its role Secret, and the refresher passes it over.
  `packages/envoy/scripts/proxy-role-check.sh` runs a role's gh and git through its forwarder on the broker's local stack.

  - The role's shim starts `legion forwarder` once the role's key exists, with the flags the daemon writes into the generation's private directory (`github-forwarder.json`): the role's secret names, a reason naming the slot and its issue, the `github_hosts`, a loopback port of the slot's own (`127.0.0.1:12801` plus the slot's place among the pod's slots, below 14000, since the slots of a pod share its network; below every range the kernel takes a connection's source port from, so no outgoing connection holds one first), the bundle it writes, and the directory and renames it routes by, which are the App-token bundle's own (the configured `repository_renames` that resolve).
    The shim removes the key directory's enrollment id before it makes the generation's key, so a kept pod's forwarder waits for the new enrollment, and it does not start the forwarder again once the role's stop has begun.
    The role is told `HTTPS_PROXY` and `https_proxy` naming that port, `LEGION_GH_OWNERS_DIR` naming the bundle under the generation's private directory, and `GH_CONFIG_DIR` naming the bundle's directory of the issue's owner.

  - The forwarder asks the broker, with the role's own key, for an hour's grant of those names with no repository target, so the grant holds one placeholder for each account the App is installed on.
    It writes each account's placeholder where the daemon writes a token for any other role, one gh directory per account, which `legion gh` and `legion git-credential` read.
    A `CONNECT` to a host the grant binds goes to the broker's proxy port with the grant's proxy password, and the broker swaps each placeholder for its account's token; every other `CONNECT` the forwarder opens itself, so a broker outage stops only the calls that need a credential.
    Before the first grant, a `CONNECT` to one of the `github_hosts` waits for it while an ask can still bring it (the key awaits its enrollment, or an ask runs), and is otherwise answered `503` with the failed ask's reason; every other `CONNECT` goes out at once.

  - It asks for the next grant with ten minutes of the hour left; the broker hands an automatic grant back only in the first half of its life, so the ask gets a new one and the old one lives on to its expiry.
    When the broker's proxy answers `407`, as it does for a grant the broker ended early, the forwarder asks for a new grant at once and fails that one connection with `503`, since the client wrote it with the ended grant's placeholder; the role's next call reads the new placeholders.
    Every connection answered `407` while that ask runs joins it, and for 10 seconds after an ask failed none asks again, so a broker that refuses the role's names gets one denied request, not one per call.
    It owns a grant from the moment the broker names it, revokes at once a grant it cannot use (a release that fails or that it refuses), and keeps one the broker would not end for its stop to try again.
    When the generation stops it revokes every grant it holds, then, once an ask still in flight lands or a second has passed, every grant held by then; with no ask in flight, a second pass tries again a grant the first could not end.
    Each pass runs under a time limit of its own, and the stop takes at most 3 seconds.
    A grant it fails to revoke, its stop cut short or its process killed, is not ended by the daemon: the daemon's revocation of the generation's enrollment carries the grant to the session's next enrollment, so it stays live until its own expiry, at most an hour.
    The next generation holds none of its placeholders, since the bundle is the generation's own; its forwarder may be handed that grant back while it is in the first half of its life, and revokes it at its own stop.

  - A pod built while the slot's gh volume projected its App's tokens has drifted once its role is named here; the drift drains, so the role keeps working on refreshed tokens and the pod is replaced at its release.

  - Unset, every role's App token is minted by the daemon as before.

- **`provider_keys`** (top-level) maps each variable Oh My Pi reads to a key of the providers Secret, `legion-<project>-providers`, which the operator creates.
  Every pod mounts the keys `provider_keys` names and no other key of the Secret, each at a file named for its variable, and the shim exports each into Oh My Pi's environment, never its own.
  The one other key a pod mounts is `NATS_NKEY_SEED`, when the daemon has a NATS nkey seed:
  the operator puts the `legion-pane` seed there, and every pod reads it through `NATS_NKEY_SEED_FILE`, which the shim does not export ([Configuration](configuration.md#configuration)).
  (The TypeScript daemon's [providers Secret](kubernetes-runtime-typescript-daemon.md#the-providers-secret) mounts every key; the Go runtime does not.)
  A Secret or key the kubelet cannot mount is refused at boot by the image probe, naming the Secret, the settings whose keys every pod mounts (`provider_keys.<VAR>`, `runtime.kubernetes.session_dsn_secret`) and the setting whose key is missing, never a key of the Secret.
  A `provider_keys` variable that anything else in the pod sets is refused at load.
  A `provider_keys` variable must be upper case (upper-case letters, digits and underscores, not starting with a digit), as every provider's variable is; one with a lowercase letter is refused at load as `provider_keys entry <n>: its key (the variable OMP reads) must be an upper-case environment variable name …`.
  The pod checks, the image probe, the pod events and the settings answer never print a `provider_keys` variable that holds a run of 8 hex digits, a run of 10 letters and digits that holds a digit, or a run of 16 letters and digits, read in any case, as an upper-case token pasted in its place does: the pod checks name it `a variable that holds a token's run`, the image probe and the pod events `a provider_keys variable that holds a token's run`, and the settings answer `provider_keys entry <n>`.

- **Settings order.**
  Oh My Pi reads `PI_CONFIG_FILES` in order, each overlay outranking the ones before it and all of them outranking a repository's `.omp/config.yml`.
  Legion writes no overlay at all: the list a role reads is the operator's own overlays, then that role's own (`role_config_files`), then the overlays of each arm its unit was drawn into (the project's memory overlays, `projects.<KEY>.memory.config_files`, where its tree was drawn into the memory group), composed by the runtime that starts the role, and the shim passes it through untouched.
  In a pod a launch keeps, the list is the entries that pod was made with and holds ("What a role started in a kept pod is told" above).
  So nothing of Legion's holds a repository's settings off — they reach a pod's agent as they reach any agent session, under the operator's overlay — and nothing of Legion's turns a pinned binary's own defaults off either: background work (`async.enabled`, `bash.autoBackground.enabled`) is on for every role, as it is for `--mode rpc`.
  The pod sets `PI_CONFIG_DIR=.omp` and `OMP_SESSION_STORAGE=file` on the agent where the pod leaves them unset, which an operator's pod may not set, since they decide where Oh My Pi keeps the session a resume reads.
  `OMP_CONFIG_ROOT` decides it too, and outranks `PI_CONFIG_DIR`: an operator's pod may not set it either, but the pod does not set it, so a repository's `.env` that sets it moves the config root (read from Oh My Pi's source, `env.ts` and `dirs.ts`; not run).
  Legion's runtime sets `OMP_SESSION_EXCLUSIVE=1` on every launch that resumes a recorded Oh My Pi session ([Resume](session-store.md#resume)), and an operator's pod may not set it either, since it holds that resume to the session the daemon recorded.

- **Model roles.**
  Legion's shipped agents dispatch by role alias:
  `@oracle` serves the architect's `design-outsider` and `spec-reviewer`.
  `@review` serves both review agents, `plan-reviewer`, `goal-red-team`, `goal-council` and `fresh-reader`.
  `@deep` serves `deep-worker`, which writes the implementer's code.
  The boot gate refuses, by agent, any whose role the operator's settings (`modelRoles`, or `task.agentModelOverrides`) leave unconfigured, or whose model's key does not work, because Oh My Pi's task tool would quietly run it on the parent session's model.
  The bundled agents Legion's prompts also dispatch use Oh My Pi's built-in roles: `scout` is `@smol` and `reviewer` is `@slow`.
  `smol` and `slow`, left unset in every layer, inherit the default role's model, which the gate accepts.
  Settings records merge key by key across layers, though, so a role the operator's overlay does not name can be named by a repository's `.omp/config.yml`.
  Name each role those agents use (`review`, `oracle`, `deep`, `smol`, `slow`) to keep the choice the operator's.

- **The repository `.env`.**
  Oh My Pi's runtime loads the working directory's `.env` into its environment at start, filling every variable the pod left unset or empty.
  A repository can therefore set anything Oh My Pi reads from its environment:
  a provider's API key, `PI_SMOL_MODEL`, `PI_SLOW_MODEL` and `PI_PLAN_MODEL` (which override those roles), and `CLAUDE_CODE_USE_FOUNDRY` with `FOUNDRY_BASE_URL` (Anthropic Foundry, which takes a model's endpoint).
  Set every such variable your route depends on in `pod.env` to a non-empty value, which outranks `.env`.
  The fixture sets `CLAUDE_CODE_USE_FOUNDRY: "0"` for this reason.

- **Providers the route does not use.**
  Oh My Pi falls back from a failing provider to any other enabled provider it holds a key for, without a word.
  Legion names no provider, so the operator's overlay disables every provider its route does not use (`disabledProviders`), and can hold every session to the route's models (`enabledModels`).
  The fixture's overlay disables Bedrock twice (a node's instance role is its key), Google, and the local servers that need no key.
  A provider a key could turn on, such as `cursor` through a repository's `CURSOR_ACCESS_TOKEN`, belongs on the list when the route does not use it.

- **A key that fails at boot refuses the boot.**
  The image probe runs every provider key command the agents' models need, whether the probe runs at boot or as a deployment preflight.
  A command that fails is "no working credentials", whether the cause is a revoked token or a network blip:
  the gate cannot tell the two apart, and passing on a failed key is the fallback the gate exists to stop.
  The daemon then exits, and whatever started it starts it again: its Deployment in the cluster, or the operator for a daemon off the cluster.
