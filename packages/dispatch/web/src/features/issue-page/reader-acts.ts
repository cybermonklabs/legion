/** A reader's own acts, any of which ends the page's own placing of the focus - the tree's
 *  (`IssueTree.tsx`), and the caret's in the row being edited (`useNodeEditing.ts`): a key, a
 *  press, a wheel and a touch. */
export const READER_ACTS = ["keydown", "pointerdown", "wheel", "touchstart"] as const;

/** A controller the reader's first act (`READER_ACTS`, read on the window in the capture phase)
 *  aborts, calling `then` after it. Aborted any other way, it calls nothing. */
export function abortOnReaderAct(then?: () => void): AbortController {
  const acts = new AbortController();
  for (const type of READER_ACTS) {
    window.addEventListener(
      type,
      () => {
        acts.abort();
        then?.();
      },
      { capture: true, signal: acts.signal }
    );
  }
  return acts;
}

/** The following (`slots/following.ts`'s `useFollowing`) each controller of `abortOnReaderAct` was
 *  started for by the stage (`slots/body.tsx`'s `ReaderActsWatch`), which a view that mounts after
 *  the following's own first commit reads (`spec-filter/address-landing.ts`'s `useAddressActed`):
 *  the controller it finds is then the following's own, whatever the view has committed. */
const STARTED_FOR = new WeakMap<AbortController, string>();

/** Notes that `acts` is the controller of `following`. */
export function startedFor(acts: AbortController, following: string): void {
  STARTED_FOR.set(acts, following);
}

/** The following `acts` was started for, or undefined where it was started for none. */
export function followingOf(acts: AbortController | undefined): string | undefined {
  return acts === undefined ? undefined : STARTED_FOR.get(acts);
}
