# Install Envoy infrastructure

[Envoy infrastructure](../README.md)

Each release is the GitHub release tagged `envoy-infra-v<version>`. For linux and darwin, each on
amd64 and arm64, it holds an archive of the plugin and one of the command, with `SHA256SUMS` and
a build provenance attestation for every archive.
The corrected AWS provider that `aws:NatsService` needs has releases of its own (see below).

### The plugin

Pulumi CLI 3.257.0 or later; the plugin is tested with 3.268.0. `pulumi package add` takes
`--server` from 3.256.0 on, and keeps it in `Pulumi.yaml` from 3.257.0 on.

The plugin runs on the machine that runs `pulumi`, and logs in to the Docker hosts it deploys to, so
verify an archive before installing it. Each release's archives carry build provenance from
`.github/workflows/release-envoy-infra.yaml` on `main`; `--repo` alone would accept an attestation
from any workflow of this repository, so the command pins the signer:

```sh
version=<version>
archive=pulumi-resource-envoy-infra-v$version-<os>-<arch>.tar.gz
gh release download "envoy-infra-v$version" --repo cybermonklabs/legion --pattern "$archive"
gh attestation verify "$archive" --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-infra.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
pulumi plugin install resource envoy-infra "$version" \
  --server 'https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}' \
  --checksum "$(sha256sum "$archive" | cut -d' ' -f1)"
```

`--source-digest <the envoy-infra-v<version> tag's commit>` added to the `verify` pins the commit as
well. `--checksum` makes `pulumi` refuse a download whose SHA-256 is not the archive's you
verified. Then add the package to the project:

```sh
pulumi package add envoy-infra@<version> --server 'https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}'
```

Keep the single quotes: Pulumi fills in `${VERSION}` itself and downloads
`pulumi-resource-envoy-infra-v<version>-<os>-<arch>.tar.gz` from the GitHub release tagged
`envoy-infra-v<version>`. The address after `--server` is the one the release built into the
plugin from the repository it ran in,
`https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}` today.
`pulumi package add` records the package in `Pulumi.yaml`:

```yaml
packages:
  envoy-infra:
    source: envoy-infra
    version: <version>
    pluginDownloadURL: https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}
```

It also generates an SDK for the project's language under `sdks/` and prints how to import it. A
TypeScript program imports `@sjawhar/envoy-infra`, which `package add` adds to `package.json`. A Go
program imports `github.com/sjawhar/envoy/infra/sdk/go/envoyinfra/host`, `.../envoyinfra/aws` and
`.../envoyinfra/gcp`. A Python program imports `sjawhar_envoy_infra`, the generated
`sjawhar-envoy-infra` package.

### The AWS provider for `aws:NatsService`

`aws:NatsService` needs the corrected AWS provider built by [`aws-provider/build.sh`](../aws-provider/build.sh).
The component sends an empty custom-health configuration so ECS can report task health to Cloud Map without a deprecated failure threshold.
An unpatched AWS provider drops that empty object, and a preview of an existing service then plans to replace it.
So the component reads the version the engine recorded for the AWS provider you pass, and refuses before it registers anything when that version is missing, unreadable or not the corrected build its release requires.

Each corrected build is the GitHub release tagged `envoy-infra-aws-v<aws version>`, where `<aws version>` is the `version` in `aws-provider/pins.json`.
For linux and darwin, each on amd64 and arm64, it holds the plugin archive, with the build's corresponding source, license notices and build record, `SHA256SUMS` and a build provenance attestation.
Verify the archive, then install it:

```sh
aws_version=<aws version>
archive=pulumi-resource-aws-v$aws_version-<os>-<arch>.tar.gz
gh release download "envoy-infra-aws-v$aws_version" --repo cybermonklabs/legion --pattern "$archive"
gh attestation verify "$archive" --repo cybermonklabs/legion \
  --cert-identity-regex '^https://github\.com/cybermonklabs/legion/\.github/workflows/(release-aws-provider|release-envoy-infra)\.yaml@refs/heads/main$' \
  --source-ref refs/heads/main --deny-self-hosted-runners
pulumi plugin install resource aws "$aws_version" \
  --server 'https://github.com/cybermonklabs/legion/releases/download/envoy-infra-aws-v${VERSION}' \
  --checksum "$(sha256sum "$archive" | cut -d' ' -f1)"
```

