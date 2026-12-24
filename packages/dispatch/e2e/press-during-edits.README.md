# Presses during edits

`press-during-edits.e2e.ts` is the driver of LINUX-2465's `c-press-during-edits` and `c-same-page` checks: it measures the keys and clicks a person sends on an issue page while a second client edits the comment, the ask and the message that the page's document links to.

## What one run does

1. It seeds the world of `doc-links-seed.ts`, opens the document view of its first issue as alice in a 1280 by 800 window, waits until the page settles, and puts the caret at the end of the document's first paragraph.
2. It starts a CPU profile (sampled every 250 µs) and in-page recorders:
   - every Event Timing entry with `durationThreshold` 16, with its `interactionId`;
   - the main thread's long tasks;
   - each trusted key and click that the page sees;
   - each character that a key inserts into the editor, with the time of the next frame;
   - each change of a margin card;
   - the first time that each edited record's new text draws, with the frame's time.
3. A second client edits the second linked comment, the second linked message and block q2's ask. All three edits go at the same time, as step 6 of `doc-links.e2e.ts` does.
4. From the first edit until 8 s after the last edit's answer, the driver sends presses through the Chrome DevTools Protocol, each at its scheduled time, without waiting for the one before:
   - a trusted key every 100 ms;
   - a trusted click on an on-screen ask card of the margin every 500 ms, then 40 ms later a trusted click back at the caret.
5. It waits until the page has reported every press and every entry. Then it maps each press to its interaction (`press-during-edits-answers.ts`) and writes two files to `PDE_OUT`:
   - `<label>.json`: every press's send time, its answer and its work, the window's long tasks, the drawn text 8 s after the last edit, and each edited record's first-draw time;
   - `<label>.cpuprofile`: the profile.

A press's answer is the longest duration among the Event Timing entries of its interaction. A press whose entries all stayed under 16 ms has none and counts as 16 ms.

The run fails when any of these holds:

- a press failed to send, or the page did not see it;
- a key did not insert its character, or a card click did not make its card current within 1 s;
- a press answered after 200 ms;
- an edited record's new text did not draw within 5 s of its edit.

## Running it

From `packages/dispatch`, on the real stack, with the test build of the web app in `web/dist`:

```bash
bun run build:web:test
PDE_OUT=/abs/out PDE_LABEL=head bunx playwright test --config e2e/playwright.config.ts --project=chromium \
  --workers=1 --retries=0 --repeat-each=20 e2e/press-during-edits.e2e.ts
```

With `--repeat-each`, each run's label is `run-<index>` unless `PDE_LABEL` names one.

To run it against another build, keep this driver and point the harness at that build's server and web app: `DISPATCH_E2E_SERVER_BIN=<envoy-dispatch built at that commit>` and `DISPATCH_E2E_WEB_DIST=<that commit's test build>`.

`PDE_BUSY_MS=300` adds a 300 ms busy loop before each message that the page's WebSockets deliver. That build is the check's control, and the run must fail on it.
