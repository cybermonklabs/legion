# GitHub CLI response traces

The 15 tabled SDK `.stderr` traces below are verbatim output from gh 2.98.0 (2026-08-20), captured on 2026-12-08 against the local HTTP stand-in.
The executable was `/usr/local/bin/gh`, SHA-256 `62885b97de6a0cd85e616cdd94bcda908bf5cf1018094385892b05cea3537163`.
Its version command was `/usr/local/bin/gh --version`.
The upstream release is https://github.com/cli/cli/releases/tag/v2.98.0.
Each refused command exited 1.
None of those 15 capture commands used a real credential or contacted GitHub.
The token was the dummy string `t`.
Every proxy and destination host was loopback or a `.localhost` placeholder.
The sixteenth member, `gh-run-list-404.stderr`, is an imported one-line workflow-resolution diagnostic, described separately below.

The original capture archive has SHA-256 `d63dfab0f55c6d795ea5aa21b1b9221f8d5ce36e760a7e4f73cbfbb180ff6d2c`.
Only the stderr members used by these harnesses are imported here.
The original archive also records stdout, exit status, command arguments, environment, response configuration and request counts.
The traces retain the SDK's original timestamps, request URLs, redacted dummy authorization header, response headers, body framing and gh-owned diagnostics.

## Exact environment and commands

For each table row, `name` is its filename without `.stderr`, `capture=/work/tmp/captures/$name`, and `proxy=http://127.0.0.1:<port>` with that row's recorded port.
The following expansion reconstructs the complete capture environment.
`<arguments>` is the row's argument list after `/usr/local/bin/gh`.

```sh
env -i GH_CONFIG_DIR="$capture/gh-config" GH_DEBUG=api GH_HOST=github.localhost \
  GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TOKEN=t HOME="$capture/home" \
  HTTPS_PROXY="$proxy" HTTP_PROXY="$proxy" LC_ALL=C NO_PROXY= \
  PATH=/usr/local/bin:/usr/bin:/bin PYTHONDONTWRITEBYTECODE=1 TERM=dumb \
  TMPDIR="$capture/tmp" TZ=UTC XDG_CACHE_HOME="$capture/cache" \
  http_proxy="$proxy" https_proxy="$proxy" no_proxy= /usr/local/bin/gh <arguments>
```

| Name | Port | Arguments | Stand-in response |
| --- | --- | --- | --- |
| api-401 | 34053 | `api repos/o/r/pulls/1` | 401, `Bad credentials` |
| api-403 | 39161 | `api repos/o/r/pulls/1` | 403, `Resource not accessible by integration`, no rate headers |
| api-404 | 41525 | `api repos/o/r/pulls/1` | 404, `Not Found` |
| api-410 | 32803 | `api repos/o/r/pulls/1` | 410, `Gone` |
| api-502 | 45433 | `api repos/o/r/pulls/1` | 502, `Bad Gateway` |
| check-run-patch | 37713 | `api --method PATCH repos/o/r/check-runs/7 -f conclusion=failure` | Permission 403 |
| check-run-post | 39829 | `api --method POST repos/o/r/check-runs -f name=ci-ok -f head_sha=0000000000000000000000000000000000000000` | Permission 403 |
| label-post | 39267 | `api --method POST repos/o/r/issues/7/labels -f 'labels[]=fixture'` | Permission 403 |
| label-delete | 34155 | `api --method DELETE repos/o/r/issues/7/labels/fixture` | Permission 403 |
| graphql-not-found-remaining-zero | 37181 | GraphQL command below | 200, all-NOT_FOUND, remaining 0 |
| run-list-runs-403 | 40565 | `run list --repo o/r --workflow ci.yaml --limit 1` | Workflow lookup 200, then runs 403 |
| run-list-runs-404 | 35347 | `run list --repo o/r --workflow ci.yaml --limit 1` | Workflow lookup 200, then runs 404 |
| run-list-lookup-404 | 37057 | `run list --repo o/r --workflow ci.yaml --limit 1` | Workflow lookup 404, no runs request |
| pages-json-404-slurp | 35647 | `api --paginate --slurp repos/o/r/pages/1` | Page 1 JSON 200 plus next Link, page 2 JSON 404 |
| logs-empty302-404 | 37871 | `api -i --allow-escape-sequences repos/o/r/actions/jobs/7/logs` | Empty 302, then blob-target 404 |

