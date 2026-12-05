/** `defineGetEntry`: an `http` inventory entry for a `GET` the signed-in reader sends (plan D4).
 *
 *  Every family's entries of reads share one request shape (a path, an optional query, the
 *  reader), so this states only those and leaves `defineHttpEntry` the rest. A `path` or a `query`
 *  that is a function of the state's ids makes the entry need that state's ids (inventory test
 *  row 8); a plain string or record needs none. */
import type { StubHttpAnswer } from "./answer";
import {
  type AnswerComparison,
  defineHttpEntry,
  type HttpInventoryEntry,
  type IdMap,
  type RequestPrincipal,
  type StateDefinition,
} from "./types";

type Query = Readonly<Record<string, string>>;

const READER: RequestPrincipal = { kind: "user", login: "alice" };

export function defineGetEntry<Ids extends IdMap, Scene, A extends StubHttpAnswer>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => A;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted?: readonly string[];
    readonly path: string | ((ids: Ids) => string);
    readonly query?: Query | ((ids: Ids) => Query);
    /** Who sends the read; the reader `alice` unless the row's claim is another's. */
    readonly principal?: RequestPrincipal;
  }
): HttpInventoryEntry<IdMap, A> {
  return defineHttpEntry(state, {
    id: def.id,
    answer: def.answer,
    compare: def.compare,
    minted: def.minted ?? [],
    request: (ids) => {
      const query = typeof def.query === "function" ? def.query(ids) : def.query;
      return {
        method: "GET",
        path: typeof def.path === "function" ? def.path(ids) : def.path,
        ...(query === undefined ? {} : { query }),
        principal: def.principal ?? READER,
      };
    },
  });
}
