import { pageStillLoads } from "../lib/read-observation";
import type { WebRead } from "./request-context";

export const BACKGROUND_BURST = 30;
const CLAIMED_START_HOLDS_MS = 4_000;

export interface StartBudget {
  claim(costs: () => readonly number[], signal?: AbortSignal): Promise<number>;
}

let installed: StartBudget | undefined;

export function limitBackgroundReads(budget: StartBudget | undefined): void {
  installed = budget;
}

export function backgroundBudget(): StartBudget | undefined {
  return installed;
}

export interface ReadContext {
  purpose: Exclude<WebRead, "write">;
  claimedAt?: number[];
  promoted?: AbortController;
  joined?: Set<ReadContext>;
  /** The read began in a refetch-interval tick of the app's timer provider. */
  readonly timer?: true;
}

export function backgroundRead(): ReadContext {
  return { purpose: "background" };
}

/** The context of a read that a refetch-interval tick starts. */
export function timerRead(): ReadContext {
  return { ...backgroundRead(), timer: true };
}

export function claimedRead(starts: number): ReadContext {
  return { ...backgroundRead(), claimedAt: Array<number>(starts).fill(Date.now()) };
}

let ambient: ReadContext | undefined;

export function readingAs<T>(context: ReadContext, run: () => T): T {
  const outer = ambient;
  ambient = context;
  try {
    return run();
  } finally {
    ambient = outer;
  }
}

export function readContext(firstRead = true): ReadContext {
  return ambient ?? { purpose: firstRead && pageStillLoads() ? "initial" : "interactive" };
}

export function promote(context: ReadContext | undefined): void {
  if (context?.purpose !== "background") return;
  context.purpose = "interactive";
  context.promoted?.abort();
  for (const shared of context.joined ?? []) promote(shared);
}

function usesClaimedStart({ claimedAt = [] }: ReadContext): boolean {
  for (let at = claimedAt.shift(); at !== undefined; at = claimedAt.shift()) {
    if (Date.now() - at < CLAIMED_START_HOLDS_MS) return true;
  }
  return false;
}

export function claimAhead(context: ReadContext): Promise<void> | undefined {
  if (installed === undefined || context.purpose !== "background") return undefined;
  return Promise.resolve(waitForStart(context)).then(() => {
    context.claimedAt = [...(context.claimedAt ?? []), Date.now()];
  });
}

export function waitForStart(
  context: ReadContext,
  signal?: AbortSignal | null
): Promise<void> | undefined {
  const budget = backgroundBudget();
  if (budget === undefined || context.purpose !== "background") return undefined;
  if (usesClaimedStart(context)) return undefined;
  context.promoted ??= new AbortController();
  const promoted = context.promoted.signal;
  const ends = signal == null ? promoted : AbortSignal.any([signal, promoted]);
  return budget
    .claim(() => (context.purpose === "background" ? [1] : []), ends)
    .then(
      () => undefined,
      (error: unknown) => {
        if (signal?.aborted === true || !promoted.aborted) throw error;
      }
    );
}

export function sameRead(): <T>(run: () => T) => T {
  const context = readContext();
  return (run) => readingAs(context, run);
}

export function sharedRead(contexts: readonly ReadContext[]): ReadContext {
  const shared =
    contexts.find(({ purpose }) => purpose !== "background") ?? contexts[0] ?? readContext();
  for (const context of contexts) {
    if (context === shared) continue;
    context.joined ??= new Set();
    context.joined.add(shared);
  }
  return shared;
}
