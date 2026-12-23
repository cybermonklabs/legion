# Actor credential verifier

Run `actorcheck serve --config /etc/actorcheck/config.json`.
The command binds the configured listeners and prints one JSON line with `listen` and, if configured, `remote_listen`.
Probe `GET /healthz` on the local listener with its configured scheme.
Keep the local listener private to the gateway or spend relay; it authenticates the actor credential, not the service that submits the check.

## Production

This example delegates only the staging actor gateway origin.
Replace the `.example` names with the deployment's actual origins and service names. Do not replace an actor-facing origin with an upstream address.

```json
{
  "listen": "0.0.0.0:8443",
  "tls_cert_file": "/var/run/actorcheck/local-tls/tls.crt",
  "tls_key_file": "/var/run/actorcheck/local-tls/tls.key",
  "cipher_url": "https://cipher.production.example",
  "cipher_account_token_file": "/var/run/actorcheck/cipher/token",
  "mapping_issuer": "cipher-actor:production",
  "local_origins": ["https://gateway.production.example", "https://spend.production.example"],
  "delegates": {
    "https://actors.gateway.staging.example": {
      "url": "https://actorcheck.staging.example/v1/check",
      "audience": "https://actorcheck.staging.example",
      "mapping_issuer": "cipher-actor:staging"
    }
  },
  "replay": {
    "nats_url": "nats://envoy-hub.envoy.svc.cluster.local:4222",
    "nats_token_file": "/var/run/actorcheck/nats/token"
  }
}
```

Give this workload its own Google service account, such as `actorcheck@production-example.iam.gserviceaccount.com`.
The verifier asks the Google metadata service for an ID token for the configured peer audience.
That token is the only `Authorization: Bearer` credential sent to the staging verifier.
The actor's Cipher token and proof stay in the JSON body.
Request paths are not rewritten, and the HTTP client does not follow redirects.

## Staging

The local and delegation listeners use separate sockets. Publish only the delegation listener on the staging private attachment.
The local service can also check the staging actor gateway origin; neither listener makes an outbound delegation.

```json
{
  "listen": "0.0.0.0:8443",
  "tls_cert_file": "/var/run/actorcheck/local-tls/tls.crt",
  "tls_key_file": "/var/run/actorcheck/local-tls/tls.key",
  "cipher_url": "https://cipher.staging.example",
  "cipher_account_token_file": "/var/run/actorcheck/cipher/token",
  "mapping_issuer": "cipher-actor:staging",
  "local_origins": ["https://actors.gateway.staging.example", "https://spend.staging.example"],
  "remote": {
    "listen": "0.0.0.0:9443",
    "tls_cert_file": "/var/run/actorcheck/remote-tls/tls.crt",
    "tls_key_file": "/var/run/actorcheck/remote-tls/tls.key",
    "audience": "https://actorcheck.staging.example",
    "caller_email": "actorcheck@production-example.iam.gserviceaccount.com",
    "origins": ["https://actors.gateway.staging.example"]
  },
  "replay": {
    "nats_url": "nats://envoy-hub.envoy.svc.cluster.local:4222",
    "nats_token_file": "/var/run/actorcheck/nats/token"
  }
}
```

The remote listener requires a Google-signed, unexpired ID token with the exact configured audience and a verified email matching `caller_email`.
Only after that check does it consider the original origin and look up the actor token in staging Cipher.

## Listener certificates and service identity

- The `cipher_account_token_file` contains a projected credential for a Cipher account with the `listener` introspection role. It is not the actor token, the Google ID token, or the NATS credential.
- The delegation listener always requires Transport Layer Security (TLS). Nonloopback local listeners also require TLS. Plain HTTP to Cipher is accepted only at a numeric loopback address, for an isolated test.
- Outbound HTTPS to Cipher and the configured peer uses the container's system trust and checks the server name. For a private certificate authority, add its root to system trust (or set Go's `SSL_CERT_FILE` to a bundle that also keeps the public roots). A `tls://` NATS connection uses the same system trust and checks the configured hostname.
- Mount each TLS Secret as a directory, not as individual `subPath` files. On a full handshake, the verifier checks for changes and loads a new matching certificate and key without a restart. If replacement is in progress, it keeps the last matching pair and checks again at the next full handshake.

## Replay protection

Provision the declared NATS JetStream stream `KV_actorcheck_replay` on each Cipher deployment's hub. Both verifier listeners and all replicas checking a given issuer use that stream. The examples assume production and staging use different NATS accounts or hubs.

Configure file storage, limits retention, and a four-minute time to live. Do not configure deletion markers or limits that discard live records to make room for new ones. If storage is full or unreachable, the verifier refuses the check rather than accepting a proof it could not record. Do not purge or replace the bucket during the validity window of a proof it may hold.

The runtime identity publishes only `$JS.API.STREAM.INFO.KV_actorcheck_replay` and `$KV.actorcheck_replay.*`, and subscribes to `_INBOX_envoy._actorcheck.>` for replies. Bucket provisioning and administration use a different identity. `nats_token_file` is a projected service token for the NATS authorization callout. The credential reader and connection keeper pick up token rotation.

Use the cluster network policy to restrict the verifier to its own hub. Outside a loopback test, plain NATS is accepted only at `nats://envoy-hub.envoy.svc.cluster.local:4222`. The hop carries the short-lived projected NATS token and spent-proof keys, not the actor's token, proof or the verifier's Google bearer. Use `tls://` on any other nonloopback hub.

The `replay` setting is required even on loopback. To run the binary in an isolated test, point it at a test JetStream server with a file-backed bucket.

## Check requests

Send `POST /v1/check` with `Content-Type: application/json`. Supply `token`, `dpop`, `method`, and `url` as strings: the actor's opaque Cipher token, the Demonstrating Proof of Possession (DPoP) proof, and the original method and actor-facing HTTPS URL. Keep the escaped path exactly as sent. Query and fragment are ignored for the proof comparison.

A complete `200` answer returns `session`, `owner`, `actor_uid`, `binding_generation`, `person`, `projects`, and `mapping_issuer`. The actor UID comes from the live Cipher binding. The issuer label is configured on the answering deployment or, for a delegated result, on the outbound route. No other response authorizes the request. For an inactive token, the verifier replies `401` with `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`. Pass that code to the actor for renewal. Do not cache the answer or retry the check with the same proof. Do not log the body or the authentication headers on either hop.
