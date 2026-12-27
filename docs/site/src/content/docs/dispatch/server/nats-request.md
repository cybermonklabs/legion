---
title: Asking the role service
---
## Asking the role service from the command line

`envoy-dispatch nats-request` sends one request to Envoy's role service as Dispatch and prints the answer.
Run it from the image and with the environment of the Dispatch you want to check:

```sh
printf '%s' "$request" | envoy-dispatch nats-request \
  --subject envoy.roles.v1.read.dispatch.host%2Eexample --timeout 10s
```

The command reads the request's bytes from standard input and changes nothing in them.
It knows neither the request's format nor the answer's.

`--subject` takes two endpoints: `envoy.roles.v1.send.dispatch.<caller>` and `envoy.roles.v1.read.dispatch.<caller>`.
`<caller>` is one subject token, with no dot and no wildcard.
In a deployment it is Dispatch's identity: `ENVOY_MACHINE_ID` with each dot written `%2E`.
The command refuses every other subject before it connects, and names the two endpoints.

It connects as the server does: to the servers `NATS_URLS` or `envoy.json` names, with the credential the server takes from its environment, and with reply inboxes under `DISPATCH_INBOX_PREFIX`.
It opens no database.

`--timeout` is required.
It bounds the whole wait after standard input ends, the connection included.

### The answer

An answer is one line of JSON on standard output:

```json
{"reply_subject":"_INBOX_envoy.dispatch.host%2Eexample.request","subject":"_INBOX_envoy.dispatch.host%2Eexample.request","headers":{"X-Example":["value"]},"body_base64":"cGluZw=="}
```

- `reply_subject`: the reply inbox this request used.

- `subject`: the subject the answer came on.

- `headers`: each header's values, in order, or `{}` for an answer with no header.

- `body_base64`: the answer's exact bytes.

### Exit codes

- `0`: the role service answered.
  An answer that refuses the request exits 0 too, since the command does not read the body.

- `1`: no answer came.
  Nothing is on standard output.
  Standard error names the request's `reply_subject` and the reason:
  `no responder` where nothing listens on the endpoint, `timeout`, or the server's refusal of the publish.
  After a timeout, the role service may still have acted on the request.

- `2`: the command refused its arguments or its settings and did not connect.
