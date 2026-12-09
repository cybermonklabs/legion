# legion-wake-envelopes.json

The Envoy listener's two stored copies of a wake report of a known project, for each project wake kind: `role_message`, `agent_message` and `followed_topic`.
Each kind holds its `shared` copy, on `notifications.legion.wake`, and its `project` copy, on the project's wake subject `notifications.legion.<project token>.wake`, each with the subject that stores it, its stream message id and its envelope as the stream holds it.
The two copies are one envelope but for its topic, which names the subject that stores the copy.
The project copy's stream message id is the shared copy's, a colon, and the project's subject.

A Legion daemon's tests decode these envelopes where the daemon reads a project's wake subject.

`TestTheProjectWakeFixtureIsTheListenersEnvelope` (`packages/envoy/cmd/listener/wake_fixture_test.go`) builds each kind from fixed inputs through the listener's own producers: the role `legion-acme-acme-1-reviewer`, the session `fixture-session`, whose Legion agent registry entry names the project `acme`, and the topic `notifications.team.fixture`.
It holds the listener's copies to this file field by field, but for the fields each report makes new: the event id and what is made of it (the source event id, the dedupe key and the stream message ids), the trace id, and the time (`issued_at` and the payload's `at`).

The command that writes the file, from `packages/envoy`:

```sh
go test -count=1 -run '^TestTheProjectWakeFixtureIsTheListenersEnvelope$' ./cmd/listener/ -update
```
