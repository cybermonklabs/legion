# A CI job's result, and its read

These calls, `dispatch result --project`, and `dispatch results` with `--project` or `--issue`,
are part of the `dispatch` command, which the package's [README](../README.md)
("The `dispatch` command") describes.
The Go test jobs of `ci.yaml` report through `.github/actions/dispatch-results`, which makes `dispatch result --project` for each check that names the job ("A job's own GitHub Actions token", below).
The action's README lists the jobs with no results step.

`dispatch result --project <KEY> --check <id> --verdict pass|fail|could_not_run --commit <sha>`
is a CI job's record of its result of a check of the spec files, and the one call that is no
session's (`jobResultCommand` in `dispatch-commands/job-result.ts`). It reads no `DISPATCH_HOST`, no envoy.json
and no session state, and it asks no AskGate and no listener. A refusal is written to a session's
ledger only where the environment names a session id, as every refusal of the command is.
Dispatch is `DISPATCH_URL`, and the credential is the value of `DISPATCH_RESULTS_TOKEN` alone
(`ownIdentityDispatch` in `dispatch-config.ts`, `resultsCredential` in `results-credential.ts`),
the write's one `Authorization` header. A value that reads as a JWT (three base64url parts, whose
first two decode to JSON objects, the second holding an `iss`) is the job's own GitHub Actions
OIDC token, which `.github/actions/dispatch-results` asks GitHub for: it goes out as
`Bearer <token>`, with no proof, and Dispatch's results route verifies it and decides alone who
issued it, so the command needs to know no issuer. Any other value is the proxy placeholder of a
result grant, which `agent-secrets result-grant -- …` gives the command after it exchanges the
run's token at the secrets broker, beside the airlock proxy's settings: it goes out as
`DPoP <placeholder>`, with no proof of its own, and the airlock proxy puts the run's results token
and a proof of its own key in its place. The broker's placeholder is never a JWT. The command
reads no other bearer and no broker variable, so it trades nothing,
`AGENT_SECRETS_MACHINE_IDENTITY` included, and no line it prints quotes the token. With no value
it sends nothing and exits 2, naming both. The body is `{commit, check, verdict, observed}` and
nothing else, and the write sends that one `POST` and nothing else to Dispatch's host. A result
keeps 2000
characters of `observed` (`SPEC_CHECK_OBSERVED_MAX`), so the command sends at most that: a
longer text goes as its first 500 characters (`SPEC_CHECK_OBSERVED_START`), a line that says the
middle was cut (`SPEC_CHECK_OBSERVED_CUT_NOTE`) and its last characters
(`SPEC_CHECK_OBSERVED_END`), since a test's output names the test at its start and says why it
failed at its end, and a test log of any size still writes its result.
A NUL, which Dispatch cannot store, goes as U+FFFD.
The command refuses a file that is not UTF-8 before it sends the write.
It prints the stored result as JSON and exits 0.
A write that landed with its answer lost prints
`{"landed_without_answer":"<code>"}` and exits 0: the result is stored, and that includes a 201
that names the request's key back, as Dispatch's does, whose JSON is not a stored result
(`ANSWER_LOST`), and a `409 KEY_COMMITTED` that names it back. Dispatch's keyed layer names the
request's key back on every answer of a write route, so only such an answer is the job's stored
result. Each other 2xx, one that names another request's key back or names none, prints
`write_outcome_unknown`, whatever it holds: the command compares nothing of it with what the call
sent. So does a `409 KEY_COMMITTED` that does not name the key back, and a 2xx whose body is empty
or not JSON-typed, whatever key it names back, since every answer Dispatch writes is JSON. Such an
answer may be a proxy's page, a server that is not Dispatch, a proxy or a cache that answers one
write with another's, or a proxy that drops the header, so the result may be stored, and a second
run is safe. A 201 whose body breaks off, or is not the JSON its type says, is asked again under
the key within the write's bound, and one whose body the bound ends prints `write_outcome_unknown`.
[`write-answers.md`](write-answers.md) gives these rules for every write. No request of the command
follows a redirect: a redirect is a refusal of whatever answered. The line of a redirect from
Dispatch's place names the origin that the redirect points at, its scheme and host, never its path
or query, and the answer's body as one redacted line, and the command exits 1. A write that
reached Dispatch with no answer that says whether it stored the result (`writeOutcomeUnknown`)
prints `{"write_outcome_unknown":"<code>"}`, the code of its last failure such as `ECONNRESET` or
`HTTP_200`, and exits 1: the result may be stored, and a second run is safe, because Dispatch keeps
each result. The command refuses an empty `--project`, `--check` or `--commit` before any request,
with exit 2, and names the flag. An empty variable of the step gives such a value.

