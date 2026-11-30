import { matchQuery, QueryClient } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { http } from "msw";
import * as Y from "yjs";

import { answerRequests } from "../../../__tests__/network";
import { pageWrapper } from "../../../__tests__/query-provider";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { dropOwnReads } from "../../../api/own-writes";
import type { DispatchEvent } from "../../../api/types";
import type { EditorHandle } from "../../doc/editor";
import { KEY } from "../decisions-filter/decisions-fixtures";
import { outlineQuery, type TreeAnswer, type TreeAnswerNode } from "../tree-read/tree-read";
import recorded from "./__fixtures__/graph-edit.json";
import { drawNewRow, type NewRowAsk, typeNewRow } from "./new-rows";
import { type NodeWrites, useNodeWrites } from "./node-writes";

/** The instant each recorded time is read as. */
const RECORDED_AT = "2026-01-01T00:00:00Z";

/**
 * The server's own answers the graph-edit cases read, `__fixtures__/graph-edit.json`, with each
 * time as one RFC 3339 instant. The Go test that records the file writes every time as `<time>`,
 * so the file is byte for byte what each run records (`graph_edit_web_fixtures_test.go`, which CI
 * compares with the file), and the file is never edited by hand; the page parses each time it
 * draws or orders by (`lib/timestamps.ts`), which a placeholder is not. Only a value that is a
 * whole `<time>` is read so: a time inside a refusal's words stays as recorded.
 */
export const fixture: typeof recorded = JSON.parse(
  JSON.stringify(recorded).replaceAll('"<time>"', JSON.stringify(RECORDED_AT))
);

/** The fixture's stable name of the issue, which no route of the page takes for a key. */
export const NAMED = "<issue>";

/** `value` with the fixture's name of an issue, `from` (this issue's by default), written as the
 *  key the routes take: a name for a name, no other change to what the server answered. */
export function renamed<T>(value: T, from = NAMED): T {
  return JSON.parse(JSON.stringify(value).replaceAll(from, KEY)) as T;
}

/** The node of read id `id` in `held`, which the fixture's read holds. */
export function nodeOf(held: TreeAnswer, id: string): TreeAnswerNode {
  const found = held.nodes?.find((each) => each.id === id);
  if (found === undefined) throw new Error(`the fixture's read holds no node ${id}`);
  return found;
}

/** A client signed in as alice, which retries no failed read and no failed write. */
export function signedIn(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** A block of a document as the room holds it, in ProseMirror's JSON (`IssueTree.test.tsx`'s
 *  `LiveBlock`): its type, its attributes - its `blockId` among them - and what it holds. */
export interface LiveBlock {
  readonly attrs?: Readonly<Record<string, string | number>>;
  readonly content?: readonly (LiveBlock | { readonly text: string; readonly type: "text" })[];
  readonly type: string;
}

/** `block` as the room holds it: a Yjs element of its type and attributes, holding its words and
 *  its blocks, as y-prosemirror writes a document there. */
export function roomBlock(block: LiveBlock): Y.XmlElement {
  const element = new Y.XmlElement(block.type);
  const attributes = element as Y.XmlElement<Record<string, string | number>>;
  for (const [name, value] of Object.entries(block.attrs ?? {})) {
    attributes.setAttribute(name, value);
  }
  element.insert(
    0,
    (block.content ?? []).map((child) =>
      "text" in child ? new Y.XmlText(child.text) : roomBlock(child)
    )
  );
  return element;
}

/** A paragraph of `words`, whose `blockId` is `blockId` where it has one. */
export function paragraphOf(words: string, blockId?: string): LiveBlock {
  return {
    ...(blockId === undefined ? {} : { attrs: { blockId } }),
    content: [{ text: words, type: "text" }],
    type: "paragraph",
  };
}

/** The room's copy of a document and the browser's, each update to either relayed to the other,
 *  and the row's editor of it, once made (`IssueTree.test.tsx`'s `LiveRoom`). */
export interface LiveRoom {
  readonly browser: Y.Doc;
  editor?: EditorHandle;
  readonly server: Y.Doc;
}

/** A room whose two copies hold nothing yet, and no editor of it. */
export function liveRoom(): LiveRoom {
  const browser = new Y.Doc();
  const server = new Y.Doc();
  for (const [from, to] of [
    [server, browser],
    [browser, server],
  ] as const) {
    from.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== "relay") Y.applyUpdate(to, update, "relay");
    });
  }
  return { browser, server };
}

/** Each block of the document `room` holds, as the room holds it: its type, its block id and its
 *  words. Strings, never nodes, are what a case compares. */
export function fragmentOf(room: LiveRoom | undefined): string[] {
  // `Y.XmlText.toString()` writes formatting marks (`proofAuthored`) as XML tags; its delta holds
  // the block's plain words.
  const textOf = (text: Y.XmlText): string =>
    (text.toDelta() as readonly { readonly insert?: unknown }[])
      .map((op) => (typeof op.insert === "string" ? op.insert : ""))
      .join("");
  const wordsIn = (element: Y.XmlElement): string =>
    element
      .toArray()
      .map((child) =>
        child instanceof Y.XmlText
          ? textOf(child)
          : child instanceof Y.XmlElement
            ? wordsIn(child)
            : ""
      )
      .join("");
  return (room?.server.getXmlFragment("prosemirror").toArray() ?? []).map((block) =>
    block instanceof Y.XmlElement
      ? `${block.nodeName} ${String(block.getAttribute("blockId"))}: ${wordsIn(block)}`
      : "text"
  );
}

