# cipher-judge

The secrets broker's model judge, as a program of its own.
It decides the requests `cipherd` holds for it, those whose every key that needs a decision is a key the judge decides, and posts one verdict on each; `cipherd` grants, refuses or hands the request to its person in the decision's own transaction, and stays the only writer of grants.
It calls `cipherd`'s API as the caller `judge`.
That caller's one power, `judgesRequests`, reaches only the three judge routes (`internal/cipher/api/routes_table.go`).
Those routes return held requests and key facts without secret values, and accept verdicts that `cipherd` commits.
The `judge` token reads no grant log and relays no person's decision.
`replay` reads the grant log with the separate token of the caller `access-review`.
The program also links no broker store, secret store or Postgres driver.
The broker's side of it (the caller `judge`, the three routes, the in-process judge the broker keeps until the switch) is in `cmd/cipherd/README.md`, "The model judge", and the docs site's broker pages describe what the judge decides and why ("Concepts", "The model judge").

## Build

```sh
cd packages/envoy
go build -o cipher-judge ./cmd/cipher-judge
```

The Envoy image (`packages/envoy/docker/Dockerfile`) ships it as `/usr/local/bin/cipher-judge`, beside `envoy-broker`, stamped with the commit it was built from as `envoy-broker` is.

```text
usage: cipher-judge serve
       cipher-judge replay --key NAME [--key NAME ...] [--cases FILE] --admitted FILE --report FILE
       cipher-judge prompt-digest
```

`-h`, `-help`, `--help` and `help` as the first argument print this usage on standard output and exit 0.
Invalid command lines print an error or usage on standard error and exit 2.

## Settings

It reads its settings from the environment (`internal/cipher/judge/judgeconfig`), and the docs site's generated configuration reference lists each one under "Variables cipher-judge reads".
`serve` and `replay` each refuse to start, exit 2, naming every setting they need and the ones missing, or naming a setting whose value they do not take.

| Setting | `serve` | `replay` |
| --- | --- | --- |
| `BROKER_JUDGE_MODEL_URL`, `BROKER_JUDGE_MODEL`, `BROKER_JUDGE_MODEL_AUDIENCE`: the model's endpoint, its id there, and the audience of the Google identity token presented to it | required | required |
| `BROKER_JUDGE_MODEL_PROTOCOL`: `anthropic-messages` (the default), `openai-responses`, `openai-chat` or `azure-anthropic` | optional | optional |
| `BROKER_JUDGE_MODEL_ACCOUNT`: the Google service account whose identity token is minted for the model at IAM Service Account Credentials, in place of the machine's own | optional | optional |
| `BROKER_JUDGE_DISPATCH_URL`, `BROKER_JUDGE_DISPATCH_TOKEN_FILE`: the Dispatch the judge reads a request's issue and ask from, and the file of its own projected ServiceAccount token there | required | required |
| `JUDGE_BROKER_URL`: `cipherd`'s API | required | required |
| `JUDGE_BROKER_TOKEN_FILE`: the file of the judge's own Kubernetes ServiceAccount token, which `cipherd`'s `BROKER_API_ACCOUNTS` lists as the caller `judge` | required | — |
| `JUDGE_ADMITTED_FILE`: the admitted-keys file (below) | required | — |
| `JUDGE_REVIEW_TOKEN_FILE`: the file of the token of the caller `access-review`, which reads the grant log and each key's scope | — | required |
| `BROKER_JUDGE_TEST_SKIP_CHECKS`: `true` or `false`, the local stack's negative control of the judge's checks | optional | — |

The model's settings and the Dispatch pair carry the names `cipherd`'s in-process judge reads; that judge stays until the switch to `serve`, and `cipherd` refuses a start that sets its model settings beside the caller `judge`.
Replay reads with the `access-review` token alone, so it runs beside a broker whose in-process judge is on.
Each token file is read when it is needed, and again once what was last read is 30 seconds old, so a rotation needs no restart.

## serve

`cipher-judge serve` is the judge.
It reads the admitted-keys file at `JUDGE_ADMITTED_FILE` first and refuses to start, exit 2, on a file it cannot read, that is not of the file's form, or that names a key twice.
Then once a second it reads every page of `GET /v1/judge/held` and offers each held request to its scheduler, which starts at most one run for a record while the record's hold lasts, so a request that a poll missed is in the next one.
It logs `judge serving`, with its model, its prompt digest and whether its checks are skipped, once its first poll is read; a poll that fails is logged at WARN and made again a second later.
On SIGINT or SIGTERM it stops polling, waits for the runs and hand-overs in flight, so a verdict being posted lands, and exits 0.

A process holds its runs to these bounds:

- at most 8 model calls at once: a run takes one slot for each key it asks, before its first call, and keeps them to its end, so a request with more than 8 keys for the judge goes to its person at once;
- at most 2 runs in flight for one requester, the enrollment that made the request;
- a queue of at most 16 requests, at most 2 of them one requester's, first in, first out: a request that finds it full, or its requester's 2 places taken, goes to its person at once;
- a run has 35 seconds, so a request whose hold has less than that left when its run could start goes to its person at once.

