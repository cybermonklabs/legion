import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { api, apiErrorCodeIn, type WriteBounds } from "../../api/client";
import { streamDraft } from "../../api/model-draft";
import type { Definition } from "../../api/types";
import { WriteBoundError } from "../writes/keyed-write";
import { defineWriteKind, signedInLogin, type Writes, writesOf } from "../writes/write-store";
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
  let readingStream = true;
  let quietTimer = setTimeout(quiet.resolve, DEFINE_STREAM_QUIET_MS);
  try {
    // A proxy can leave a dead server's stream open. Check the final read
    // when the stream is quiet, without giving up on drafts from a slow model.
    await Promise.race([
      quiet.promise,
      streamDraft<Draft>(
        `/api/v1/definitions/${encodeURIComponent(pending.id)}/stream`,
        (draft) => {
          drafts.show(draft);
          if (readingStream) {
            clearTimeout(quietTimer);
            quietTimer = setTimeout(quiet.resolve, DEFINE_STREAM_QUIET_MS);
          }
        },
        controller.signal
      ).catch(() => undefined),
    ]);
    readingStream = false;
    clearTimeout(quietTimer);
    for (;;) {
      controller.signal.throwIfAborted();
      const read = await api.getDefinition(pending.id, controller.signal);
      if (!("state" in read) || read.state !== "defining") return read;
      const next = Promise.withResolvers<void>();
      setTimeout(next.resolve, Math.min(1_000, Math.max(0, deadline - Date.now())));
      await next.promise;
    }
  } catch (error) {
    controller.signal.throwIfAborted();
    throw error;
  } finally {
    clearTimeout(timer);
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