/** The page's query client and router, over `client`, on Graph's route of `KEY`. */
export function graphWrapper(client: QueryClient) {
  return pageWrapper(client, `/issues/${KEY}/graph`);
}

/** `useNodeWrites` for `KEY` under `graphWrapper(client)`. */
export function hookNodeWrites(client: QueryClient) {
  return renderHook(() => useNodeWrites({ closed: false, key: KEY }), {
    wrapper: graphWrapper(client),
  });
}

/** `useNodeWrites` mounted over a signed-in client holding `held` as Graph's outline read. */
export function mountNodeWrites(held: TreeAnswer) {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  const view = hookNodeWrites(client);
  return { client, view, writes: (): NodeWrites => view.result.current };
}

/** One answer of a write, as the route sent it, held until `gate` settles where it has one. */
export interface Exchange {
  readonly status: number;
  readonly body: unknown;
  readonly gate?: Promise<void>;
}

/** One `PATCH` as it reached the wire. */
export interface Patch {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly body: unknown;
}

/** Answers each `PATCH` of a node of `KEY` with the next of `answers`, held until its `gate`
 *  settles where it has one, and keeps each request as it came. */
export function answerPatches(...answers: readonly Exchange[]): { readonly calls: Patch[] } {
  const calls: Patch[] = [];
  const waiting = [...answers];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, async ({ params, request }) => {
      calls.push({
        body: await request.json(),
        id: decodeURIComponent(String(params.id)),
        ifMatch: request.headers.get("If-Match"),
      });
      const next = waiting.shift();
      if (next === undefined) throw new Error("a PATCH came that the case answered nothing for");
      await next.gate;
      return Response.json(renamed(next.body), { status: next.status });
    })
  );
  return { calls };
}

/** One `DELETE` as it reached the wire: the node, its `If-Match` and its `expected_count`. */
export interface Delete {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly expected: string | null;
}

/** Answers each `DELETE` of a node of `KEY` with the next of `answers`, held until its `gate`
 *  settles where it has one, and keeps each request as it came. */
export function answerDeletes(...answers: readonly Exchange[]): { readonly calls: Delete[] } {
  const calls: Delete[] = [];
  const waiting = [...answers];
  answerRequests(
    http.delete(`/api/v1/issues/${KEY}/nodes/:id`, async ({ params, request }) => {
      calls.push({
        expected: new URL(request.url).searchParams.get("expected_count"),
        id: decodeURIComponent(String(params.id)),
        ifMatch: request.headers.get("If-Match"),
      });
      const next = waiting.shift();
      if (next === undefined) throw new Error("a DELETE came that the case answered nothing for");
      await next.gate;
      return Response.json(renamed(next.body), { status: next.status });
    })
  );
  return { calls };
}

/** The read ids of `read`'s nodes under `parent`, in the read's order. */
export function childIdsIn(read: TreeAnswer | undefined, parent: string): string[] {
  return (read?.nodes ?? []).flatMap((node) => (node.parent?.id === parent ? [node.id] : []));
}

/** The read ids `read` holds, in its order. */
export function idsIn(read: TreeAnswer | undefined): string[] {
  return (read?.nodes ?? []).map((node) => node.id);
}

/** Draws the new row `ask` and has its first character written in the room. */
export function typeNewRowIn(client: QueryClient, ask: NewRowAsk): void {
  act(() => {
    drawNewRow(client, KEY, ask);
    typeNewRow(client, KEY, ask.blockId, "A");
  });
}

let versionEventId = 10;

/** Whether an `artifact.version` of `artifact` written by alice with no `act` (and carrying
 *  `writeKey` where given), heard now, asks for Graph's outline read of `KEY` held by `client`,
 *  as the event feed asks for an event's reads (`dropOwnReads` over `eventRefreshTargets`). Throws
 *  where `client` holds no Graph outline read. */
export function versionReadsOutline(
  client: QueryClient,
  artifact: string,
  writeKey?: string
): boolean {
  versionEventId += 1;
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: versionEventId,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: artifact, name: "spec", version: versionEventId },
    project: "CORE",
    seq: versionEventId,
    type: "artifact.version",
    ...(writeKey === undefined ? {} : { write_key: writeKey }),
  } as unknown as DispatchEvent;
  const targets = eventRefreshTargets(event, "alice");
  dropOwnReads(client, event, "alice", targets);
  const { queryKey } = outlineQuery(KEY, "graph");
  const outline = client.getQueryCache().find({ exact: true, queryKey });
  if (outline === undefined) throw new Error("the page holds no outline read");
  return targets.some(
    (target) =>
      matchQuery(target, outline) &&
      (target.when === undefined || target.when(outline.state.data, outline, client))
  );
}
