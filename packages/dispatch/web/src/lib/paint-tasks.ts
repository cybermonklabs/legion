/** How long one task of a paint works, a document's paint and the outline's rows alike: each
 *  task of each paint has a bound of its own. */
const SLICE_MS = 50;

/** Spend one task's work budget, stopping sooner after a batch the browser must lay out. */
export function paintSlice(
  slices: Generator<"page" | undefined>,
  afterPageBatch: () => void,
  cancelled?: () => boolean
): boolean {
  const until = performance.now() + SLICE_MS;
  do {
    const piece = slices.next();
    if (piece.done || cancelled?.()) return true;
    if (piece.value === "page") {
      afterPageBatch();
      break;
    }
  } while (performance.now() < until);
  return false;
}

/** Run a paint starting in this task. Cancellation closes its unfinished generator. */
export function paintAcrossTasks(
  slices: Generator<"page" | undefined>,
  afterPageBatch: () => void,
  onComplete: () => void
): () => void {
  let timer: number | undefined;
  let cancelled = false;
  const nextSlice = (): void => {
    if (cancelled) return;
    if (paintSlice(slices, afterPageBatch)) {
      onComplete();
      return;
    }
    if (!cancelled) timer = window.setTimeout(nextSlice, 0);
  };
  nextSlice();
  return () => {
    cancelled = true;
    window.clearTimeout(timer);
    slices.return(undefined);
  };
}

/** The longest a caller waits for an animation frame before it goes on without one
 *  (`afterComponents`). WebKit can hold a page's frames back while nothing on it is drawn -
 *  measured in headless WebKit, one wait for a frame lasted 775 ms, and another had none in 2 s
 *  while the page's timers ran - and a caller is not to wait that long: an armed press
 *  (`components/focus-place.ts`) would stay live that long past its answer. */
const FRAME_WAIT_MS = 100;

/** Runs `then` once the components have had their turn with what its caller did: a frame, or
 *  `FRAME_WAIT_MS` where no frame comes, and then a task later. Answers what cancels it.
 *
 *  That is after the commit a press of the reader's makes and after its effects: React commits
 *  an update made in an event of theirs before the next paint and runs its passive effects at
 *  the end of that commit. A commit at normal priority - one an update outside any event makes,
 *  as a write's answer or a read's own bound does - runs its passive effects in a task of
 *  React's scheduler, which can come after this. A component whose hand-off must run in such a
 *  commit commits it synchronously, so the hand-off runs with it: the project List's bar goes
 *  that way (`features/project/issues-table-actions.ts`). Once cancelled it does nothing, even
 *  where a timer it set fires after all: a cancel made under another clock than the one the
 *  timer was set on - a unit test's fake clock, installed or put back between the two - leaves
 *  that timer set, and a zero-delay timer set on the fake clock and left there holds up every
 *  zero-delay timer after the real clock is back. A caller can outlive the test that made it -
 *  an armed press (`components/focus-place.ts`'s `armHandOff`) - so its end is cancelled under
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
