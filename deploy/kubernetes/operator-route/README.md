# The operator's model route

Everything a Legion pod needs to reach a model is the operator's, delivered through
`runtime.kubernetes.pod` and `provider_keys`. This directory is an example of it:
[`pod.yml`](pod.yml) is the pieces an operator supplies, in the shape the daemon loads, and
[`models.yml`](models.yml) and [`overlay.yml`](overlay.yml) are the two files its ConfigMap holds,
on the model names every other agent uses. The Go live harnesses run on all three.
`models.yml` routes two providers through the operator's model gateway, Anthropic and an
OpenAI-compatible endpoint, and `overlay.yml` runs the roles that write on Claude and the
cross-check roles on GPT.

**The key-file alternative.** An operator with no model gateway — Stage 4a's
GKE run, `LEGION_E2E_MODEL_ROUTE=key-file` — uses [`pod-key-file.yml`](pod-key-file.yml) and
[`models-key-file.yml`](models-key-file.yml) instead: `provider_keys` (`runtime.kubernetes.
provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY, OPENAI_API_KEY: OPENAI_API_KEY}`) maps
Anthropic's and OpenAI's keys straight into the agent's environment as providers-Secret keys, so
there is no gateway token to audience and `pod-key-file.yml` carries no
`operator-token` volume. Everything else — the ConfigMap mount, the ServiceAccount, the Foundry
override — is unchanged from `pod.yml`.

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

A gateway serves only the ids it was set up for and answers any other with 404, so on the gateway
route run one `omp -p --model @<role> "Reply ok."` turn through the new `models.yml` for each new
model id before applying.
Run that turn at `--thinking off` too: for a turn with thinking off, the pinned Oh My Pi asks
`claude-sonnet-5-6` for `between_tools` thinking, which the model refuses with a 400, so its entry
in both model files sets `compat.supportsBetweenToolsThinking: false`.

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

## Signing in as the Legion machine user

A gateway that admits Cognito user tokens takes a token from `legion model-token`, which the worker
image carries at `/opt/legion/bin/legion`. Oh My Pi runs it as the model `apiKey` and runs it
again after a 401.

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

`runtime.kubernetes.pod` delivers files and environment variables.
`provider_keys` delivers environment variables from the providers Secret.

- On the gateway route, each provider's key command in `models.yml` reads the mounted credential
  file. On the key-file route, `provider_keys` supplies the provider keys.
- `provider_keys` names variables Oh My Pi or the extension reads that must come from the providers
  Secret. The shim exports each into the Oh My Pi child's environment only, after the pod's own
  variables, so a `provider_keys` name that collides with one of `pod.env` is refused at config load.
- `pod.env`'s `PI_CONFIG_FILES` names the operator's overlay. The role's own files and its
  experiment or memory overlays follow it and take precedence. For each Oh My Pi issue role,
  including a launch in a kept pod, the launcher stages the worker overlay with the generation's
  files and lists it last. That overlay sets `bash.autoBackground.enabled` and
  `eval.autoBackground.enabled` to `true`. Every overlay outranks the repository's `.omp/config.yml`.
