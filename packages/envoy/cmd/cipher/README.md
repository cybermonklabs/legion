# agent-secrets

## Install

Each `legion-envoy-v*` release of this repository ships the client. The release tag names the Envoy
package, not `agent-secrets`, and the repository's newest release can be another package's, so
look the tag up rather than reading `releases/latest`. These commands need `curl`, `tar`, `sort`
and `sha256sum` (on Ubuntu: `apt-get install -y curl ca-certificates`), and install into
`~/.local/bin`. On Linux arm64 run `asset=agent-secrets-arm64.tar.gz` first, and on macOS
`asset=agent-secrets-darwin-arm64.tar.gz` (Apple silicon) or `asset=agent-secrets-darwin-amd64.tar.gz`
(Intel); the block uses `agent-secrets-amd64.tar.gz` otherwise. The install steps run in a subshell
with `set -eu`, so a failed download or checksum stops them before anything is installed:

```sh
asset=${asset:-agent-secrets-amd64.tar.gz}
tag=legion-envoy-$(curl -fsSL 'https://github.com/cybermonklabs/legion.git/info/refs?service=git-upload-pack' \
  | grep -aoE 'refs/tags/legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+([^-0-9]|$)' | grep -aoE 'v[0-9.]+[0-9]' \
  | sort -u -t . -k 1.2,1n -k 2,2n -k 3,3n | tail -n 1)
(
  set -eu
  test "$tag" != legion-envoy-
  echo "installing $tag"
  base=https://github.com/cybermonklabs/legion/releases/download/$tag
  curl -fsSLO "$base/$asset"
  curl -fsSLO "$base/SHA256SUMS"
  grep " $asset\$" SHA256SUMS > "$asset.sha256"
  if command -v sha256sum >/dev/null; then sha256sum -c "$asset.sha256"; else shasum -a 256 -c "$asset.sha256"; fi
  tar -xzf "$asset"
  mkdir -p ~/.local/bin
  install -m 0755 agent-secrets/bin/* ~/.local/bin/
)
export PATH="$HOME/.local/bin:$PATH"
agent-secrets --version
```

`sha256sum -c` (`shasum` on macOS) prints `<asset>: OK`; any other result stops the subshell.
If `~/.local/bin` is not already on your `PATH`, add the `export PATH=...` line to your shell
profile. The Linux archives hold `agent-secrets` and `agent-secrets-helper`; the macOS archives
hold `agent-secrets` alone. `agent-secrets --version` prints the release tag, such as
`agent-secrets legion-envoy-v28.1.1`. To also check that this repository's release
workflow on `main` built the archive from the commit the tag names, run, in the same shell and with
the GitHub CLI signed in:

```sh
commit=$(gh api "repos/cybermonklabs/legion/commits/$tag" --jq .sha) &&
  test -n "$commit" &&
  gh attestation verify "$asset" --repo cybermonklabs/legion \
    --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
    --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners
```

## Give a new machine access

A machine that runs agent sessions needs the helper and a machine login that its operator (the
person whose agents it runs) approves in Dispatch. The helper runs on Linux only, as a
`systemd --user` service. Replace `<broker URL>` with your deployment's broker address and
`<you@example.com>` with your Dispatch login:

```sh
export AGENT_SECRETS_URL=<broker URL>
mkdir -p ~/.config/agent-secrets
echo '<you@example.com>' > ~/.config/agent-secrets/operator
agent-secrets-helper install --url "$AGENT_SECRETS_URL"
loginctl enable-linger "$USER"
agent-secrets machine login
```

`loginctl enable-linger` keeps your `systemd --user` services, the helper among them, running
after you log out; without it, the helper stops when your last login session ends.

`agent-secrets machine login` prints a confirmation code and waits. Open Dispatch's machine-login
page (`/credentials/machine`; set `AGENT_SECRETS_APPROVE_URL` to Dispatch's address and the
command prints the full link), type the code, check that it matches your terminal, and approve. The
command then exits 0. Only the person named in the operator file can approve. The helper keeps the
login in `~/.config/agent-secrets/machine.json` and refreshes it itself, so you log a machine in
once; `agent-secrets machine login-status` prints `issued` while it holds the login.

