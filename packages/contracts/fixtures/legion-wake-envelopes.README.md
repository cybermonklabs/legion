# legion-wake-envelopes.json

The Envoy listener's two stored copies of a wake report of a known project, for each project wake kind: `role_message`, `agent_message` and `followed_topic`.
Each kind holds its `shared` copy, on `notifications.legion.wake`, and its `project` copy, on the project's wake subject `notifications.legion.<project token>.wake`, each with the subject that stores it, its stream message id and its envelope as the stream holds it.
The two copies are one envelope but for its topic, which names the subject that stores the copy.

Each report has one key, which is the shared copy's stream message id and the envelope's `dedupe_key`.
The project copy's stream message id is that key, a colon, and the project's subject.
The envelope's `event_id`, and its `source_event_id`, which repeats it, are made from the key.
The key's last part is new for each report: for the role wake a new id, for the agent wake the dedupe key of the message to the session, and for the followed-topic wake the start of its interval in Unix seconds.
The message's dedupe key at the end of an agent wake's key can hold dots of its own, as a send's `agent.<session>.<idempotency key>` does; the fixture's agent message carries the key `fixture-agent-message`, which holds none.

No test of the Legion daemon reads this file yet.
It is for the daemon's future tests of its decoder for a project's wake subject, which the daemon does not read yet.

`TestTheProjectWakeFixtureIsTheListenersEnvelope` (`packages/envoy/cmd/listener/wake_fixture_test.go`) builds each kind from fixed inputs through the listener's own producers: the role `legion-acme-acme-1-reviewer`, the session `fixture-session`, whose Legion agent registry entry names the project `acme`, and the topic `notifications.team.fixture`.
It holds the listener's copies to this file field by field, but for the parts each report makes new.
It compares the stream message ids and the `dedupe_key` in full but for the key's last segment.
It does not compare the `event_id` and `source_event_id`, which are made from the whole key, the `trace_id`, or the time (`issued_at` and the payload's `at`).

The command that writes the file, from `packages/envoy`:

```sh
go test -count=1 -run '^TestTheProjectWakeFixtureIsTheListenersEnvelope$' ./cmd/listener/ -update
```

The command names its test with `-run` because the listener package's one `-update` flag also has `TestRecipientCountsEqualMainsOverOneThousandPublishes` write `packages/envoy/cmd/listener/testdata/recipient-counts-at-main.json`.
That file holds main's counts, so it is written only at the baseline commit that `packages/envoy/cmd/listener/testdata/README.md` names.
The same flag also has `TestTheTooLargeNoticeFixtureIsTheBuildersOwn` write `packages/contracts/fixtures/relay-too-large-notice.json` at the current tree, so the `-run` selection keeps that fixture unchanged too.
