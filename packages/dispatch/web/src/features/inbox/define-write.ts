import type { Definition } from "@legion/contracts/dispatch-api-v2";
import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import {
  ApiError,
  api,
  apiErrorCodeIn,
  NetworkError,
  RequestTimeoutError,
  type WriteBounds,
} from "../../api/client";
import { streamDraft } from "../../api/model-draft";
import { signedInLogin } from "../../api/query-client";
import { WriteBoundError } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { defineWriteKind } from "../writes/write-kind";
import type { Writes } from "../writes/write-store";
import type { DefinitionPlace } from "./ask-rewrite";

export const DEFINE_BOUND_MS = 145_000;
const DEFINE_STREAM_QUIET_MS = 5_000;

const DEFINITION_NOT_GIVEN = "Dispatch made the definition but did not give it back.";

export class DefineFailedError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "DefineFailedError";
  }
}

const defineWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "define",
  resume: () => undefined,
});

const DEFINE_REFUSALS: ReadonlySet<string> = new Set(["INTERNAL", "DEFINE_NO_MODEL"]);

async function defineAttempt(
  place: DefinitionPlace,
  words: string,
  bounds: WriteBounds
): Promise<Definition> {
  try {
    return await api.defineWords({ ...place, words: [words] }, bounds);
  } catch (error) {
    if (apiErrorCodeIn(error, DEFINE_REFUSALS) && error.status >= 500) {
      throw new DefineFailedError(error.message);
    }
    throw error;
  }
}

type DefinitionDraft = Pick<NonNullable<Definition["definitions"]>[number], "words" | "meaning">;
type Draft = { readonly definitions: readonly DefinitionDraft[] } | null;

interface DefineDrafts {
  current(): readonly DefinitionDraft[] | undefined;
  subscribe(listener: () => void): () => void;
}

interface WritableDefineDrafts extends DefineDrafts {
  show(draft: Draft): void;
}

function definitionDrafts(): WritableDefineDrafts {
  let held: readonly DefinitionDraft[] | undefined;
  const listeners = new Set<() => void>();
  return {
    current: () => held,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    show(draft: Draft) {
      held = draft?.definitions;
      for (const listener of listeners) listener();
    },
  };
}

const noDrafts = definitionDrafts();

export function useRunningDefineDraft(run: RunningDefine | undefined) {
  const drafts = run?.drafts ?? noDrafts;
  return useSyncExternalStore(drafts.subscribe, drafts.current, drafts.current);
}

async function pauseDefine(signal: AbortSignal, ms: number): Promise<void> {
  if (signal.aborted) return;
  const next = Promise.withResolvers<void>();
  const wake = () => next.resolve();
  const timer = setTimeout(wake, ms);
  signal.addEventListener("abort", wake, { once: true });
  await next.promise;
  signal.removeEventListener("abort", wake);
  clearTimeout(timer);
}

