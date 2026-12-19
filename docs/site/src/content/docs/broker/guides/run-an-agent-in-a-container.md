---
title: Run an agent in a container
description: Give an agent in a container (a box) its own signing key, enroll it through the machine's helper, keep its lease alive, and end it.
sidebar:
  order: 11.5
---

An agent in a container on a machine, a **box**, signs its broker calls with a key of its own
rather than asking the machine's helper to sign for it. The machine's helper still enrolls it,
under the machine's login, so the box holds nothing but its key and its enrollment id. This guide
needs a machine that is already [logged in](/legion/broker/guides/log-a-machine-in/), with its
helper running.

The box's key directory is shared: the box keeps its key there, and the enrollment on the machine
writes the enrollment id beside it. Mount a directory of the machine into the container (a tmpfs
is best, since the key never needs to outlive the box) and point `AGENT_SECRETS_KEY_DIR` at it on
both sides. The box also needs `AGENT_SECRETS_URL`, the broker's address.

## 1. Make the box's key, inside the box

```console
$ agent-secrets keygen --out "$AGENT_SECRETS_KEY_DIR"
8fa_6Q6_dZjxymPd1gyObzWQpCn06S3L9L2PqZzN5dM
```

`keygen` writes `key.pem` (readable by its owner alone) and prints the key's thumbprint.

## 2. Enroll it, on the machine

Name the box with a runtime id that stays the same for its whole life (its container id, say), and
pass the thumbprint:

```console
$ agent-secrets enroll --helper --runtime-id example-box-1 --thumbprint 8fa_6Q6_dZjxymPd1gyObzWQpCn06S3L9L2PqZzN5dM
edd9a18c-41ff-46f9-8a15-bddb30f0abc3
```

The helper enrolls the box under the machine's login, as a `session` like any other session on the
machine, and `enroll` writes the enrollment id to
`$AGENT_SECRETS_KEY_DIR/enrollment`, where the box reads it. A box that may start before this, such
as one whose agent connects at launch, needs its launcher to create
`$AGENT_SECRETS_KEY_DIR/enrollment.pending` before the box starts and remove it once `enroll` has
written the id. While that file is there, and for up to 160 seconds, a call waits up to
`AGENT_SECRETS_ENROLL_WAIT` (20 seconds by default) for the enrollment, and says on stderr that it
waits and for which of `key.pem` and `enrollment`. Without it, a call made before enrollment fails
at once.

