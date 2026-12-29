# A test that reads a model request's messages

Oh My Pi sends its date/cwd reminder (`<system-reminder>\nToday: …`) with a model request:
ahead of a user turn that is new since the session's previous request, or, when the local date or the working directory has changed since then and the request holds no such turn, as a message of its own after the request's newest message, where it stays in every later request.
A run that crosses midnight therefore sends requests that a run within one day does not, and a test that takes a request's last message for the one that started its turn, or reads a message by its place or its exact text, fails for the date alone.
The stall watch's restart row did, in merge-group run 44963211024, whose case ran across midnight UTC: the turn ran, and its request ended with the reminder.

- Read a stand-in's requests through `ownMessages` and `newestMessage` (`packages/pi-shared/test/omp-harness.ts`), which give the messages as the session sent them, without the reminder in either form, and tell a side turn with `isSelfCheck`, which reads the newest of them.
  The daemon's live proofs skip the reminder message with `isDateCwdReminder` (`packages/daemon/internal/daemon/claim_compaction_live_test.go`).

- A plugin's own context hook needs neither: it runs before the provider transform that adds the
  reminder (`agent-loop.ts` of the pinned Oh My Pi).

- Prove such a read with the date moved inside the host:
  start omp with `TZ=Etc/GMT+12`, and set `process.env.TZ = "Etc/GMT-14"` from an extension of the pane at the moment the row needs.
  The two zones are 26 hours apart, so the local date moves on whatever the time of day, and Bun applies a TZ set at run time.
