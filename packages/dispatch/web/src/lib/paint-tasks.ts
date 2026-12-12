/** `"page"` ends the task so the browser can lay out the batch just written. `undefined`
 *  lets the scheduler decide when to yield based on the time spent in the task. */
export type SliceYield = "page" | undefined;

/** How long one task of a document's paint (`useRenderedMarkdown.tsx`) works through its pieces
 *  before it leaves the rest to a later task. A piece that ends on a batch the browser must lay
 *  out (`"page"`) ends the task sooner, and the work done after that batch (`afterPageBatch`) is
 *  outside this bound. The outline's rows end each piece on a batch, so their task is bounded by
 *  their own pieces (`row-paint.ts`'s `ROW_SLICE_MS`), not by this. */
const SLICE_MS = 50;

/** Spend one task's work budget, stopping sooner after a batch the browser must lay out. */
export function paintSlice(
  slices: Generator<SliceYield>,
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
  slices: Generator<SliceYield>,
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