The airlock proxy can refuse the write itself, and then nothing reached Dispatch. Before any byte
of the write left the proxy, an outage (`outage`: a 408, a 429 or a 5xx) is asked again within
the write's bound, and every other status ends the write at once. The command prints such a
refusal as one JSON line, `{"airlock_refused":{"status":<status>,"code":<code>,"said":"<words>"}}`,
so a program reads its status and the airlock's own code and never its words;
`said` is the line a person reads. A tunnel it refuses at the CONNECT reaches the command as Bun's
`ERR_PROXY_TUNNEL`, whose message carries the status line and which keeps the answer's headers,
the `Cipher-Proxy-Code` among them (`code`, null at the CONNECT where the answer names none): a
407 for a grant that ended (`GRANT_NOT_LIVE`), or a proxy password that names none, ends the
write at once, and `said` is `AIRLOCK_TUNNEL_REFUSED: the airlock proxy refused the connection
(407 Proxy Authentication Required); nothing was sent to Dispatch`; an outage, such as a 503, is
a connection that never opened, asked again within the write's bound as a refused connection is,
and then printed the same way. An answer the proxy gives itself inside an open connection, before
any byte of the write left it, carries `Cipher-Proxy-Forwarded: false`: its line's `code` is its
`Cipher-Proxy-Code`, or `HTTP_<status>` where it names none, and its `said` is `<code>: <the
proxy's words>; nothing was stored`, the words quoted through the client's bounded excerpt, one
line with each piece of the
placeholder redacted; an outage of it (`503 GRANT_UNREADABLE`, `502 UPSTREAM_UNREACHABLE` for a
dial to Dispatch that failed) is asked again within the bound first, since nothing reached
Dispatch and the write is keyed, and any other status ends the write at once. Each exits 1, and
none is a `write_outcome_unknown`, but where an earlier attempt of the
same write may have reached Dispatch, which leaves its outcome unknown. An answer the proxy gives
itself after the
write may have reached Dispatch, a connection to Dispatch that broke after the write was sent
(`502 UPSTREAM_UNREACHABLE`) or a grant that ended while Dispatch held the call (`407
GRANT_NOT_LIVE`), carries `Cipher-Proxy-Forwarded: unknown` and its `Cipher-Proxy-Code`: the
write may be stored, so it is asked again under its key within the bound, and ends
`{"write_outcome_unknown":"<code>"}` when no answer settles it. A call that Dispatch's check of
the run's token
(`429 BROKER_TOKEN_RATE_LIMITED`, `503 BROKER_UNAVAILABLE`, `tokenNotChecked`) turns away before
anything is stored is asked again after the answer's `Retry-After`, or a second.
Broker-proxied CI writes reach Dispatch from a broker pod's address, so concurrent jobs using
that proxy share the check's address bucket; jobs presenting their own GitHub Actions token
post directly. The whole call has one bound, 60 s from its start
(`SPEC_CHECK_RESULT_BOUND_MS` in `@legion/contracts`): one timeout, made where the call starts, is
the signal every await of it runs under (`ResultBound`). The write
client's deadline is that signal, its asks again under the key and the command's rounds start no
later than 7 s before its end, a reserve greater than the 5 s Dispatch's check of a token waits on
the broker, and a call turned away until then prints which turned it away with the last answer,
its code named, and exits 1, with no `write_outcome_unknown`: only an attempt that may have
reached a handler prints that line. An attempt the deadline ends before it is sent reached
nothing.

