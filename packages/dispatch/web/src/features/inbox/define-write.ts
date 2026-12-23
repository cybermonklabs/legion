import type { QueryClient } from "@tanstack/react-query";

import { api, apiErrorCodeIn, type WriteBounds } from "../../api/client";
import type { Definition } from "../../api/types";
import {
  defineWriteKind,
  isLive,
  ofKind,
  signedInLogin,
  type Writes,
  writesOf,
} from "../writes/write-store";
import type { DefinitionPlace } from "./ask-rewrite";

export const DEFINE_BOUND_MS = 145_000;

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

export interface RunningDefine {
  readonly pressedAt: number;
  readonly definition: Promise<Definition>;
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
  if (
    out !== undefined &&
    writes.rows().some((row) => {
      const write = ofKind(row, defineWrite);
      return write?.subject === subject && write.login === login && isLive(write);
    })
  ) {
    return out;
  }
  const pressedAt = Date.now();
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
        return answer;
      }),
    pressedAt,
  };
  defines.set(subject, pressed);
  const ended = () => {
    if (defines.get(subject) === pressed) defines.delete(subject);
  };
  pressed.definition.then(ended, ended);
  return pressed;
}