The GraphQL arguments were:

```sh
api graphql -f 'query=query{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:999999999){number baseRefOid headRefOid}}}'
```

The GraphQL response uses a previously captured pull-request NOT_FOUND body.
That original body was captured with gh 2.98.0 using the same query.
It is 226 bytes, SHA-256 `ea86ef1373f2243f65195e20d5ce331e24bc834a0ca8898f2b492e786652f46e`, and its decoded JSON equals this local trace's response body.
The local response adds `x-ratelimit-limit: 5000`, `x-ratelimit-remaining: 0`, `x-ratelimit-used: 5000`, `x-ratelimit-reset: 4102444800` and `x-ratelimit-resource: graphql`.
The trace here is the actual new local capture, not an edited trace.

The permission responses contain `message`, `documentation_url` and `status`, and no rate headers.
Their message is `Resource not accessible by integration`.
The run-list captures limit the refusal to the exact runs or lookup path, not every request.
The redirected-log capture sends 302 with `Content-Length: 0` from `/repos/o/r/actions/jobs/7/logs` to `http://blob.github.localhost/repos/o/r/raw`.
Its blank header/body separator is followed immediately by the SDK request trailer and the next request.
The second response is the actual 404, not metadata inferred from Location.

## Verbatim member hashes

| Filename | SHA-256 |
| --- | --- |
| api-401.stderr | bd53c6c0cea6bc9ddb7bfaa8928bf539d5361d5ba21cac6ec63f5c9beae5abc7 |
| api-403.stderr | db4c181e6e1124ce64399e9e6fd707961f66cd0dfd1d105e9dcaa281d59a4e3e |
| api-404.stderr | da0005baa764e6af0acc3617a24a449e40989e7183ec4c1f96f414ed65c292d6 |
| api-410.stderr | af0403eb6441861fae5e849bef5b862eb5e1188ac601477ccc1d1256b5966dd4 |
| api-502.stderr | 2e76e8824d7d786c1d6d86f8dcd4b076adc07625715d42612829644a88eb18cf |
| check-run-patch.stderr | fed90c7ab4e17f7b4f5a450e6185d6bade9bd27674167b36ee8dec92f2fd21a1 |
| check-run-post.stderr | 236ccad2376db4ada3c957c3f430556f387baf08d9d9ffaf38a080ec89cfd691 |
| label-post.stderr | 4e8c1043408e817108c78069276986e33ec75a6f7ab1f8502e88a568c33b6439 |
| label-delete.stderr | 187bdef7ae3e5c04f786942263bea48363db48504bb5c0cf24eb617f4d533307 |
| graphql-not-found-remaining-zero.stderr | bf5119db492273deaa06d354ff3aa99908cdea4e3b201a3789bb1185bf712464 |
| run-list-runs-403.stderr | 2dc5a1738e0a31b81b05d58098c5beaf3ced06983e6ae802f8cc1bd38d494809 |
| run-list-runs-404.stderr | cfe058da193e835cefcd4c7a11116c79bc4fd1557a7806cd5e1c77c38795a452 |
| run-list-lookup-404.stderr | 039a45d6fd2842ff797dce7e9ca5ccf2a4e3b6f5d8547b1c1b0e58037b5c9ebf |
| pages-json-404-slurp.stderr | 46403ecfa741fe3be34b4e153c3193e0c39cf623f5b84b8b4009fbdf402df532 |
| logs-empty302-404.stderr | 5037c44154c50981c9a1552b335032c7accd3c9630491f3b0e7e6064eeedb175 |

`gh-run-list-404.stderr` is the imported historical diagnostic, SHA-256 `d7b42b873afe03356972b4d647e985a7cfb9f97423855aeb7323d6fe65188074`.
Its real command was `gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1`, gh 2.98.0, exit 1.
It contains gh's workflow-resolution diagnostic, not an SDK trace.

## Replays and variants

A caller harness can replay one of these response traces for a differently named consumer resource.
The response bytes remain verbatim, but that route pairing is a fixture variant, not a capture of the consumer command.
The stand-in counts the actual consumer route independently.
Finite retry-boundary cases queue a valid completed success after a permanent refusal so another request changes the outcome or exact count.
Persistent-refusal fixtures do not all queue a success.
Non-debug replay prints only gh's own last diagnostic, an explicitly derived diagnostic variant.

