// Pending Defines belong to the write store, not to a popover instance. A second press of the
// same words in the same place joins the running Define until it answers, fails or reaches its bound.
import type { QueryClient } from "@tanstack/react-query";

import { api, apiErrorCodeIn, type WriteBounds } from "../../api/client";
import type { Definition } from "../../api/types";
import { definePeriod } from "../../lib/periods";
import {
  defineWriteKind,
  isLive,
  ofKind,
  signedInLogin,
  type Writes,
  writesOf,
} from "../writes/write-store";
import type { DefinitionPlace } from "./ask-rewrite";

/** How long a Define may go without Dispatch's answer, from its press: past it the Define ends
 *  (`WriteBoundError`, "Dispatch did not answer within 145 seconds"). It is 5 s under the 150 s
 *  a Define must end in, which leaves the popover time to draw that end, and under the server's
 *  own 150 s bound on a Define, so the page's reason comes first. */
export const DEFINE_BOUND_MS = 145_000;
const defineBound = definePeriod("defineBound", DEFINE_BOUND_MS);

/** Why a Define shows no definition when Dispatch made one and gave no copy of it back: a send
 *  under its key answered `409 KEY_COMMITTED`, or a repeat whose first answer was not kept. */
const DEFINITION_NOT_GIVEN = "Dispatch made the definition but did not give it back.";

/** A Define that ended with no definition to show, and why: Dispatch's own words for its refusal
 *  (`DEFINE_REFUSALS`), or `DEFINITION_NOT_GIVEN`. */
export class DefineFailedError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "DefineFailedError";
  }
}

/** A reload drops a Define rather than asking the question again. */
const defineWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "define",
  resume: () => undefined,
});

/** The codes of the 5xx answers Dispatch itself refuses a Define with: `INTERNAL`, its store
 *  failed the Define (`writeHandlerError`), and `DEFINE_NO_MODEL`, it has no model to ask. */
const DEFINE_REFUSALS: ReadonlySet<string> = new Set(["INTERNAL", "DEFINE_NO_MODEL"]);

/** One attempt of a Define of `words` at `place`. A 5xx carrying one of Dispatch's own refusal
 *  codes (`DEFINE_REFUSALS`) is Dispatch's refusal, and ends the Define with Dispatch's words for
 *  it. Any other 5xx - no code, or one Dispatch does not refuse a Define with, such as what a
 *  proxy answers when the Dispatch process it sent the Define to went away - is no refusal: that
 *  process may have committed the definition before its answer was lost. Like every other answer
 *  it is the store's to read, which sends again under the key after it, no answer at all, a 408,
 *  a 429 or `409 KEY_IN_FLIGHT`, within the bound the press set (`DEFINE_BOUND_MS`); Dispatch
 *  answers that send with the definition the key recorded, if one committed. */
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

/** A Define the page has out: when it was pressed, and what it ends with. */
export interface RunningDefine {
  /** When it was pressed: what the asking agent's wait is counted from. */
  readonly pressedAt: number;
  /** Dispatch's definition, or why there is none: Dispatch's refusal, `DefineFailedError`, or
   *  `WriteBoundError` once it passes `DEFINE_BOUND_MS`. */
  readonly definition: Promise<Definition>;
}

/** The Defines each store has out, by what each is of (`subjectOf`). */
const running = new WeakMap<Writes, Map<string, RunningDefine>>();

function runningIn(writes: Writes): Map<string, RunningDefine> {
  let defines = running.get(writes);
  if (defines === undefined) {
    defines = new Map();
    running.set(writes, defines);
  }
  return defines;
}

/** What one Define is of: the person who pressed it, where the words stand - the ask, or the
 *  document - at the version the page draws, and the words. */
function subjectOf(login: string | undefined, place: DefinitionPlace, words: string): string {
  const where = "ask_id" in place ? { ask: place.ask_id } : { document: place.document };
  return JSON.stringify([login ?? null, where, place.version ?? null, words]);
}

/**
 * The Define of `words` at `place` for the person signed in to `client`'s app: the one still out,
 * where a press of the same words in the same place made one that has not ended, which sends
 * nothing more; else a new one, a quiet write of the page's store (`Writes.run`) that ends
 * `DEFINE_BOUND_MS` after this press at the latest. A Define that ended is never answered again:
 * the next press makes a new one. It goes from the list as it ends, whatever ends it - its
 * answer, its failure, its bound, or the person's sign-out, which lets go of their writes.
 */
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
  // The store may have settled or dropped the write before the promise's cleanup has run.
  // A new press then replaces this entry; that cleanup must not remove the replacement.
  const pressedAt = Date.now();
  const pressed: RunningDefine = {
    definition: writes
      .run({
        detail: null,
        endsAfterMs: defineBound(),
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
