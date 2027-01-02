# The operator's model route

How a Legion agent reaches a model is the operator's choice. This directory is an example of it:
[`models.yml`](models.yml) and [`overlay.yml`](overlay.yml) are two Oh My Pi files, on the model
names every other agent uses.
`models.yml` routes two providers through the operator's model gateway, Anthropic and an
OpenAI-compatible endpoint, and `overlay.yml` runs the roles that write on Claude and the
cross-check roles on GPT.

**The key-file alternative.** An operator with no model gateway uses
[`models-key-file.yml`](models-key-file.yml) in place of `models.yml`: each provider's `apiKey`
prints the variable that `provider_keys` puts in the agent's environment
(`provider_keys: {ANTHROPIC_API_KEY: …, OPENAI_API_KEY: …}`), so there is no gateway token.
Under `runtime: tmux`, each value of `provider_keys` is a secretsd key or a `file:/abs/path` the
daemon reads once at boot. `runtime: actors` refuses `provider_keys`: an actor's model calls go to
the model gateway with its actor token.
The e2e proofs' [`lib/install-key-file-model-route.sh`](../../../scripts/e2e/docs/lib/install-key-file-model-route.md)
writes the same pattern.

## What an operator supplies

- **The two files**, in a directory of the operator's own.
- **The overlay's path in `PI_CONFIG_FILES`.** Under `runtime: tmux`, `runtime.tmux.pi_config_files`
  names it. Under `runtime: actors`, `runtime.actors.env` sets `PI_CONFIG_FILES` to a path inside
  the actor, which the actor's template provides.
- **The credential each provider's key command reads.** `models.yml`'s `apiKey` is a command
  (`!cat /var/run/operator/token`) that reads a token file.
- **Each model endpoint's base URL**, which the operator puts in place of `models.yml`'s
  placeholders in their own copy, so the repository holds no endpoint: the gateway's Anthropic
  endpoint for `${MODEL_BASE_URL}`, and its OpenAI Responses endpoint, `/v1` included, for
  `${OPENAI_MODEL_BASE_URL}` (Oh My Pi calls `<base URL>/responses`).

## Writing the ConfigMap

Copy `models.yml` and `overlay.yml` into a directory of the operator's own (for example
`~/.local/state/legion-model-config`), put each model endpoint's base URL in place of
`${MODEL_BASE_URL}` and `${OPENAI_MODEL_BASE_URL}` in that copy of `models.yml`, and write both
into the ConfigMap `legion-operator-route` in namespace `legion`:

```bash
deploy/kubernetes/operator-route/apply.sh --context <kube context> <directory>
```

`--context` is required, and the output names the cluster it wrote to. `apply.sh` refuses a
`models.yml` still holding either placeholder.

## Changing a role's model

The two files in that directory are the operator's.
To change the model of one of Oh My Pi's model roles (`default`, `review`, `smol` and the rest), edit
its line under `modelRoles` in `overlay.yml`. Nothing in this repository changes.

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

`--service-account-token-file` names a projected service-account token, with the operator's
dedicated sign-in audience, that answers the sign-in challenge. Set each provider's `apiKey`, and
anthropic's `X-Api-Key`, to the same command.

## How the pieces compose

- On the gateway route, each provider's key command in `models.yml` reads the credential file. On
  the key-file route, `provider_keys` supplies the provider keys.
- `PI_CONFIG_FILES` names the operator's overlay first. The role's own files (`role_config_files`)
  and its experiment or memory overlays follow it and take precedence. Every overlay outranks the
  repository's `.omp/config.yml`.