async function waitForDefinition(
  pending: Definition,
  drafts: WritableDefineDrafts,
  pressedAt: number,
  controller: AbortController
): Promise<Definition> {
  controller.signal.throwIfAborted();
  // The previous build has no state and already returned the complete meaning.
  if (!("state" in pending) || pending.state !== "defining") return pending;
  const deadline = pressedAt + DEFINE_BOUND_MS;
  const timeout = new WriteBoundError(DEFINE_BOUND_MS);
  const timer = setTimeout(() => controller.abort(timeout), Math.max(deadline - Date.now(), 0));
  const quiet = Promise.withResolvers<void>();
  let quietTimer = setTimeout(quiet.resolve, DEFINE_STREAM_QUIET_MS);
  let waitingForQuiet = true;
  let connection: AbortController | undefined;
  let lastDraft = Date.now();
  const signal = controller.signal;
  const path = `/api/v2/definitions/${encodeURIComponent(pending.id)}`;
  const wake = () => quiet.resolve();
  signal.addEventListener("abort", wake, { once: true });
  const followDrafts = async () => {
    let backoff = 1_000;
    while (!signal.aborted) {
      connection = new AbortController();
      lastDraft = Date.now();
      const readSignal = AbortSignal.any([signal, connection.signal]);
      const outcome = await streamDraft<Draft>(
        path,
        (draft) => {
          if (readSignal.aborted) return;
          lastDraft = Date.now();
          backoff = 1_000;
          drafts.show(draft);
          if (waitingForQuiet) {
            clearTimeout(quietTimer);
            quietTimer = setTimeout(quiet.resolve, DEFINE_STREAM_QUIET_MS);
          }
        },
        readSignal
      ).catch(() => "gone" as const);
      connection = undefined;
      quiet.resolve();
      if (outcome === "end") return;
      // The next connection does not send an initial null for a fresh attempt.
      if (!signal.aborted && drafts.current() !== undefined) drafts.show(null);
      await pauseDefine(signal, backoff);
      backoff = Math.min(backoff * 2, 5_000);
    }
  };
  try {
    // The two readers are independent: a proxy can leave a dead worker's
    // stream open, and a failed completion read must not close a live stream.
    void followDrafts();
    await quiet.promise;
    waitingForQuiet = false;
    clearTimeout(quietTimer);
    let backoff = 1_000;
    for (;;) {
      controller.signal.throwIfAborted();
      let delay = 1_000;
      try {
        const read = await api.getDefinition(pending.id, controller.signal);
        if ("state" in read && (read.state === "defined" || read.state === "failed")) return read;
        // A rolling server may not know `state`. A missing state cannot
        // finish a request whose POST already said it was pending.
        if (Date.now() - lastDraft >= 3 * DEFINE_STREAM_QUIET_MS) connection?.abort();
        backoff = 1_000;
      } catch (error) {
        controller.signal.throwIfAborted();
        const transient =
          error instanceof NetworkError ||
          error instanceof RequestTimeoutError ||
          (error instanceof ApiError &&
            (error.status === 408 || error.status === 429 || error.status >= 500));
        if (!transient) {
          drafts.show(null);
          throw error;
        }
        delay = backoff;
        backoff = Math.min(backoff * 2, 5_000);
      }
      await pauseDefine(signal, Math.min(delay, Math.max(0, deadline - Date.now())));
    }
  } catch (error) {
    controller.signal.throwIfAborted();
    throw error;
  } finally {
    clearTimeout(timer);
    clearTimeout(quietTimer);
    signal.removeEventListener("abort", wake);
    controller.abort();
  }
}

export interface RunningDefine {
  readonly pressedAt: number;
  readonly definition: Promise<Definition>;
  readonly drafts: DefineDrafts;
}

const running = new WeakMap<Writes, Map<string, RunningDefine>>();

function runningIn(writes: Writes): Map<string, RunningDefine> {
  let defines = running.get(writes);
  if (defines === undefined) {
    defines = new Map();
    running.set(writes, defines);
  }
  return defines;
}

function subjectOf(login: string | undefined, place: DefinitionPlace, words: string): string {
  const where = "ask_id" in place ? { ask: place.ask_id } : { document: place.document };
  return JSON.stringify([login ?? null, where, place.version ?? null, words]);
}

export function runningDefine(
  client: QueryClient,
  place: DefinitionPlace,
  words: string
): RunningDefine {
  const writes = writesOf(client);
  const defines = runningIn(writes);
  const login = signedInLogin(client);
  const subject = subjectOf(login, place, words);
  const out = defines.get(subject);
  if (out !== undefined) return out;
  const pressedAt = Date.now();
  const drafts = definitionDrafts();
  const controller = new AbortController();
  const pressed: RunningDefine = {
    definition: writes
      .run({
        detail: null,
        endsAfterMs: DEFINE_BOUND_MS,
        kind: defineWrite,
        label: `Definition of “${words}”`,
        method: "POST",
        presentation: "quiet",
        stored: false,
        subject,
        write: (bounds) => defineAttempt(place, words, bounds),
      })
      .then((answer) => {
        if (answer === null) throw new DefineFailedError(DEFINITION_NOT_GIVEN);
        return waitForDefinition(answer, drafts, pressedAt, controller);
      }),
    drafts,
    pressedAt,
  };
  defines.set(subject, pressed);
  const stopSignedOut = writes.onSignedOut((signedOut) => {
    if (signedOut !== login) return;
    if (defines.get(subject) === pressed) defines.delete(subject);
    drafts.show(null);
    controller.abort(new DefineFailedError("Signed out before the definition finished."));
  });
  const ended = () => {
    stopSignedOut();
    if (defines.get(subject) === pressed) defines.delete(subject);
  };
  pressed.definition.then(ended, ended);
  return pressed;
}