Put `export AGENT_SECRETS_URL=<broker URL>` in the profile your shells and agents start from, and
start each agent as a machine session, so the helper signs for it:

```sh
agent-secrets register --wait 10 --exec -- <agent command>
```

`--exec` also starts the command with `OMP_SERVICE_REQUESTER` naming the session's root: the
command itself where it became a new session's root or the helper did not answer, and otherwise
the root of the session it joined. A register run inside an existing session's tree joins that
session and makes no root of its own (from under omp's service broker, the session above the
broker). The helper names that root by its pid alone, so `register` reads its start ticks after
the answer and names it only while it is still an ancestor of the command; otherwise the command
names itself. An omp with pi-envoy names itself in its own environment over that value, and the
helper follows the value the command started with when that omp is itself under the broker.
Its limits:

- An omp that loads no pi-envoy and was not started by this release's `register --exec` names
  nothing itself. Where its environment lacks the variable, it hands its services the broker's
  own value: the broker gives a service whose environment lacks the variable its own, that of the
  omp that started the broker. Those services sign as that omp's session, as every service under
  the broker did before this release, or are refused where the broker holds no value either.
  Where it inherited another session's value, it hands its services that value, and they sign as
  that session, also where the omp runs its own broker (before this release they signed as the
  session of the omp that started the broker). A launcher that starts omp without `register`, as
  when no helper answers, should export `OMP_SERVICE_REQUESTER=` (empty) first: its services
  then carry the empty value, which the helper refuses.
- An omp launched without the variable (not under `register --exec`) in a project whose `.env`
  file declares `OMP_SERVICE_REQUESTER` drops pi-envoy's value from the environment it gives
  commands and services, so its services take the broker's value as above.
- A service started with an `OMP_SERVICE_REQUESTER` of its own (in the environment its start
  names) carries that value.
- A service signs only while the process its value names lives: a service that outlives the omp
  that asked for it, a nested omp's included, is refused once that omp exits, even while the
  session's root lives on.
- An omp run as a service through `register --exec` names the session above the broker, which
  is the session of the omp that started the broker, not always the one whose service it is.
- `register` checks that the root it names is still its ancestor by reading each ancestor's
  parent by pid, as the helper's own walks do, so a pid an ancestor gave up during that walk and
  another process took is read as that process.

Start omp under `register --exec`.

## Build

```sh
cd packages/envoy
go build -o bin/agent-secrets ./cmd/cipher
go build -o bin/agent-secrets-helper ./cmd/cipher-helper
```

On macOS, build `agent-secrets` alone: the helper builds for Linux only. Each
`legion-envoy-v*` GitHub release ships both binaries for Linux, as `agent-secrets-amd64.tar.gz` and
`agent-secrets-arm64.tar.gz`, and `agent-secrets` alone for macOS, as
`agent-secrets-darwin-amd64.tar.gz` and `agent-secrets-darwin-arm64.tar.gz`.

The hidden value prompt is available on Linux and macOS for amd64 and arm64. Other targets,
including Windows, FreeBSD and other Linux architectures, build without a prompt and require
the value on stdin, for example `agent-secrets secret set DEMO_API_KEY < value.txt`.

## Test

```sh
cd packages/envoy
go test -tags testhooks ./cmd/cipher/... ./cmd/cipher-helper/...
```

On Linux, Bazel starts PostgreSQL and runs both pinned GitHub CLI releases:

```sh
bazel test //packages/envoy/cmd/cipher:cipher_github_session_test
```

For a native Go run on Linux, set `GH_PILOT_TEST_BIN` to the absolute paths of both stock
clients (`/path/to/gh-2.98.0:/path/to/gh-2.106.0`) and `BROKER_TEST_DATABASE_URL` to a test
PostgreSQL server, then run from `packages/envoy`:

```sh
go test -tags testhooks ./cmd/cipher -run '^TestGitHubSession' -count=1 -v
```