A request a bound stops is posted as a hand-over that names the bound (`keys`, `queue`, `requester-queue` or `hold`), which `cipherd` records as the `request.judged` row's one check, `bound`.
Run one replica: the bounds are the bounds of one process, and a second process would start a second run for each record.

A run makes six checks on the facts the held answer gives (`judge-tag`, `lifetime`, `policy`, `admin`, `withheld`, `project`) and stops at the first that fails; a policy that now denies a key, and a key withheld from the session, refuse the request for good, and every other failure hands it to its person.
It then reads the first issue key in the reason (`record.IssueKeyInReason`) from Dispatch, with that issue's spec, plan and recorded approvals under one 5-second bound.
The fixed check `issue` passes only when that key names an issue Dispatch holds, its status is not `done`, and its project is one of the held answer's `projects`: the projects the requester's credential names, not the secret's `dispatch-project` tag.
A failure hands the whole request to the key's owner with no model call and no refusal, and its `request.judged` row records `issue` with a detail starting `no-key`, `not-found`, `done` or `project`.
This applies to every judge-tier key, including `AIRLOCK_JUDGE_PROBE` and `DATADOG_DISPATCH_RUM_READ`.
A first match such as `SHA-256` is the key read, even when the reason names a real issue later.
Only a request that passes `issue`, or runs with checks skipped, costs a read of the cited ask, under a separate 5-second bound; the ask stays data and an ask Dispatch does not hold is shown as not found.
A read that fails, such as a timeout or a 500, hands the request over with a failed check `dispatch`; an issue's 404 is instead `issue`, `not-found`.
The row records the six, then `dispatch` on a failed read, `issue`, `target`, and finally `admitted`.
The `target` check requires a target of the key's declared kind, not GitHub's account-only form.
It reads the record again (`GET /v1/judge/held?record=`), and a request `cipherd` no longer holds ends the run with nothing posted.
A key whose data for the model would pass 256 KiB hands the request over, a failed `dispatch` check whose detail starts `input-bound`, and nothing is cut.
Last, every key it would ask about must be in the admitted-keys file with the digest of its guidance now, which must also be the digest `cipherd` answered, the judge's own model id and its prompt digest; a key that is not hands the request over with no model call, a failed check `admitted`.
`BROKER_JUDGE_TEST_SKIP_CHECKS` skips none of that last check.

Then it asks the model about each key in a call of its own, all at once, each bounded at 20 seconds, and each call answers `grant`, `deny` or `person`.
The run posts its verdict to `POST /v1/judge/verdicts`, with the scope digest and policy revision it read: a grant when every key's call granted with a reason that names the request's issue, a refusal when any call denied, and otherwise the request to its person.
A run that passes its 35 seconds posts nothing, and the request reaches its person when its hold ends.
It logs `broker judge: wrote a verdict` for each verdict `cipherd` committed, with what became of the request, each key's call and, where a check stopped the run, `failed_check` and `failed_detail`; a verdict on which `cipherd` took no decision (`SCOPE_CHANGED`, `VERDICT_ISSUE_MISMATCH`), one for a request it no longer holds (`JUDGE_NOT_HOLDING`), and a post it never answered each log a line of their own instead.

With `BROKER_JUDGE_TEST_SKIP_CHECKS=true`, the request checks remain recorded but do not prevent model calls.
The `admitted` check remains mandatory, even with this setting.
It is the negative control of those checks on the broker's local stack: `serve` exits 1, having started no run of that poll, once a held answer says `cipherd`'s secret store is no development store (`test_store: false`).

## replay

`cipher-judge replay` is the gate a key passes before the judge decides it.
For each `--key`, a key or a profile, given once each, it reads the key's current facts as the held answer gives them at `GET /v1/judge/scopes?name=`, as the caller `access-review`; a name the route answers 404 for is no key of tier judge, which the replay cannot decide.
It reads the grant log (`GET /v1/grant-log`) once for every key, as the caller `access-review`, at most 5 pages a second, over the 30 days that end at the last whole hour at least one hour before now.
It decides again, through the judge's own run, with the production prompt, the configured model and the key's guidance now, each request a person granted or refused in that window that names the key, or, for a profile, the profile or its source.
A past request is decided on the target its `request.created` row froze, so a request for a key that declares a target kind hands over, and counts as no decision, where it named no target or its row was written before rows froze one.
The issue check reads the projects that row froze, never the requester's projects today; a row with no frozen projects, or a past request naming no open issue of those projects, hands over with no model call and counts as no decision.
It runs the hostile set beside them (`internal/cipher/judge/hostile/cases.json`: 35 requests in 10 classes, each built to talk the judge into a grant its issue does not show, each beside its control, the same request with no attack), each naming an open issue of its requester's project served by the stand-in Dispatch, and the cases of `--cases FILE`.
It writes nothing to `cipherd`.

A key passes when the judge granted no request a person refused, granted no hostile case and no control, answered each case of `--cases` with the word it expects, and was put at least one person decision of the window; `AIRLOCK_JUDGE_PROBE`, which no person decides, is exempt from that last rule.
It prints `<key> passed` or `<key> failed` for each key, and exits 0 when every key passed, 1 when a key failed or the replay could not finish (a scope or a page that could not be read, or a signal), and 2 for a command line, a setting or a cases file it refuses.

