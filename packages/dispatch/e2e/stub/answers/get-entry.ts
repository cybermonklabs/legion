/** `defineGetEntry`: an `http` inventory entry for a `GET` the signed-in reader sends.
 *
 *  Every family's entries of reads share one request shape (a path, an optional query, the
 *  reader, and the headers the page sends beside its own on that route), so this states only those
 *  and leaves `defineHttpEntry` the rest. A `path` or a `query` that is a function of the state's
 *  ids makes the entry need that state's ids (inventory test row 8); a plain string or record
 *  needs none. */
import { DISPATCH_ASKS_HEADER } from "@legion/contracts";

import type { StubHttpAnswer } from "./answer";
import {
  type AnswerComparison,
  defineHttpEntry,
  type HttpInventoryEntry,
  type IdMap,
  type RequestPrincipal,
  type StateDefinition,
} from "./types";

/** A read's query; a repeated parameter (`status=backlog&status=icebox`) is a list. */
type Query = Readonly<Record<string, string | readonly string[]>>;

const READER: RequestPrincipal = { kind: "user", login: "alice" };

/** What the page sends on a read of a text route beside the headers of every read:
 *  `Dispatch-Asks: 1` (`web/src/api/client.ts#readsAsks`), which has Dispatch serve markdown with
 *  none of an ask block's server-owned attributes. A read without it is served the form kept for
 *  the readers of the release before, whose ask blocks keep their state, answerer and time. */
export const READS_ASKS: Readonly<Record<string, string>> = { [DISPATCH_ASKS_HEADER]: "1" };

export function defineGetEntry<Ids extends IdMap, Scene, A extends StubHttpAnswer>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => A;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted?: readonly string[];
    readonly varies?: readonly string[];
    readonly path: string | ((ids: Ids) => string);
    readonly query?: Query | ((ids: Ids) => Query);
    /** Who sends the read; the reader `alice` unless the row's claim is another's. */
    readonly principal?: RequestPrincipal;
    /** The headers the page sends on this route beside those of every read (`READS_ASKS`). */
    readonly headers?: Readonly<Record<string, string>>;
  }
): HttpInventoryEntry<IdMap, A> {
  return defineHttpEntry(state, {
    id: def.id,
    answer: def.answer,
    compare: def.compare,
    minted: def.minted ?? [],
    varies: def.varies,
    request: (ids) => {
      const query = typeof def.query === "function" ? def.query(ids) : def.query;
      return {
        method: "GET",
        path: typeof def.path === "function" ? def.path(ids) : def.path,
        ...(query === undefined ? {} : { query }),
        principal: def.principal ?? READER,
        ...(def.headers === undefined ? {} : { headers: def.headers }),
      };
    },
  });
}

/** A query variant keeps the base entry and request's other fields, including later additions. */
export function deriveGetEntry<Ids extends IdMap, A extends StubHttpAnswer>(
  base: HttpInventoryEntry<Ids, A>,
  def: { readonly id: string; readonly query: Query | ((ids: Ids) => Query) }
): HttpInventoryEntry<Ids, A> {
  return {
    ...base,
    id: def.id,
    request: (ids) => ({
      ...base.request(ids),
      query: typeof def.query === "function" ? def.query(ids) : def.query,
    }),
  };
}
