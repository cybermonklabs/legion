# merge-bot-check

Run from `packages/envoy`:

```sh
go run ./cmd/merge-bot-check staging --run 123 --sha <staging-commit>
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before ruleset-before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID
git fetch origin main && go run ./cmd/merge-bot-check writer --day YYYY-MM-DD
go run ./cmd/merge-bot-check private-names --day YYYY-MM-DD --record private-names.json
go run ./cmd/merge-bot-check goal --from <the cutover time, RFC 3339> --days 7
go run ./cmd/merge-bot-check verdict-time --day YYYY-MM-DD --source-manifest sources.json --record verdict-time.json
go run ./cmd/merge-bot-check staging --ref-prefix automation/merge-bot/ --since <RFC 3339> --until <RFC 3339>
```

These commands only read. `required-set` requires `--repo owner/name` for a live read.
The other commands default to `cybermonklabs/legion` and accept `--repo` to select another repository.
GitHub reads use `GH_TOKEN` when set.
`--github-api` changes the API base URL, including for local process checks.
Reads of the bot's records use `DISPATCH_URL` and `DISPATCH_TOKEN`.

Use `merge-bot-check --help` to list the checks. Use
`merge-bot-check <subcommand> --help` for its purpose, evidence, exits and flags.
Both help forms accept `-h` and exit successfully without reading an API.

## The released writer and its executed inputs

Each `legion-envoy-vX.Y.Z` release holds `merge-bot-check-amd64.tar.gz` and
`merge-bot-check-arm64.tar.gz`. Each holds the static binary `merge-bot-check` and its
`THIRD_PARTY_NOTICES`, and the release's `SHA256SUMS` lists its SHA-256. The archive is for
Dispatch's build-service part Jobs to download by that digest and run the writer from, so that a
staging commit that breaks the writer's own build still gets its failed-target file. To check an
archive by hand:

```sh
gh release download legion-envoy-vX.Y.Z --repo cybermonklabs/legion \
  --pattern merge-bot-check-amd64.tar.gz --pattern SHA256SUMS
grep ' merge-bot-check-amd64.tar.gz$' SHA256SUMS | sha256sum --check
```

## Record and replay

Every command supports `--record path.json` and `--from-file path.json`:

```sh
go run ./cmd/merge-bot-check required-set --repo OWNER/REPO --profile cutover \
  --before before.json --workflow .github/workflows/verify.yml \
  --ci-app-id CI_APP_ID --merge-bot-app-id MERGE_BOT_APP_ID --record ruleset.json
go run ./cmd/merge-bot-check required-set --from-file ruleset.json
```

Exit status 0 means PASS, 1 means FAIL, 2 means invalid arguments, and 3 means
UNKNOWN. An unreadable input or an empty population cannot produce PASS.
`go run` reports a child exit status but returns its own nonzero status. Build the
binary when a caller needs to distinguish exit 3 from exit 1. Under `bazel run` the working
directory is the binary's runfiles: goal reads `main`'s history in `BUILD_WORKSPACE_DIRECTORY`,
but give `--record`, `--from-file` and `--job-minutes-file` as absolute paths.

Use a Dispatch token that sees every project. Dispatch leaves out a group or a staging that
lists a pull request the token may not read, and empties each text of which no record says which
pull requests it names. Its answer does not say so. With a narrower token a check can therefore
pass on what is left.

## Local tests

```sh
go test -tags testhooks -count=1 ./cmd/merge-bot-check/
go test -tags testhooks -race -count=1 ./cmd/merge-bot-check/
go vet -tags testhooks ./cmd/merge-bot-check/
```

The job-minutes tests run `job-minutes.sh`, so the tests need `jq` and GNU `date` on `PATH`.

The fixture tests cover the failing controls. Transport tests collect and replay
inputs through local HTTP servers. They do not write to GitHub.

The reset-wait cases share a test-controlled clock with their GitHub stand-ins so
the early-request assertions do not depend on machine speed.
The command uses the real clock outside those cases.