Keep the single quotes: Pulumi fills in `${VERSION}` with the AWS plugin's version.

`release-aws-provider.yaml` publishes the provider's releases. The releases published before it
existed came from `release-envoy-infra.yaml`, so the identity accepts either workflow, read from
`main` and no other.

See [the corrected AWS provider's consumer contract](../README.md#the-consumer-contract) for how to select that build in your stack.

### The command

The command's archive is `envoy-infra-<os>-<arch>.tar.gz`, holding the `envoy-infra` binary and
its `THIRD_PARTY_NOTICES` in one directory, `envoy-infra-<os>-<arch>/`. The command writes seeds
with your cloud credentials, so check the archive's provenance before you install it. For linux on
amd64:

```sh
gh release download envoy-infra-v<version> --repo cybermonklabs/legion --pattern envoy-infra-linux-amd64.tar.gz --pattern SHA256SUMS
grep '  envoy-infra-linux-amd64.tar.gz$' SHA256SUMS | sha256sum -c -
gh attestation verify envoy-infra-linux-amd64.tar.gz --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-infra.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
tar -xzf envoy-infra-linux-amd64.tar.gz
envoy-infra-linux-amd64/envoy-infra --version
```

`sha256sum -c` checks the archive against its line of `SHA256SUMS` before the provenance check and
the extraction, and fails on any other digest or when no line names the archive.

`--cert-identity` pins the signer to this repository's `release-envoy-infra.yaml` read from `main`,
`--source-ref` to a run started on `main`, and `--deny-self-hosted-runners` to a GitHub-hosted
runner, so an archive attested by any other workflow, branch or runner in the repository fails;
`--repo` alone checks only the repository (`docs/kubernetes/pin-by-digest-never-by-tag.md`, "Pin by digest, never by tag",
explains each flag). `--version` prints the release's version, `<version>`. Put the binary on your
`PATH`; the commands below call it `envoy-infra`.

The Envoy image (`ghcr.io/cybermonklabs/legion/envoy`) carries the same command at
`/usr/local/bin/envoy-infra`, built from the image's own commit, so a Kubernetes Job can run it from
the image a deployment already pins. The image's entrypoint is `envoy-listener`, so such a Job sets
its command: `command: [envoy-infra, buckets, create, --inbox-prefix, _INBOX., ...]`. The image's
`/usr/share/doc/legion/THIRD_PARTY_NOTICES` names the modules it compiles in.

To install it with mise, give it a tool alias: `github:cybermonklabs/legion` is also where the `legion`
command's releases come from, so a second pin of that repository needs a name of its own. Pin the
tag, and name each platform's archive with its digest, since each release holds the plugin's
archives beside the command's:

```toml
[tool_alias]
envoy-infra = "github:cybermonklabs/legion"

[tools.envoy-infra]
version = "envoy-infra-v<version>"
platforms.linux-x64   = { asset_pattern = "envoy-infra-linux-amd64.tar.gz", checksum = "sha256:<digest>" }
platforms.linux-arm64 = { asset_pattern = "envoy-infra-linux-arm64.tar.gz", checksum = "sha256:<digest>" }
platforms.macos-x64   = { asset_pattern = "envoy-infra-darwin-amd64.tar.gz", checksum = "sha256:<digest>" }
platforms.macos-arm64 = { asset_pattern = "envoy-infra-darwin-arm64.tar.gz", checksum = "sha256:<digest>" }
```

Each `<digest>` is the SHA-256 of that platform's archive: `sha256sum` of the one you verified
above, or GitHub's digest for it, which
`gh api repos/cybermonklabs/legion/releases/tags/envoy-infra-v<version> --jq '.assets[] | .name, .digest'`
lists. mise strips the archive's one directory, so `envoy-infra` lands at the top of the install
and on `PATH`.
