# Activity architecture

Activity is a read-only explorer for Dispatch issue trees and related agent and delivery records.
The browser and other clients use the same JSON endpoints.
The Bun server serves the built browser app and owns the connection to the transcript store: the browser never receives that credential.

A scope can contain several roots without implying a Dispatch parent relationship between them.
The explorer only puts a session on an issue's timeline when the session's Legion title, working folder, or Dispatch claim names the issue.
Text mentions are leads, read separately and excluded from the session count.
A model turn without a recorded end is a point, and waiting is shown only when a wait call is recorded.
Blank time is not a claim that a session was idle.

An operator builds and runs the server as described in the [package guide](README.md).
