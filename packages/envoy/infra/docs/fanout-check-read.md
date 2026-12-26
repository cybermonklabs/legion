# `envoy-infra fanout marks check-read`

[Envoy infrastructure](../README.md)

`envoy-infra fanout marks check-read` is the check mode of the fan-out's turn-on read.
It reaches one owner's Deployment by the path the turn-on read takes, before an owner-serves file names that owner, so an operator learns that the credential reaches that owner, and is refused another Deployment beside it, before the read depends on it.

```sh
envoy-infra fanout marks check-read --owner-serves-label <key> <project>/<location>/<cluster>/<namespace>/<deployment>
```

`--owner-serves-label` names the key of the Deployment's label that lists the owner-serves rules, such as `example.com/owner-serves`.
It is required and has no default.
The key is a Kubernetes label key: an optional prefix, a DNS subdomain of at most 253 characters, and `/`, then a name of 1 to 63 characters that starts and ends with a letter or digit and holds only those, `-`, `_` and `.` between.

The one argument after the flag is the target: the GKE cluster's project, location and name, then the namespace and name of the owner's Deployment, joined by `/`.
A target that does not split into exactly five parts, none of them empty, is malformed.
No `--owner-serves-label`, a key that is not a label key, or any other number of arguments is a usage error, which prints the usage on stderr, nothing on stdout, and exits 2.
`--help` prints the usage and exits 0.

## The steps

The command runs four steps, in this order:

| Step | What it does | It passes on |
| --- | --- | --- |
| `get_cluster` | GKE's `projects.locations.clusters.get` of `projects/<project>/locations/<location>/clusters/<cluster>`. | 200 with an `endpoint` and a `masterAuth.clusterCaCertificate` that holds a PEM certificate. |
| `get_deployment` | `GET https://<endpoint>/apis/apps/v1/namespaces/<namespace>/deployments/<deployment>`, trusting that CA alone. | 200. |
| `label` | Reads the label under the `--owner-serves-label` key of the Deployment `get_deployment` read, split on `.`, and makes no request. | The label holds all three of `restore-last-intent`, `lane-reader` and `owner-lane`. |
| `other_refused` | `GET` of the Deployment `envoy-turn-on-check-absent` in the same namespace. | 403 with a Kubernetes `Status` of reason `Forbidden` that names `envoy-turn-on-check-absent`, in `details.name`, or in its message where `details` names nothing. |

`get_cluster` takes the cluster's `endpoint`, never the DNS-based endpoint in `controlPlaneEndpointsConfig.dnsEndpointConfig`, and the command never uses the in-cluster configuration of the pod it runs in.

The Kubernetes reads do not follow HTTP redirects.
A redirect fails its step with the original HTTP status, without contacting the redirect destination or sending it the credential.

`get_deployment` and `other_refused` need that endpoint and CA, so a failed `get_cluster`, a 200 without either among them, skips both.

`label` needs the Deployment, so a failed `get_deployment` skips it; `other_refused` still runs.

A 404, a 403 with any other body, any other status, or no answer fails `other_refused`.

Each request has 30 seconds.

## The report

The command prints exactly one JSON object, on one line, on stdout, and nothing else there; stderr gets a text for people.

- `mode` is `check-read`.

- `target` is the argument as given.

- `ok` is true exactly when every step passed, which is when the command exits 0.

- `steps` holds the four steps in the order above, each once, each with `name` and `ok`.

- `http_status`, a number, is on a step that got an HTTP answer, and only there, so never on `label`.

- `error`, a text for people, is on a step that got no HTTP answer, such as a transport error or a timeout, and that step's `ok` is false.

- `skipped`, true, is on a step that did not run, whose `ok` is false and which has no `http_status`.

A program reads `ok`, `http_status` and `skipped` alone.

Every step passing, shown here across lines, exits 0:

```json
{
  "mode": "check-read",
  "target": "<project>/<location>/<cluster>/<namespace>/<deployment>",
  "ok": true,
  "steps": [
    { "name": "get_cluster", "ok": true, "http_status": 200 },
    { "name": "get_deployment", "ok": true, "http_status": 200 },
    { "name": "label", "ok": true },
    { "name": "other_refused", "ok": true, "http_status": 403 }
  ]
}
```

A refused Deployment read exits 1:

```json
{
  "mode": "check-read",
  "target": "<project>/<location>/<cluster>/<namespace>/<deployment>",
  "ok": false,
  "steps": [
    { "name": "get_cluster", "ok": true, "http_status": 200 },
    { "name": "get_deployment", "ok": false, "http_status": 403 },
    { "name": "label", "ok": false, "skipped": true },
    { "name": "other_refused", "ok": true, "http_status": 403 }
  ]
}
```

