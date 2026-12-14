/** The longest a wait for an animation frame lasts before it goes on without one
 *  (`afterComponents`). WebKit can hold a page's frames back while nothing on it is drawn -
 *  measured in headless WebKit, one wait for a frame lasted 775 ms, and another had none in 2 s
 *  while the page's timers ran - and neither of the waits `afterComponents` serves is to last that
 *  long: an armed press is not to stay live that long past its answer, and a view switch is not to
 *  hold its destination back that long behind its loading line. */
export const FRAME_WAIT_MS = 100;

/** Runs `then` once the components have had their turn with what came before: a frame, or
 *  `FRAME_WAIT_MS` where no frame comes, and then a task later. Answers what cancels it.
 *
 *  For a press, that is after the commit a press of the reader's makes and after its effects:
 *  React commits an update made in an event of theirs before the next paint and runs its passive
 *  effects at the end of that commit. A commit at normal priority - one an update outside any
 *  event makes, as a write's answer or a read's own bound does - runs its passive effects in a
 *  task of React's scheduler, which can come after this. A component whose effects must run in
 *  such a commit commits it synchronously, so they run with it: the project List's bar goes that
 *  way (`features/project/issues-table-actions.ts`). Once
 *  cancelled it does nothing, even where a timer it set fires after all: a cancel made under
 *  another clock than the one the timer was set on - a unit test's fake clock, installed or put
 *  back between the two - leaves that timer set, and a zero-delay timer set on the fake clock and
 *  left there holds up every zero-delay timer after the real clock is back. An armed press can
 *  outlive the test that made it (`armHandOff` in `focus-place.ts`), so its end is cancelled under
 *  the next test's clock. */
export function afterComponents(then: () => void): () => void {
  return afterFrame(then, (run) => {
    const task = window.setTimeout(run, 0);
    return () => window.clearTimeout(task);
  });
}

/** Runs `then` after a frame, or `FRAME_WAIT_MS` where no frame comes, as `afterComponents` does,
 *  but in a task posted at `scheduler.postTask`'s "user-blocking" priority where the browser has
 *  one: it runs ahead of the timers and other tasks already queued, which a task later as
 *  `afterComponents` posts it waits behind. Elsewhere it is `afterComponents`. Answers what
 *  cancels it. */
export function afterFrameAhead(then: () => void): () => void {
  // No DOM typing this package compiles against declares `scheduler`.
  const scheduler: unknown = Reflect.get(globalThis, "scheduler");
  if (
    typeof scheduler !== "object" ||
    scheduler === null ||
    !("postTask" in scheduler) ||
    typeof scheduler.postTask !== "function"
  ) {
    return afterComponents(then);
  }
  const postTask = scheduler.postTask;
  return afterFrame(then, (run) => {
    const posted = new AbortController();
    const options = { priority: "user-blocking", signal: posted.signal };
    Promise.resolve(postTask.call(scheduler, run, options)).catch(() => undefined);
    return () => posted.abort();
  });
}

/** Runs `then` inside the next animation frame's callbacks, before that frame's rendering steps,
 *  so what it commits is painted in that frame rather than after the tasks already queued; where
 *  no frame comes in `FRAME_WAIT_MS` it runs then, in that task. Answers what cancels it. */
export function inNextFrame(then: () => void): () => void {
  return afterFrame(then, (run) => {
    run();
    return () => undefined;
  });
}

/** Waits for a frame, or `FRAME_WAIT_MS` where none comes, then has `post` queue the task that
 *  runs `then`; answers what cancels the wait, the task and `then`. */
function afterFrame(then: () => void, post: (run: () => void) => () => void): () => void {
  let cancelTask: (() => void) | undefined;
  let cancelled = false;
  const go = () => {
    if (cancelTask !== undefined || cancelled) return;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    cancelTask = post(() => {
      if (!cancelled) then();
    });
  };
  const frame = window.requestAnimationFrame(go);
  const late = window.setTimeout(go, FRAME_WAIT_MS);
  return () => {
    cancelled = true;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    cancelTask?.();
  };
}