`enroll` waits up to 30 seconds for the helper's answer, and the helper ends its call to the
broker after 20 seconds. If `enroll` fails with `ENROLL_OUTCOME_UNKNOWN`, or says
`the helper gave no answer`, it did not get the broker's answer: the broker may have made the
enrollment, and `enroll` wrote no id. Run the same command again. If the broker made the
enrollment, it answers with that enrollment, and `enroll` prints and writes its id as above
([troubleshooting](/legion/broker/guides/troubleshooting/#an-enroll-or-unenroll-with-an-unknown-outcome)).

## 3. Keep its lease alive, inside the box

An enrollment is leased for `BROKER_LEASE_SECONDS` (the
[configuration reference](/legion/broker/reference/config/) gives its default). Run
`agent-secrets renew` in the box for its whole life; it renews the lease until it is stopped:

```sh
agent-secrets renew &
```

The box's agent then uses secrets as any session does:

```console
$ agent-secrets self
enrollment_id: edd9a18c-41ff-46f9-8a15-bddb30f0abc3
kind: session
operator: ada@example.com
projects: -
lease_expires_at: 2026-10-03T03:39:03Z
source: the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
$ agent-secrets DEMO_READ_TOKEN -- printenv DEMO_READ_TOKEN
agent-secrets: DEMO_READ_TOKEN from the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
demo-read-token-value
```

## Its sessions' Dispatch tokens

An Oh My Pi session in the box needs a Dispatch access token of its own session name for Dispatch and the Envoy hub.
The box holds no credential of the person whose machine login enrolled it, so the session's Dispatch and Envoy plugins trade the box's enrolled key for that token at the broker's token exchange.
Set `AGENT_SECRETS_MACHINE_IDENTITY=enrollment` in the environment of that session, beside `AGENT_SECRETS_URL` and `AGENT_SECRETS_KEY_DIR`.
Only those plugins trade it: `agent-secrets` and every other Go tool refuse that value, so set it for the session alone and not for the whole box.
Each trade signs a new assertion with `key.pem`, naming the id in `$AGENT_SECRETS_KEY_DIR/enrollment`, and signs the trade's DPoP proof with the same key.
The broker answers the token of the session the enrollment names, acting as the person whose machine login enrolled the box, bound to the box's key, and living no longer than the enrollment's lease.
Once the enrollment, or the machine login that made it, is revoked, the broker answers the token inactive.
The revoke deactivates the token in the database itself, so a broker of an earlier release, during a rolling update or after a rollback, refuses it too.

So enroll the box under the session's name, with `--session-id`, and keep its lease renewed (step 3):

```console
$ agent-secrets enroll --helper --runtime-id example-box-1 --thumbprint 8fa_6Q6_dZjxymPd1gyObzWQpCn06S3L9L2PqZzN5dM --session-id example-session
edd9a18c-41ff-46f9-8a15-bddb30f0abc3
```

A box whose enrollment names no session trades nothing (`invalid_grant`), and neither does one whose enrollment has been revoked or whose lease has run out.
A trade that names another session than the enrollment's is refused `invalid_grant`.
The enrollment holds the session's name for the person, so the machine's own identity is refused that name ([Sessions and enrollment](/legion/broker/concepts/#sessions-and-enrollment)).

## When the box stops

Unenroll it from the machine when the container exits; it prints nothing and exits 0, and the
broker revokes the box's grants and cancels its pending requests at once:

```sh
agent-secrets unenroll --helper --enrollment edd9a18c-41ff-46f9-8a15-bddb30f0abc3
```

A box nobody unenrolls ends anyway once `agent-secrets renew` stops. Its lease lapses
`BROKER_LEASE_SECONDS` after the last renewal, and from then on every call it makes is refused:

```console
$ agent-secrets self
agent-secrets self: proof invalid: not live (PROOF_INVALID) (answer <answer id>); asked the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
```

The answer id names the broker's log line for that refusal
([Refusals and the answer id](/legion/broker/operate/#refusals-and-the-answer-id)). On its next
run, within `BROKER_SWEEP_SECONDS`, the broker's sweep ends the enrollment: its grants are
revoked, its pending requests are cancelled and leave the approver's Inbox (approving one now
answers `request is already decided`), and the broker logs one JSON line, here with its time left
out:

```json
{"time":"<time>","severity":"INFO","message":"broker sweeper: ended an enrollment whose lease lapsed","enrollment_id":"edd9a18c-41ff-46f9-8a15-bddb30f0abc3","kind":"session","runtime_id":"example-box-1","slot":"","lease_expired_at":"2026-10-03T03:39:03.386Z","grants_revoked":1,"requests_cancelled":1,"left_dormant":false,"handed_to":""}
```

A lapsed lease cannot be renewed: to use the box again, start over from step 1 with a new key.

An enrollment whose id the launcher never learnt ends the same way. If `enroll` ended with an
unknown outcome and the launcher did not run it again, the launcher has no id to unenroll, and
nothing renews that enrollment. If the broker made it, its lease lapses `BROKER_LEASE_SECONDS`
after the broker made it, and the sweep ends it.

An outage of the broker itself is different. If the box's lease runs out while no broker is
serving (every broker process down, or the database out of reach), the lease stays live and the
sweep does not end it. Once a broker serves again, the box's running `agent-secrets renew` renews
as before ([when no broker is serving](/legion/broker/concepts/#when-no-broker-is-serving)). A
broker that runs but that the box cannot reach still ends the lease.