A refused cluster read exits 1 with `get_cluster` failed on its status and the other three steps skipped.

A malformed target or no credential exits 2 before any request, with `error` and an empty `steps`:

```json
{ "mode": "check-read", "target": "a/b", "ok": false, "error": "malformed_target", "steps": [] }
```

## Credentials

The command takes Application Default Credentials, with the scopes `cloud-platform` and `userinfo.email`, and asks the credential for an access token before its first request.
The Kubernetes requests carry that same token.
No credential found, or one that gives no access token, as in a pod with no ServiceAccount credential, is `no_credential`.
The command prints no part of the credential.

It opens no file but the credential file Application Default Credentials name, opens no NATS connection, and writes nothing.

## Exit codes

- `0`: every step passed.

- `1`: a step failed, or the report could not be printed.

- `2`: a usage error, a malformed target or no credential, each before any request.

## How the tests prove it

`TestTheCheckReadModeExitsByItsSteps`, in `fanoutcmd`, runs the command against two stand-ins.
The GKE stand-in answers from the captured cluster, `testdata/captured/cluster.json`, with its `endpoint` and CA rewritten to the Kubernetes stand-in, a TLS server that answers from the captured Deployment, 403 and 404 answers beside it.
Each stand-in answers only a request that carries the stand-in credential's token, and counts the requests it takes.
Each capture's `.source.md` says where it came from and how it was scrubbed.

Five committed cases in `testdata/check-read/` hold the arguments, the exit code and the exact stdout, which the test compares byte for byte:

- `all-pass.json` exits 0.

- `deployment-denied.json` answers `get_deployment` 403, skips `label`, passes `other_refused` and exits 1.

- `cluster-refused.json` answers `get_cluster` 403, skips the other three steps and exits 1.

- `malformed-target.json` and `no-credential.json` exit 2, and no stand-in takes a request.
  The no-credential case points `GOOGLE_APPLICATION_CREDENTIALS` at a missing file and runs the command's own credential lookup.

The cases without a vector check the report's fields:

- `other_refused` fails on a 404, and on a 403 with an empty body, with a plain-text body that names the probe, with a body that is no `Status`, with a `Status` of another reason, and with a `Forbidden` status naming another Deployment in `details` or in its message; it passes on a `Forbidden` status that names the probe in its message alone.

- A transport error fails `get_cluster` with an `error` and no `http_status`, and skips the other three steps.

- A cluster answer with no `endpoint`, and one with no CA, fails `get_cluster` with `http_status` 200, and the Kubernetes stand-in takes no request.

- A Kubernetes stand-in whose certificate the cluster's CA did not sign fails `get_deployment` and `other_refused` with an `error` and no `http_status`, and skips `label`; the TLS handshake fails before the stand-in takes a request.

- A Deployment whose label names two of the three rules, and one with no such label, fails `label` with no `http_status`, while the other three steps pass, and exits 1.

- A Deployment that holds the three rules under another key than the one passed fails `label` the same way, among such keys a name of 63 characters with no prefix and with a prefix of 253 characters.
  One that holds them under `example.org/owner-serves` and under no other key, in its labels and its `managedFields`, run with that key, passes every step and exits 0.

- Three more malformed targets, and a credential that gives no access token, exit 2 with no request.

- No `--owner-serves-label`, the flag with no value, a key that is not a label key (empty, an empty prefix or name, an upper-case prefix, two `/`, a name that starts with `-`, a name of 64 characters, a prefix of 254 characters), no target, two targets, and the target before the flag each exit 2 with nothing on stdout, the usage on stderr and no request.

`TestCheckReadRefusesKubernetesRedirects` runs both Kubernetes reads against redirects with status 301, 302, 303, 307 and 308.
Each status points to a plain-HTTP destination, a TLS destination outside the cluster CA, and a relative path on the cluster endpoint.
The test requires the original redirect status in the failed step and no request or credential at the destination.
Both reads also receive a 302 whose declared body length exceeds the bytes sent; each must retain the received status without reading that unused body.
Both reads also receive a 302 with a malformed, missing or empty `Location`; the failed step must retain that status.
`TestKubernetesReadCancellationStopsBodyRead` cancels a request after the Kubernetes server sends its headers; the body read must stop without waiting for the request timeout.

`TestCheckReadDoneRefusesARunStepAfterAFailedOne` checks the two constructors the report is built through.
`checkReadDone` derives each step's `ok` from its outcome and its rule, gives `label` and a skipped step no `http_status`, computes the top-level `ok`, and refuses a step that ran after its prerequisite failed and a step skipped after its prerequisite passed.
`checkReadRefused` writes `ok` false and an empty `steps`.
