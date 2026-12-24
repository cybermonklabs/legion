# Legion actor runtime

The daemon owns one Agent Substrate actor per issue. A role launch stores the actor name before requesting creation and records the returned unique identifier before mutating the actor. After a daemon restart, it reads the recorded actor rather than creating a replacement.

## Runtime configuration

Select the `runtime.actors` mapping only on a stack approved for actor placement. Set `api_address` and `api_audience` for the Substrate control service. Use `legion-<project token>` as the `atespace`, with the released `issue_template` and `controller_template`. The daemon uses its Google identity to call Substrate over TLS. The actor does not receive this identity.

`egress` names each destination by exact DNS name, with a port where it is not 443. `daemon_stream` names the daemon's HTTPS listener. Set the daemon's certificate and key, and configure `stream_ca_file` as the corresponding authority bundle path inside the guest. The worker stream uses secure WebSocket at `/stream`; the gateway passes TLS through without decrypting it. The egress policy uses the session store's front door, not its database or connection pooler.

The held launch starts PID 1 so Substrate can provision the external volume. The launcher waits for its token; no role starts at this point. Set `volume_issuer_url` to the exact HTTPS claim endpoint, `volume_issuer_ca_file` to its serving authority bundle, and `volume_issuer_token_file` to a projected service-account token with the `actor-claim-writer` audience. The daemon rereads that file for each request. The issuer returns the claim for the held actor and its exact external volume. The start-token Job uses that claim, a digest-pinned `start_token_image`, and the configured `start_token_worker_class` in `actor-start-token`. The daemon does not create or guess a volume or claim name.

## Reading state and protecting work

In `legion state` JSON, an issue that holds an actor includes `actor.uid`, `actor.atespace`, `actor.state`, and its active transition `actor.phase`. A quiet issue's actor can retain memory instead of restarting its roles; the actor owner records an owed wake until the same issue runs again. A normal cleanup must obtain a positive clean-workspace answer for the held actor. A missing or unreadable answer keeps the volume.

See [Idle release](idle-release.md) for the admission conditions and wake path. This runtime does not replace the host's tmux runtime.
