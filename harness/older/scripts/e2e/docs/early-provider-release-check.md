# early-provider-release-check.sh

`packages/envoy/infra/scripts/early-provider-release-check.sh` checks that the published `envoy-infra` release and Envoy image carry the early provider's interfaces.
It runs the release's own plugin, command and broker against fixtures of its own, and builds no production binary.
It changes no deployed stack.

## Run it

Run it after the merge, on a Linux runner with Docker, from a checkout of the merge commit or a later `main`:

```sh
EARLY_PROVIDER_RELEASE=envoy-infra-v<X.Y.Z> \
EARLY_PROVIDER_MERGE_COMMIT=<the merge commit, 40 hex digits> \
EARLY_PROVIDER_ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@sha256:<64 hex digits> \
  packages/envoy/infra/scripts/early-provider-release-check.sh --out <new directory>
```

`EARLY_PROVIDER_ENVOY_IMAGE` is the digest that `release-envoy-listener.yaml` published for a commit that contains the merge.
`--out` names a directory that does not exist yet.

The runner needs `docker`, `pulumi` 3.257.0 or later, `go`, `git`, `gh`, `curl`, `jq`, `tar`, `cmp`, and `python3` where GitHub answers an attestation as a `bundle_url`.
The script fetches the release and its attestations with no GitHub token, and passes no ambient credential and no `ENVOY_TEST_HUB_RULE` to what it runs.
It builds `packages/envoy/infra/scripts/early-provider-fixture`, the fixture driver, from the checkout.

## What it checks

- The release publishes the Linux archives of the plugin and of the command for the runner's architecture, and `SHA256SUMS`.
  Each archive matches its one line of `SHA256SUMS`.

- The release tag's commit contains the merge commit.

- Each archive's attestation verifies as signed by `release-envoy-infra.yaml` on `main`, on a GitHub-hosted runner, at the tag's commit.

- The image's attestation verifies as signed by `release-envoy-listener.yaml` on `main`, on a GitHub-hosted runner.
  Its source commit is on `main` and contains the merge commit.

- `pulumi plugin install`, as `packages/envoy/infra/docs/install.md` runs it, installs the archive's own plugin binary, and the command's `--version` prints the release's version.

- The plugin's schema names `envoy-infra:index:declaredGraphDigest` and the custom resource `envoy-infra:index:CensusGate`, and no `envoy-infra:index:readLayoutStep`.

- `declaredGraphDigest` answers the reviewed digest of `accounts { A {} }`, and the reviewed other digest of `accounts { A {}, B {} }`.
  The driver states both digests as literals, computed apart from the code.

- A preview of a live-mode `CensusGate` plans the gate's create and makes no Job, no credential mint, no hold read and no fixture request.
  The fixture supplies its kubeconfig through encrypted Pulumi secret configuration; the program source holds only its configuration reference.

- `envoy-infra census read`, against a broker route that refuses the hold read, exits 0 and prints one envelope of its run, attempt and commit, with no reading and the reason `hold_unreadable`.
  It asks the cluster for no ConfigMap and starts no Job.

- The image's `/usr/local/bin/envoy-broker` starts on a PostgreSQL of its own with `BROKER_GOOGLE_OIDC_AUDIENCE` set and `BROKER_NATS_HOLD_READERS` as its only Google caller.
  The listed reader's ID token from the fixture issuer gets `404` with `no_row` and `hold_read` false on `GET /v1/nats-hold`.
  The broker refuses that token on `HEAD /v1/nats-hold`, on the other hold routes, on `GET /v1/pending` and on `POST /v1/requests`.
  It refuses an unlisted account's token and a token for another audience, and the hold tables hold the same rows after these calls.

## What it records

The `--out` directory holds:

- `evidence.json`: the verdict and its reason, whether the run qualifies, the release tag, the merge commit, the release and image source commits, the archives' digests, the PostgreSQL image and the tools' versions.

- `fixture.json`: the driver's verdict, each process it ran and its exit, what it observed, the Kubernetes fixture's requests and the broker's answer to each call.

- `SHA256SUMS`, `plugin-provenance.json`, `command-provenance.json` and `image-provenance.json`: the release's checksums and `gh attestation verify`'s verified attestations.

- `schema.json`, `digest-up.log`, `gate-preview.json`, `cli-stdout.json`, `cli-stderr.log` and `broker.log`: each process's own output.

## Exit status

- `0`: every check held.

- `1`: a check failed; `evidence.json` and `fixture.json` name it.
  A failed check of the plugin, the command or the broker stops none of the others, so `fixture.json` holds what each of them did.

- `2`: the script refused its input: a missing or malformed input, a missing tool, or an `--out` that exists.

- `3`: pending: the release does not publish its archives or `SHA256SUMS` yet, or GitHub's rate limit refused the read of a release asset or of an attestation list.
  GitHub counts calls without a token per address, so other users of a shared address can use the limit up.
  The reason in `evidence.json` says which, and when the limit ends where GitHub says so: run the check again after that.
  A pending run is no pass, and says nothing against the release.

## Before the merge

`--staged-dir <directory>` checks the harness itself against locally built archives and an image named by its digest, before any release exists.
The directory holds `pulumi-resource-envoy-infra-v<X.Y.Z>-linux-<arch>.tar.gz`, `envoy-infra-linux-<arch>.tar.gz` and `SHA256SUMS`.
A staged run skips the release, provenance and ancestry checks, installs the plugin from the archive with `--file`, and runs every fixture check.
Its `evidence.json` records `"qualifying": false`, and it proves nothing about a release.

## Negative control

Run the same command on the `envoy-infra` release published just before the merge.
It fails, since that release's source commit does not contain the merge commit, and the script stops there.

A second run shows the fixture checks fail too.
Give it an `envoy-infra` release that still serves `readLayoutStep`, an Envoy image whose broker does not know `BROKER_NATS_HOLD_READERS`, and that image's source commit as the merge commit.
Ancestry then holds, and `fixture.json` records the schema that names `readLayoutStep`, the command's reason in place of `hold_unreadable`, and the broker that does not start, whose own message is in `broker.log`.

`packages/envoy/infra/scripts/early-provider-fixture`'s tests hold the driver to failing a wrong digest, wrong provenance, a missing schema token, a schema that still names `readLayoutStep`, a preview with a side effect, a command that claims a reading, and a broker that refuses to start or admits the reader elsewhere.
