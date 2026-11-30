// Work the page starts at boot that nothing on a route's first screen reads, in two kinds. The
// first is the headless Markdown renderer's chunks, which `DeploymentResilience` loads so that a
// long-lived tab can still render Markdown after a deployment replaced them: it runs on the turn of
// the event loop after it is asked for (`deferBootWork`). The second is the shell's later work
// (`later-work.ts`): the parts the shell mounts that draw nothing until the reader opens them,
// and the reads behind the counts and lists of its navigation, which the shell starts as it first
// commits. A route whose first paint ends long after the shell's own holds both
// (`holdBootWork`): the Evals tab's, whose first paint their work on the main thread would delay
// (dispatch://INFRA-2918). The shell's later work goes on once the holder says its first
// screen has painted (`firstScreenPainted`), and the Markdown chunks once it lets go
// (`releaseBootWork`), by when it has drawn everything; each goes on BOOT_WORK_HOLD_MS after the
// hold was taken at the latest, so a route whose first paint never ends delays neither longer
// than that.

/** The longest a hold delays the boot work. */
export const BOOT_WORK_HOLD_MS = 2000;

/** The mark the page's entry sets as its last statement (main.tsx), once every module of it has
 *  run and it has asked React to draw: a browser row reads when a chunk's request began against
 *  it (`e2e/first-byte-code.e2e.ts`). */
export const ENTRY_EVALUATED_MARK = "dispatch:entry-evaluated";

/** One holder's hold: the timer that ends it, and whether its route's first screen has still to
 *  paint, so that the shell's later work waits for it too. */
interface Hold {
  readonly timer: ReturnType<typeof setTimeout>;
  firstScreen: boolean;
}

/** Each holder's hold, by its name. */
const holds = new Map<string, Hold>();

/** The work asked for while a hold stood, which runs once the last hold goes. */
const waiting = new Set<() => void>();

/** What hears the shell's later work held or let go (`onLaterShellWork`). */
const shellListeners = new Set<() => void>();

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

/** Whether a route holds the shell's later work: one holds the boot work, and its first screen
 *  has not painted yet. */
export function laterShellWorkHeld(): boolean {
  for (const hold of holds.values()) if (hold.firstScreen) return true;
  return false;
}

/** Calls `listener` each time the shell's later work is held or let go (`laterShellWorkHeld`).
 *  Answers the listener's removal. */
export function onLaterShellWork(listener: () => void): () => void {
  shellListeners.add(listener);
  return () => {
    shellListeners.delete(listener);
  };
}

/** Tells the shell's listeners where its later work was `held` before and is not now, or the
 *  other way. */
function tellShell(held: boolean): void {
  if (held === laterShellWorkHeld()) return;
  for (const listener of [...shellListeners]) listener();
}

/**
 * Holds the boot work for `holder`, the shell's later work with it, until it lets go
 * (`releaseBootWork`), or for BOOT_WORK_HOLD_MS at the latest. A holder that holds it already
 * holds it on, from its first hold.
 */
export function holdBootWork(holder: string): void {
  if (holds.has(holder)) return;
  const held = laterShellWorkHeld();
  holds.set(holder, {
    firstScreen: true,
    timer: setTimeout(() => releaseBootWork(holder), BOOT_WORK_HOLD_MS),
  });
  tellShell(held);
}

/** `holder`'s route has painted its first screen: the shell's later work waits for it no more,
 *  while the rest of the boot work waits until it lets go (`releaseBootWork`). */
export function firstScreenPainted(holder: string): void {
  const hold = holds.get(holder);
  if (hold === undefined || !hold.firstScreen) return;
  hold.firstScreen = false;
  tellShell(true);
}

/** Lets go of `holder`'s hold on the boot work, if it holds it. */
export function releaseBootWork(holder: string): void {
  const hold = holds.get(holder);
  if (hold === undefined) return;
  clearTimeout(hold.timer);
  const held = laterShellWorkHeld();
  holds.delete(holder);
  tellShell(held);
  runWaiting();
}
