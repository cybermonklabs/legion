/** The read of several records (`GET /api/v1/reference-reads`) for a stubbed row: the entry that
 *  holds each single read the row's page can batch, and the answer the matcher gives any batch of
 *  them (`match.ts`).
 *
 *  A page reads the records its references draw through one request that names several single
 *  reads, batching what its surfaces ask within one tick in the order they asked (`ReadsTogether`
 *  in `web/src/features/refs/reference-reads-together.ts`). Two surfaces of one page can ask in
 *  either order or in separate ticks - the margin's ask card asks once it is on screen, a
 *  document's link titles once its text has built - so only the batching depends on that race.
 *  The server answers each read alone, as its own route answers it (`api/reference_reads.go`), so
 *  a member stands for its read in any batch: an entry here holds every single read a row's page
 *  can batch, each member the answer of the row's entry of that read, and the matcher answers any
 *  batch of them, in any order (`readsBatchedAnotherWay`). */
import { REFERENCE_TARGETS_MAX } from "@legion/contracts/dispatch-api-constants";

import type { StubHttpAnswer } from "./answer";
import { referenceReads } from "./builders/references";
import type { AnswerBody } from "./contract";
import {
  type AnswerComparison,
  defineHttpEntry,
  type HttpEntryRequest,
  type HttpInventoryEntry,
  type IdMap,
  type StateDefinition,
} from "./types";

/** The route of the read of several records. */
export const READS_ROUTE = "/api/v1/reference-reads";

type ReadsPage = AnswerBody<typeof READS_ROUTE, "GET", 200>;
/** One member of the page: the read as the request names it, its status and its JSON body. */
export type ReadMember = NonNullable<ReadsPage["items"]>[number];

/** The origin a read is parsed against: only its path and query are read. */
const PLACEHOLDER_ORIGIN = "http://stub.invalid";

/** The single read `request` is, as a member names it: its path, then its query with each
 *  parameter in the order the request lists it and each value of a list as one parameter, as the
 *  web client writes a read (`routeUrl` in `web/src/api/paths.ts`). */
export function singleRead(request: HttpEntryRequest): string {
  const query = new URLSearchParams();
  for (const [name, value] of Object.entries(request.query ?? {})) {
    for (const item of typeof value === "string" ? [value] : value) query.append(name, item);
  }
  const search = query.toString();
  return search === "" ? request.path : `${request.path}?${search}`;
}

/** A read as one comparable string: its path, then its query's decoded pairs in sorted order, so
 *  one read whose parameters a page writes in another order is the same read. */
function readKey(read: string): string {
  const url = new URL(read, PLACEHOLDER_ORIGIN);
  const pairs = [...url.searchParams].sort(([n1, v1], [n2, v2]) =>
    n1 === n2 ? v1.localeCompare(v2) : n1.localeCompare(n2)
  );
  return JSON.stringify([url.pathname, pairs]);
}

/** The reads a request of the read of several records names, where it names them as a page does:
 *  `read` and no other parameter. Undefined for any other query. */
export function requestedReads(url: URL): readonly string[] | undefined {
  const names = new Set(url.searchParams.keys());
  if (names.size !== 1 || !names.has("read")) return undefined;
  return url.searchParams.getAll("read");
}

/** `base`'s answer for `ids` as a member: the read as its request names it, its status and its
 *  JSON body. A base is a read of the signed-in reader with no header of its own, answered with a
 *  JSON object: the page sends the read of several records with no header beside those of every
 *  read (`getReferenceReads` in `web/src/api/client.ts`), and a member's body is an object
 *  (`ReferenceRead` in the OpenAPI document). */
function memberOf(base: HttpInventoryEntry, ids: IdMap): ReadMember {
  const request = base.request(ids);
  if (request.method !== "GET") throw new Error(`${base.id} is not a read`);
  if (Object.keys(request.headers ?? {}).length > 0) {
    throw new Error(
      `${base.id} sends headers of its own, which the read of several records does not send`
    );
  }
  const answer = base.answer(ids);
  if (
    answer.format !== "json" ||
    answer.body === null ||
    typeof answer.body !== "object" ||
    Array.isArray(answer.body)
  ) {
    throw new Error(`${base.id} answers no JSON object, which a member's body is`);
  }
  return {
    read: singleRead(request),
    status: answer.status,
    body: answer.body as Record<string, unknown>,
  };
}

/** The entry of the read of several records that names each single read `bases` answer, in their
 *  order, which is the request the value test sends; the matcher answers any batch of those reads,
 *  in any order (`readsBatchedAnotherWay`). Each member is its base's answer (`memberOf`). Each
 *  base's comparisons, minted and varying fields move under its member's `/items/<i>/body`, beside
 *  each member's read and status and the page's count, size and start. Every base is an entry of
 *  `state` with one reader; no read may be named twice, and at most `REFERENCE_TARGETS_MAX` of
 *  them, as many as the server takes in one request. */
