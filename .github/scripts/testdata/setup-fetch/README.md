# Captured registry stderr fixtures for setup-fetch tests

Each `.stderr` file in this directory but the `docker-pull-job-*`, `bun-install-*` and `written-*` ones is the stderr of the named tool captured on a GitHub `ubuntu-24.04` runner (Ubuntu 24.04.5, Docker 28.0.4, skopeo 1.13.3, crane 0.22.1 from `.github/actions/install-crane`, buildx v0.39.1) on 2026-12-04 in scratch pull request cybermonklabs/legion#7139, verbatim but for one image name (below).
The `docker-pull-job-*` ones come from the logs of CI jobs (the last section), the `bun-install-*` ones from Bun in a Legion pod (the section before it), and the `written-*` ones were written by hand, not captured (the section after Docker's answer to a digest that does not match).

In the commands below, `<zero>` is `sha256:0000000000000000000000000000000000000000000000000000000000000000`, `<ci>` is `ghcr.io/cybermonklabs/legion/ci`, and `<nopkg>` is `ghcr.io/cybermonklabs/no-such-package-acme-7846`.
The 502 stand-in is a Python `http.server` listening on `127.0.0.1:5502` that answers every request with `502 Bad Gateway`.

As first recorded, `<nopkg>` ended in the deployment's Dispatch key in lower case.
This repository is public and names no such key (AGENTS.md, "Conventions"), so the five `*-no-package.stderr` captures and `written-skopeo-name-unknown.stderr` read `acme` where that key's project part stood, with its number kept, in the plain and the URL-encoded image name alike.
Nothing else in those files changed: each tool's words, error codes, statuses, digests and times, and each URL but the image name in it, are as captured or written, and no pattern the scripts match against these files names the image.
The bytes as captured are kept outside this repository, with the private evidence of the issue that [pull request #7157](https://github.com/cybermonklabs/legion/pull/7157) links.

## Run 47365470124, job 145153985682 (`captures`), 2026-12-04T15:44Z

Each command below exited 1.

| File | Command |
| --- | --- |
| `skopeo-manifest-unknown.stderr` | `skopeo inspect --raw docker://<ci>@<zero>` |
| `skopeo-no-package.stderr` | `skopeo inspect --raw docker://<nopkg>@<zero>` |
| `skopeo-denied-creds.stderr` | `skopeo inspect --raw --creds x:y docker://<ci>@<zero>` |
| `skopeo-502.stderr` | `skopeo inspect --raw --tls-verify=false docker://127.0.0.1:5502/x@<zero>` |
| `crane-manifest-unknown.stderr` | `crane manifest <ci>@<zero>` |
| `crane-config-unknown.stderr` | `crane config <ci>@<zero>` |
| `crane-digest-unknown.stderr` | `crane digest <ci>@<zero>` |
| `crane-manifest-no-package.stderr` | `crane manifest <nopkg>@<zero>` |
| `crane-config-no-package.stderr` | `crane config <nopkg>@<zero>` |
| `crane-manifest-badlogin.stderr` | `crane manifest <ci>@<zero>`, after `crane auth login ghcr.io -u x` with a wrong password |
| `crane-manifest-502.stderr` | `crane manifest --insecure 127.0.0.1:5502/x@<zero>` |
| `crane-config-502.stderr` | `crane config --insecure 127.0.0.1:5502/x@<zero>` |
| `crane-digest-502.stderr` | `crane digest --insecure 127.0.0.1:5502/x@<zero>` |
| `crane-manifest-mismatch.stderr` | `crane manifest --insecure 127.0.0.1:5000/y@<digest>`, against a local `registry:2` whose manifest blob on disk had bytes appended after the push |
| `buildx-manifest-unknown.stderr` | `docker buildx imagetools inspect --raw <ci>@<zero>` |
| `buildx-format-unknown.stderr` | `docker buildx imagetools inspect --format '{{json .Manifest}}' <ci>@<zero>` |
| `buildx-no-package.stderr` | `docker buildx imagetools inspect --raw <nopkg>@<zero>` |
| `buildx-badlogin.stderr` | `docker buildx imagetools inspect --raw <ci>@<zero>`, after `docker login ghcr.io -u x` with a wrong password |
| `buildx-502-default.stderr` | `docker buildx imagetools inspect --raw 127.0.0.1:5502/x@<zero>` |
| `buildx-502-insecure.stderr` | the same read through a `docker-container` builder named `ins`, whose `buildkitd.toml` marks `127.0.0.1:5502` `http` and `insecure` |
| `docker-pull-manifest-unknown.stderr` | `docker pull <ci>@<zero>` |
| `docker-pull-no-package.stderr` | `docker pull <nopkg>@<zero>` (a denial) |

## Docker's answer to a digest that does not match

Each command below exited 1, on the same kind of runner (Docker 28.0.4), against a local `registry:2` on `127.0.0.1:5000` whose blob of the pulled digest was changed on its disk after the push.

| File | Run, job | Command |
| --- | --- | --- |
| `docker-pull-manifest-mismatch.stderr` | 47369527190, 145168345014 (`mismatch`), 16:06Z | `docker pull 127.0.0.1:5000/y@<manifest digest>` of an image built `FROM scratch` with 2 MB of random bytes, pushed, removed from the daemon, and its manifest blob given a newline and a space at its end |
| `docker-pull-layer-mismatch.stderr` | 47373701722, 145183091376 (`layer`), 16:35Z | `docker pull 127.0.0.1:5000/z@<manifest digest>` of an image `crane append --insecure` made of a 3 MB random layer the daemon never held, that layer's blob with one byte flipped |

## Written, not captured

No captured file holds these answers, so each was written by hand.

`written-name-unknown.stderr` was written from the exact text that `.github/scripts/gh-read.sh#gh_read_registry_answer`'s list for a read after a write matches, and the loops of the push and index steps match.

| File | Text |
| --- | --- |
| `written-name-unknown.stderr` | the registry's JSON error body for a repository name it does not know, as the OCI distribution spec gives it: the code `NAME_UNKNOWN` with that spec's message, `repository name not known to registry`. skopeo 1.13.3 prints a body it parses as that message alone, or as `name unknown: <message>` where the registry's message differs, so the file stands for a tool or a registry that hands the code on as the registry wrote it |

Each `written-skopeo-*` file is the one line skopeo 1.13.3 writes to stderr when `skopeo inspect --raw docker://<image>@<zero>`, the push steps' read, is answered with a registry error whose message is its code's default message.
Its `time` and its image are chosen; the rest is the text that skopeo v1.13.3's source and the code its `go.mod` pins, containers/image v5.26.2, docker/distribution v2.8.2 and logrus v1.9.3, write, read from skopeo's tag and its `vendor/` directory:

- containers/image's `fetchManifest` (`docker/docker_client.go`, line 891) returns `reading manifest <tag or digest> in <name>: <error>` for an answer that is no 200, the error from `registryHTTPResponseToError` (`docker/errors.go`), which writes an `errcode.Error` whose message equals its code's default message as that message alone, with no code (`err = fmt.Errorf("%s%.0w", e.Message, e)`).
- Its `newImageSource` (`docker/docker_image_src.go`, line 105) returns that error as it is where no mirror is configured, and skopeo's `(*inspectOptions).run` (`cmd/skopeo/inspect.go`, line 100) wraps the image source's failure as `Error parsing image name "<image name>": <error>`.
- skopeo's `main` (`cmd/skopeo/main.go`, line 132) hands the error to `logrus.Fatal`, whose text formatter writes `time="<time>" level=fatal msg="<message>"` with each `"` of the message escaped, as the captured `skopeo-manifest-unknown.stderr` shows.
- docker/distribution v2.8.2 registers the default messages: `repository name not known to registry` for `NAME_UNKNOWN` (`ErrorCodeNameUnknown` in `registry/api/v2/errors.go`), and `authentication required` for `UNAUTHORIZED` and `requested access to the resource is denied` for `DENIED` (`ErrorCodeUnauthorized` and `ErrorCodeDenied` in `registry/api/errcode/register.go`).

| File | Code | Image |
| --- | --- | --- |
| `written-skopeo-name-unknown.stderr` | `NAME_UNKNOWN` | `<nopkg>` |
| `written-skopeo-unauthorized.stderr` | `UNAUTHORIZED` | `<ci>` |
| `written-skopeo-denied.stderr` | `DENIED` | `<ci>` |

## Bun's answers

Each file below is the verbatim stderr of Bun 1.4.4's `bun install --frozen-lockfile`, captured in a Legion pod; each run exited 1.

The two registry answers were captured on 2026-12-04.
The project's `package.json` depends on `is-number` 7.0.0, and its `bun.lock` was written by `bun install` against npm's registry.
Then `NPM_CONFIG_REGISTRY=http://127.0.0.1:<port>/ BUN_INSTALL_CACHE_DIR=<an empty directory> bun install --frozen-lockfile` ran against a local stand-in that answers every GET with one status, and printed one line.

| File | The stand-in's answer |
| --- | --- |
| `bun-install-404.stderr` | `404` |
| `bun-install-503.stderr` | `503` |

`bun-install-frozen.stderr` was captured on 2026-12-05, with no registry.
The project's `package.json` depends on `a` as `file:./a`, and `BUN_INSTALL_CACHE_DIR=<a directory of its own> bun install` wrote its `bun.lock`.
Then the manifest gained `b` as `file:./b`, and `BUN_INSTALL_CACHE_DIR=<the same directory> bun install --frozen-lockfile` ran.

## The daemon's faults of the network in the window's job logs

Each `docker-pull-job-<id>.stderr` is the one `Error response from daemon:` line of a failed pull of `<ci>` in job `<id>`'s log, without the runner's timestamp, read with `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<id>/logs` on 2026-12-04: a client timeout in jobs 141735185798 and 144549154697, an EOF in jobs 143629030822 and 143639235624.
