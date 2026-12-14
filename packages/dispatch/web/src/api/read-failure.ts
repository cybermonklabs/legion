/**
 * Whether a read stands failed, by its state (TanStack Query's; a read's observer gives the same
 * fields): it holds no answer, and a fetch of it has failed (`errorUpdateCount`). That count goes
 * back to 0 only when the read is reset or made afresh, never with an answer. A read loses its
 * answer only then, the same moment its count goes back to 0, so a failure it counts while it holds
 * no answer came after it last held one.
 *
 * The read's status is not the rule, for two reasons. A read that holds an answer and whose
 * refresh failed reads `error`, though its rows are still drawn from that answer: it is not
 * failed, and draws no line, which would stand over rows that are all drawn and take the page's
 * opening. And TanStack sets a read that holds no answer back to `pending`, its error cleared,
 * the moment it fetches again: a failed read goes on standing failed while it runs again - its
 * Retry, or window focus - so its line stays, with the focus its Retry holds, until the read
 * answers.
 */
export function standsFailed(state: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
}): boolean {
  return state.data === undefined && state.errorUpdateCount > 0;
}

/** Whether a page draws a read as failed: its status is `error` (`isError`), or it stands failed
 *  (`standsFailed`). A page asks `standsFailed` because TanStack sets a read that holds no answer
 *  back to pending, its error cleared, as any fetch of it starts. This reports presentation state,
 *  not a TypeScript type guard. Keep an explicit `isError` check where later code needs narrowing. */
export function drawsFailure(read: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
  readonly isError: boolean;
}): boolean {
  return read.isError || standsFailed(read);
}

/** Whether a page draws a read as loading: it holds no answer (`isPending`) and does not stand
 *  failed (`standsFailed`). A page asks `standsFailed` because TanStack sets a read that holds no
 *  answer back to pending, its error cleared, as any fetch of it starts. */
export function drawsLoading(read: {
  readonly data: unknown;
  readonly errorUpdateCount: number;
  readonly isPending: boolean;
}): boolean {
  return read.isPending && !standsFailed(read);
}
