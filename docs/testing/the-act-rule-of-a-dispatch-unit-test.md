# The act rule of a Dispatch unit test

The preload of Dispatch's unit suite (`web/src/__tests__/setup.ts`) fails a row in which React printed an act message, naming each message with its component and the frames that printed it (`web/src/__tests__/act-warnings.ts`).
Each `web/src/` path in this section is under `packages/dispatch`.

- Wrap a state update the row causes in `act`, and one that a promise settles in
  `await act(async () => …)`.

- Under a held clock (`jest.useFakeTimers()`), hold the answer to the request a press sends, and give it inside `act` once the press is out.
  A press's own wait ends a few turns after its last event, so an answer given at once lands after that wait and updates the page outside `act`.

- A mock that answers a write some frames late waits with `frameAndTasks` (`web/src/__tests__/frames.ts`), not with `afterFrameAndTasks`, which opens an `act` of its own.
  The row can be inside another `act` then, and once two overlap React may never draw the page again, so the row runs out of its time.

- `holdFrames` in the same file replaces `setTimeout` with no spy, because Testing Library takes a mocked one for fake timers and then refuses each user event and `waitFor`.

- `pauseRead` (`web/src/__tests__/paused-read.ts`) pauses one read in a hidden tab, and the other reads still run.
  A page taken offline pauses them all, so a write that also reads one of the others waits for it.

- A row that dispatches a DOM event itself (`window.dispatchEvent(new Event("scroll"))`, say) dispatches it inside `act` when a listener of a rendered component sets React state from it, even a state the event leaves as it was.
  React drops a set of the same value without scheduling it only while the component has no update left from an earlier render;
  when an update of that component lands just before the event, the set is scheduled outside `act` and the act rule fails the row.
  Under a lane's load that is rare, and the file alone does not show it.
  `useFollowLatest`'s scroll listener (`web/src/features/conversation/use-follow-latest.ts`) sets the follow state at every scroll of the page, even when the state does not change, so `web/src/features/conversation/use-follow-latest.test.tsx` dispatches each of its scroll events inside `act`.

- A row whose tree can still hold a real timer when its body ends, such as the 150 ms debounce of a composer's draft pills (`useSettled`), ends its body by unmounting inside `act`:
  `cleanup()` in a `finally` around the body, which the `test` of `web/src/__tests__/unmounting-test.ts` (and its `test.each`) does for every row of a file that imports it in place of `bun:test`'s.
  A row's last wait ends on a 0 ms timer of Testing Library's, and the rest of the body runs in that timer's microtasks; a timer due by then runs in the same pass of the event loop, after the body and before its `afterEach`, with the act environment on and no act scope open, so an `afterEach` that unmounts comes too late.
  A timer that comes due only while the last statement runs, or in a body that never yields, waits for a later pass, after `afterEach` (on Bun 1.4.4).
  Only a loaded run ends the body before the timer:
  `ThreadBody.test.tsx`'s row "an Agent card whose thread moves on under a refused reply says what its box can do" failed 1 run in 20 that way.
  A row that reads what the timer does lets it run out inside `act` instead (`settleRefPickerSearch` in `web/src/features/refs/ref-picker-fixture.ts`).

- A draft pill can queue a batched `getKnownSessions` request before the dialog unmounts.
  Keep the per-test API stub installed until `afterEach`, as `web/src/features/inbox/ComposeDialog.test.tsx` does.
  If the row restores the stub in the `finally` that unmounts the dialog, the batch can reach the network in the turn before `afterEach`.

- Bun drops the frame of an arrow whose whole body is the call that sets the state, as in `setTimeout(() => setValue(next), ms)`:
  JavaScriptCore runs that call as a tail call.
  The act rule then names the component and no frame of `web/src`, so look in that component's own hooks for a timer or a promise that ends in such a call.
