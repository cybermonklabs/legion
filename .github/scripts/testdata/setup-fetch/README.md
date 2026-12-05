# Captured registry stderr fixtures for setup-fetch tests

Each `.stderr` file in this directory is the verbatim stderr of the named tool captured on a GitHub `ubuntu-24.04` runner (Ubuntu 24.04.5, Docker 28.0.4, skopeo 1.13.3, crane 0.22.1 from `.github/actions/install-crane`, buildx v0.39.1) on 2026-12-04 in scratch pull request cybermonklabs/legion#7139.

In the commands below, `<zero>` is `sha256:0000000000000000000000000000000000000000000000000000000000000000`, `<ci>` is `ghcr.io/cybermonklabs/legion/ci`, and `<nopkg>` is `ghcr.io/cybermonklabs/no-such-package-infra-7846`.
The 502 stand-in is a Python `http.server` listening on `127.0.0.1:5502` that answers every request with `502 Bad Gateway`.

## Run 47365470124, job 145153985682 (`captures`), 2026-12-04T15:44Z

- `skopeo-manifest-unknown.stderr`: `skopeo inspect --raw docker://<ci>@<zero>` (exit 1).
- `skopeo-no-package.stderr`: `skopeo inspect --raw docker://<nopkg>@<zero>` (exit 1).
- `skopeo-denied-creds.stderr`: `skopeo inspect --raw --creds x:y docker://<ci>@<zero>` (exit 1).
- `skopeo-502.stderr`: `skopeo inspect --raw --tls-verify=false docker://127.0.0.1:5502/x@<zero>` (exit 1).
- `crane-manifest-unknown.stderr`: `crane manifest <ci>@<zero>` (exit 1).
- `crane-config-unknown.stderr`: `crane config <ci>@<zero>` (exit 1).
- `crane-digest-unknown.stderr`: `crane digest <ci>@<zero>` (exit 1).
- `crane-manifest-no-package.stderr`: `crane manifest <nopkg>@<zero>` (exit 1).
- `crane-config-no-package.stderr`: `crane config <nopkg>@<zero>` (exit 1).
- `crane-manifest-badlogin.stderr`: `crane manifest <ci>@<zero>` after `crane auth login ghcr.io -u x` with a wrong password (exit 1).
- `crane-manifest-502.stderr`: `crane manifest --insecure 127.0.0.1:5502/x@<zero>` (exit 1).
- `crane-config-502.stderr`: `crane config --insecure 127.0.0.1:5502/x@<zero>` (exit 1).
- `crane-digest-502.stderr`: `crane digest --insecure 127.0.0.1:5502/x@<zero>` (exit 1).
- `crane-manifest-mismatch.stderr`: `crane manifest --insecure 127.0.0.1:5000/y@<digest>` against a local `registry:2` whose manifest blob on disk had bytes appended after push (exit 1).
- `buildx-manifest-unknown.stderr`: `docker buildx imagetools inspect --raw <ci>@<zero>` (exit 1).
- `buildx-format-unknown.stderr`: `docker buildx imagetools inspect --format '{{json .Manifest}}' <ci>@<zero>` (exit 1).
- `buildx-no-package.stderr`: `docker buildx imagetools inspect --raw <nopkg>@<zero>` (exit 1).
- `buildx-badlogin.stderr`: `docker buildx imagetools inspect --raw <ci>@<zero>` after `docker login ghcr.io -u x` with a wrong password (exit 1).
- `buildx-502-default.stderr`: `docker buildx imagetools inspect --raw 127.0.0.1:5502/x@<zero>` (exit 1).
- `buildx-502-insecure.stderr`: `docker buildx imagetools inspect --raw --builder ins 127.0.0.1:5502/x@<zero>` with a `docker-container` builder whose `buildkitd.toml` marks `127.0.0.1:5502` `http` and `insecure` (exit 1).
