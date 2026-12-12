# Hook inventory

`intake-hooks` reads every page of each requested repository's and organization's GitHub hooks.
It keeps hooks whose `config.url` exactly matches `-relay` or `-receiver`.
The operator's summary (kind, owner, webhook id) goes to stderr; stdout is one JSON hook list that `internal/intake/hooks.Parse` and `Load` read.
Nothing is printed until all reads succeed.
A refused read exits nonzero, names the permission from GitHub's `X-Accepted-Github-Permissions` header when present, and writes no hook list.

## Operator read

The command's usage:

```text
intake-hooks [-api URL] [-token-env NAME] -repo owner/name ... -org owner ... -relay URL -receiver URL
```

Run it from `packages/envoy` with a token the operator has already put in `GITHUB_TOKEN`:

```sh
go run -p 1 ./cmd/intake-hooks \
  -repo example/first -repo example/second -org example \
  -relay https://relay.example.invalid/webhook/github \
  -receiver https://receiver.example.invalid/webhook/github > hooks.json
```

Repeat `-repo owner/name` and `-org owner` for every scope to inventory.
At least one scope and one delivery URL are required.
`-api` defaults to `https://api.github.com`; `-token-env NAME` reads another token environment variable.
The command never takes a token on its command line or prints it.
It follows only links and redirects on the configured API origin.
Each HTTP request has a 30-second timeout.
A refused request stops the read without retrying it.

A token-valued or proxied hook-read profile can lend that variable for one run:

```sh
agent-secrets "${HOOK_READ_PROFILE}=GITHUB_TOKEN" \
  --target "$OWNER" --reason 'Read hooks before changing webhook intake' -- \
  go run -p 1 ./cmd/intake-hooks \
    -repo "$OWNER/$REPOSITORY" -org "$OWNER" \
    -relay "$RELAY_URL" -receiver "$RECEIVER_URL" > hooks.json
```

The operator supplies the profile name and scopes; this example requests no particular deployed profile.
The HTTP transport uses the run's proxy and TLS certificate environment.
For a profile that releases an installations JSON object instead of a token or proxy placeholder, extract the selected account's token inside the run before invoking the command, as `agent-secrets --help` describes.
The reads need `repository_hooks=read` for repositories and `organization_hooks=read` for organizations.
A token that cannot read every requested list cannot produce a complete inventory.
Keep the output in the deployment's configuration, not in this public repository: it may name private repositories.

Repository and organization entries have no `app_id` and an empty `profile`.
The command does not discover App webhooks or invent their configuration.
The installation supplies its App's webhook id, App id and Cipher profile entry separately.
The processor currently refuses repository and organization entries because only App hooks have a sweep.
Before applying the deployment, each discovered repository or organization hook needs a sweep and scoped profile, or removal as the deployment procedure directs.

## Format

Standard output is one JSON object, indented by two spaces, in the hook list's format that the processor reads (`cmd/intake-processor/README.md`, "The hook list"):

```json
{
  "hooks": [
    {
      "kind": "repository",
      "owner": "octocat/Hello-World",
      "id": "12345678",
      "profile": ""
    },
    {
      "kind": "organization",
      "owner": "octocat",
      "id": "1",
      "profile": ""
    }
  ]
}
```

Each entry names its `kind` (`repository` or `organization`), its `owner` (the repository's `<owner>/<name>` or the organization's login) and GitHub's webhook `id`.
Standard error holds one line for each entry, its kind, owner and webhook id separated by tabs.
The list the deployment applies adds the App's entry by hand: `kind` `app`, the App's slug as `owner`, its webhook id, `app_id`, the Cipher `profile` entry that sweeps it and the App's required, nonempty `installations` map from account logins to positive `int64` installation ids (1 through 9223372036854775807).
`legion-envoy` is one deployment's App profile entry, an example and no default: each installation names its own.

## Local fake GitHub

From `packages/envoy`, start the fake:

```sh
go run -p 1 ./cmd/intake-hooks/testdata/fakegithub -addr 127.0.0.1:8080
```

In another terminal, run:

```sh
go run -p 1 ./cmd/intake-hooks -api http://127.0.0.1:8080 \
  -repo octocat/Hello-World -repo octocat/Spoon-Knife -org octocat \
  -receiver https://receiver.example.invalid/webhook/github \
  -relay https://relay.example.invalid/webhook/github
```

The fake shares `internal/hookstest`'s handler with the command's `httptest` tests.
It reads the unchanged reference bodies and captured refusal under `testdata`.
Hello-World serves `repos-hooks-2.json` first and `repos-hooks-1.json` second, with the fake's own `Link` headers.
The reversed order puts the receiver hook on page 2, so a first-page-only reader loses it.
Spoon-Knife returns an empty list, and octocat's organization list is its one reference page addressed to the relay.
The two matching hooks are repository `octocat/Hello-World` id `12345678` and organization `octocat` id `1`.
The hook addressed to `https://example.com/webhook` is omitted.

Restart the fake with `-refuse octocat/Spoon-Knife` and repeat the inventory command.
It serves the captured repository 403 after the command has read Hello-World's matching hook.
The command must still print no JSON or hook summary and must report `repository_hooks=read`.
The fake stays under `testdata`, outside `go list ./...` and the native CI leg map.
