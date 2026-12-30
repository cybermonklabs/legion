# Deadline fixture source review

The repaired C changes the deadline expression to `owner.records.silentMs(input.silentSince) + input.silentBefore`.
The observation generator must bind that expression on the candidate, and retain the old `silentAtTake` expression only for the genuine a284 negative control.
The old control needs a proof patch that fits a284; candidate repair 3's `8db75c8c` fits the repaired C instead, and candidate `4c52249713cc42f7b4675ac6a397fbeb20d3c684` has committed it.
No candidate preparation or host run with the present fixture has passed yet.

The source reader found no second time limit on this fixture's direct command path.
The fixture distinguishes first unanswered store call from first refusal at release beyond 60 seconds.

On hung, companions of two and 57 seconds must run the command, so hung also sets a lower bound near 60 seconds.
Slow refusal has only the two-second companion, so it sets no such bound.
A companion counts only if its save finishes before `storedAt + 59_500`, where `storedAt` is when Envoy stored the command.
The product cannot count silence from before that moment, so the bound includes any silence in its earlier `acceptance-attempt` save.

Setup and timing faults are refused.
After the release, a product that does not ask the store again, or does not finish the held save, within 30 seconds each, fails.
A save that finishes too late for its bound is refused.
A companion whose deadline reply left Pi at `storedAt + 60_000` or later, with no shell run and no card, is refused too: its store can have been silent for 60 seconds in all.
The same reply before that moment fails.

The 57-second companion leaves 2.0–2.5 seconds for all other steps since `storedAt`, and nobody has measured them yet.
Source review of reset and independent request clocks remains required separately.
