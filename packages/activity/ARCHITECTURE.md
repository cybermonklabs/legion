# Activity architecture

Activity explores Dispatch issue trees, delivery records, and sessions running on agent hosts.
The browser and other clients use the same JSON endpoints.
The Bun server serves the built browser app and owns the connection to the transcript store: the browser never receives that credential.

Fleet reads the running roster from the host's Envoy registry and the Kubernetes API.
Only the server calls those sources; the browser receives the roster, activity records, and coverage limits.

A scope can contain several roots without implying a Dispatch parent relationship between them.
The explorer only puts a session on an issue's timeline when the session's Legion title, working folder, or Dispatch claim names the issue.
Text mentions are leads, read separately and excluded from the session count.
A model turn without a recorded end is a point, and waiting is shown only when a wait call is recorded.
Blank time is not a claim that a session was idle.

An operator builds and runs the server as described in the [package guide](README.md).
