# The act rule of a Dispatch unit test

The preload of Dispatch's unit suite (`web/src/__tests__/setup.ts`) fails a row in which React printed an act message, naming each message with its component and the frames that printed it (`installActRule` of `@legion/design/testing/act-rule`, `packages/design/src/testing/act-rule.ts`).
The design package's preload (`packages/design/tests/preload/setup.ts`) installs the same rule for the package's tests and its consumer's, and names the frames of the package's `src/` and `tests/`.
The rules below hold there too.
Each `web/src/` path in this section is under `packages/dispatch`.

- Wrap a state update the row causes in `act`, and one that a promise settles in
  `await act(async () => …)`.

- Under a held clock (`jest.useFakeTimers()`), hold the answer to the request a press sends, and give it inside `act` once the press is out.
  A press's own wait ends a few turns after its last event, so an answer given at once lands after that wait and updates the page outside `act`.

- A row that dispatches a DOM event itself (`window.dispatchEvent(new Event("scroll"))`, say) dispatches it inside `act` when a listener of a rendered component sets React state from it, even a state the event leaves as it was.
  React drops a set of the same value without scheduling it only while the component has no update left from an earlier render;
  when an update of that component lands just before the event, the set is scheduled outside `act` and the act rule fails the row.
  Under a lane's load that is rare, and the file alone does not show it.
  `useFollowLatest`'s scroll listener (`web/src/features/conversation/use-follow-latest.ts`) sets the follow state at every scroll of the page, even when the state does not change, so `web/src/features/conversation/use-follow-latest.test.tsx` dispatches each of its scroll events inside `act`.

- A row whose tree can still hold a real timer when its body ends, such as the 150 ms debounce of a composer's draft pills (`useSettled`), ends its body by unmounting inside `act`:
  `cleanup()` in a `finally` around the body, as `web/src/features/delivery/DeliveryPage.test.tsx` and `web/src/features/inbox/ThreadBody.test.tsx` wrap their rows.
  Bun gives the event loop a turn between a row's body and its `afterEach`, so a timer due then fires with the act environment on and no act scope open, and an `afterEach` that unmounts comes after that turn.
  Only a loaded run ends the body before the timer:
  `ThreadBody.test.tsx`'s row "an Agent card whose thread moves on under a refused reply says what its box can do" failed 1 run in 20 that way.
  A row that reads what the timer does lets it run out inside `act` instead (`settleRefPickerSearch` in `web/src/features/refs/ref-picker-fixture.ts`).

- A draft pill can queue a batched `getKnownSessions` request before the dialog unmounts.
  Keep the per-test API stub installed until `afterEach`, as `web/src/features/inbox/ComposeDialog.test.tsx` does.
  If the row restores the stub in the `finally` that unmounts the dialog, the batch can reach the network in the turn before `afterEach`.

- Bun drops the frame of an arrow whose whole body is the call that sets the state, as in `setTimeout(() => setValue(next), ms)`:
  JavaScriptCore runs that call as a tail call.
  The act rule then names the component and no frame of `web/src`, so look in that component's own hooks for a timer or a promise that ends in such a call.

- `packages/design/tests/testing/act-warnings.test.ts` runs five fixtures of the act rule, `packages/design/tests/testing/act-rule*.fixture.tsx`, under the design package's preload.
  Four draw React's act messages.
  `packages/design/tests/testing/act-rule-quiet-restore.fixture.tsx` proves that the preload puts back a spy of `quietConsoleError()` that a row leaves in place.
  `web/src/__tests__/act-rule-preload.test.ts` runs `packages/design/tests/testing/act-rule.fixture.tsx` under Dispatch's preload, which fails its row as the package's preload does.
  `web/src/__tests__/act-warnings.final-hook.test.ts` runs `web/src/__tests__/act-rule-final-hook.fixture.tsx`, which stays in Dispatch because it imports Dispatch's modules.
  It proves that a row that the network report and the act check both fail fails with one report naming both, and that every reset and restore of the preload still runs after it, so the next row starts with nothing that row left.