`dispatch results --project` prints its lines and `--json` by the same rule of a runner's
log as the command's own output. The
stored result names the run as its recorder and no person, so the job's log holds no person's
address. It prints Dispatch's refusal as `<CODE>: <message>` and exits 1, such as
`SPEC_FILES_REFUSED` with the first problem of spec files the graph logic refuses. A refusal of
its arguments, or of its environment, sends nothing and exits 2. `--observed`
text that opens with `-`, such as a test's `--- FAIL` line, goes as `--observed=<text>` or through
`--observed-file`. A GitHub runner reads workflow commands from the job's log, so each text the
command did not write (an argument, a variable, a file's name, an answer of the airlock proxy or of
Dispatch) prints by the rule of Go's `runnerlog.Printable` (`runner-log.ts`): each control
character, format character, line or paragraph separator as its escape, `\n` or `\u0085`, and
the `[` of every `##[` as `\x5b`, or as `\u005b` inside JSON, so no such text starts a line of its
own or names a workflow command. A refusal that starts with `::` has that first `:` written as
`\x3a`.
`dispatch results --project <KEY> --commit <sha> [--check <id>]` is a session's read of those
results and of the results Dispatch's own read of a CI-results run writes ("A run Dispatch reads",
below) alike, one line each, newest first, or the stored results array as JSON with `--json`. With
`--reads` (and no `--check`) it prints instead each read Dispatch recorded of a CI-results run of
the project at that commit, newest first: the run and its attempt, its workflow file and event,
the outcome, with a refusal's code and reason or a recorded read's count of results, and the time
of the read, or one line that says no read is recorded; with `--json` it prints the `run_reads`
array as JSON (or a one-line notice when an older Dispatch build answered no `run_reads`, in text
and with `--json` alike).
`dispatch results --issue <KEY>` escapes each line it prints (`escapeLineText` in
`dispatch-commands/check-results.ts`): each character `printable` escapes as `\n`, `\uXXXX` or
`\u{X…}`, and the `[` of every `##[` as `\x5b`. So a result's reading, a CI run's output among
them, is one line, its line breaks written as `\n`, and no line of it names a workflow command
or reads as a line of the command's own, such as another check's head line or an
`A pass stands:` line. A result whose `not_counted` says why it counts for nothing prints
`It counts for nothing: <reason>` under its reading. The `--json` forms of `dispatch results`
print by the rule in JSON's escapes (`printableJson`).

## A run Dispatch reads

This reader remains for repositories that use the older artifact-reporting workflow pair.
This repository no longer holds that pair: its Go test jobs report through `.github/actions/dispatch-results` instead.

Dispatch reads a CI-results run itself, with its own GitHub App, once the run completes: a push
run of the legacy caller `ci-results-push.yaml`, whose one job calls main's `ci-results.yaml`,
or a scheduled run of that reusable workflow at `main`, of a project's default repository.
It takes each job's test report from the run's
artifact `spec-report--<job id>--<attempt>`, a zip of the one file `report.jsonl`, the job's
`go test -json` output, kept 7 days. It hears of a run from GitHub's
`workflow_run` event, and its CI reconcile pass reads each such run that no event brought: one
created in the last 7 days at each pass, and at a process's first pass and once a day after one
created in the last 72 days, since GitHub lets a run be re-run up to 30 days after its creation,
an attempt can last up to 35 days, and the re-run's report is kept 7. It reads the spec files at
the run's commit, takes the checks whose `test.job` is a job of the run, and gives each check the
outcome of its test in that job's report, as `cmd/ci-report` plans a job's `dispatch result`
calls from its report (`PlanReports` in `packages/envoy/internal/dispatch/specreport`): a check
whose test the report does not hold, holds as skipped, or holds twice gets no result. It writes
every result of an attempt at once, or records why it refused the run and writes none, and a
second read of that attempt writes nothing.
`dispatch results --project` reads these results as it reads a job's own, and each names
Dispatch's read as its recorder (below). `packages/envoy/cmd/dispatch/README.md` ("CI reconcile")
describes the read. `delivery.CIResults.Read` (`packages/envoy/internal/dispatch/delivery/ci_results.go`)
gives each condition of the read and the code it refuses a run with, and the description of
`GET /api/v1/projects/{key}/results` in the
[HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) gives
what Dispatch answers of each read it recorded.

## A job's own GitHub Actions token

`.github/actions/dispatch-results`, a step at the end of a job, just before its ci-ok report
step, asks GitHub for the job's own OIDC token, for the audience Dispatch's results route takes
(Dispatch's resolved canonical URL or a `DISPATCH_SERVED_ORIGINS` entry, never a
`DISPATCH_FORMER_ORIGINS` entry), and gives it to each
`dispatch result --project` that `cmd/ci-report` runs as `DISPATCH_RESULTS_TOKEN`. The command
presents it as `Bearer <token>`, and Dispatch's results route takes it for a `pull_request`, a
`merge_group` or a `schedule` run of `ci.yaml`, or a `pull_request_review` run of
`large-pr-lanes.yaml`, a caller of `ci.yaml` at a pull request's approval, which this repository no
longer has: it holds the result to the token's check run, its `head_sha` the result's commit, and
to the checks whose job that check run's name maps to.
A failed Tailscale join prints a notice and still runs the reporter against the configured URL.
The action's own description says what it reads and when it joins no network and writes nothing.

## The Go producer and the broker's grant

A CI job writes a check from the spec files at its commit with:

```sh
agent-secrets result-grant -- dispatch result --project ACME \
  --check BUNDLE-c1 --verdict pass --commit "$GITHUB_SHA" \
  --observed 'the command or evidence the job actually ran'
```