export function deriveReferenceReads<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  id: string,
  bases: readonly [HttpInventoryEntry, ...HttpInventoryEntry[]]
): HttpInventoryEntry {
  if (bases.length > REFERENCE_TARGETS_MAX) {
    throw new Error(
      `${id} names ${bases.length} reads, past the ${REFERENCE_TARGETS_MAX} a request takes`
    );
  }
  const seen = new Map<string, string>();
  for (const base of bases) {
    if (base.state !== state.id) throw new Error(`${base.id} is not an entry of state ${state.id}`);
    const key = readKey(memberOf(base, state.fixed).read);
    const other = seen.get(key);
    if (other !== undefined) throw new Error(`${id} names one read twice: ${other} and ${base.id}`);
    seen.set(key, base.id);
  }
  const principal = bases[0].request(state.fixed).principal;
  const other = bases.find(
    (base) => JSON.stringify(base.request(state.fixed).principal) !== JSON.stringify(principal)
  );
  if (other !== undefined) {
    throw new Error(`${id}: ${other.id} is sent by another reader than ${bases[0].id}`);
  }
  const under = (index: number, pointer: string): string => `/items/${index}/body${pointer}`;
  const compare: AnswerComparison[] = [
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
    { kind: "value", pointer: "/offset" },
    { kind: "length", pointer: "/items" },
  ];
  for (const [index, base] of bases.entries()) {
    compare.push(
      { kind: "value", pointer: `/items/${index}/read` },
      { kind: "value", pointer: `/items/${index}/status` }
    );
    for (const comparison of base.compare) {
      if (!("pointer" in comparison)) {
        throw new Error(`${base.id} compares its ${comparison.kind} answer, which no member holds`);
      }
      compare.push({ ...comparison, pointer: under(index, comparison.pointer) });
    }
  }
  const varies = bases.flatMap((base, index) =>
    (base.varies ?? []).map((pointer) => under(index, pointer))
  );
  return defineHttpEntry(state, {
    id,
    answer: (ids) =>
      referenceReads({
        items: bases.map((base) => memberOf(base, ids)),
        limit: REFERENCE_TARGETS_MAX,
        offset: 0,
        total: bases.length,
      }),
    compare: compare as [AnswerComparison, ...AnswerComparison[]],
    minted: bases.flatMap((base, index) => base.minted.map((pointer) => under(index, pointer))),
    ...(varies.length === 0 ? {} : { varies }),
    request: (ids) => ({
      method: "GET",
      path: READS_ROUTE,
      query: { read: bases.map((base) => singleRead(base.request(ids))) },
      principal,
    }),
  });
}

/** `page`, an entry's answer to the read of several records, as it answers a request naming
 *  `reads`: the member for each read, in the order `reads` names them, each naming its read as
 *  `reads` writes it, in the page the server writes for them (their count, from offset 0, at the
 *  entry's limit). Undefined where the server would not answer such a page or the entry holds no
 *  member for it: no read, a read named twice (the server answers each occurrence on its own),
 *  more than `REFERENCE_TARGETS_MAX` (`400 CAP_EXCEEDED`), or a read the entry does not name. */
export function readsBatchedAnotherWay(
  page: StubHttpAnswer,
  reads: readonly string[]
): StubHttpAnswer | undefined {
  if (page.format !== "json" || page.route !== READS_ROUTE || page.status !== 200) return undefined;
  if (reads.length === 0 || reads.length > REFERENCE_TARGETS_MAX) return undefined;
  const keys = reads.map(readKey);
  if (new Set(keys).size !== keys.length) return undefined;
  const body = page.body as ReadsPage;
  const members = new Map((body.items ?? []).map((member) => [readKey(member.read), member]));
  const items: ReadMember[] = [];
  for (const [index, key] of keys.entries()) {
    const member = members.get(key);
    const read = reads[index];
    if (member === undefined || read === undefined) return undefined;
    items.push({ ...member, read });
  }
  return referenceReads({ items, limit: body.limit, offset: 0, total: items.length });
}

/** Whether `a` and `b`, answers of two entries of the read of several records, name the same
 *  reads, in any order: the entries of one list in a row answer one request alike. */
export function sameReads(a: StubHttpAnswer, b: StubHttpAnswer): boolean {
  const [first, second] = [a, b].map((answer) =>
    answer.format === "json"
      ? JSON.stringify(((answer.body as ReadsPage).items ?? []).map((m) => readKey(m.read)).sort())
      : ""
  );
  return first === second;
}
