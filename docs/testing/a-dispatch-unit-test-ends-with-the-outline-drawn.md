# A Dispatch unit test ends with the outline drawn

The new issue page's outline draws its rows in tasks of its own after the render that asked for them, each task's work bounded by time rather than by a count of rows (`web/src/features/issue-page/row-paint.ts`).
How many tasks a change of the rows takes depends on how loaded the machine is, so a row of a test that ended while rows were still queued had the queue's later tasks run after it, outside `act`, in some runs and not others.
Each `web/src/` path below is under `packages/dispatch`.

- Testing Library waits and user actions keep their usual completion conditions.
  Assert urgent focus, disabled controls and editing state before waiting for the rest of the outline.
  Focus-only helpers return when the focus lands, not when every row is drawn.

- After the behavioral assertions, use `await waitForRows(...)` (`web/src/features/issue-page/outline-fixtures.ts`) when the test needs the complete outline or leaves it mounted.
  A test intentionally ending during partial drawing unmounts in its body's `finally`, cancelling the queue without waiting out the state under test.
  The end-of-body check (`web/src/__tests__/setup.ts`, `reportRowsStillToDraw`) reports an outline left drawing; it never runs the drawing queue itself.

- Always unmount an outline in `finally` before `realClock()`, even if an assertion or a drawing wait throws.
  `realClock()` runs one final millisecond on the fake clock: after cancellation that releases happy-dom's grouped zero-delay timer without starting another slice.
  Leaving drawing active can strand a successor on the discarded clock and stop later zero-delay timers in the file.
  `IssueTree.test.tsx` checks that a later zero-delay timer still works after both normal and interrupted cleanup.

- Restore API spies unconditionally in a nested `finally`.
  Cancel the outline before restoring reads it could still use; a failed cleanup wait must not leave either drawing work or mocks installed for the next test.
