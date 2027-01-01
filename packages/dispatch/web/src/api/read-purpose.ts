import { pageStillLoads } from "../lib/read-observation";
import type { WebRead } from "./request-context";

export interface ReadContext {
  readonly purpose: Exclude<WebRead, "write">;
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

export function sameRead(): <T>(run: () => T) => T {
  const context = readContext();
  return (run) => readingAs(context, run);
}

export function sharedRead(contexts: readonly ReadContext[]): ReadContext {
  return contexts.find(({ purpose }) => purpose !== "background") ?? contexts[0] ?? readContext();
}
