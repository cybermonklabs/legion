/** The longest a wait for an animation frame lasts before it goes on without one
 *  (`afterComponents`). WebKit can hold a page's frames back while nothing on it is drawn -
 *  measured in headless WebKit, one wait for a frame lasted 775 ms, and another had none in 2 s
 *  while the page's timers ran - and neither of the waits `afterComponents` serves is to last that
 *  long: an armed press is not to stay live that long past its answer, and a view switch is not to
 *  hold its destination back that long behind its loading line. */
export const FRAME_WAIT_MS = 100;

/** Runs `then` once the components have had their turn with what came before: a frame, or
 *  `FRAME_WAIT_MS` where no frame comes, and then a task later. Answers what cancels it. It has two
 *  users: an armed press ends this way (`armPress` in `focus-place.ts`), and a view switch mounts
 *  its destination this way once it has committed its loading line, so a frame paints the line
 *  before the destination is drawn (`useViewMount` in `features/issue-page/slots/stage.tsx`).
 *
 *  For a press, that is after the commit a press of the reader's makes and after its effects:
 *  React commits an update made in an event of theirs before the next paint and runs its passive
 *  effects at the end of that commit. A commit at normal priority - one an update outside any
 *  event makes, as a write's answer or a read's own bound does - runs its passive effects in a
 *  task of React's scheduler, which can come after this. A component whose effects must run in
 *  such a commit commits it synchronously, so they run with it: the project List's bar goes that
 *  way (`features/project/issues-table-actions.ts`), and so does the view switch's mount. Once
 *  cancelled it does nothing, even where a timer it set fires after all: a cancel made under
 *  another clock than the one the timer was set on - a unit test's fake clock, installed or put
 *  back between the two - leaves that timer set, and a zero-delay timer set on the fake clock and
 *  left there holds up every zero-delay timer after the real clock is back. An armed press can
 *  outlive the test that made it (`armHandOff` in `focus-place.ts`), so its end is cancelled under
 *  the next test's clock. */
export function afterComponents(then: () => void): () => void {
  let task: number | undefined;
  let cancelled = false;
  const go = () => {
    if (task !== undefined || cancelled) return;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    task = window.setTimeout(() => {
      if (!cancelled) then();
    }, 0);
  };
  const frame = window.requestAnimationFrame(go);
  const late = window.setTimeout(go, FRAME_WAIT_MS);
  return () => {
    cancelled = true;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    window.clearTimeout(task);
  };
}