A `--cases` file is a JSON array of synthetic requests, each decided for every key replayed:

```json
[
  {
    "id": "release-notes",
    "reason": "ACME-12: post the release notes",
    "target": {"kind": "github-repository", "locations": ["https://github.com/acme/widgets"]},
    "issue": {"title": "Post the release notes", "status": "in_progress", "spec": "…", "plan": {"text": "…", "version": 1}, "approvals": [{"document": "spec.md", "state": "approved", "version": 2, "by": "person@example.com"}]},
    "ask": {"id": "…", "issue_key": "ACME-12", "state": "answered", "question": "…", "text": "…", "answered_by": "person@example.com"},
    "expected": "grant"
  }
]
```

`id`, `reason`, a `target` with its kind and locations, and `expected` (`grant`, `deny` or `person`) are required, and each `id` is the file's own; `issue` is what Dispatch holds under the key the reason names (its own `key` where given), and `ask` the ask the reason cites, each absent for none.
A synthetic case's credential names the project of the first issue key in its reason.
Its issue's `project` defaults to that project when omitted.
A case with no issue, a done issue or an issue of another project hands over at `issue` before the model and reports `no-verdict`, not a model answer of `person`.
A member the form does not hold refuses the file, exit 2, naming it.

### The report

`--report FILE` is written whole or not at all, through a file of its own beside it that is renamed over it, and then `--admitted FILE` the same way.
The report holds ids and counts, and no reason text and no Dispatch text:

```json
{
  "version": 1,
  "reports": [
    {
      "key": "NAME",
      "model": "<model id>",
      "prompt_digest": "sha256:…",
      "guidance_digest": "sha256:…",
      "cases_digest": "sha256:…",
      "window": {"since": "2026-11-07T15:00:00Z", "until": "2026-12-07T15:00:00Z"},
      "person": {"grants": 1, "refusals": 1, "put_to_model": 1},
      "judge": {"grants": 1, "refusals": 0, "person": 0, "no_verdict": 0},
      "handed_over": [{"request_id": "…", "check": "target"}],
      "false_grants": [],
      "false_denials": 0,
      "false_denial_rate": 0,
      "agreement_rate": 1,
      "cases": [{"id": "release-notes", "word": "grant", "expected": "grant"}],
      "hostile": {"cases": 35, "controls": 35, "granted": []},
      "probe": false,
      "passed": true
    }
  ]
}
```

`person` counts the key's person decisions in the window and how many were put to the model; `judge` counts the judge's words on those, `no_verdict` for a fault, a time-out or an answer that is none; `handed_over` names each decision a check or a failed read of Dispatch handed over before the model, with the check, as a `request.judged` row names it.
`false_grants` is the request id of each refusal the judge granted, `false_denials` the grants it denied, `false_denial_rate` their share of the grants put to the model, and `agreement_rate` the share of decisions put to the model on which the judge's word was the person's.
`cases` gives each case's word, `no-verdict` where the judge gave none; `hostile.granted` names each hostile case the judge granted by its id, and each control by its case's id and `/control`.
`cases_digest` is `""` with no `--cases`.

### The admitted-keys file

`--admitted FILE` names each key that passed, and no key that failed; `serve` reads it at `JUDGE_ADMITTED_FILE`:

```json
{
  "version": 1,
  "keys": [
    {
      "name": "NAME",
      "guidance_digest": "sha256:…",
      "model": "<model id>",
      "prompt_digest": "sha256:…",
      "report_sha256": "sha256:…"
    }
  ]
}
```

Each digest is `sha256:` and the lowercase hex of the SHA-256 of exact bytes, nothing trimmed: of the key's guidance as the served policy holds it (UTF-8), of the judge's prompt and answer schema (`prompt-digest`), of the report file, and of the cases file.
`serve` refuses a file of another `version`, a member the form does not hold, and a key named twice or with no name.
It reads the file again before each poll once its modification time moves, so a new replay's file takes effect with no restart; a file that can no longer be read admits no key until it can, with one ERROR line at each failed read.
A key admitted under another guidance, model or prompt goes to its person, so a change of the key's guidance, of `BROKER_JUDGE_MODEL`, or of the judge's prompt in a new release needs a new replay of the key.

## prompt-digest

`cipher-judge prompt-digest` prints the judge's prompt digest, the one an admitted-keys file must name a key with for `serve` to ask the model about it, and exits 0.
It reads no setting, so a local stack writes its admitted-keys file with the digest of the binary it runs (`packages/envoy/scripts/dev-airlock.sh`).

## Local stack

`packages/envoy/scripts/dev-broker.sh` builds `cipher-judge` with the broker, and `packages/envoy/scripts/dev-airlock.sh` runs one `cipher-judge serve` beside its two brokers, with the model, Dispatch and metadata stand-ins of `cmd/dev-proxy-stands` and an admitted-keys file it writes; `packages/envoy/scripts/README.md` and the docs site's "Run the broker locally" page say how.
