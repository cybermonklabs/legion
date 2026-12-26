# What `gh attestation verify` answered, for jj-pin-attestation.test.sh

These files hold the shapes of `gh attestation verify` that `.github/scripts/jj-pin-attestation.sh` reads, which the stand-in gh of the harness `.github/scripts/jj-pin-attestation.test.sh` answers with.
The script verifies offline, against the bundle committed for the archive and the trusted root the change base holds: one read, `gh attestation verify <archive> --bundle <bundle> --custom-trusted-root <the base's root> --repo <owner>/<repo> --cert-identity https://github.com/<owner>/<repo>/<signer_workflow>@<source_ref> --source-ref <source_ref> --deny-self-hosted-runners`, and where that read fails, a second of the same bundle, `gh attestation verify <archive> --bundle <bundle> --custom-trusted-root <the base's root> --repo <owner>/<repo> --source-ref <source_ref> --deny-self-hosted-runners --format json`, which says why. An archive with no bundle committed is refused before gh is asked, so no shape below is that one. The captures below were made without `--deny-self-hosted-runners`, which refuses none of them: every captured attestation was made on a GitHub-hosted runner.
Most captures read the attestations from GitHub's API, without `--bundle`. With `--bundle` and the bundle of an sjawhar/jj release archive, gh 2.106.0 and gh 2.98.0, with no token in an empty environment, answer each shape in the same words: its own workflow and ref exit 0 and print nothing; another workflow exits 1 with `Error: verifying with issuer "sigstore.dev"`; another ref exits 1 with `Error: expected SourceRepositoryRef to be refs/heads/main, got refs/heads/sami`; and the archive held to another archive's bundle exits 1 with `Error: verifying with issuer "sigstore.dev"`.
They were captured with gh 2.98.0 (`/usr/local/bin/gh`, the real gh), from a shell whose standard output and standard error were files, as a step's are.
Each shape is three files: `<shape>.out` is what gh printed on standard output, `<shape>.err` what it printed on standard error, and `<shape>.status` its exit status.
Where a shape lists more than one command below, each of them printed exactly these bytes (`cmp` of the captures).
No file holds a credential.

The archives are gh_2.98.0_linux_amd64.tar.gz of cli/cli's release v2.98.0, whose sha256 is 3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de, and jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz of sjawhar/jj's release v0.46.0-sami.20261128-120945, whose sha256 is 7de9194d37b14ff2c1dc9271fbfb1f72622653a686feb7f83e80c229d207e565:

```sh
gh release download v2.98.0 -R cli/cli -p 'gh_*_linux_amd64.tar.gz'
gh release download v0.46.0-sami.20261128-120945 -R sjawhar/jj -p 'jj-v0.46.0-sami.20261128-120945-*-unknown-linux-musl.tar.gz'
```

The cli/cli archive's attestation was made by `https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk` on `refs/heads/trunk`, which `verified-json.out` holds as its certificate's `subjectAlternativeName` and `sourceRepositoryRef`.

## verified

The cli/cli archive held to its own workflow and ref: gh exited 0 and printed nothing, since it writes its report only to a terminal.
The last command holds it to `--signer-workflow` with a shortened workflow path, `deploy` for `deployment.yml`, which gh 2.98.0 accepts as a prefix of the identity: that is why the script passes `--cert-identity`.

```sh
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --cert-identity https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk --source-ref refs/heads/trunk
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --signer-workflow cli/cli/.github/workflows/deploy --source-ref refs/heads/trunk
```

## verified-json

The second read's answer where the attestation verifies for the repository and the ref: gh exited 0 and printed the verified attestations as JSON.

```sh
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --source-ref refs/heads/trunk --format json
```

## identity-mismatch

The cli/cli archive held to an identity its attestation does not carry: a shortened workflow path with the attestation's own ref, and the attestation's own workflow with another ref.
gh exited 1 with the words it answers an attestation that does not verify with (`does-not-verify` below).

```sh
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --cert-identity https://github.com/cli/cli/.github/workflows/deploy@refs/heads/trunk --source-ref refs/heads/trunk
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --cert-identity https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/other --source-ref refs/heads/other
```

## source-ref-mismatch

The cli/cli archive held to another source ref than the one its attestation's run was on, with its own identity and in the second read's form: gh exited 1 and named both refs.

```sh
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --cert-identity https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk --source-ref refs/heads/other
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --source-ref refs/heads/other --format json
```

## does-not-verify

The cli/cli archive with an attestation bundle whose signature is one byte changed: `gh attestation download` wrote the archive's two bundles, and the DSSE signature of the SLSA provenance one, which `gh attestation verify` enforces by default, had one base64 character moved to the next one of the alphabet, which changes one byte of the decoded signature.
gh found the signature invalid and exited 1, in both reads' forms.

```sh
gh attestation download gh_2.98.0_linux_amd64.tar.gz --repo cli/cli
python3 alter-bundle.py sha256:3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de.jsonl altered.jsonl
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --cert-identity https://github.com/cli/cli/.github/workflows/deployment.yml@refs/heads/trunk --source-ref refs/heads/trunk --bundle altered.jsonl
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --source-ref refs/heads/trunk --format json --bundle altered.jsonl
```

alter-bundle.py is not in this repository: it moves the 20th character of the `dsseEnvelope.signatures[0].sig` of each bundle whose payload's `predicateType` is `https://slsa.dev/provenance/v1`, and checks that one byte of the decoded signature moved.

gh 2.98.0 printed these same bytes with no network at all, in a network namespace with no interface (`unshare -rn`), for the archive jj-v0.48.0-sami.20261222-110855-x86_64-unknown-linux-musl.tar.gz of sjawhar/jj's release v0.48.0-sami.20261222-110855 held to the bundle committed for that release's aarch64 archive, against the trusted root `gh attestation trusted-root` wrote, in both reads' forms.
In the same namespace each of the two archives held to its own committed bundle verified, exited 0 and printed nothing.

```sh
unshare -rn gh attestation verify jj-v0.48.0-sami.20261222-110855-x86_64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-e7d9bfb6f2dc83f31a3acbab56781cb0d407bde8995abcee14b2b2814f97beaf.jsonl --custom-trusted-root trusted-root.jsonl --repo sjawhar/jj --cert-identity https://github.com/sjawhar/jj/.github/workflows/sami-build.yml@refs/heads/sami --source-ref refs/heads/sami --deny-self-hosted-runners
unshare -rn gh attestation verify jj-v0.48.0-sami.20261222-110855-x86_64-unknown-linux-musl.tar.gz --bundle .github/ci-tools-attestations/sha256-e7d9bfb6f2dc83f31a3acbab56781cb0d407bde8995abcee14b2b2814f97beaf.jsonl --custom-trusted-root trusted-root.jsonl --repo sjawhar/jj --source-ref refs/heads/sami --deny-self-hosted-runners --format json
```