The priority harness also derives a header variant by removing only the GraphQL capture's `X-Ratelimit-*` response headers.
It labels that variant in place.
The helper harness generates route/header/body variants through the stand-in, not by editing these files.
The huge, gzip, missing-length and body-spoof page shapes are generated real-gh scenarios, not additional committed `.stderr` members.
Nonempty redirect bodies remain unsupported even when they look like JSON or an omitted-body SDK note.
The outgoing-phrase cases send the phrase in both a body and a header, as separately retained real-gh captures demonstrated.
The silent-secondary case retains both the response message in the actual trace and gh's own diagnostic.
Those generated scenarios and separately retained captures are not additional committed `.stderr` members.

`.github/scripts/BUILD.bazel` declares the helper's whole capture family and each reading caller's exact members.
The existing `STEP_TRANSITIVE_READS` inventory in `.github/scripts/ci-bazel-jobs.test.sh` checks those declarations through its `step-transitive-reads` case.
It also checks equality with the closed sixteen-member `*.stderr` inventory.
BUILD data declares inputs, not which native harnesses run: the admitted native test job runs its complete suite.

## What gh_read returns, and what its parser holds

The sourced helper returns 0 for success, 77 for a known permanent refusal, 75 for a terminal
rate/deadline failure, and 1 for unknown failure or an exhausted transient ladder.
Only a failed complete command with the final gh marker returns 77.
A handled internal gh failure keeps the wrapped command's success 0.
The helper classifies HTTP response evidence. Caller loops consume 77 at their retry boundary,
not by parsing HTTP text again. Terminal-only callers keep their existing failing, warning or
UNKNOWN outcomes.

Both api and run-list commands are traced under gh_read. Single-response metadata and a
validated final response from a failed multi-request trace can establish a permanent answer.
The reused inline SDK parser needs Python 3.9 or later on that failed multi-request path.
Only a validated empty intermediate redirect can lead to another frame.
Outgoing headers and bodies are not response evidence, including under `--silent`.
Paginated and traced run-list calls keep their original unread-budget representation
for rate decisions. A permanent marker takes precedence before that representation can probe.
`GH_READ_PERMANENT` is a private per-call pathname holding an empty file or the word `permanent`.
gh_read creates it, supplies it only to its wrapped command and deletes it when that call ends.
The marker applies throughout the wrapped command, including a nested wait if used.
Completed gh calls, including untraced calls, clear it and can set it sequentially.
The last completed gh decides the marker, but a successful wrapped command still returns 0.
Run-list stderr is buffered until gh ends, then gh's own lines are forwarded without the trace.

The multi-request parser, `.github/scripts/gh-read.sh#_gh_read_json_pages`, consumes prior successful
frames line by line and replaces current
page and header state. At the first non-2xx, nonredirect failure, `stream.read().splitlines()`
materializes the remaining completed trace tail. An offsets list and joined evidence add linear
storage. Memory is O(failed tail + current GraphQL page body + headers/longest line), with no
local constant byte bound and no fixed bound on one input line. A timeout bounds time, not bytes.
SDK per-body omission does not bound the total trace. The committed family's 16 members total
16,391 bytes, with a maximum member of 1,952 bytes. Those static sizes do not bound production
traces. No demonstrated exploit or measured parser-memory failure was established, and this
description adds no byte cap, defensive gate or instrumented telemetry. It claims no SDK-wide
cap or measured memory compliance.

Under the marker, paginated API and run-list calls produce a temporary on-disk trace and an awk
scan even when the complete command succeeds. The Python multi-request parser runs only for a
completed failure needing classification. No latency or heap measurement of this cost is
claimed, and no result cache skips it.

ci-ok.sh is the indirect shutdown consumer. One report action resets
`_RUNNER_SHUTDOWN_REFUSED_ROUTE`, stores only a shutdown reader's status 77 payload, and passes it only
to that report's ci-ok.sh child. The child suppresses only that exact request.
The report never treats a nonzero payload as killed-job names. Transient failures still get
the child's existing second observation. Successful shutdown evidence is not cached.
Reconciliation likewise remembers no ineligible row, successful PATCH or transient failure.
Its process-local refusal set prevents only a repeated qualifying PATCH after status 77.
