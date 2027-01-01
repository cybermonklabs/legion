import { pageStillLoads } from "../lib/read-observation";
import { backgroundBudget } from "./background-budget";
import type { WebRead } from "./request-context";

const CLAIMED_START_HOLDS_MS = 1_000;

export interface ReadContext {
  purpose: Exclude<WebRead, "write">;
  startClaimedAt?: number;
  promoted?: AbortController;
}

export function backgroundRead(): ReadContext {
  return { purpose: "background" };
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
}

export function waitForStart(
  context: ReadContext,
  signal?: AbortSignal | null
): Promise<void> | undefined {
  const budget = backgroundBudget();
  if (budget === undefined || context.purpose !== "background") return undefined;
  const claimedAt = context.startClaimedAt;
  context.startClaimedAt = undefined;
  if (claimedAt !== undefined && Date.now() - claimedAt < CLAIMED_START_HOLDS_MS) return undefined;
  context.promoted ??= new AbortController();
  const promoted = context.promoted.signal;
  const ends = signal == null ? promoted : AbortSignal.any([signal, promoted]);
  return budget
    .claim(() => (context.purpose === "background" ? 1 : 0), ends)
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
  return contexts.find(({ purpose }) => purpose !== "background") ?? contexts[0] ?? readContext();
}
