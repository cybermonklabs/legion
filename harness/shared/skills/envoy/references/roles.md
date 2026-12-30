# How a role claim lives

## Recover a claim

- **Resume from the shell.** A claim belongs to the session, not the process.
  `omp --resume` attempts to reclaim the role its transcript records, even after the reaper removes the old session's row.
- **Switch transcripts.** `/fork`, `/branch`, `/handoff` and other switches that carry the transcript attempt to move the role to the new ID.
  `/new` and `/resume` load an unrelated transcript and carry no role.
- **Read the holder state.** A holder past the live window is `unresponsive`. That alone does not release its role or prevent a soft claim under the rules below.
  For claim-release rules, see **Whether a session is live** in `skill://envoy`.
- **Automatic reclaim.** The listener grants a soft claim only in these cases:
  - The role is unheld or its holder is not `live`.
  - The holder is the session this one continues, such as a fork's parent. Their client instance IDs name the same process, or either session has no client instance ID.

  Any other `live` holder keeps the role.
  The listener refuses the claim and names the holder. The resumed session logs a warning and holds no role.
- **After a soft-claim refusal.** The session keeps running and stays registered without the role. It does not claim again at each heartbeat.
  Once the holder is no longer live, the Oh My Pi plugin tries to reclaim at the next session event, such as a switch or branch. The Claude Code channel tries again on an explicit `envoy_role_set` claim.
- **Explicit claim.** Only `envoy_role_set` is last-claim-wins. Running it again for a role this session holds is harmless.

## Read a holder from a shell

Without Envoy tools, use this Bash command if the shell has `ENVOY_URL` and `ENVOY_TOKEN_FILE` set.
The `<(...)` keeps the token out of `curl`'s arguments.

```sh
curl -sS -H @<(printf 'Authorization: Bearer %s' "$(< "$ENVOY_TOKEN_FILE")") "$ENVOY_URL/v1/roles/<role>" | jq -c '{holder, holder_state, reason, error}'
```

A Legion pod's shell has that file only if its daemon gives its pods the listener's bearer token.
Without the file, the listener refuses the shell request. Use `envoy_role_get` in a session with Envoy tools.
