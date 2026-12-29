# The operator's model route

Legion carries no provider or route knowledge. It names a model only where `legion.yaml` or an
issue's plan names one: `models`, a role block's `model` or the `model` of a repository's role file
`.legion/roles/<role>.md`. Everything a
Legion pod needs to reach a model is the operator's, delivered through `runtime.kubernetes.pod` and
`provider_keys` (`docs/kubernetes/operator-configuration.md`, "Operator configuration"). This directory is an example of it:
[`pod.yml`](pod.yml) is the pieces an operator supplies, in the shape the daemon loads, and
[`models.yml`](models.yml) and [`overlay.yml`](overlay.yml) are the two files its ConfigMap holds,
on the model names every other agent uses. The Go live harnesses run on all three.
`models.yml` routes two providers through the operator's model gateway, Anthropic and an
OpenAI-compatible endpoint, and `overlay.yml` runs the roles that write on Claude and the
cross-check roles on GPT ([Which model reads another's work](#which-model-reads-anothers-work)).

**The key-file alternative.** An operator with no model gateway — Stage 4a's
GKE run, `LEGION_E2E_MODEL_ROUTE=key-file` — uses [`pod-key-file.yml`](pod-key-file.yml) and
[`models-key-file.yml`](models-key-file.yml) instead: `provider_keys` (`runtime.kubernetes.
provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY, OPENAI_API_KEY: OPENAI_API_KEY}`) maps
Anthropic's and OpenAI's keys straight into the agent's environment as providers-Secret keys, so
there is no gateway token to audience and `pod-key-file.yml` carries no
`operator-token` volume. Everything else — the ConfigMap mount, the ServiceAccount, the Foundry
override — is unchanged from `pod.yml`. Stage 4a's key-file run gives its pods `ANTHROPIC_API_KEY`
and no OpenAI key, so its copies of `models-key-file.yml` and `overlay.yml` take the
[one-provider override](#one-provider).

## What an operator supplies

- **A ConfigMap** with two keys, named where `pod.yml` names it (`legion-operator-route`):
  `models.yml`, an Oh My Pi provider file, and `overlay.yml`, an Oh My Pi settings overlay.
- **A mount path for each.** `models.yml` goes where the worker image's Oh My Pi profile reads it,
  `/home/legion/.omp/profiles/legion/agent/models.yml`. `overlay.yml` goes anywhere the operator
  chooses, and `pod.env`'s `PI_CONFIG_FILES` names that path.
- **The credential each provider's key command reads, as a mounted file.** `models.yml`'s `apiKey`
  is a command (`!cat <path>`), and `pod.yml` mounts the directory holding it at
  `/var/run/operator`.
- **Each model endpoint's base URL**, which the operator puts in place of `models.yml`'s
  placeholders in their own copy, so the repository holds no endpoint: the gateway's Anthropic
  endpoint for `${MODEL_BASE_URL}`, and its OpenAI Responses endpoint, `/v1` included, for
  `${OPENAI_MODEL_BASE_URL}` (Oh My Pi calls `<base URL>/responses`).
- **The audience its model endpoint accepts on the pod's projected ServiceAccount token**, which the
  operator puts in place of `pod.yml`'s `${MODEL_TOKEN_AUDIENCE}` placeholder when copying `pod.yml`
  into `legion.yaml`, so the repository holds no audience either.
- **The ServiceAccount the pods run as**, which the operator puts in place of `pod.yml`'s
  `${POD_SERVICE_ACCOUNT}` placeholder in the same copy, so the repository holds no account either.

Every mount in `pod.yml` is read-only: `read_only` defaults to true, and none of them sets it false.
A mount added later goes beside these paths, never beneath one: the container runtime must create
a nested mount's mountpoint inside the read-only mount above it, and runc refuses with a read-only
filesystem error.

## Standing it up

Copy `models.yml` and `overlay.yml` into a directory of the operator's own (for example
`~/.local/state/legion-model-config`), put each model endpoint's base URL in place of
`${MODEL_BASE_URL}` and `${OPENAI_MODEL_BASE_URL}` in that copy of `models.yml`, and write both
into the ConfigMap, `legion-operator-route` in namespace `legion`:

```bash
deploy/kubernetes/operator-route/apply.sh --context <kube context> <directory>
```

`--context` is required, and the output names the cluster it wrote to. `apply.sh` refuses a
`models.yml` still holding either placeholder. Then put `pod.yml` under `runtime.kubernetes.pod` in
the deployment's `legion.yaml`, with the gateway's audience in place of `${MODEL_TOKEN_AUDIENCE}`
and the ServiceAccount the pods run as in place of `${POD_SERVICE_ACCOUNT}`, and run
`legion config check --config <file>`, which applies the daemon's own collision checks and
refuses a token audience or a ServiceAccount still holding its placeholder. Every deployment whose
pods mount `legion-operator-route` in that namespace reads the same copy.

## Changing a role's model

The two files in that directory are the operator's, and `apply.sh` writes the ConfigMap from them.
To change the model of one of Oh My Pi's model roles (`default`, `review`, `smol` and the rest), edit
its line under `modelRoles` in `overlay.yml` and run the same `apply.sh` command. Nothing in this
repository changes. Pods started after that read the new file.
A running pod keeps the files it started with until it restarts, because `pod.yml` mounts both by
`subPath`, which the kubelet never refreshes.
Those lines are Oh My Pi's model roles, not Legion's: every session of Legion's own roles runs on
`modelRoles.default`, and `review` is the model of the `@review` subagents, so no line of
`overlay.yml` moves one Legion role alone. To give one Legion role a model of its own (the reviewer
on another model family than the implementer, say), name under that role in `role_config_files` an
overlay that sets its own `modelRoles.default`: that role's `PI_CONFIG_FILES` names it after the
operator's overlays, so its `default` outranks theirs for that role alone. The file must be in an
operator mount, and an issue pod made before that mount has drifted: a role's overlays are drift
that drains, so the pod opens no update round for it and no launch replaces it, its roles keep
running in it on the overlays it holds, and the role stays on its old model until the pod's idle
release, when the issue's next pod mounts the file; the controller's pod alone is replaced for it,
at the restart where the controller runs and otherwise at its next launch (`docs/kubernetes/operator-configuration.md`,
`role_config_files` and "Rolling it out").
A role an issue's plan defines names its model in its `plan_role` block, from the models `models` lists (`docs/deployment.md`, "Roles beyond Legion's own").
Where the deployment's `plan_guidance` file names the models that its recent issues' reviewer and
implementer ran on, measure them again once issues have run on a role's new model, and write that
sentence again: Legion reads no model from that file.

`modelRoles.default` is the model of every role's session that names no model of its own, a resumed
session included: such a launch names `--model @default`, Oh My Pi's own name for that role, so the
role takes the model this file gives it now rather than the one its session saved when it started.
A role an issue's plan defines with a `model` starts on that model instead (`--model <model>`).
A settings set without that key is not refused anywhere: Oh My Pi reads `@default` as its own
built-in chat role and the session starts, silently, on a model that is no model of this
directory's and reachable from no pod.

A bump of `.omp-pin` moves each `modelRoles` line in `overlay.yml` to the newest model of the same
series (a newer Opus for an Opus, a newer GPT Sol for a GPT Sol) that the new pin catalogues
(`omp models anthropic` and `omp models openai` on the new build) and the model route serves,
never to another series or vendor. It also adds that model to `enabledModels` and to `models.yml`
and `models-key-file.yml`. A gateway serves only the ids it was set up for and answers any other
with 404, so on the gateway route run one `omp -p --model @<role> "Reply ok."` turn through the new
`models.yml` for each new model id before applying.
Run that turn at `--thinking off` too: for a turn with thinking off, the pinned Oh My Pi asks
`claude-sonnet-5-6` for `between_tools` thinking, which the model refuses with a 400, so its entry
in both model files sets `compat.supportsBetweenToolsThinking: false`.
An older model can leave all three once no role, no plan and no fallback chain names it.
A resumed session does not need it, since each launch names its model with `--model`.
The pinned Oh My Pi restores a session's saved model only for a launch that names none
(`docs/kubernetes/selecting-the-store.md`).

`apply.sh` writes with a server-side apply under its own field manager,
`legion-operator-route-apply`, and forces conflicts. When another tool wrote the ConfigMap before
(an earlier client-side apply, or an infrastructure tool's server-side apply), the script takes the
two data keys over from it instead of failing, and leaves that tool's labels and annotations as they
are. Before it applies, it names on stderr each other field manager that holds a data key, kubectl's
client-side apply (an earlier run of the script) aside. A tool that still declares the ConfigMap
acts at its own next apply: an apply that forces conflicts writes the tool's copy back, and one that
does not fails on any key whose value differs and leaves the operator's copy in place. Either way,
stop the tool declaring the ConfigMap before the operator's directory takes over.

The ConfigMap carries no `legion.dev/project` label. A live harness run creates its own copy under a
run-scoped name and deletes only objects labelled with its own run's project, so it never touches
this one.

## Which model reads another's work

The example runs the roles that write on Claude and the cross-check roles on GPT. `default`,
`plan` and `deep` (the deep-worker agent) name `anthropic/claude-fable-5-1`; `review` and `oracle`
name `openai/gpt-6.2-sol`. The agents that read a plan, a spec, a design or a change run on
those two: plan-reviewer, fresh-reader, goal-red-team, goal-council and the thermonuclear reviewers on `@review`,
and spec-reviewer and design-outsider on `@oracle`.
So the work is read on another vendor's model than the one that wrote it.
This is the example's default, not a rule:
Legion refuses no review by the writer's vendor.

### One provider

An installation whose one provider is Anthropic runs as well. The steps below keep the roles that
write on Claude and remove OpenAI, so they do not fit an installation whose one provider is OpenAI.
In the operator's own copies:

- set `review` and `oracle` under `modelRoles` in `overlay.yml` to models of that provider (on
  Anthropic, for example, `anthropic/claude-opus-5:high`), take `openai/gpt-6.2-sol` out of
  `enabledModels`, and add `openai` to `disabledProviders`, so no session reaches OpenAI;
- remove the `openai` provider from `models.yml` (or `models-key-file.yml`), so `apply.sh` has no
  `${OPENAI_MODEL_BASE_URL}` to refuse; on the key-file route, leave `OPENAI_API_KEY` out of
  `provider_keys`.

The daemon's image probe then holds `review` and `oracle` to that provider's models, each with a key
that works, as it holds every role the task agents name.

## Signing in as the Legion machine user

A gateway that admits Cognito user tokens takes a token from `legion model-token`, which the worker
image carries at `/opt/legion/bin/legion`. Oh My Pi runs it as the model `apiKey` and runs it
again after a 401. It signs in with Cognito's custom authentication (`InitiateAuth` with
`CUSTOM_AUTH`, then `RespondToAuthChallenge`), answering the challenge with the pod's projected
service-account token, and prints the access token. It signs in on every run and keeps no token,
which suits Oh My Pi: Oh My Pi holds the token for the life of its process, so the run after a 401
brings a token never used, the one a gateway that refuses a spent token accepts. It never keeps or
uses the refresh or ID token Cognito also returns. A refused sign-in exits 1 with Cognito's error
code on stderr, never the endpoint's own text, and prints no token. It reaches Cognito directly and
trusts only the image's certificate store: Oh My Pi runs it with the workspace's `.env` in its
environment, so no `HTTPS_PROXY`, `SSL_CERT_FILE` or `SSL_CERT_DIR` steers it.

The daemon's image probe runs the command too, so every probe performs a real sign-in.

Every value is the operator's, passed as flags in their own `models.yml`:

```yaml
    apiKey: "!/opt/legion/bin/legion model-token --region <pool region> --client-id <app client id> --username <machine user> --service-account-token-file /var/run/operator/token"
```

The service-account token is the projected token `pod.yml` already mounts at
`/var/run/operator/token`, with the operator's dedicated sign-in audience in place of
`${MODEL_TOKEN_AUDIENCE}`; `legion config check` refuses that placeholder unfilled, and the
pods' `${POD_SERVICE_ACCOUNT}` the same way. Set each provider's `apiKey`, and anthropic's
`X-Api-Key`, to the same command.

## How the pieces compose

`runtime.kubernetes.pod` delivers **files and variables**; `provider_keys` delivers **variables from
a Secret**, and they meet nowhere:

- The route's credential is a **file**, which each provider's key command in `models.yml` reads. It
  needs no `provider_keys` entry, and using one would put the key in the agent's environment for no
  gain.
- `provider_keys` names variables Oh My Pi or the extension reads that must come from the providers
  Secret. The shim exports each into the Oh My Pi child's environment only, after the pod's own
  variables, so a `provider_keys` name that collides with one of `pod.env` is refused at config load.
- `pod.env`'s `PI_CONFIG_FILES` names the operator's overlay. The role's own files and its
  experiment or memory overlays follow it and take precedence. For each Oh My Pi issue role,
  including a launch in a kept pod, the launcher stages the worker overlay with the generation's
  files and lists it last. That overlay sets `bash.autoBackground.enabled` and
  `eval.autoBackground.enabled` to `true`. Every overlay outranks the repository's `.omp/config.yml`.