The Go producer reads the job's signed GitHub identity and trades it at the broker's token endpoint for a proxy placeholder (`requested_token_type=urn:envoy:params:oauth:token-type:proxy-placeholder`, the one placeholder type a person's approve trade asks for too). The broker answers a result entry's run a placeholder and a result grant, which it keeps in its database, and never an access token: the same run asking for an access token is refused, and no other identity is granted a result grant. The child receives `DISPATCH_RESULTS_TOKEN`, the placeholder, and the normal proxy and certificate settings. It receives neither a Dispatch access token nor a DPoP private key.

The airlock proxy carries a write to the configured Dispatch host only when the write's one `Authorization` header is `DPoP <placeholder>` and the rule's allow list names its method and path; it refuses a write with no placeholder, with the placeholder under another scheme or beside a second `Authorization` header (`403 NO_PLACEHOLDER`), and a write that asks to upgrade (`403 PROTOCOL_SWITCH_REFUSED`), before it dials anything. A result grant's placeholder, as every minted grant's, carries that one write and nothing else: as the proxy password it opens no tunnel and no plain-HTTP forward to any other host, or to the bound host on another port (`403 MINTED_GRANT_HOST_ONLY`, before it resolves or dials anything), so a command under `agent-secrets result-grant` reaches Dispatch's host alone through the proxy. For a write it carries, the broker pod that serves it mints the run's results token for the grant, bound to that pod's own DPoP key, which the pod makes at start, holds in memory and logs by thumbprint alone (`broker: the proxy's DPoP key`). The proxy puts the token in place of the placeholder, replaces any `DPoP` header the command sent with a proof of the pod's key for Dispatch's public origin (`https://` and the bound host) and the write's path, whatever address it sends the write to, and drops the `Forwarded`, `X-Forwarded-For`, `X-Forwarded-Host`, `X-Forwarded-Proto`, `X-Real-IP` and `Via` headers the command sent. An answer the proxy gives itself names its `Cipher-Proxy-Code` and says `Cipher-Proxy-Forwarded: false` when no byte of the write had left it, and `Cipher-Proxy-Forwarded: unknown` when the write may have reached Dispatch first; an answer it carried from Dispatch says `Cipher-Proxy-Forwarded: true` and carries no `Cipher-Proxy-Code`. Its line for the write names the grant and the job's `ci_check_run_id`. A refused, expired or lost grant does not fall back to ordinary secret release or another identity. A grant lives in the broker's database, so any broker pod serves it and a pod's end ends none, and lasts fifteen minutes, or the broker's access-token lifetime when that is shorter; the token ends with it, and a write after its end is refused `407 GRANT_NOT_LIVE` at the proxy.

## Job and broker configuration

The job needs `id-token: write` and the GitHub runner's `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`. Configure:

- `AGENT_SECRETS_URL`: the broker's base URL.
- `AGENT_SECRETS_MACHINE_IDENTITY=github-actions`.
- `AGENT_SECRETS_MACHINE_AUDIENCE`: the audience the broker requires for this workflow.
- `DISPATCH_URL`: the Dispatch HTTPS origin.

A job whose runner writes its signed identity to a file can instead set `AGENT_SECRETS_MACHINE_TOKEN_FILE`. The Go identity source rereads it; no TypeScript metadata client trades this identity. Do not put a bearer, signing key or session login in the command's arguments. A personal `DISPATCH_TOKEN` is not a results credential and cannot replace the placeholder.

The job must be written in the workflow the broker's result entry names, at the repository's default branch. The entry is `<repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person>` in `BROKER_EXCHANGE_RESULT_WORKFLOWS`, its workflow ref the default branch's, such as `refs/heads/main`, and the broker takes a run only where the job's `job_workflow_ref` is exactly that workflow at that ref and the run's `ref` matches the pattern. The workflow on the pushed branch calls it as a reusable workflow (the called file declares `on: workflow_call`):

```yaml
jobs:
  results:
    permissions:
      id-token: write
    uses: <owner>/<name>/.github/workflows/ci-results.yaml@main
```

A job written in the branch's own copy of that workflow, or in the copy at any other ref, is refused `invalid_request`, since a push to that ref changes it. The caller's `inputs` and `secrets` are the branch's to choose, so the called workflow takes none that decides what it records.

The broker needs its result-workflow entry, the existing airlock proxy and certificate configuration, and a profile in its profiles file (`BROKER_PROFILES_FILE`) whose proxy block binds the actual Dispatch host and allows the results write:

```json
{
  "profiles": [
    {"name": "DISPATCH_RESULTS_TOKEN",
     "proxy": {"kind": "dpop", "hosts": ["dispatch.example.com"], "headers": ["Authorization"],
               "allow": [{"method": "POST", "pathPrefix": "/api/v1/projects/"},
                         {"method": "POST", "pathPrefix": "/api/v1/issues/"}]}}
  ]
}
```

The profile is a name and a proxy block and nothing else: the broker refuses a profiles file whose profile of kind `dpop` sets a `source`, `tier`, `requesters`, `maxGrant`, `github` or `google`.
The allow list names a `POST` under `/api/v1/projects/` and one under `/api/v1/issues/`, as the local stack's profile (`test/ci-results-stack.ts`) and the broker's tests do.
Dispatch's results list names `POST /api/v1/projects/{key}/results` and admits its `/api/v2` successor `POST /api/v2/projects/{key}/spec-check-results` from that one declaration (`applyResultsPolicy`, `results_policy.go`).
The proxy allow list above names no `/api/v2` path, so a deployment must add that path before a job's write can reach it (dispatch://INFRA-4076).
A proxy prefix also matches other routes such as `POST /api/v1/projects/{key}/artifacts`.
Dispatch refuses a results token `403 RESULTS_ONLY_TOKEN` outside the results list and caller-introspection routes, currently `GET /api/v2/openapi`.
The proxy allow list bounds where the placeholder goes; Dispatch decides which of those requests the token may make.

The proxy block carries the placeholder only in `Authorization`, and the proxy sends only the requests its allow list names. Every broker with a profiles file checks the profile at start, whether or not it has result-workflow entries, since every broker with an airlock port serves every minted grant of its database: its proxy block is of kind `dpop`, and, as every `dpop` block, it binds one exact host (Dispatch's, with no `*.` name, since the run's token and a proof of the pod's key go to every host the block binds) that an entry of `BROKER_PROXY_PRIVATE_UPSTREAM` names, has a non-empty allow list none of whose entries names every path (the path prefix `""` or `/`), has `Authorization` as its one header, and no proxy block of another kind binds that host; each entry of `BROKER_PROXY_PRIVATE_UPSTREAM` names the host of a `dpop` block. A broker with a result-workflow entry and no such profile refuses to start too. `envoy-broker profiles check <file> --private-upstream '<host>=<url> ...' --cluster-ranges <CIDR prefixes>` runs the same check on the file, and the start's check of each destination's address, given the broker's values of `BROKER_PROXY_PRIVATE_UPSTREAM` and `BROKER_AIRLOCK_CLUSTER_RANGES`; a destination whose address the start refuses exits 2, as a value the setting does not take. A deployment's pull-request check of its profiles file passes both values as the deployment renders them for its broker: without `--cluster-ranges`, an address outside the private ranges, which only those ranges can admit, is reported as not judged rather than refused. Each result grant records the profile and the destination it was made under, and a broker of another profile or destination refuses the grant's writes, so the brokers that share one database need the same profile and the same destination. The profile does not grant a project or choose a run: the broker derives those from the verified GitHub identity and its result-workflow entry. A workflow authorized only for ordinary credentials cannot obtain a placeholder through this endpoint. Use HTTPS outside the isolated loopback test environment.

A failure to prove the job, trade its token or obtain the required scope runs no child command. The producer prints one safe diagnostic. A failure after the child sends its result follows the normal keyed-write rules: matching successful answers settle the call, a committed write with a lost answer is a landing, and an uncertain write must be read back before a new command uses another key.

## Stored statement and scope

`stored.attestation` is a bare, unsigned in-toto Statement v1 (`https://in-toto.io/Statement/v1`) with predicate type `https://github.com/cybermonklabs/legion/attestations/spec-check-result/v1` (`specresults.go` in `packages/envoy/internal/dispatch/specresults`). The statement is the immutable result row in a standard envelope, not a claim of cryptographic signing. A later DSSE envelope would have to sign exactly this stored statement.

Dispatch derives the subject SHA, project, workflow, job, check run and run attempt from what GitHub and the broker authenticated. A request cannot substitute another commit or job. The recorder is the authenticated workflow run and session, **not** the person named in the broker's configuration; that person did not run the job and is not attributed as its recorder. A result Dispatch wrote from its own read of a run (above) names that read as its recorder instead: the session `dispatch:ci-results-read`, the principal of the run's workflow, and `recorder.read`, the run's `repository`, its `run_id` and the `attempt` read, which no result of the command carries. Each accepted invocation appends a result. Retries of the same keyed write do not append it twice.

A broker's results token can call the results write of each version and caller-introspection routes, but it cannot read stored results.
A CI job's own GitHub Actions token is taken only by the `/api/v1` results write.
A normal session can read stored results on both versions (`GET /api/v1/projects/{key}/results` and `GET /api/v2/projects/{key}/spec-check-results`), but cannot write one.
The `/api/v2` write refuses a non-results credential `403 RESULTS_SCOPE_REQUIRED` before it reads the body.

## Real local verification

With a local Postgres server, run:

```sh
DISPATCH_TEST_DATABASE_URL=postgres://… bun packages/envoy-client/test/ci-results-stack.ts
```

The stack runs two real brokers on one database and the real Dispatch, built from this checkout, with a stand-in for GitHub. It claims no fixed host port and changes no host setting. As two pods of one deployment, the brokers sit behind one `dev-proxy-stands front` for their API ports and another for their proxy ports, and each new connection goes to the next broker in turn. Dispatch's public URL is `https://dispatch.ci-results.test`, a name no resolver answers, and each broker's private destination (`BROKER_PROXY_PRIVATE_UPSTREAM`) is Dispatch's own loopback port, which `BROKER_AIRLOCK_TEST_DIAL_ALLOW` lets the proxy dial. So a job's write reaches Dispatch through the proxy alone, and a write around it opens no connection. The stack seeds project ACME and one commit with the probe spec, prints the variables of one job of a push run and complete `agent-secrets result-grant -- …` commands, the controls among them (another commit, another job, a write around the proxy and a forged token), and runs until Ctrl-C.

`src/__tests__/ci-results.live.test.ts` runs the same stack with `LEGION_E2E_DISPATCH_STACK=1` and `DISPATCH_TEST_DATABASE_URL`, each CI job's command under `agent-secrets result-grant`. It asserts the stored statement and its run-only recorder, wrong-commit and wrong-job refusals, forged issuer and unlisted-ref refusals, a random access token refused as not active, session-token restrictions, results-only route restrictions, no person in the stored result or the command's output, refusals of spec files that the graph logic refuses, and an observed text of 1 MiB stored as its start and its end. Its rows A1 to A7 hold the airlock itself: a result stored with the placeholder alone in the job's environment and the results token bound to a broker's own key, with one proxy line for the write; a write around the proxy that cannot authenticate; two runs that cannot use each other's grant; a grant that ended refused at the proxy's CONNECT; another private address and an address in `BROKER_AIRLOCK_CLUSTER_RANGES` refused; one grant served by both brokers; and Dispatch seeing the broker's address and never the command's forwarding headers.

To exercise the forged-issuer case separately:

```sh
bun packages/envoy-client/test/ci-results-stack.ts --forge-only
```

It starts the stand-in's token endpoint alone and prints the variables a job reads it by. Each token it mints is signed by a key absent from the issuer's published key set, so a broker that verifies GitHub's tokens refuses it before the child writes anything.

## Real Actions result proof

`test/actions-result-proof.ts` runs a separately pinned candidate Dispatch server beside a genuine GitHub Actions job.
It reuses `startDispatchStack` for the process, loopback listener, migrations, fresh database and teardown.
It starts no broker and changes no production handler or authentication verifier.
The candidate must support the direct Actions result route and the bounded older-ancestor exception.
The driver can merge before that candidate.
Publish the driver on its public repository's default branch before a sandbox workflow consumes it.
The candidate may remain unmerged.

### Prerequisites and source pins

- Provide two clean source checkouts, one for the driver and one for the candidate.
  Pin each with its full 40-character commit.
  Run the script from the driver checkout that `--driver-checkout` names.
  The driver confirms both HEADs and working copies before it creates a database or starts a process.
  It builds the candidate's `packages/envoy/cmd/dispatch` into fresh scratch, never selects a prebuilt server, and confirms both source trees again.
  Supply Bun dependencies in the driver checkout and the Go version required by the candidate.
  Install dependencies before running this helper.

- Provide an **existing isolated test PostgreSQL server** through `DISPATCH_TEST_DATABASE_URL`.
  The account must create and force-drop databases.
  The helper creates a UUID-named database from `template1`.
  It does not start PostgreSQL.
  Never give it a production database or a session-store URL.

- Set `TMPDIR` to an absolute scratch directory outside both source checkouts.
  Candidate binaries, logs, client state and Go build/module caches stay beneath a fresh directory there.
  The receipt's parent directory must exist outside both checkouts.
  Its filename must not exist.

- Give genuine jobs only `contents: read`, `checks: read` and `id-token: write`.
  Pass the runner's `GITHUB_TOKEN` as an environment variable.
  Keep `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` available to the driver.
  After the candidate build, the helper requests a genuine token for the candidate's audience (Caller command, below).
  It never changes the candidate's GitHub issuer or verifier.
  Outbound HTTPS to GitHub's API and Actions issuer must work.
  The helper also requires the default public Go module proxy and checksum database, `proxy.golang.org` and `sum.golang.org`.
  The build environment holds none of the runner's Go settings: not `GOPROXY`, `GOSUMDB` or `GOFLAGS`, and, with `GOENV=off`, no `go env -w` file.
  It sets `GOTOOLCHAIN=local`, so the runner's `go` must be the version the candidate needs.
  GitHub and runner credentials stay out of the build environment.
  Each run builds with a fresh empty module cache, so its first build downloads the modules.

- Configure checked ancestor `A` as nonsecret committed configuration, not an extra manual workflow input.
  `A` must contain the actual `.dispatch/spec` fixture whose check names job `reconcile`.
  Merge that fixture before the manual workflows at descendant `B`.
  Pass `B` as `--sandbox-commit`.
  The standalone reporting job must run at `B`, not at an unrelated later head.
  The driver reads the committed fixture through GitHub, never from a dirty checkout or generated file.
  The candidate reads the workflow at the genuine token's `job_workflow_sha`.

The caller's three manual workflow inputs remain `driver_commit`, `candidate_commit` and `probe_context`.
This repository adds no sandbox workflow.
The sandbox's committed configuration supplies `A` and the fixture check id.
The merge that makes `B` also commits the sandbox's workflows, so the configuration cannot name `B`: the sandbox takes `B` from its first-parent history.
For a negative context, the sandbox reads the real negative branch's head at run time from the fetched ref.
The driver takes `B` as `--sandbox-commit` and that head as `--negative-commit`.
Create the negative branch separately from `B` with a distinct real commit.
Do not overwrite an existing ref.
Delete only that task-owned ref after its last proof run.

### Caller command

Run this command in the genuine job.
Each variable below is a path or a nonsecret value: a manual workflow input, the runner's repository, committed proof configuration, or a commit the sandbox reads from its history or a fetched ref.
`GITHUB_TOKEN` and the database URL are the credentials: set them in the job environment, not in command arguments.

```sh
bun "$DRIVER_CHECKOUT/packages/envoy-client/test/actions-result-proof.ts" \
  --driver-checkout "$DRIVER_CHECKOUT" --driver-commit "$DRIVER_COMMIT" \
  --candidate-checkout "$CANDIDATE_CHECKOUT" --candidate-commit "$CANDIDATE_COMMIT" \
  --repository "$GITHUB_REPOSITORY" \
  --sandbox-commit "$WORKFLOW_SURFACE_COMMIT" \
  --checked-ancestor "$FIXTURE_ANCESTOR_COMMIT" --check "$FIXTURE_CHECK_ID" \
  --probe-context "$PROBE_CONTEXT" --default-branch main \
  --receipt "$RECEIPT_DIRECTORY/$PROBE_CONTEXT.json"
```

The command passes no `--audience`.
The token's audience is then the candidate's canonical `DISPATCH_SERVER_URL`, its loopback `http://127.0.0.1:<port>`, and the helper sets no audience setting on the candidate.
A candidate that takes GitHub Actions tokens takes one minted for its `DISPATCH_SERVER_URL`.
An explicit `--audience`, which must not be empty, reaches the candidate as `DISPATCH_RESULTS_OIDC_AUDIENCE`, for a candidate that reads that setting.
When it is an `http` or `https` origin as Dispatch writes one, with no path, user, query or fragment, a lowercase scheme and host and no default port, the helper also passes it as `DISPATCH_SERVED_ORIGINS`, so a candidate that takes a token minted for a served address takes it too.
One trailing slash is trimmed from such an origin, in the token's audience and in both settings.
Its host must not be `127.0.0.1`, the host of `DISPATCH_SERVER_URL`, since Dispatch refuses to start with a served address on that host.

For `nonancestor`, `offdefault` and `checkrun-mismatch`, also pass:

```sh
  --negative-ref refs/heads/proof/negative --negative-commit "$NEGATIVE_COMMIT"
```

Use the actual task-owned branch instead of the neutral example `proof/negative`.
The helper reads that real ref and requires its head to equal the pin.
For `nonancestor`, that head is the submitted checked commit.
For `offdefault`, it is the actual job head.
For `checkrun-mismatch`, it replaces only the served check-run `head_sha`.
The original head must still equal the genuine token's reporting commit.
No fixture changes any token's branch, workflow, job or event.

The fixed contexts are:

| Context | Genuine manual job | Required response | Total rows after |
| --- | --- | --- | --- |
| `standalone` | `reconcile` in `formal-models-deep-jobs.yaml` on the default branch at `B`, reporting `A` | 201 | 1 |
| `nonancestor` | The same default-branch job, reporting the real negative ref's pinned head | 403 `COMMIT_NOT_THE_CHECK_RUNS` | 0 |
| `offdefault` | The deep workflow on the real negative ref | 403 `WORKFLOW_NOT_CI` | 0 |
| `reusable` | `formal-models-deep-called.yaml`, called by the deep workflow on the default branch | 403 `RUN_EVENT_REFUSED` | 0 |
| `other-workflow` | `formal-models-other-manual.yaml` on the default branch | 403 `RUN_EVENT_REFUSED` | 0 |
| `checkrun-mismatch` | The default-branch deep job, with only the controlled metadata head substitution | 403 `CHECK_RUN_NOT_THE_RUNS` | 0 |
| `forged-token` | The default-branch deep job, with genuine run claims signed by a local throwaway key | 401 `ACTIONS_TOKEN_INVALID` | 0 |

All workflow paths are under `.github/workflows/`.
The driver sends one result POST, with no outcome retry.
A transport error, malformed answer, missing input, 503, wrong code, wrong count or cleanup failure fails the probe.
There is no skip outcome.
Every request counts **all** `spec_check_results` rows before and after it, not one commit's list.
The initial count must be zero.
The standalone row must retain verdict `fail`, checked commit `A`, and the authenticated run id, attempt, check-run id and workflow separately.
The existing `dispatch results --project ... --json` client must read that exact result at `A` and no result at reporting commit `B`.

### Metadata, receipts and cleanup

The existing `startFakeGitHubActions` adapter has an API-only metadata mode.
In that mode it has no OIDC discovery, signing-key or runner-token endpoint.
Its token, file, default-branch and comparison fixture setters all refuse calls.
The driver forwards only read-only repository metadata to `https://api.github.com` with `GITHUB_TOKEN`.
Default branch, comparison orientation, check runs, trees, blobs and workflow contents therefore reflect the requested real history.
Its isolated App installation and installation-token answers are explicitly fixtures, not evidence of job identity.
Only `checkrun-mismatch` replaces metadata, and only the one check-run head.
Early refusals need not read the later files or comparisons.

The JSON receipt records:

- Immutable driver, candidate, sandbox, reporting, workflow, checked and configured-ancestor commits, plus the reporting run URL.
- Expected and actual HTTP status/code, with complete before/after result-row counts.
- Required claim-presence and equality booleans, never a decoded claim dump.
  `configured_ancestor_differs_from_reporting` checks only that the configured ancestor and reporting commits differ; it does not establish ancestry.
- Every metadata read actually served, its source and sanitized answer.
  File answers retain the actual object identity, decoded size and SHA-256 digest, not raw source.
  A head substitution retains its genuine original head and a `fixture_override` marker.
  Negative-ref input reads are separate from candidate metadata reads.
- Selected stored identity columns and the two existing-client read counts.
- The fixture marker `model_proof: false`, final stage and cleanup outcome.

The driver prints only a short JSON outcome.
It does not print bearer values, runner request credentials, keys, database URLs, environment dumps, child logs or unfiltered exceptions.
Upload only the requested receipt file, never scratch or an environment dump.
A failure before the output path and both checkouts are validated writes no receipt.
The helper stops Dispatch before dropping its database, stops the metadata adapter, and removes its exact scratch tree on success or failure.
Cleanup attempts every resource even when another cleanup fails.
`SIGINT` and `SIGTERM` cancel pending run-stage work and enter cleanup; the probe exits non-zero with its stage named.
The signal does not cancel cleanup.
A runner killed with `SIGKILL` cannot execute teardown, so use a disposable job and isolated PostgreSQL service.

For a local signature-refusal smoke, use the same command with `--probe-context forged-token --local-forged`.
This mode needs no runner OIDC credential or `GITHUB_TOKEN`.
It reads GitHub's genuine published signing-key id, constructs explicitly marked fixture run claims and signs them locally.
It still builds the pinned candidate, uses a fresh database, checks the exact 401/code/zero-row transition, and cleans up.
Its receipt has `claim_source: local-forged-fixture` and no genuine run URL.
It is not evidence of a genuine positive job.
`--help` prints the complete interface without starting anything.

These manual probes do not replace scheduled or ordinary-CI checks.
The candidate's own ordinary-CI and API tests must keep the scheduled other-workflow and reusable-job refusals with `WORKFLOW_NOT_CI`.
They must also keep the ordinary direct-Actions wrong-commit refusal `COMMIT_NOT_THE_CHECK_RUNS`.
The broker-path wrong-commit refusal remains `COMMIT_NOT_THE_RUNS`.
The ordinary CI ancestor-comparison fault control stays outside this manual helper.
