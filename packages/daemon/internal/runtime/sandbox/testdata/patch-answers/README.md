# Kubernetes' answers to the writes of the gateway-class mark

The daemon writes the pod-template label `legion.dev/gateway-class: high` and its counter annotation `legion.dev/gateway-class-seq` on a Sandbox with JSON patches, and branches on what the API server answers.
Its mark-write tests read the answers here, which a real API server gave, not answers a test's author wrote.

[`scripts/e2e/sandbox-patch-answers-kind.sh`](../../../../../../../scripts/e2e/sandbox-patch-answers-kind.sh) captures them on a throwaway kind cluster of a GitHub-hosted runner:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=sandbox-patch-answers-kind
gh run download <run> -R cybermonklabs/legion     # the evidence directory: these files, versions.txt and the transcript
```

The cluster runs kind v0.33.0 on its node image `kindest/node:v1.37.0` (the copy `.github/ci-images.yaml` makes by digest) with Agent Sandbox v1.0.3;
the run's `versions.txt` names the kind, the kubelet, the API server and the Agent Sandbox controller it ran.

Captured by run: https://github.com/cybermonklabs/legion/actions/runs/47306419164 (kind v0.33.0, kubelet and API server v1.37.0, Agent Sandbox v1.0.3), at commit 7385965352e162d4d73464ad7cfe37fe9254fc95.

## Files

- `root-marked-sandbox.json`, the input:
  the golden `root` manifest (`../golden/root.json`) with `legion.dev/gateway-class: high` among its pod template's labels, `legion.dev/gateway-class-seq: "1"` among its annotations, and `operatingMode: Suspended`, so no pod starts.
  The script creates it in the `legion` namespace.

- `stored-template.json`: a GET of that Sandbox right after its create, the Sandbox as the API server stores it.

- `test-failed-seq.json`: a JSON patch whose first op tests the counter annotation at a stale `"0"`, then replaces it.

- `test-failed-uid.json`: a JSON patch whose first op tests `/metadata/uid` at another uid, then replaces the counter.

- `test-failed-resourceversion.json`: a JSON patch whose first op tests `/metadata/resourceVersion` at an earlier version of the Sandbox, then replaces the counter.

- `admission-denied.json`: a patch that takes the label and the counter off, whose tests of the uid and the counter hold, denied by a `ValidatingAdmissionPolicy` and its binding that refuse any change of the template's `legion.dev/gateway-class`.

- `forbidden.json`: that patch, sent as the ServiceAccount `legion/no-grant`, which no grant lets patch a Sandbox, refused by RBAC.

- `not-found.json`: that patch, of a Sandbox name the API server does not hold.

- `already-exists.json`: a create of `root-marked-sandbox.json` again, whose name the API server holds.

- `too-many-requests.json`: a GET of the Sandbox as the ServiceAccount `legion/apf-limited`, which a FlowSchema sends to a priority level that seats none of its requests, refused by API Priority and Fairness.

Each answer is one JSON object:

```json
{"code": 422, "headers": {"Content-Type": "application/json"}, "body": {"kind": "Status", "...": "..."}}
```

`code` is the HTTP status, a number.
`headers` holds `Retry-After` and `Content-Type`, each only where the API server sent it.
`body` is the body parsed as JSON, or the string the API server sent where the body is no JSON.

What the captured answers show, which the daemon's writer must read rightly:

- A failed `test` of a JSON patch, of the counter, the uid or the resourceVersion alike, answers 422 with reason `Invalid`, the generic message `the server rejected our request due to an error in our request` and empty `details`.

- The admission denial answers 422 with reason `Invalid` too, so its status and reason alone do not tell it from a failed `test`: its message and `details.causes` name the `ValidatingAdmissionPolicy` and its binding.

- API Priority and Fairness's 429 is no Kubernetes `Status`: its body is the text `Too many requests, please try again later.` with `Content-Type: text/plain; charset=utf-8` and `Retry-After: 1`.

- `stored-template.json`'s pod template is the input's byte for byte once both are sorted (`jq -S .spec.podTemplate root-marked-sandbox.json` and `jq -S .body.spec.podTemplate stored-template.json` print the same text, since an answer holds the Sandbox under `body`): the API server adds no default to a Sandbox's template.

To refresh them, run the script again, copy the input and the nine answers of its evidence directory over these files, and name the run above.
