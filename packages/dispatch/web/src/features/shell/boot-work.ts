// Work the page starts at boot that nothing on a route's first screen reads: the headless Markdown
// renderer's chunks, which `DeploymentResilience` loads so that a long-lived tab can still render
// Markdown after a deployment replaced them. It runs on the turn of the event loop after it is
// asked for (`deferBootWork`), unless a route whose first paint ends long after the shell's own
// holds it (`holdBootWork`): the Evals tab's, whose first paint the chunks' evaluation on the main
// thread would delay (dispatch://INFRA-2918, T33). A hold lets go when its holder says so
// (`releaseBootWork`), or BOOT_WORK_HOLD_MS after it was taken at the latest, so a route whose
// first paint never ends delays the work no longer than that.

/** The longest a hold delays the boot work. */
export const BOOT_WORK_HOLD_MS = 2000;

/** Each holder's hold, by its name, with the timer that ends it. */
const holds = new Map<string, ReturnType<typeof setTimeout>>();

/** The work asked for while a hold stood, which runs once the last hold goes. */
const waiting = new Set<() => void>();

/** Runs the waiting work on the next turn of the event loop, once nothing holds it. */
function runWaiting(): void {
  if (holds.size > 0 || waiting.size === 0) return;
  setTimeout(() => {
    if (holds.size > 0) return;
    for (const run of [...waiting]) {
      waiting.delete(run);
      run();
    }
  }, 0);
}

/**
 * Runs `run` on the next turn of the event loop, or, where a hold stands then, once the last hold
 * goes. The function it returns cancels it, if it has not run.
 */
export function deferBootWork(run: () => void): () => void {
  let done = false;
  const go = (): void => {
    if (done) return;
    done = true;
    run();
  };
  const timer = setTimeout(() => {
    if (holds.size === 0) go();
    else waiting.add(go);
  }, 0);
  return () => {
    done = true;
    clearTimeout(timer);
    waiting.delete(go);
  };
}

/**
 * Holds the boot work for `holder` until it lets go (`releaseBootWork`, or the function this
 * returns), or for BOOT_WORK_HOLD_MS at the latest. A holder that holds it already holds it on,
 * from its first hold.
 */
export function holdBootWork(holder: string): () => void {
  if (!holds.has(holder)) {
    holds.set(
      holder,
      setTimeout(() => releaseBootWork(holder), BOOT_WORK_HOLD_MS)
    );
  }
  return () => releaseBootWork(holder);
}

/** Lets go of `holder`'s hold on the boot work, if it holds it. */
export function releaseBootWork(holder: string): void {
  const timer = holds.get(holder);
  if (timer === undefined) return;
  clearTimeout(timer);
  holds.delete(holder);
  runWaiting();
}
