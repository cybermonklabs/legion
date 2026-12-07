# What `gh attestation verify` answered, for jj-pin-attestation.test.sh

These files hold the three shapes of `gh attestation verify <archive> --repo <owner>/<repo>` that `.github/scripts/jj-pin-attestation.sh` reads, which the stand-in gh of the harness `.github/scripts/jj-pin-attestation.test.sh` answers with.
The implementer of INFRA-8091 captured them on 2026-12-07 with gh 2.98.0 (`/usr/local/bin/gh`, the real gh), from a shell whose standard output and standard error were files, as a step's are.
Each shape is three files: `<shape>.out` is what gh printed on standard output, `<shape>.err` what it printed on standard error, and `<shape>.status` its exit status.
No file holds a credential.

## verified

gh_2.98.0_linux_amd64.tar.gz of cli/cli's release v2.98.0, whose sha256 is 3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de, verified against the attestation GitHub holds for it: gh exited 0 and printed nothing, since it writes its report only to a terminal.

```sh
gh release download v2.98.0 -R cli/cli -p 'gh_*_linux_amd64.tar.gz'
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli > verified.out 2> verified.err; echo $? > verified.status
```

## no-attestation

jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz of sjawhar/jj's release v0.46.0-sami.20261128-120945, whose sha256 is 7de9194d37b14ff2c1dc9271fbfb1f72622653a686feb7f83e80c229d207e565, the archive the `jj` row of `.github/ci-tools.yaml` pins: that release carries no attestation, so GitHub's attestations API answered 404 for the archive's digest and gh exited 1.

```sh
gh release download v0.46.0-sami.20261128-120945 -R sjawhar/jj -p 'jj-v0.46.0-sami.20261128-120945-*-unknown-linux-musl.tar.gz'
gh attestation verify jj-v0.46.0-sami.20261128-120945-x86_64-unknown-linux-musl.tar.gz --repo sjawhar/jj > no-attestation.out 2> no-attestation.err; echo $? > no-attestation.status
```

## does-not-verify

The cli/cli archive of `verified`, with an attestation bundle whose signature is one byte changed: `gh attestation download` wrote the archive's two bundles, and the DSSE signature of the SLSA provenance one, which `gh attestation verify` enforces by default, had one base64 character moved to the next one of the alphabet, which changes one byte of the decoded signature.
gh found the signature invalid and exited 1.

```sh
gh attestation download gh_2.98.0_linux_amd64.tar.gz --repo cli/cli
python3 alter-bundle.py sha256:3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de.jsonl altered.jsonl
gh attestation verify gh_2.98.0_linux_amd64.tar.gz --repo cli/cli --bundle altered.jsonl > does-not-verify.out 2> does-not-verify.err; echo $? > does-not-verify.status
```

alter-bundle.py is a scratch script of INFRA-8091, kept with its evidence and not in this repository: it moves the 20th character of the `dsseEnvelope.signatures[0].sig` of each bundle whose payload's `predicateType` is `https://slsa.dev/provenance/v1`, and checks that one byte of the decoded signature moved.
