# Codex `/new` outside a pod, with and without a role

Two new selections cover the architect's rule ([comment](dispatch://INFRA-8612/comment/060ab97a-eccf-4216-8cfb-7687cec7c499)): a message that Codex does not have yet goes to the new session only if that session holds a role.
Without a role it stays with the older session.
The fixture has passed source review, bundle construction, selector validation and driver-only type checking; neither selection nor its control has run on a host.

| Selection | Expected |
| --- | --- |
| `handled/new-thread-role-held` | Each waiting message shows once, in the new thread, after its first prompt. The role and new role mail are with the new session. |
| `handled/new-thread-role-absent` | No waiting message shows in either thread. After a person resumes the older session, each shows once there. The new session's own message stays in its own thread. |

No existing selection covers this. `new-thread-interrupted` waits until Codex has the message in its queue, and claims no role. `new-thread-unloaded` claims no role. `pod-new-thread` runs in a pod. `follows/new-session` has no waiting mail at the switch.

## Composition

1. Copy `host-records-codex-role-new.ts` into the driver's `scripts/e2e/lib`.
2. `python3 codex-role-new-wire.py wire <driver>/scripts/e2e/lib`. It registers both selections and exports eight existing declarations of `host-records-codex-pod.ts`. It checks every anchor before it writes.
3. Run each selection from a checkout with the product and the driver:

```
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule new-thread-role-held --evidence-dir <new directory>
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule new-thread-role-absent --evidence-dir <new directory>
```

Placement is local and the store is file. There is no `--base`, no proof patch, no proof hook and no new environment variable. `HOST_RECORDS_CODEX_LAYOUT_FILE` must be unset.

## The cut

The driver stops the plugin's own `codex queue` process with SIGSTOP, through the existing `QueueWatch`. The plugin starts one such process at a time, so later mail waits behind it in the plugin's memory. The driver then types `/new` and sends a session message, a topic message and, with a role, a role message. The new thread's first prompt comes after that.

The run is refused unless both looks, before the first prompt and once the new session is registered, show all of this:

- the same queue process, still stopped, under the same plugin process;
- for each later message: no file in `waiting` or `queued`, no attempt in `sent`, no queue process, no row in Codex's queue, no line in a rollout and no `done`;
- for the stopped message: one attempt for the older thread, no row in Codex's queue and no line.

The first look also needs the plugin's `received` for each frame, and no `done` or `nak`. The run is refused too if the Codex process changes, or if Codex or a plugin has `AGENT_SESSION_OMP_ID` or `CODEX_ENVOY_POD_REGISTRATION_PID`.

The plugin ends the stopped process itself, 30 seconds after its start (`QUEUE_RUN_MAX_MS`). The driver does not continue or end it. In a saved pod run of this same stop, the listener delivered to the new thread about 3 seconds after the stop, so 30 seconds should be enough. That is an inference for this run.

The role is claimed by the real `envoy_role_set`. The fixture reads the holder from the listener, and the role record that the plugin saved. It writes neither. `role-new.jsonl` holds each look. It holds no value of an environment variable and no credential.

## Why the topic message decides

With a role there are two ways into the new thread. The plugin can pass on what it holds (`decideTake` answers `next`). The listener also copies the older session's unread direct and role mail to its successor (`takenFrame` in `role_takeover.go`). It does not copy topic mail. So only the topic message shows that the plugin's own rule worked. Direct and role mail could arrive by the copy and hide a fault.

## The control

```
python3 codex-role-new-wire.py control --repo <repository> --product <full commit of the positive product> --out <new directory>
```

It writes `codex-held-role-as-none.patch` and `manifest.json`. The patch changes the last two lines of `decideTake` in `packages/claude-envoy/src/codex/codex-take-rule.ts`, so that a held role outside a pod is treated as no role. Expected failure of `new-thread-role-held`:

> A message that Codex did not have at /new did not reach the new session that holds the role: topic

It counts only if both looks passed, the new session held the role, the new role mail showed, and the topic message has no line, no attempt and no queue process in either thread. The manifest lists what does not count. `new-thread-role-absent` should pass unchanged on the control product.
The unmodified product at the same head must pass, or fail only with `The new session showed a message more than once`, before this control can qualify.
That later failure follows the assertions that the topic arrived through the plugin's move, not a follow; an unrelated setup or routing fault does not qualify the control.

## A possible failure of the product

From the source, not from a run: `new-thread-role-held` can fail on the product because the session and role messages show twice in the new thread.
The plugin passes on each message under the older session's identity, and `codex-takes.ts` saves no held input for it, since that needs the new session's identity.
The listener's copy names the new session, so it cannot match the moved message's identity regardless of which arrives first.

That failure has its own words, `The new session showed a message more than once`, and comes only after every message has arrived. It is a finding about the product, not a control result. The approved limit on repeats covers a message that the ended session had handled. These were not handled.

## Limits

- A person's message is not covered. It takes another path at the switch, and the architect names only messages that are not in the queue.
- The held selection does not bring the messages again. The older session can also show the topic message if somebody resumes it, since the listener has no `done` for it. The fixture does not judge that.
- The stopped-run message is direct and reaches the new thread through the listener's copy; the fixture does not cover a topic message whose own queue run was stopped.
- A step that fails before the cut is a refusal, also where the product caused it. A role that does not move to the new session is a failure.

## Still needed

Run both selections and the genuine control on GitHub with Codex 0.171.0 at the final frozen D head.
