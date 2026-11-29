import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import {
  hashKey,
  matchQuery,
  type QueryClient,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { jump, onFakeClock, settle } from "../../../__tests__/fake-clock";
import { type KeptTab, keptTab, memoryFiles } from "../../../__tests__/kept-sends-harness";
import { installFakeLiveSockets } from "../../../__tests__/live-socket-harness";
import { answerRequests } from "../../../__tests__/network";
import {
  ApiError,
  api,
  NetworkError,
  RequestTimeoutError,
  type WriteRequest,
  withIfMatch,
  writeRequest,
} from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { tellFeedEvent } from "../../../api/feed-listeners";
import { liveFeedUp, liveSocketFor } from "../../../api/live-socket";
import { dropOwnReads } from "../../../api/own-writes";
import { refreshQueries } from "../../../api/query-refresh";
import type { DispatchEvent } from "../../../api/types";
import { newSendKey } from "../../../lib/send-key";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { plainWrite, Writes } from "../../writes/write-store";
import { KEY } from "../decisions-filter/decisions-fixtures";
import { waitInAct } from "../outline-fixtures";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { mergeTreePages, nextTreeCursor } from "../tree-read/tree-nodes";
import {
  outlineQuery,
  readNextTreePage,
  readOlderComments,
  subscribeTreeFreshness,
  type TreeAnswer,
  type TreeAnswerNode,
  viewQuery,
} from "../tree-read/tree-read";
import { fixture, nodeOf, renamed, signedIn } from "./graph-edit-fixtures";
import {
  drawNewRow,
  NEW_ROW_READ_MS,
  NEW_ROW_WAIT_MS,
  type NewRowAsk,
  newRowLine,
  subscribeRefusedPlacings,
  typeNewRow,
  useNewRows,
} from "./new-rows";
import {
  drawnRead,
  heldRead,
  keptUnderDelete,
  type NodeWrites,
  parentRefOf,
  placeNode,
  readOutlinesAgain,
  refusalLine,
  serverRead,
  useNodeWrites,
} from "./node-writes";
import { bandOf, openOf, placementOf, standsAt } from "./placement";
import { verdictsFor } from "./row-edits";

/**
 * The writes of Graph's node menu: `graph-edit/node-writes.ts` (R4, R7, R8 of this part's spec),
 * and the header the two node routes need, in `api/client.ts` (`withIfMatch`, and the sender that
 * puts the header on the request) and in `features/writes/write-storage.ts` (the kept request).
 *
 * The interface this file expects of `node-writes.ts`. Every answer a case reads is the server's
 * own, from `__fixtures__/graph-edit.json`; the requests are answered at `fetch`, so the header and
 * the body that reach the wire are the ones asserted.
 *
 * - `refusalLine(error: unknown, context?: { held: TreeAnswer; node: string }): RefusalLine`, the
 *   line a row draws for a write that did not go: `error` is what the write store holds, an
 *   `ApiError`, a `NetworkError`, a `RequestTimeoutError`; `context` is the held outline read and
 *   the read id of the node that was written. `RefusalLine` is
 *   `{ text, container?, reads, gone, retry }`:
 *   - `text`: the whole line, in the page's words (`ANSWER_LINES`, key `refused_` and the code in
 *     lower case). Any other code, a 5xx and no answer give `ANSWER_LINES.not_made`, then
 *     `ANSWER_LINES.not_made_code` and the code in brackets where there is one;
 *   - `container`: the read id of the row a `409 CONTAINER_WOULD_EMPTY` links to, where the held
 *     tree shows the node's parent as a list item or a callout. `text` then reads
 *     `ANSWER_LINES.container_empties`, the kind (`CONTROL_LABELS.container_list_item` or
 *     `container_callout`) and the parent's first line; else it reads the code's own words and
 *     quotes the server's message;
 *   - `reads`: the page reads the tree again (412, `NODE_GONE`, 404); `gone`: the row leaves where
 *     the read lacks it (`NODE_GONE`, 404); `retry`: a press on the line tries the act again (the
 *     fallback line alone).
 * - `useNodeWrites(issue: { closed: boolean; key: string; zoomRoot?: string }): NodeWrites`, a
 *   hook under the page's query client and router, whose held tree is Graph's outline read:
 *   - `move(node, entry, row?)` queues `entry` (`indent`, `outdent`, `move_up`, `move_down`) for the
 *     node of that read id (`row` as `placementOf` takes it) and resolves with `{ status:
 *     "taken" }`, `{ status: "refused" }` or `{ status: "dropped", reason }` once it is sent,
 *     refused or dropped. The queue is one for each node; a move's body is made by `placementOf`
 *     when the move leaves the queue, as the menu's verdicts are: on the read the page draws
 *     (`heldRead`), the server's read as the cache holds it with each earlier answer of the queue
 *     written over it at the place it names, or the one its body asked for (the answer's
 *     `parent`, `after` and `placement_seq`); with the nodes whose children may go on past the
 *     loaded pages as the server's walk stands them (`openOf`); with whether an answer left the
 *     node right after a sibling past those pages (`placeUnread`); and with the nodes drawn at a
 *     place the server's read does not show (`unshown`): all of them `planningOf`'s. The cache
 *     keeps the server's read as it answered it. The body goes as one `PATCH` through the write
 *     store with `withIfMatch`;
 *   - `lines: ReadonlyMap<string, { text: string }>`, the line of each row by read id, which a
 *     refusal and a drop write: `refusalLine`'s `text`, then, where moves were dropped, their
 *     count and `ANSWER_LINES.dropped_move` or `dropped_moves` ("2 moves were not sent");
 *   - `remove(node, expectedCount)` takes the node's row and its held subtree out of the read the
 *     page draws at its press, but each node Dispatch keeps, which stays drawn under the node's
 *     parent, at its place, and queues one `DELETE` with `expected_count` and `withIfMatch`;
 *   - `busy(node)`, whether an act of the node of that read id is out or waiting in its queue: from
 *     the press of its first act until its last act is taken, refused or dropped;
 *   - once a node's queue is empty after a taken move, or a taken delete whose held subtree holds
 *     no node Dispatch keeps and as many nodes that are not context as its confirm named, the hook
 *     reads no outline read (`keptUnderDelete`); after any other taken delete, a taken placing, a
 *     412, a `NODE_GONE` or a 404 it reads each outline read the page holds again, its loaded
 *     pages included, once; after any other refusal it reads nothing.
 * - `withIfMatch<T>(request: WriteRequest<T>, placementSeq: number | string): WriteRequest<T>` in
 *   `api/client.ts`: the request with `headers: { "If-Match": '"<placementSeq>"' }`, the one
 *   precondition header the page sends; `api.send` sets each header the request carries, and a
 *   kept request (`write-storage.ts`) keeps `headers` and gives it back.
 */

const ROUTE = "/api/v1/issues/{key}/nodes/{id}";

const converted = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
const moved = fixture.moved;
const refused = fixture.refused;

/** The statement every case moves: the third of the criterion, which the server's own moves of the
 *  fixture are the moves of. */
const STATEMENT = "<statement-3>";

/** The answer of one exchange of the fixture, as the route sent it. */
interface Exchange {
  readonly status: number;
  readonly body: unknown;
}

/** One `PATCH` as it reached the wire. */
interface Patch {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly body: unknown;
}

/** Answers each `PATCH` of a node of the issue with the next of `answers`, held until its `gate`
 *  settles where it has one, and keeps each request as it came. */
function answerPatches(...answers: readonly (Exchange & { gate?: Promise<void> })[]): {
  readonly calls: Patch[];
} {
  const calls: Patch[] = [];
  const pending = [...answers];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, async ({ params, request }) => {
      calls.push({
        body: await request.json(),
        id: decodeURIComponent(String(params.id)),
        ifMatch: request.headers.get("If-Match"),
      });
      const next = pending.shift();
      if (next === undefined) throw new Error("a PATCH came that the case answered nothing for");
      await next.gate;
      return Response.json(renamed(next.body), { status: next.status });
    })
  );
  return { calls };
}

/** Answers each read of the issue's tree with the fixture's: the first page of `pages` where it
 *  names no cursor, the page it names otherwise. Keeps each read's cursor, null where it names
 *  none. */
function answerTreeReads(pages: readonly unknown[] = [fixture.tree.converted.person]): {
  readonly cursors: (string | null)[];
} {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      const page = cursor === null ? pages[0] : pages[1];
      return Response.json(renamed((page as { body: unknown }).body));
    })
  );
  return { cursors };
}

/** Answers no read of the issue's tree: R7's re-read is held out, so the case reads the held read
 *  the answers are drawn over. */
function holdRereadOut(): void {
  answerRequests(http.get(`/api/v1/issues/${KEY}/tree`, () => new Promise<never>(() => {})));
}

/** The page's query client and router, over `client`, as a hook's wrapper. */
function pageWrapper(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(MemoryRouter, { initialEntries: [`/issues/${KEY}/graph`] }, children)
    );
}

/** The page's hook under the page's query client and router, over `client`. */
function hookOver(client: QueryClient) {
  return renderHook(() => useNodeWrites({ closed: false, key: KEY }), {
    wrapper: pageWrapper(client),
  });
}

/** The page's hook, with the held outline read in its client. */
function mount(held: TreeAnswer = converted) {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  const view = hookOver(client);
  return { client, view, writes: (): NodeWrites => view.result.current };
}

/** The held read's node `id`, as the page draws it now (`heldRead`): the server's read with each
 *  taken move drawn over it. */
function heldNode(client: QueryClient, id: string) {
  return heldRead(client, KEY)?.nodes?.find((node) => node.id === id);
}

/** Graph's read as the cache holds it: the server's answers alone, which no move writes into. */
function cached(client: QueryClient): TreeAnswer | undefined {
  return serverRead(client, KEY);
}

/** The ids of the held read's nodes under `parent`, in the read's order. */
function heldChildIds(client: QueryClient, parent: string) {
  return (heldRead(client, KEY)?.nodes ?? []).flatMap((node) =>
    node.parent?.id === parent ? [node.id] : []
  );
}

/** The read ids of `read`'s nodes under `parent`, in the read's order. */
function childIdsIn(read: TreeAnswer | undefined, parent: string): string[] {
  return (read?.nodes ?? []).flatMap((node) => (node.parent?.id === parent ? [node.id] : []));
}

/** The verdicts for the node of read id `node` of `held`, a read of the server with no taken move
 *  drawn over it, as the page asks them for the node's own row of an issue that is not closed,
 *  and for a node that is no new row: `held`'s own walk gives the open nodes. */
function verdictsOn(held: TreeAnswer, node: string) {
  return placementOf({
    closed: false,
    held,
    node,
    open: openOf(held),
    placeUnread: false,
    unplaced: false,
    unshown: new Set(),
  });
}

/** The words of `ANSWER_LINES` by key, for a key a case writes out of a code. */
const WORDS: Readonly<Record<string, string>> = ANSWER_LINES;

/** What the two node routes may refuse with, read from the contract (`packages/contracts`): every
 *  `[45]\d\d CODE` the description of the `PATCH` and the one of the `DELETE` name, and the
 *  refusal that no description names, `409 NODE_GONE`. A code either route adds fails the
 *  inventory below until it has its words. */
const OPENAPI = new URL(
  "../../../../../../contracts/schemas/dispatch-openapi.json",
  import.meta.url
);

function refusalsOfTheRoutes(): { readonly status: number; readonly code: string }[] {
  const route = (
    JSON.parse(readFileSync(OPENAPI, "utf8")) as {
      paths: Record<string, Record<string, { description?: string }>>;
    }
  ).paths[ROUTE];
  const found = new Map<string, number>([["NODE_GONE", 409]]);
  for (const verb of ["patch", "delete"]) {
    const description = route?.[verb]?.description;
    expect(description, `the contract describes no ${verb} of ${ROUTE}`).toBeString();
    for (const named of (description ?? "").matchAll(/([45]\d\d) ([A-Z_]+)/gu)) {
      found.set(named[2] ?? "", Number(named[1]));
    }
  }
  return [...found].map(([code, status]) => ({ code, status }));
}

// R8: every code of both routes' rows has its own words, and so has NODE_GONE.
test("each refusal code of both node routes and NODE_GONE has its own words", () => {
  const codes = refusalsOfTheRoutes();
  expect(codes.map((one) => one.code)).toEqual(
    expect.arrayContaining([
      "NODE_GONE",
      "NOT_FOUND",
      "PARENT_DOCUMENT_REMOVABLE",
      "DELETE_COUNT_MOVED",
    ])
  );
  const lines = new Map<string, string>();
  for (const { code, status } of codes) {
    const error = new ApiError(status, { code, error: "the server's own message" });
    const line = refusalLine(error);
    const words = WORDS[`refused_${code.toLowerCase()}`];
    expect(words, `${code} has no words in ANSWER_LINES`).toBeString();
    expect(line.text, code).toContain(words ?? "");
    expect(line.text, `${code} draws the fallback line`).not.toContain(ANSWER_LINES.not_made);
    expect(line.retry, `${code} is no line that tries again`).toBe(false);
    lines.set(code, line.text);
  }
  // Each its own: no two codes share a line.
  expect(new Set(lines.values()).size).toBe(codes.length);
  // What the page does after a refusal that says the page read a stale tree or a node that is
  // gone (R8).
  expect(refusalLine(new ApiError(412, { code: "PRECONDITION_FAILED", error: "x" }))).toMatchObject(
    {
      gone: false,
      reads: true,
    }
  );
  for (const [status, code] of [
    [409, "NODE_GONE"],
    [404, "NOT_FOUND"],
  ] as const) {
    expect(refusalLine(new ApiError(status, { code, error: "x" })), code).toMatchObject({
      gone: true,
      reads: true,
    });
  }
  expect(refusalLine(new ApiError(400, { code: "INVALID_POINTER", error: "x" }))).toMatchObject({
    gone: false,
    reads: false,
  });
});

test("any other code, a 5xx and no answer draw the line that the change was not made", () => {
  const path = `/api/v1/issues/${KEY}/nodes/x`;
  for (const error of [
    new ApiError(418, { code: "TEAPOT", error: "short and stout" }),
    new ApiError(500, { code: "INTERNAL", error: "the server broke" }),
    new ApiError(503, { error: "the server is down" }),
    new NetworkError(path, new TypeError("Failed to fetch")),
    new RequestTimeoutError(path, 30_000),
  ]) {
    const line = refusalLine(error);
    expect(line.text, String(error)).toContain(ANSWER_LINES.not_made);
    expect(line.retry, "a press on the line tries the act again").toBe(true);
    expect(line.reads).toBe(false);
    if (error instanceof ApiError && error.code !== undefined) {
      expect(line.text).toContain(ANSWER_LINES.not_made_code);
      expect(line.text).toContain(error.code);
    }
    // No code of a refusal that has its own words reads as this one.
    for (const words of Object.entries(WORDS)
      .filter(([key]) => key.startsWith("refused_"))
      .map(([, value]) => value)) {
      expect(line.text).not.toContain(words);
    }
  }
});

test("a container refusal names the container with a link to its row where the held tree shows it, and else quotes the server", () => {
  const listParagraph = "<list-paragraph>";
  const container = converted.nodes?.find((node) => node.id === listParagraph)?.parent;
  // The server reads each item of a list as a block of its own, so the paragraph stands under the
  // list's first item, whose block the seed names.
  const item = converted.nodes?.find((node) => node.block_id === "<list-item>")?.id;
  expect(item, "the fixture holds the list's first item").toBeDefined();
  expect(container?.id, "the fixture's list paragraph stands under its list item").toBe(item);
  for (const exchange of [
    refused.CONTAINER_WOULD_EMPTY,
    fixture.deleted.refused.CONTAINER_WOULD_EMPTY,
  ]) {
    const error = new ApiError(exchange.status, exchange.body);
    // The held tree shows the parent: its kind and its first line, and a link to its row.
    const named = refusalLine(error, { held: converted, node: listParagraph });
    expect(named.container).toBe(item);
    expect(named.text).toContain(ANSWER_LINES.container_empties);
    expect(named.text).toContain(CONTROL_LABELS.container_list_item);
    expect(named.text).toContain(container?.first_line ?? "");
    expect(named.text, "the server's message is quoted only where no row is named").not.toContain(
      exchange.body.error
    );
    // The held tree does not show the node: the line quotes the server's message.
    const quoted = refusalLine(error);
    expect(quoted.container).toBeUndefined();
    expect(quoted.text).toContain(exchange.body.error);
    expect(quoted.text).toContain(ANSWER_LINES.refused_container_would_empty);
    // A node the held tree holds under a parent that is no list item and no callout is quoted too.
    const elsewhere = refusalLine(error, { held: converted, node: "<statement-1>" });
    expect(elsewhere.container).toBeUndefined();
    expect(elsewhere.text).toContain(exchange.body.error);
  }
});

test("If-Match carries the quoted placement_seq", async () => {
  const body = moved.indent.request.body;
  const request = withIfMatch(
    writeRequest("patch", ROUTE, { id: STATEMENT, key: KEY }, body),
    "<seq:statement-3>"
  );
  // The header is the tag, quoted (RFC 9110 section 13.1.1), whatever the sequence is written as.
  expect(request.headers).toStrictEqual({ "If-Match": '"<seq:statement-3>"' });
  expect(withIfMatch(request, 7).headers).toStrictEqual({ "If-Match": '"7"' });
  expect(request.method).toBe("PATCH");
  expect(request.body).toBe(body);
  // On the wire the sender sets it: one header, the quoted tag.
  const seen: (string | null)[] = [];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, ({ request: sent }) => {
      seen.push(sent.headers.get("If-Match"));
      return Response.json(moved.indent.body);
    })
  );
  await api.send(request, { key: newSendKey() });
  expect(seen).toEqual(['"<seq:statement-3>"']);
});

/** A kept entry of the write `key`, as a page of the release that kept it left it in the tab. */
function keptEntry(tab: KeptTab, key: string, request: WriteRequest): void {
  tab.storage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      detail: null,
      issue: KEY,
      key,
      kind: "write",
      label: "A move",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request,
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
}

test("a kept move keeps its If-Match across a reload", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    const request = withIfMatch(
      writeRequest("patch", ROUTE, { id: STATEMENT, key: KEY }, moved.indent.request.body),
      "<seq:statement-3>"
    );
    const hang = () => Promise.withResolvers<never>().promise;
    const send = spyOn(api, "send").mockImplementation(hang);
    const before = new Writes(signedIn(), tab.page(), memoryFiles());
    try {
      void before
        .run({
          detail: null,
          issue: KEY,
          kind: plainWrite,
          label: "A move",
          presentation: "indicator",
          request,
        })
        .catch(() => {});
      await settle();
      const [key] = before.rows().map((write) => write.key);
      // The tab keeps the request with its header.
      expect(tab.kept(key ?? "")).toMatchObject({
        request: {
          body: moved.indent.request.body,
          headers: { "If-Match": '"<seq:statement-3>"' },
          method: "PATCH",
        },
      });
      // A page of the next load takes it up again, and sends the precondition it had.
      send.mockImplementation(async () => moved.indent.body as never);
      const after = new Writes(signedIn(), tab.page(), memoryFiles());
      after.resume("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(2);
      expect((send.mock.calls[1]?.[0] as WriteRequest).headers).toEqual({
        "If-Match": '"<seq:statement-3>"',
      });
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

test("a kept write of an older release with no headers loads", async () => {
  await onFakeClock(async () => {
    const tab = keptTab();
    // An older release kept `{ body, method, path }` and no header.
    const old: WriteRequest = {
      body: moved.indent.request.body,
      method: "PATCH",
      path: `/api/v1/issues/${KEY}/nodes/%3Cstatement-3%3E`,
    };
    keptEntry(tab, newSendKey(), old);
    const send = spyOn(api, "send").mockResolvedValue(moved.indent.body as never);
    try {
      const page = new Writes(signedIn(), tab.page(), memoryFiles());
      page.resume("alice");
      await settle();
      expect(send).toHaveBeenCalledTimes(1);
      const resent = send.mock.calls[0]?.[0] as WriteRequest;
      expect(resent).toMatchObject(old);
      expect(resent.headers).toBeUndefined();
    } finally {
      send.mockRestore();
      tab.close();
    }
  });
});

afterEach(() => {
  document.body.replaceChildren();
});

/** A case runs on real timers, which the moves' answers settle on. */
beforeEach(() => {
  answerTreeReads();
});

test("a move sends one PATCH with the node's placement_seq", async () => {
  const patches = answerPatches(moved.indent);
  const { client, writes } = mount();
  expect<unknown>(heldNode(client, STATEMENT)?.placement_seq).toBe("<seq:statement-3>");
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(STATEMENT, "indent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls).toEqual([
    {
      body: moved.indent.request.body,
      id: STATEMENT,
      ifMatch: moved.indent.request.if_match,
    },
  ]);
});

test("moves of one node wait for the answer before them and take its placement_seq", async () => {
  const gate = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.indent, gate: gate.promise }, moved.outdent);
  const { writes } = mount();
  let both: Promise<unknown[]> | undefined;
  await act(async () => {
    both = Promise.all([writes().move(STATEMENT, "indent"), writes().move(STATEMENT, "outdent")]);
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  // The second move waits: nothing more is sent while the first is out.
  await waitInAct(50);
  expect(patches.calls).toHaveLength(1);
  await act(async () => {
    gate.resolve();
    await both;
  });
  expect(patches.calls).toHaveLength(2);
  // The outdent carries the placement_seq the indent answered, which no read gave the page.
  expect(patches.calls[0]?.ifMatch).toBe(moved.indent.request.if_match);
  expect(patches.calls[1]?.ifMatch).toBe(moved.outdent.request.if_match);
  expect(
    moved.indent.body.placement_seq,
    "the fixture's second move waits for the first's"
  ).not.toBe("<seq:statement-3>");
});

test("the next move takes the answer's placement_seq and place", async () => {
  const gate = Promise.withResolvers<void>();
  const patches = answerPatches(moved.indent, { ...moved.outdent, gate: gate.promise });
  // The re-read once the queue is empty (R7) is held until the case ends, so the fixture's read
  // from before the moves does not take the place of the answers the case reads.
  const reread = Promise.withResolvers<void>();
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async () => {
      await reread.promise;
      return Response.json(renamed(fixture.tree.converted.person.body));
    })
  );
  const { client, writes } = mount();
  try {
    let both: Promise<unknown[]> | undefined;
    await act(async () => {
      both = Promise.all([writes().move(STATEMENT, "indent"), writes().move(STATEMENT, "outdent")]);
    });
    await waitFor(() => expect(patches.calls).toHaveLength(2));
    // The first answer is drawn over the held read while the second move is out: the node
    // stands under the second statement, first among its children, with the placement_seq it
    // answered. The cache holds the server's read as it answered it.
    const standing = heldNode(client, STATEMENT);
    expect(standing?.parent?.id).toBe(moved.indent.body.parent);
    expect<unknown>(standing?.placement_seq).toBe(moved.indent.body.placement_seq);
    expect(cached(client), "a move was written into the cache").toEqual(converted);
    // The second move's body was made from the read with the first applied: it leaves the second
    // statement, and stands after it (the old parent is a block of the node's own document).
    expect(patches.calls[1]?.body).toStrictEqual(moved.outdent.request.body);
    await act(async () => {
      gate.resolve();
      await both;
    });
    // And the second answer puts the node back where the read had it, with the newest sequence.
    expect(heldNode(client, STATEMENT)?.parent?.id).toBe("<criterion>");
    expect<unknown>(heldNode(client, STATEMENT)?.placement_seq).toBe(
      moved.outdent.body.placement_seq
    );
    expect(cached(client), "a move was written into the cache").toEqual(converted);
  } finally {
    reread.resolve();
  }
});

test("a refusal empties the node's queue and says how many moves were dropped", async () => {
  const patches = answerPatches(refused.INVALID_POINTER);
  const { writes } = mount();
  let outcomes: unknown[] = [];
  await act(async () => {
    outcomes = await Promise.all([
      writes().move(STATEMENT, "indent"),
      writes().move(STATEMENT, "outdent"),
      writes().move(STATEMENT, "move_up"),
    ]);
  });
  expect(patches.calls, "a move was sent after the refusal").toHaveLength(1);
  expect(outcomes[0]).toMatchObject({ status: "refused" });
  expect(outcomes.slice(1)).toMatchObject([{ status: "dropped" }, { status: "dropped" }]);
  const line = writes().lines.get(STATEMENT)?.text ?? "";
  expect(line).toContain(ANSWER_LINES.refused_invalid_pointer);
  expect(line).toContain(`2 ${ANSWER_LINES.dropped_moves}`);
  // One move dropped reads in the singular.
  const gate = Promise.withResolvers<void>();
  answerPatches({ ...refused.INVALID_POINTER, gate: gate.promise });
  const again = mount();
  await act(async () => {
    const first = again.writes().move(STATEMENT, "indent");
    const second = again.writes().move(STATEMENT, "outdent");
    gate.resolve();
    await Promise.all([first, second]);
  });
  expect(again.writes().lines.get(STATEMENT)?.text).toContain(`1 ${ANSWER_LINES.dropped_move}`);
});

test("a queued move that turned grey is dropped with its reason", async () => {
  const patches = answerPatches(moved.indent);
  const { writes } = mount();
  let outcomes: unknown[] = [];
  await act(async () => {
    outcomes = await Promise.all([
      writes().move(STATEMENT, "indent"),
      writes().move(STATEMENT, "indent"),
      writes().move(STATEMENT, "outdent"),
    ]);
  });
  // The first indent puts the node first under the second statement: the second indent has no
  // sibling above it, so it is dropped with that reason, and the outdent after it with it.
  expect(patches.calls).toHaveLength(1);
  expect(outcomes[0]).toMatchObject({ status: "taken" });
  expect(outcomes[1]).toMatchObject({ reason: "grey_no_sibling_above", status: "dropped" });
  expect(outcomes[2]).toMatchObject({ reason: "grey_no_sibling_above", status: "dropped" });
  const line = writes().lines.get(STATEMENT)?.text ?? "";
  expect(line).toContain(ANSWER_LINES.grey_no_sibling_above);
  expect(line).toContain(`2 ${ANSWER_LINES.dropped_moves}`);
});

// R4: a node's chain is busy from the press of its first act until its last act ends, and a move
// queued behind one that is out is judged on that move's answer. The third statement is the last
// block of its document under the criterion, so Move down is grey on the read the page holds; behind
// Move up it goes all the same, after the second statement, under the placement_seq Move up
// answered.
test("a node's chain is busy while an act is out, and a move queued behind it is judged on its answer", async () => {
  const gate = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.move_up, gate: gate.promise }, moved.move_down);
  const { writes } = mount();
  expect(verdictsOn(converted, STATEMENT).move_down).toEqual({ kind: "grey", reason: "grey_last" });
  expect(writes().busy(STATEMENT), "a node with no act is busy").toBe(false);
  let both: Promise<unknown[]> | undefined;
  await act(async () => {
    both = Promise.all([
      writes().move(STATEMENT, "move_up"),
      writes().move(STATEMENT, "move_down"),
    ]);
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(writes().busy(STATEMENT), "the chain is not busy while its move is out").toBe(true);
  expect(writes().busy("<statement-2>"), "another node's chain is busy").toBe(false);
  let outcomes: unknown[] = [];
  await act(async () => {
    gate.resolve();
    outcomes = (await both) ?? [];
  });
  expect(outcomes).toMatchObject([{ status: "taken" }, { status: "taken" }]);
  expect(patches.calls).toEqual([
    { body: moved.move_up.request.body, id: STATEMENT, ifMatch: '"<seq:statement-3>"' },
    {
      body: moved.move_down.request.body,
      id: STATEMENT,
      ifMatch: `"${moved.move_up.body.placement_seq}"`,
    },
  ]);
  expect(writes().busy(STATEMENT), "the chain is busy once its last act ended").toBe(false);
  expect(writes().lines.get(STATEMENT), "the row draws a line").toBeUndefined();
});

test("the page reads no outline read once the queue is empty", async () => {
  // The held read is the first page and the second the page has loaded: no read of them follows
  // the moves, whose answers give the node's place (this issue's R3).
  const pages = fixture.paged.pages;
  const reads = answerTreeReads(pages);
  const client = signedIn();
  await client.fetchQuery(outlineQuery(KEY, "graph"));
  await readNextTreePage(client, KEY, "graph");
  expect(reads.cursors, "the page held both pages before the moves").toHaveLength(2);
  reads.cursors.length = 0;
  const view = hookOver(client);
  const gate = Promise.withResolvers<void>();
  const patches = answerPatches(moved.indent, { ...moved.outdent, gate: gate.promise });
  let both: Promise<unknown[]> | undefined;
  await act(async () => {
    both = Promise.all([
      view.result.current.move(STATEMENT, "indent"),
      view.result.current.move(STATEMENT, "outdent"),
    ]);
  });
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  // No read between the two moves.
  expect(reads.cursors).toEqual([]);
  await act(async () => {
    gate.resolve();
    await both;
  });
  // No read of the outline after the last answer either.
  await waitInAct(50);
  expect(reads.cursors, "the outline was read after the moves").toEqual([]);
});

// R3: a move the server took reads no page of the outline: its answer and its body give the
// node's place, and the rank and the attributes the answer does not give change nothing the page
// reads. Neither Graph's read nor Conversation's, both held, is read, while the PATCH is out, with
// the move drawn at its press, nor after its answer.
test("a taken move reads no outline page", async () => {
  const reads = answerTreeReads();
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.indent, gate: out.promise });
  const { client, writes } = mount();
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, converted);
  let taken: Promise<unknown> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await waitInAct(50);
  const drawnNode = drawnRead(client, KEY)?.nodes?.find((node) => node.id === STATEMENT);
  expect(drawnNode?.parent?.id, "the move was not drawn at its press").toBe(
    moved.indent.body.parent
  );
  expect(reads.cursors, "the move read the outline while its PATCH was out").toEqual([]);
  let outcome: unknown;
  await act(async () => {
    out.resolve();
    outcome = await taken;
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls).toHaveLength(1);
  await waitInAct(50);
  expect(reads.cursors, "a taken move read the outline").toEqual([]);
  expect(heldNode(client, STATEMENT)?.parent?.id).toBe(moved.indent.body.parent);
  expect(drawnRead(client, KEY), "a pending change is still drawn").toBe(heldRead(client, KEY));
});

/** The live feed of `client` up, as the shell's event feed holds it on the page: its socket open
 *  and the feed's subscription started (`RowMenu.drawn.test.tsx`' `liveFeedOn`). With it up, the
 *  end of the write store's hold on the issue's tree reads reads only what the hold left owed
 *  (`subscribeTreeFreshness`). Answers how to end it. */
function liveFeedOn(client: QueryClient): () => void {
  const sockets = installFakeLiveSockets();
  const live = liveSocketFor(client);
  live.subscribeEvents({ onEvent: () => undefined, onStart: () => undefined, since: () => null });
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  act(() => socket.receive({ type: "events_start", sub, since: "1", replay_complete: true }));
  expect(liveFeedUp(client), "the live feed is not up").toBe(true);
  return () => {
    live.close();
    sockets.restore();
  };
}

// R3: once a change is taken the page marks stale Conversation's read and each view of the issue,
// reading none of them, and leaves Graph's read and the Decisions read alone. The write store's
// hold on the issue's tree reads (`subscribeTreeFreshness`), which holds them while the PATCH is
// out, reads at its end, once, the view the page draws - the Spec view here - and the rest when a
// view next draws them: the plan's view, held and not drawn, and Conversation's read, which Graph
// does not draw, are read by no one.
test("a taken change marks Conversation's read and the views stale with no read, and the hold's end reads a drawn view once", async () => {
  const reads: string[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const query = new URL(request.url).searchParams;
      reads.push(query.get("view") ?? (query.has("kind") ? "conversation" : "graph"));
      return Response.json(converted);
    })
  );
  const out = Promise.withResolvers<void>();
  answerPatches({ ...moved.indent, gate: out.promise });
  const { client, writes } = mount();
  const endFeed = liveFeedOn(client);
  const keys = {
    conversation: outlineQuery(KEY, "conversation").queryKey,
    decisions: issueDecisionsQuery(KEY, true).queryKey,
    graph: outlineQuery(KEY, "graph").queryKey,
    plan: viewQuery(KEY, "plan").queryKey,
    spec: viewQuery(KEY, "spec").queryKey,
  };
  client.setQueryData(keys.conversation, converted);
  client.setQueryData(keys.spec, converted);
  client.setQueryData(keys.plan, converted);
  client.setQueryData(keys.decisions, []);
  const names = new Map(Object.entries(keys).map(([name, key]) => [hashKey(key), name]));
  // Each mark and each read of those queries, with whether a write's hold held the query then
  // and how many tree reads had gone.
  const seen: string[] = [];
  const unseen = client.getQueryCache().subscribe((event) => {
    if (event.type !== "updated") return;
    const name = names.get(event.query.queryHash);
    const { type } = event.action;
    if (name === undefined || (type !== "invalidate" && type !== "fetch")) return;
    const held = event.query.isDisabled() ? " held" : "";
    seen.push(`${type} ${name}${held}, ${reads.length} read`);
  });
  const release = subscribeTreeFreshness(client, KEY);
  const drawn = renderHook(() => useQuery(viewQuery(KEY, "spec")), {
    wrapper: pageWrapper(client),
  });
  try {
    let taken: Promise<unknown> | undefined;
    act(() => {
      taken = writes().move(STATEMENT, "indent");
    });
    await waitInAct(50);
    expect(seen, "a read was marked or made while the PATCH was out").toEqual([]);
    await act(async () => {
      out.resolve();
      await taken;
    });
    await waitFor(() =>
      expect(reads, "the hold's end did not read the drawn view").toEqual(["spec"])
    );
    await waitInAct(50);
    expect(reads, "a read went that no drawn view owed").toEqual(["spec"]);
    expect([...seen].sort((left, right) => left.localeCompare(right))).toEqual([
      "fetch spec, 0 read",
      "invalidate conversation, 0 read",
      "invalidate plan, 0 read",
      "invalidate spec held, 0 read",
    ]);
  } finally {
    drawn.unmount();
    release();
    unseen();
    endFeed();
  }
});

test("a 412 says the node moved and reads the tree again", async () => {
  const reads = answerTreeReads();
  const patches = answerPatches(refused.PRECONDITION_FAILED);
  const { writes } = mount();
  await act(async () => {
    await Promise.all([writes().move(STATEMENT, "indent"), writes().move(STATEMENT, "outdent")]);
  });
  expect(patches.calls, "the queue was not emptied").toHaveLength(1);
  const line = writes().lines.get(STATEMENT)?.text ?? "";
  expect(line).toContain(ANSWER_LINES.refused_precondition_failed);
  expect(line).toContain(`1 ${ANSWER_LINES.dropped_move}`);
  await waitFor(() => expect(reads.cursors).toHaveLength(1));
});

test("a gone node's move reads the tree again", async () => {
  for (const exchange of [refused.NODE_GONE, refused.NOT_FOUND]) {
    const reads = answerTreeReads();
    answerPatches(exchange);
    const { writes, view } = mount();
    await act(async () => {
      await writes().move(STATEMENT, "indent");
    });
    const code = exchange.body.code.toLowerCase();
    expect(writes().lines.get(STATEMENT)?.text, code).toContain(WORDS[`refused_${code}`] ?? "");
    await waitFor(() => expect(reads.cursors, code).toHaveLength(1));
    view.unmount();
  }
});

test("a refused move keeps the tree and draws one line", async () => {
  const reads = answerTreeReads();
  answerPatches(refused.INVALID_POINTER);
  const { client, writes } = mount();
  const before = heldNode(client, STATEMENT);
  await act(async () => {
    await writes().move(STATEMENT, "indent");
  });
  // The tree is the server's: the node stands where the read had it, with the sequence it had.
  expect(heldNode(client, STATEMENT)).toEqual(before);
  expect(cached(client)).toEqual(converted);
  expect(writes().lines.size).toBe(1);
  expect(writes().lines.get(STATEMENT)?.text).toContain(ANSWER_LINES.refused_invalid_pointer);
  // And nothing is read for it: the refusal is no taken write and no stale tree.
  await waitInAct(50);
  expect(reads.cursors).toEqual([]);
});

/** One `DELETE` as it reached the wire: the node, its `If-Match` and its `expected_count`. */
interface Delete {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly expected: string | null;
}

/** Answers each `DELETE` of a node of the issue with the next of `answers`, held until its `gate`
 *  settles where it has one, and keeps each request as it came. */
function answerDeletes(...answers: readonly (Exchange & { gate?: Promise<void> })[]): {
  readonly calls: Delete[];
} {
  const calls: Delete[] = [];
  const pending = [...answers];
  answerRequests(
    http.delete(`/api/v1/issues/${KEY}/nodes/:id`, async ({ params, request }) => {
      calls.push({
        expected: new URL(request.url).searchParams.get("expected_count"),
        id: decodeURIComponent(String(params.id)),
        ifMatch: request.headers.get("If-Match"),
      });
      const next = pending.shift();
      if (next === undefined) throw new Error("a DELETE came that the case answered nothing for");
      await next.gate;
      return Response.json(renamed(next.body), { status: next.status });
    })
  );
  return { calls };
}

/** A taken `DELETE` that took `count` nodes, as the fixture's capture of one answers. */
function deleteTaken(count: number): Exchange {
  return { body: { count }, status: fixture.deleted.taken.status };
}

/** The read ids of the read the page draws (`drawnRead`), in its order. */
function drawnIds(client: QueryClient): string[] {
  return (drawnRead(client, KEY)?.nodes ?? []).map((node) => node.id);
}

/** `held` with its node `id` moved, alone, to stand right after the node `after`, under
 *  `parent`: a node Dispatch keeps, or one of another issue, put under a node a case deletes. */
function standingAfter(held: TreeAnswer, id: string, after: string, parent: string): TreeAnswer {
  const node = nodeOf(held, id);
  const rest = (held.nodes ?? []).filter((each) => each !== node);
  const at = rest.indexOf(nodeOf(held, after)) + 1;
  const moved = { ...node, parent: parentRefOf(nodeOf(held, parent)) };
  return { ...held, nodes: [...rest.slice(0, at), moved, ...rest.slice(at)] };
}

// R3: a delete whose held subtree holds no node Dispatch keeps, and whose count of nodes that are
// not context is the count its confirm named, reads no page of the outline: the second statement
// and its check, two nodes, leave the drawing at the press and the held read at the answer, and
// neither Graph's read nor Conversation's, both held, is read while the DELETE is out, nor after.
test("a taken delete of a whole held subtree reads no outline page", async () => {
  const NODE = "<statement-2>";
  const subtree = [NODE, "<check-agent>"];
  const reads = answerTreeReads();
  const out = Promise.withResolvers<void>();
  const deletes = answerDeletes({ ...deleteTaken(subtree.length), gate: out.promise });
  const { client, writes } = mount();
  client.setQueryData(outlineQuery(KEY, "conversation").queryKey, converted);
  expect(heldChildIds(client, NODE), "the second statement holds another node").toEqual(
    subtree.slice(1)
  );
  let removed: Promise<unknown> | undefined;
  act(() => {
    removed = writes().remove(NODE, subtree.length);
  });
  for (const id of subtree) {
    expect(drawnIds(client), `${id} was not taken out at the press`).not.toContain(id);
  }
  await waitFor(() => expect(deletes.calls).toHaveLength(1));
  await waitInAct(50);
  expect(reads.cursors, "the delete read the outline while its DELETE was out").toEqual([]);
  await act(async () => {
    out.resolve();
    expect(await removed).toEqual({ status: "taken" });
  });
  await waitInAct(50);
  expect(reads.cursors, "a taken delete read the outline").toEqual([]);
  for (const id of subtree) {
    expect(heldNode(client, id), `the held read keeps ${id}`).toBeUndefined();
  }
  expect(drawnRead(client, KEY), "a pending change is still drawn").toBe(heldRead(client, KEY));
  expect(keptUnderDelete(converted, NODE, subtree.length), "the held subtree keeps a node").toBe(
    false
  );
});

// R3: a delete whose held subtree holds a node Dispatch keeps - a comment, an `:::ask` block - or
// a node of a child issue, which the dry run does not count, reads the loaded pages once after
// its answer and none before it, and until that read answers each node Dispatch keeps stays drawn
// under the deleted node's parent, at its place. The third statement holds a comment; the case
// stands the question's `:::ask` block under the paragraph of the issue's own fragment, and the
// child issue's check under the second statement, after its own check.
test("a delete whose held subtree holds a comment, an ask block or a child issue's check reads the loaded pages once", async () => {
  const PARAGRAPH = "<tree/paragraph>";
  const ASK_BLOCK = "<question-block>";
  const CHILD_CHECK = "<child-check>";
  const COMMENT = "<comment-on-statement-3>";
  expect(nodeOf(converted, ASK_BLOCK).supertag, "the question's block is no :::ask block").toBe(
    "ask"
  );
  expect(nodeOf(converted, CHILD_CHECK).issue, "the check is no node of the child issue").toBe(
    "<child>"
  );
  for (const { held, kept, node, count, taken } of [
    {
      count: fixture.deleted.dry_run.body.count,
      held: converted,
      kept: [COMMENT],
      node: STATEMENT,
      taken: ["<lens>", "<risk>", "<finding>"],
    },
    {
      count: 1,
      held: standingAfter(converted, ASK_BLOCK, PARAGRAPH, PARAGRAPH),
      kept: [ASK_BLOCK],
      node: PARAGRAPH,
      taken: [],
    },
    {
      count: 2,
      held: standingAfter(converted, CHILD_CHECK, "<check-agent>", "<statement-2>"),
      kept: [],
      node: "<statement-2>",
      taken: ["<check-agent>", CHILD_CHECK],
    },
  ]) {
    const cursors: (string | null)[] = [];
    answerRequests(
      http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
        cursors.push(new URL(request.url).searchParams.get("cursor"));
        return new Promise<never>(() => {});
      })
    );
    const out = Promise.withResolvers<void>();
    const deletes = answerDeletes({ ...deleteTaken(count), gate: out.promise });
    const { client, view, writes } = mount(held);
    const parent = nodeOf(held, node).parent?.id ?? "";
    const drawnUnder = childIdsIn(held, parent).flatMap((id) => (id === node ? kept : [id]));
    let removed: Promise<unknown> | undefined;
    act(() => {
      removed = writes().remove(node, count);
    });
    for (const id of [node, ...taken]) {
      expect(drawnIds(client), `${node}: ${id} was not taken out at the press`).not.toContain(id);
    }
    expect(
      childIdsIn(drawnRead(client, KEY), parent),
      `${node}: a node Dispatch keeps does not stand where the deleted node stood`
    ).toEqual(drawnUnder);
    await waitFor(() => expect(deletes.calls, node).toHaveLength(1));
    await waitInAct(50);
    expect(cursors, `${node}: the delete read the outline before its answer`).toEqual([]);
    await act(async () => {
      out.resolve();
      expect(await removed, node).toEqual({ status: "taken" });
    });
    await waitFor(() =>
      expect(cursors, `${node}: no read of the loaded pages went`).toEqual([null])
    );
    await waitInAct(50);
    expect(cursors, `${node}: the loaded pages were read more than once`).toEqual([null]);
    expect(childIdsIn(drawnRead(client, KEY), parent), node).toEqual(drawnUnder);
    expect(keptUnderDelete(held, node, count), `${node}: the held subtree keeps no node`).toBe(
      true
    );
    view.unmount();
  }
});

// This issue's R3, and R8 of the node menu's part: any refusal but a 412, a 409 NODE_GONE and a
// 404 reads nothing: a refused move stands its row back at its held place, and a refused delete,
// its rows out of the drawing from its press, draws them again, each with its line, and no page
// of the outline is read for either.
test("any other refusal reads nothing", async () => {
  const NODE = "<statement-2>";
  const reads = answerTreeReads();
  answerPatches(refused.INVALID_POINTER);
  const no = Promise.withResolvers<void>();
  answerDeletes({ ...fixture.deleted.refused.PARENT_CONTENDED, gate: no.promise });
  const { client, writes } = mount();
  await act(async () => {
    expect(await writes().move(STATEMENT, "indent")).toMatchObject({ status: "refused" });
  });
  expect(writes().lines.get(STATEMENT)?.text).toBe(ANSWER_LINES.refused_invalid_pointer);
  expect(drawnRead(client, KEY), "the refused move is still drawn").toBe(heldRead(client, KEY));
  let removed: Promise<unknown> | undefined;
  act(() => {
    removed = writes().remove(NODE, 2);
  });
  expect(drawnIds(client), "the delete was not drawn at its press").not.toContain(NODE);
  await act(async () => {
    no.resolve();
    expect(await removed).toMatchObject({ status: "refused" });
  });
  expect(writes().lines.get(NODE)?.text).toBe(ANSWER_LINES.refused_parent_contended);
  expect(drawnRead(client, KEY), "the refused delete's rows are not drawn again").toBe(
    heldRead(client, KEY)
  );
  expect(drawnIds(client)).toEqual((converted.nodes ?? []).map((node) => node.id));
  await waitInAct(50);
  expect(reads.cursors, "a refusal read the outline").toEqual([]);
});

// ---------------------------------------------------------------------------------------------
// A new row (R3, its logic): the wait for its node and the one `PATCH` that places it
// (`new-rows.ts`), over the fixture's issue whose tree artifact owes its index - `owed`, the read
// before the block index has read the room's write, which names the tree artifact among
// `owed_documents` and holds no node of the block, and `indexed`, the read after, which holds the
// paragraph the page wrote with a rank and a `placement_seq`, at the end of the issue's own blocks
// under the issue, where the server keeps it.
// ---------------------------------------------------------------------------------------------

const OWED_ISSUE = "<owed-issue>";
const owedRead = renamed(fixture.owed.owed.body, OWED_ISSUE) as unknown as TreeAnswer;
const indexedRead = renamed(fixture.owed.indexed.body, OWED_ISSUE) as unknown as TreeAnswer;

/** The block the page wrote, by the block id it chose for it, which the fixture's server indexed
 *  the paragraph under. */
const WRITTEN = "<owed-paragraph>";

/** The new row New row below makes on the owed issue's criterion, a block of its spec: first among
 *  the issue's own blocks, right after the spec's, under the issue. */
function belowCriterion(): NewRowAsk {
  const from = "<owed-criterion>";
  const verdict = verdictsOn(owedRead, from).new_below;
  if (verdict.kind !== "new") throw new Error("New row below is not offered on the owed criterion");
  return {
    blockId: WRITTEN,
    entry: "new_below",
    from,
    parent: KEY,
    place: verdict.place,
    under: KEY,
  };
}

/** The new row New row below makes on the owed issue's requirement, a block of the issue's own
 *  fragment under the issue that the indexed read holds: right after it, under the issue. */
function belowRequirement(): NewRowAsk {
  const from = "<owed-requirement>";
  const verdict = verdictsOn(indexedRead, from).new_below;
  if (verdict.kind !== "new") throw new Error("New row below is not offered on the requirement");
  return {
    blockId: WRITTEN,
    entry: "new_below",
    from,
    parent: KEY,
    place: verdict.place,
    under: KEY,
  };
}

/** The server's answer to the one placing `PATCH` of `ask`: the node where its body puts it, under
 *  `placementSeq`, the next placement_seq unless given, as a move's answer is (`fixture.moved`). */
function placedAnswer(ask: NewRowAsk, placementSeq = "<seq:owed-paragraph>@2"): Exchange {
  return { body: { ...ask.place.body, placement_seq: placementSeq }, status: 200 };
}

// What a case holds - the reads it answers and the live feed it put up - each put back or ended
// after the case.
const spies: { mockRestore(): void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** Answers each read of the tree: a read of Graph's outline, or of a next page of it, with
 *  `answer`, or with none where none is given; and the prose read (`kind=prose`, the read a new
 *  row's node is read with) with the next of `prose`, its last again once they run out, or with
 *  none where none is given. Counts the reads of the outline (`count`) and the prose reads
 *  (`prose`). */
function answerOutline(
  answer?: TreeAnswer,
  ...prose: readonly TreeAnswer[]
): { readonly count: () => number; readonly prose: () => number } {
  const sent = { outline: 0, prose: 0 };
  const left = [...prose];
  const never = Promise.withResolvers<TreeAnswer>().promise;
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      if (query.kind?.includes("prose") === true) {
        sent.prose += 1;
        const next = left.length > 1 ? left.shift() : left[0];
        return next === undefined ? never : Promise.resolve(next);
      }
      sent.outline += 1;
      return answer === undefined ? never : Promise.resolve(answer);
    })
  );
  return { count: () => sent.outline, prose: () => sent.prose };
}

/** The page's new rows of the issue and its node writes, under a client that holds Graph's read
 *  `held`, observed as Graph observes it, so a refresh of it reads it. Answers how the page hears
 *  the tree artifact's version the room's write publishes, as the page's one live feed hands each
 *  event it reads to the readers that listen (`api/feed-listeners.ts`): what sends the prose read
 *  (`new-rows.ts`' `listen`). */
function mountNewRows(held: TreeAnswer = owedRead) {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  const view = renderHook(
    () => {
      useQuery(outlineQuery(KEY, "graph"));
      return { rows: useNewRows(KEY), writes: useNodeWrites({ closed: false, key: KEY }) };
    },
    { wrapper: pageWrapper(client) }
  );
  const hearVersion = () =>
    act(() => tellFeedEvent(client, treeVersion(serverRead(client, KEY)?.tree ?? "")));
  return { client, hearVersion, view };
}

/** Draws the new row `ask` and has its first character written in the room. */
function typed(client: QueryClient, ask: NewRowAsk): void {
  act(() => {
    drawNewRow(client, KEY, ask);
    typeNewRow(client, KEY, ask.blockId, "A");
  });
}

let versions = 1;

/** The version the room's write publishes for the tree artifact `tree` (the owed issue's where none
 *  is given), as the live feed delivers it. */
function treeVersion(tree = owedRead.tree): DispatchEvent {
  versions += 1;
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: versions,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: tree, name: "tree", version: versions },
    project: "CORE",
    seq: versions,
    type: "artifact.version",
  } as unknown as DispatchEvent;
}

// The tree is read again on the tree artifact's version event by the page's event refresh, to
// which the new rows add no read of their own; the first character reads nothing. That read of
// Graph's outline places no new row's node: the prose read does (`new-rows.test.ts`).
test("the tree artifact's version reads the tree again", async () => {
  const reads = answerOutline(indexedRead);
  const ask = belowCriterion();
  const patches = answerPatches(placedAnswer(ask));
  const { client } = mountNewRows();
  typed(client, ask);
  await waitInAct(50);
  expect(reads.count(), "the first character read the tree").toBe(0);
  // The feed runs each event's refresh as this does (`api/event-feed.ts`).
  act(() => refreshQueries(client, eventRefreshTargets(treeVersion())));
  await waitFor(() => expect(reads.count(), "the version read no tree").toBe(1));
  // That read holds the node with a rank and a placement_seq, which places nothing.
  await waitInAct(50);
  expect(patches.calls, "Graph's read placed the new row's node").toEqual([]);
});

// While the read Graph holds names the tree artifact among `owed_documents`, one prose read goes
// each 30 s of the page's clock from the first character, and none at the 2 minutes or past them.
test("an owed fragment is read again every 30 s for at most 2 minutes", async () => {
  await onFakeClock(async () => {
    const reads = answerOutline(owedRead, owedRead);
    const send = spyOn(api, "send");
    spies.push(send);
    expect(owedRead.owed_documents?.some((owed) => owed.artifact_id === owedRead.tree)).toBe(true);
    const { client } = mountNewRows();
    typed(client, belowCriterion());
    await settle();
    expect(reads.prose(), "the first character read the tree").toBe(0);
    for (const period of [1, 2, 3]) {
      await jump(NEW_ROW_READ_MS);
      expect(reads.prose(), `the read of the period ending at ${period * 30} s`).toBe(period);
    }
    for (const period of [4, 5, 6]) {
      await jump(NEW_ROW_READ_MS);
      expect(reads.prose(), `a read in the period ending at ${period * 30} s`).toBe(3);
    }
    expect(reads.count(), "a tick read Graph's outline").toBe(0);
    expect(send, "a write went for a node no read holds").not.toHaveBeenCalled();
  });
});

// A prose read that lacks the node sends nothing; the first that holds it with a rank and a
// placement_seq sends one PATCH to the row's place, under that placement_seq, through the node's
// chain: its answer is drawn over the held read, the row leaves the store, and no outline is read.
// A version after it sends no second PATCH.
test("the read that holds the node sends the one placing PATCH", async () => {
  const ask = belowCriterion();
  const patches = answerPatches(placedAnswer(ask));
  const reads = answerOutline(undefined, owedRead, indexedRead);
  const { client, hearVersion, view } = mountNewRows();
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(reads.prose()).toBe(1));
  await waitInAct(50);
  expect(patches.calls, "a read that lacks the node sent a PATCH").toEqual([]);
  const written = indexedRead.nodes?.find((node) => node.id === WRITTEN);
  expect(written?.rank, "the fixture's indexed read holds the node with no rank").toBeString();
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]).toEqual({
    body: ask.place.body,
    id: WRITTEN,
    ifMatch: `"${String(written?.placement_seq)}"`,
  });
  await waitFor(() => expect(view.result.current.rows).toEqual([]));
  expect<unknown>(heldNode(client, WRITTEN)?.placement_seq).toBe("<seq:owed-paragraph>@2");
  expect(heldNode(client, WRITTEN)?.parent?.id).toBe(KEY);
  expect(cached(client), "the placing was written into the cache").toEqual(owedRead);
  await waitInAct(50);
  expect(reads.count(), "the outline was read after the PATCH").toBe(0);
  hearVersion();
  await waitInAct(50);
  expect(patches.calls, "a later read sent a second PATCH").toHaveLength(1);
  expect(reads.count(), "the outline was read more than once").toBe(0);
});

// New row below on a block of the issue's own fragment that stands directly under the issue keeps
// the node under the issue: the server writes no part_of and answers the placing PATCH with the
// placement_seq it went under. The fixture's indexed read holds the written paragraph right before
// the requirement, a block of the issue's own fragment under the issue; New row below on the
// requirement places it right after it. The answer drawn over the held read puts the node there,
// which lets the row go: its placement_seq never changes.
test("a placing answered with the placement_seq it went under lets the row go once the held read holds the node at the answer's place", async () => {
  const ask = belowRequirement();
  const { from } = ask;
  const sentSeq = nodeOf(indexedRead, WRITTEN).placement_seq;
  const patches = answerPatches(placedAnswer(ask, String(sentSeq)));
  answerOutline(undefined, indexedRead);
  const { client, hearVersion, view } = mountNewRows();
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual({ after: from, parent: `issue/${KEY}` });
  await waitFor(() =>
    expect(view.result.current.rows, "the new row under the same parent is placed").toEqual([])
  );
  expect(heldNode(client, WRITTEN)?.placement_seq, "the answer's placement_seq changed").toBe(
    sentSeq
  );
  const underIssue = heldChildIds(client, KEY);
  expect(underIssue, "the node stands elsewhere than right after the requirement").toEqual([
    "<owed-criterion>",
    from,
    WRITTEN,
  ]);
  expect(cached(client), "the placing was written into the cache").toEqual(owedRead);
});

// New row below on the owed criterion, the last block of the spec under the issue that a read
// holds, sends `after: null`, and the server answers it with the last ranked sibling of the spec's
// band it holds: a statement an edit removed, gone, which keeps its part_of and its rank and which
// no tree read holds. The answer drawn over the held read finds no such sibling and puts the
// node at the place the body asked for, ranked, first in its band, right after the criterion,
// which lets the row go by the parent the answer names; no read of the outline follows.
test("a placing whose answer names a gone sibling as after lets the row go once the held read holds the node under the answer's parent", async () => {
  const ask = belowCriterion();
  const gone = "<owed-gone-statement>";
  expect(ask.place.body, "New row below on the criterion names another place").toEqual({
    after: null,
    parent: `issue/${KEY}`,
  });
  expect(
    indexedRead.nodes?.some((node) => node.id === gone),
    "the read holds the gone statement"
  ).toBe(false);
  const patches = answerPatches({
    body: { after: gone, parent: `issue/${KEY}`, placement_seq: "<seq:owed-paragraph>@2" },
    status: 200,
  });
  const reads = answerOutline(indexedRead, indexedRead);
  const { client, hearVersion, view } = mountNewRows();
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await waitInAct(50);
  expect(reads.count(), "the outline was read after the PATCH").toBe(0);
  await waitFor(() =>
    expect(
      view.result.current.rows,
      "the new row whose answer names a gone sibling is placed"
    ).toEqual([])
  );
  const underIssue = heldChildIds(client, KEY);
  expect(underIssue, "the node stands elsewhere than right after the criterion").toEqual([
    "<owed-criterion>",
    WRITTEN,
    "<owed-requirement>",
  ]);
});

// An answer that names another parent than the body - the requirement, a block of the issue's own
// fragment under the issue - and, as `after`, a sibling gone under it that no read holds: the
// answer drawn over the held read puts the node under the requirement, ranked, right after no
// sibling, and the row is let go by the parent the answer names.
test("a placing whose answer names another parent and a gone sibling there lets the row go once the held read holds the node ranked under that parent", async () => {
  const ask = belowCriterion();
  const parent = "<owed-requirement>";
  const gone = "<owed-gone-paragraph>";
  expect(ask.place.body.parent, "the body names the answer's parent").not.toBe(parent);
  expect(
    indexedRead.nodes?.some((node) => node.id === gone),
    "the read holds the gone sibling"
  ).toBe(false);
  const patches = answerPatches({
    body: { after: gone, parent, placement_seq: "<seq:owed-paragraph>@2" },
    status: 200,
  });
  answerOutline(undefined, indexedRead);
  const { client, hearVersion, view } = mountNewRows();
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await waitFor(() =>
    expect(
      view.result.current.rows,
      "the new row whose answer names another parent and a gone sibling is placed"
    ).toEqual([])
  );
  const placed = heldNode(client, WRITTEN);
  expect(placed?.parent?.id, "the node stands under another parent than the answer's").toBe(parent);
  expect(placed?.rank, "the node holds no rank").toBeString();
  expect(cached(client), "the placing was written into the cache").toEqual(owedRead);
});

/** A second block the page wrote under the owed issue, by the block id it chose for it. */
const SECOND = "<owed-paragraph-2>";

// New row below on the owed criterion twice before the index's tick: two rows with one body,
// `after: null` under the issue, whose nodes one prose read holds, so both placing PATCHes go from
// it, each on its own chain. The server puts each first in the band of the issue's own blocks as
// it takes it, right after the gone statement, which it answers as `after`: the node it took first
// stands second. The page draws each answer at its body's place as it takes it, first in that
// band, so the held read holds the two nodes in that order, and each row is let go by the parent
// the answer names, with no read of the outline.
test("two placings under one parent that land together let each row go once the held read holds its node under that parent", async () => {
  const gone = "<owed-gone-statement>";
  const first = belowCriterion();
  const second: NewRowAsk = { ...belowCriterion(), blockId: SECOND };
  expect(first.place.body, "New row below on the criterion names another place").toEqual({
    after: null,
    parent: `issue/${KEY}`,
  });
  const written = nodeOf(indexedRead, WRITTEN);
  const secondNode = {
    ...written,
    block_id: SECOND,
    id: SECOND,
    placement_seq: "<seq:owed-paragraph-2>" as unknown as number,
    rank: "<rank:4>",
  };
  const bothHeld: TreeAnswer = {
    ...indexedRead,
    nodes: [...(indexedRead.nodes ?? []), secondNode],
  };
  const taken: Readonly<Record<string, string>> = {
    [SECOND]: "<seq:owed-paragraph-2>@2",
    [WRITTEN]: "<seq:owed-paragraph>@2",
  };
  const patches: string[] = [];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, ({ params }) => {
      const id = decodeURIComponent(String(params.id));
      patches.push(id);
      return Response.json({ after: gone, parent: `issue/${KEY}`, placement_seq: taken[id] });
    })
  );
  // The server's order once both are taken: the second row's node right after the criterion, then
  // the first row's, of one band.
  const landed: TreeAnswer = {
    ...indexedRead,
    nodes: [
      nodeOf(indexedRead, KEY),
      nodeOf(indexedRead, "<owed-criterion>"),
      { ...secondNode, placement_seq: taken[SECOND] as unknown as number },
      { ...written, placement_seq: taken[WRITTEN] as unknown as number },
      nodeOf(indexedRead, "<owed-requirement>"),
    ],
  };
  const reads = answerOutline(landed, bothHeld);
  const { client, hearVersion, view } = mountNewRows();
  typed(client, first);
  typed(client, second);
  hearVersion();
  await waitFor(() => expect(patches).toHaveLength(2));
  expect(patches, "a PATCH went for another node").toEqual(
    expect.arrayContaining([WRITTEN, SECOND])
  );
  await waitInAct(50);
  expect(reads.count(), "the outline was read after the PATCHes").toBe(0);
  await waitFor(() =>
    expect(heldChildIds(client, KEY), "the held read holds another order").toEqual([
      "<owed-criterion>",
      SECOND,
      WRITTEN,
      "<owed-requirement>",
    ])
  );
  await waitFor(() =>
    expect(
      view.result.current.rows,
      "each new row placed together with another under one parent is let go"
    ).toEqual([])
  );
});

// New row below on the requirement names it as `after`. An edit of the room removes the
// requirement while the reader types, so the reads that hold the node hold it no more - the tree
// read leaves a gone block out - and the PATCH goes with that `after` all the same. The server
// takes it and answers with that same sibling, which no read holds: the answer drawn over the
// held read puts the node last under the issue, ranked, and the row is let go by the parent the
// answer names.
test("a placing whose body names a sibling gone before the PATCH lets the row go once the held read holds the node under the answer's parent", async () => {
  const ask = belowRequirement();
  const { from } = ask;
  const removed: TreeAnswer = {
    ...indexedRead,
    nodes: (indexedRead.nodes ?? []).filter((node) => node.id !== from),
  };
  const patches = answerPatches({
    body: { after: from, parent: `issue/${KEY}`, placement_seq: "<seq:owed-paragraph>@2" },
    status: 200,
  });
  const reads = answerOutline(removed, removed);
  const { client, hearVersion, view } = mountNewRows({
    ...owedRead,
    nodes: (owedRead.nodes ?? []).filter((node) => node.id !== from),
  });
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body, "the PATCH names another place").toEqual({
    after: from,
    parent: `issue/${KEY}`,
  });
  await waitInAct(50);
  expect(reads.count(), "the outline was read after the PATCH").toBe(0);
  await waitFor(() =>
    expect(
      view.result.current.rows,
      "the new row whose body names a sibling gone before the PATCH is let go"
    ).toEqual([])
  );
  expect(heldChildIds(client, KEY), "the node stands elsewhere than under the issue").toEqual([
    "<owed-criterion>",
    WRITTEN,
  ]);
});

// Past 2 minutes of the page's clock from the first character, the row says that its block is
// saved and not yet placed, and no read and no PATCH goes for it, then or later, though a version
// of the tree artifact comes.
test("past 2 minutes the row says the block is saved and not yet placed", async () => {
  await onFakeClock(async () => {
    const reads = answerOutline(owedRead, owedRead);
    const send = spyOn(api, "send");
    spies.push(send);
    const { client, hearVersion, view } = mountNewRows();
    typed(client, belowCriterion());
    await settle();
    // `jump` moves the clock 1 ms past its span: this stands 1 ms before the 2 minutes, and the
    // jump after it at them.
    await jump(NEW_ROW_WAIT_MS - 2);
    expect(view.result.current.rows[0]?.stage, "the row is waited out before 2 minutes").toBe(
      "typed"
    );
    await jump(0);
    expect(view.result.current.rows[0]?.stage).toBe("waited");
    expect(newRowLine(view.result.current.rows, WRITTEN)).toBe(ANSWER_LINES.saved_not_placed);
    const atTwoMinutes = reads.prose();
    hearVersion();
    await jump(NEW_ROW_READ_MS * 2);
    expect(send, "a PATCH went past the 2 minutes").not.toHaveBeenCalled();
    expect(reads.prose(), "a read went past the 2 minutes").toBe(atTwoMinutes);
    expect(newRowLine(view.result.current.rows, WRITTEN)).toBe(ANSWER_LINES.saved_not_placed);
  });
});

// A refusal of the placing PATCH draws the node where the server keeps it, under the issue with
// its placement_seq, at the end of the issue's own blocks, with the refusal's line on its row:
// the row leaves the store, so the tree draws the node there, and the outline hears of it, which
// keeps the focus on it.
test("a refused placing PATCH keeps the node where the server holds it", async () => {
  const patches = answerPatches(refused.INVALID_POINTER);
  answerOutline(undefined, indexedRead);
  const { client, hearVersion, view } = mountNewRows();
  const heard: string[] = [];
  const stop = subscribeRefusedPlacings(client, KEY, (node, blockId) =>
    heard.push(`${node} ${blockId}`)
  );
  try {
    typed(client, belowCriterion());
    hearVersion();
    await waitFor(() => expect(patches.calls).toHaveLength(1));
    await waitFor(() => expect(view.result.current.rows).toEqual([]));
    expect(heldNode(client, WRITTEN)).toEqual(
      indexedRead.nodes?.find((node) => node.id === WRITTEN)
    );
    expect(cached(client)).toEqual(owedRead);
    expect(view.result.current.writes.lines.get(WRITTEN)?.text).toContain(
      ANSWER_LINES.refused_invalid_pointer
    );
    expect(heard).toEqual([`${WRITTEN} ${WRITTEN}`]);
  } finally {
    stop();
  }
});

// ---------------------------------------------------------------------------------------------
// A new row on a tree read of several pages (R3, R15): until its PATCH the server keeps the block
// at the end of the issue's own blocks, which the fixture's `paged` read holds on its second page,
// and a read made again reads only the pages the page has loaded. The paragraph of the issue's own
// fragment under the issue that only that page holds, with a rank and a placement_seq, stands for
// the new row's block, which the prose read holds as that page does.
// ---------------------------------------------------------------------------------------------

const firstPage = renamed(fixture.paged.pages[0]?.body) as unknown as TreeAnswer;
const secondPage = renamed(fixture.paged.pages[1]?.body) as unknown as TreeAnswer;

/** The block the page wrote, by the block id it chose for it: the paragraph the second page
 *  holds. */
const PAGED = "<tree/paragraph>";

/** New row under the first statement, a row of the first page whose subtree stands whole there,
 *  made on the first page alone. */
function underFirstStatement(): NewRowAsk {
  const from = "<statement-1>";
  const verdict = verdictsOn(firstPage, from).new_under;
  if (verdict.kind !== "new")
    throw new Error("New row under is not offered on the first statement");
  return {
    blockId: PAGED,
    entry: "new_under",
    from,
    parent: from,
    place: verdict.place,
    under: from,
  };
}

/** The paged cases' new row under the first statement (`underFirstStatement`), the gate `out`
 *  that holds its placing PATCH's answer until the case resolves it, and the PATCHes sent, each
 *  answered with the paragraph's next placement_seq. */
function pagedPlacing(): {
  readonly ask: NewRowAsk;
  readonly out: { readonly resolve: () => void };
  readonly patches: { readonly calls: Patch[] };
} {
  const ask = underFirstStatement();
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({
    ...placedAnswer(ask, "<seq:tree/paragraph>@2"),
    gate: out.promise,
  });
  return { ask, out, patches };
}

// A typed row whose node only the second page holds, on a first page that owes the tree artifact
// nothing: the prose read holds the node with a rank and a placement_seq, so the one placing
// PATCH goes with the row's body under that placement_seq, and no page of Graph's read is read.
test("a new row's node the first page lacks is read with the prose read and placed, and no next page", async () => {
  const reads = answerOutline(undefined, secondPage);
  const { ask, out, patches } = pagedPlacing();
  expect(firstPage.owed_documents ?? [], "the first page owes an index").toEqual([]);
  expect(
    firstPage.nodes?.some((node) => node.block_id === PAGED),
    "the first page holds it"
  ).toBe(false);
  const written = secondPage.nodes?.find((node) => node.id === PAGED);
  expect(written?.rank, "the second page holds the node with no rank").toBeString();
  const { client, hearVersion, view } = mountNewRows(firstPage);
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(reads.count(), "a page of Graph's read was read before the PATCH").toBe(0);
  expect(patches.calls[0]).toEqual({
    body: ask.place.body,
    id: PAGED,
    ifMatch: `"${String(written?.placement_seq)}"`,
  });
  await act(async () => {
    out.resolve();
  });
  await waitFor(() => expect(view.result.current.rows).toEqual([]));
  await waitInAct(50);
  expect(patches.calls, "a later read sent a second PATCH").toHaveLength(1);
});

// While the prose read names the tree artifact among `owed_documents`, the block is not indexed
// yet: no page of Graph's read is read for its node, however often that read is sent. The first
// prose read that owes it no more holds the node, which is placed, and no page is read then either.
test("no next page is read for a new row's node while the read owes the tree artifact's index", async () => {
  const { ask, out, patches } = pagedPlacing();
  const { tree } = firstPage;
  if (tree === null) throw new Error("the paged read names no tree artifact");
  const owing: TreeAnswer = { ...firstPage, owed_documents: [{ artifact_id: tree, version: 1 }] };
  const reads = answerOutline(undefined, owing, owing, secondPage);
  const { client, hearVersion } = mountNewRows(owing);
  typed(client, ask);
  hearVersion();
  await waitInAct(50);
  hearVersion();
  await waitInAct(50);
  expect(reads.count(), "a page was read while the read owes the tree's index").toBe(0);
  expect(patches.calls).toEqual([]);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(reads.count(), "a page of Graph's read was read before the PATCH").toBe(0);
  await act(async () => {
    out.resolve();
  });
});

// Three pages: where the second page still lacks the node and names a third, no page of Graph's
// read is read for it: the prose read holds the node, and the one placing PATCH goes.
test("a new row's node past the second page is read with the prose read and placed, and no page", async () => {
  const middleCursor = "<cursor:page-2>";
  const page1: TreeAnswer = { ...firstPage, cursor: middleCursor };
  const reads = answerOutline(page1, secondPage);
  const { ask, out, patches } = pagedPlacing();
  const { client, hearVersion } = mountNewRows(page1);
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(reads.count(), "a page of Graph's read was read before the PATCH").toBe(0);
  await act(async () => {
    out.resolve();
  });
});

// A refused prose read leaves the row waiting with no retry loop of its own; the next version of
// the tree artifact within the 2 minutes sends it again.
test("a refused prose read does not retry on its own and leaves the row waiting", async () => {
  let prose = 0;
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
      if (query.kind?.includes("prose") !== true) return Promise.withResolvers<never>().promise;
      prose += 1;
      if (prose === 1) throw new Error("unavailable");
      return secondPage;
    })
  );
  const { ask, out, patches } = pagedPlacing();
  const { client, hearVersion, view } = mountNewRows(firstPage);
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(prose).toBe(1));
  await waitInAct(80);
  expect(prose, "a refused prose read retried on its own").toBe(1);
  expect(patches.calls).toEqual([]);
  expect(view.result.current.rows[0]?.stage).toBe("typed");
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(prose).toBe(2);
  await act(async () => {
    out.resolve();
  });
});

// A read of Graph's tree out as the placing PATCH goes, made again from the first page, can read
// its first page before the move put the node under the first statement and its next page after
// the move took the node from the end of the issue's own blocks, so it answers with the node on no
// page. The page gives that read up before the PATCH goes, its request aborted and the answer held
// before it kept, and owes it, so it never takes the place of the read the PATCH's answer is drawn
// over, which holds the node as the prose read gave it.
test("a tree read out as the placing PATCH goes is given up and never lands over its answer", async () => {
  const { ask, out, patches } = pagedPlacing();
  const never = Promise.withResolvers<TreeAnswer>().promise;
  const leftEnd: TreeAnswer = {
    ...secondPage,
    nodes: (secondPage.nodes ?? []).filter((node) => node.id !== PAGED),
  };
  // Whether the PATCH has moved the node: a next page read since lacks it.
  let moved = false;
  // The read out as the PATCH goes, held until the case lets it answer, and the signal it went
  // with. Every read from the first page after it never answers here.
  const spanning = Promise.withResolvers<void>();
  const signals: AbortSignal[] = [];
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}, init = {}) => {
      if (query.kind?.includes("prose") === true) return secondPage;
      if (query.cursor !== undefined) return moved ? leftEnd : secondPage;
      if (init.signal === undefined || signals.length > 0) return never;
      signals.push(init.signal);
      await spanning.promise;
      return firstPage;
    })
  );
  const { queryKey } = outlineQuery(KEY, "graph");
  const { client, hearVersion } = mountNewRows(firstPage);
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  expect(signals, "Graph's read was not read again").toHaveLength(1);
  typed(client, ask);
  hearVersion();
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  const state = client.getQueryState(queryKey);
  const asPatchWent = { fetchStatus: state?.fetchStatus, isInvalidated: state?.isInvalidated };
  moved = true;
  await act(async () => {
    out.resolve();
  });
  await waitFor(() =>
    expect<unknown>(heldNode(client, PAGED)?.placement_seq, "the answer was not taken").toBe(
      "<seq:tree/paragraph>@2"
    )
  );
  await act(async () => {
    spanning.resolve();
  });
  await waitInAct(50);
  expect(heldNode(client, PAGED)?.parent?.id, "the held read lost the placed node").toBe(
    "<statement-1>"
  );
  expect<unknown>(heldNode(client, PAGED)?.placement_seq).toBe("<seq:tree/paragraph>@2");
  expect(cached(client), "the placing was written into the cache").toEqual(firstPage);
  expect(signals[0]?.aborted, "the read out as the PATCH went was not given up").toBe(true);
  expect(asPatchWent, "the read given up is not owed").toEqual({
    fetchStatus: "idle",
    isInvalidated: true,
  });
});

// R4: a move's PATCH gives up Graph's read out as it goes, as a placing does: that read can read a
// page before the move and another after it, and its answer would land over the held read the
// move's answer is drawn over. The read given up is owed, and the move's answer stands.
test("a tree read out as a move's PATCH goes is given up and its answer stands", async () => {
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.move_up, gate: out.promise });
  const signals: AbortSignal[] = [];
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, _query = {}, init = {}) => {
      if (init.signal !== undefined) signals.push(init.signal);
      return Promise.withResolvers<TreeAnswer>().promise;
    })
  );
  const { queryKey } = outlineQuery(KEY, "graph");
  const { client, writes } = mount();
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  expect(signals, "Graph's read was not read again").toHaveLength(1);
  let taken: Promise<unknown> | undefined;
  await act(async () => {
    taken = writes().move(STATEMENT, "move_up");
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  const state = client.getQueryState(queryKey);
  expect(
    { fetchStatus: state?.fetchStatus, isInvalidated: state?.isInvalidated },
    "the read out as the move went is not given up and owed"
  ).toEqual({ fetchStatus: "idle", isInvalidated: true });
  expect(signals[0]?.aborted, "the read out as the move went was not aborted").toBe(true);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect<unknown>(heldNode(client, STATEMENT)?.placement_seq).toBe(
    moved.move_up.body.placement_seq
  );
  expect(cached(client), "the move was written into the cache").toEqual(converted);
});

// ---------------------------------------------------------------------------------------------
// A taken move to a place the held pages lack (R4, R12): R7's re-read reads as many pages as the
// page had loaded, so where the answer's place stands on a page the page has not read, the page
// first reads the next pages until one holds it, and the re-read reads as far. The paragraph of
// the issue's own fragment that the fixture's second page holds stands here under the question,
// at the end of the issue's subtree on the first page, as the page held it before an outdent;
// outdented, it goes under the issue at the end of the issue's own blocks, right after the code
// block, which only the second page holds.
// ---------------------------------------------------------------------------------------------

/** The last block of the issue's own fragment, which only the fixture's second page holds. */
const LAST_OWN = "<tree/code_block>";

const pagedParagraph = nodeOf(secondPage, PAGED);

const firstNodes = firstPage.nodes ?? [];

/** Where the context the first page carries starts, after the issue's subtree. */
const contextAt = firstNodes.findIndex((node) => node.role === "context");

/** The first page as the page held it before the outdent: the paragraph under the question, at
 *  the end of the issue's subtree, after the criterion's. */
const underQuestion: TreeAnswer = {
  ...firstPage,
  nodes: [
    ...firstNodes.slice(0, contextAt),
    { ...pagedParagraph, parent: nodeOf(firstPage, "<criterion>").parent },
    ...firstNodes.slice(contextAt),
  ],
};

const OUTDENT_SEQ = "<seq:tree/paragraph>@2";

/** The server's second page once the outdent is taken: the paragraph right after the code block. */
const outdentedSecond: TreeAnswer = {
  ...secondPage,
  nodes: (secondPage.nodes ?? [])
    .filter((node) => node.id !== PAGED)
    .flatMap((node) =>
      node.id === LAST_OWN
        ? [
            node,
            {
              ...pagedParagraph,
              placement_seq: OUTDENT_SEQ as unknown as number,
              rank: "<rank:8>",
            },
          ]
        : [node]
    ),
};

/** The server's answer to the outdent of the paragraph: under the issue, right after the sibling
 *  `after` names, under its next placement_seq. */
function outdentedTo(after: string): Exchange {
  return {
    body: { after, parent: "issue/<issue>", placement_seq: OUTDENT_SEQ },
    status: 200,
  };
}

/** Answers each read of the issue's tree as the server does once the outdent is taken: the first
 *  page where the read names no cursor, once `first` settles, and `next` for the page its cursor
 *  names, or a 503 where `next` is `refused`. Keeps each read's cursor, null where it names none. */
function answerOutdentedReads(
  next: TreeAnswer | "refused",
  first: Promise<void> = Promise.resolve()
): { readonly cursors: (string | null)[] } {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor === null) {
        await first;
        return Response.json(firstPage);
      }
      if (next === "refused") {
        return Response.json({ code: "UNAVAILABLE", error: "unavailable" }, { status: 503 });
      }
      return Response.json(next);
    })
  );
  return { cursors };
}

// The outdent's answer puts the paragraph after the code block, which the first page lacks: the
// page reads the next page, from the press, and no read of the outline follows (this issue's R3).
// The held read is the two pages as the server answered them with the outdent drawn over them: the
// paragraph once, at the next page's place, its copy on the first page, which the cache keeps, not
// drawn.
test("a taken move to a place the held pages lack reads the next page and no read of the outline after it", async () => {
  expect(underQuestion.cursor, "the first page names no next page").toBeString();
  expect(nodeOf(underQuestion, PAGED).parent?.id, "the paragraph stands under no question").toBe(
    "<question>"
  );
  expect(
    underQuestion.nodes?.some((node) => node.id === LAST_OWN),
    "the first page holds the code block"
  ).toBe(false);
  const reread = Promise.withResolvers<void>();
  const reads = answerOutdentedReads(outdentedSecond, reread.promise);
  const patches = answerPatches(outdentedTo(LAST_OWN));
  const { client, writes } = mount(underQuestion);
  try {
    let outcome: unknown;
    await act(async () => {
      outcome = await writes().move(PAGED, "outdent");
    });
    expect(outcome).toMatchObject({ status: "taken" });
    expect(
      patches.calls.map((call) => call.body),
      "the outdent names the issue alone"
    ).toEqual([{ parent: `issue/${KEY}` }]);
    await waitFor(() =>
      expect(reads.cursors, "the reads after the outdent").toEqual([firstPage.cursor])
    );
    const ids = heldIds(client);
    expect(
      ids.filter((id) => id === PAGED),
      "the held read holds the paragraph but once"
    ).toHaveLength(1);
    expect(ids.indexOf(PAGED), "the paragraph stands right after the code block").toBe(
      ids.indexOf(LAST_OWN) + 1
    );
    expect(heldNode(client, PAGED)?.parent?.id).toBe(KEY);
    expect(cached(client), "the cache holds another read than the server's two pages").toEqual(
      mergeTreePages([underQuestion, outdentedSecond])
    );
  } finally {
    reread.resolve();
  }
  await waitInAct(50);
  expect(reads.cursors, "the outline was read after the outdent").toEqual([firstPage.cursor]);
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "a read of the outline is out"
    ).toBe("idle")
  );
  expect(heldNode(client, PAGED)?.parent?.id, "the paragraph left its place").toBe(KEY);
});

test("a move queued behind a move to a page not loaded is planned after that page is read", async () => {
  const { client, writes } = mount(underQuestion);
  answerOutdentedReads(outdentedSecond);
  const patches: { body: unknown; ids: string[]; ifMatch: string | null }[] = [];
  const movedUp = { after: "<tree/table>", parent: `issue/${KEY}` };
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, async ({ request }) => {
      // Capture the held nodes when the PATCH arrives, before its answer or a refresh can change them.
      const ids = heldIds(client);
      patches.push({ body: await request.json(), ids, ifMatch: request.headers.get("If-Match") });
      return Response.json(
        patches.length === 1
          ? renamed(outdentedTo(LAST_OWN).body)
          : { ...movedUp, placement_seq: OUTDENT_SEQ }
      );
    })
  );

  await act(async () => {
    const outcomes = await Promise.all([
      writes().move(PAGED, "outdent"),
      writes().move(PAGED, "move_up"),
    ]);
    expect(outcomes).toEqual([{ status: "taken" }, { status: "taken" }]);
  });

  expect(patches).toHaveLength(2);
  expect(patches[0]?.ids).not.toContain(LAST_OWN);
  expect(patches[1]?.ids, "the second PATCH waits for the next page").toContain(LAST_OWN);
  expect(patches[1]?.body).toEqual(movedUp);
  expect(patches[1]?.ifMatch).toBe(`"${OUTDENT_SEQ}"`);
  expect(patches[1]?.ids.filter((id) => id === PAGED)).toHaveLength(1);
});

// The reads go only until the held pages hold the place. The same outdent answered with the memo
// as `after` reads the next page first: the answer names the body's parent, so the place is the
// one the body asked for, last of the issue's own blocks, which go on past the first page.
// Answered with the end of the issue's own blocks, which only the next page holds, it reads that
// page first too. No read of the outline follows.
test("the same move with a place past the held pages reads the next page first", async () => {
  const expected = [firstPage.cursor];
  for (const after of ["<memo>", LAST_OWN]) {
    const reads = answerOutdentedReads(outdentedSecond);
    answerPatches(outdentedTo(after));
    const { view, writes } = mount(underQuestion);
    await act(async () => {
      await writes().move(PAGED, "outdent");
    });
    await waitFor(() => expect(reads.cursors, `the reads after ${after}`).toEqual(expected));
    await waitInAct(50);
    expect(reads.cursors, `a read more after ${after}`).toEqual(expected);
    view.unmount();
  }
});

// An answer that names a gone sibling as `after` under a parent whose children the held pages hold
// all of: the prose block under the criterion indented under the statement above it, which holds
// no ranked child of the issue's own fragment, on a held read that names a next page. The server
// answers with the last ranked sibling of the spec's band under the statement, a block an edit
// removed, gone, which no page holds. The statement's subtree ends on the page held, so no next
// page can hold the place: none is read for it, and the outline is read no more.
test("a taken move whose answer names a gone sibling under a parent the held pages hold whole reads no next page", async () => {
  const prose = "<prose-under-criterion>";
  const parent = "<statement-3>";
  const paged: TreeAnswer = { ...converted, cursor: "<cursor:past-the-child-issue>" };
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      return cursor === null ? Response.json(paged) : lastPage();
    })
  );
  const patches = answerPatches({
    body: {
      after: "<gone-under-statement-3>",
      parent,
      placement_seq: "<seq:prose-under-criterion>@2",
    },
    status: 200,
  });
  const { writes } = mount(paged);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(prose, "indent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(
    patches.calls.map((call) => call.body),
    "the indent names another place"
  ).toEqual([{ after: null, parent }]);
  await waitInAct(50);
  expect(cursors, "the outline was read after the move").not.toContain(null);
  expect(
    cursors.filter((cursor) => cursor !== null),
    "a next page was read for a place no page holds"
  ).toEqual([]);
});

// R4 on a read of two pages, both held: the first page ends with the read's context nodes, and
// the issue's own blocks stand on the second. Move down on the paragraph is taken after the
// heading; until R7's re-read lands, the held read is the one the answer was written into, so a
// second Move down goes from where the first left it, after the bullet list, and not after the
// heading again.
test("a second Move down on a read of two pages goes from where the first left the block", async () => {
  const held: TreeAnswer = {
    ...secondPage,
    nodes: [...(firstPage.nodes ?? []), ...(secondPage.nodes ?? [])],
  };
  // R7's re-read is held out, so the case reads the held read the answers were written into.
  answerRequests(http.get(`/api/v1/issues/${KEY}/tree`, () => new Promise<never>(() => {})));
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    {
      body: { after: "<tree/heading>", parent, placement_seq: "<seq:tree/paragraph>@2" },
      status: 200,
    },
    {
      body: { after: "<tree/bullet_list>", parent, placement_seq: "<seq:tree/paragraph>@3" },
      status: 200,
    }
  );
  const { writes } = mount(held);
  await act(async () => {
    await writes().move(PAGED, "move_down");
  });
  await act(async () => {
    await writes().move(PAGED, "move_down");
  });
  expect(
    patches.calls.map((call) => call.body),
    "the second Move down goes from where the first left the block"
  ).toEqual([
    { after: "<tree/heading>", parent },
    { after: "<tree/bullet_list>", parent },
  ]);
});

// ---------------------------------------------------------------------------------------------
// A subtree on a read of two pages (R4, R7): the fixture's two pages as the server answered them,
// merged as the page merges a next page into the read it holds (`mergeTreePages`). The first page
// ends with the read's context nodes, which stand under no parent; the second goes on with more
// children of the issue and of the criterion, which the first page holds. So a subtree that the
// first page holds can go on past those context nodes on the second, and each taken move is
// drawn over the held read with the whole of each subtree it moves or follows.
// ---------------------------------------------------------------------------------------------

/** The fixture's two pages, merged as the page merges them. */
const twoPages = mergeTreePages([firstPage, secondPage]);

/** The read ids of the two pages, in the read's order. */
const twoPageIds = (twoPages.nodes ?? []).map((node) => node.id);

/** The criterion's block of the issue's own fragment: the first node of the second page. */
const UNDER_CRITERION = "<prose-under-criterion>";

/** The statement's subtree, which the first page holds whole: its lens, the lens's risk and
 *  finding, and its comment with that comment's block. */
const STATEMENT_SUBTREE = [
  STATEMENT,
  "<lens>",
  "<risk>",
  "<finding>",
  "<comment-on-statement-3>",
  "comment/<comment-on-statement-3>#b1",
];

/** The read ids of the held read's nodes, in the read's order. */
function heldIds(client: QueryClient): string[] {
  return (heldRead(client, KEY)?.nodes ?? []).map((node) => node.id);
}

/** `ids` with the run `subtree` taken out and put back right after `anchor`. */
function placedAfter(ids: readonly string[], subtree: readonly string[], anchor: string): string[] {
  const others = ids.filter((id) => !subtree.includes(id));
  const at = others.indexOf(anchor) + 1;
  return [...others.slice(0, at), ...subtree, ...others.slice(at)];
}

// Outdent on the statement goes under the question, after the criterion. The criterion's subtree
// goes on to the second page, past the first page's context nodes, with its block of the issue's
// own fragment, so the statement's subtree stands right after that block, on the second page.
test("a taken move after a block whose subtree goes on to the next page stands after the whole of that subtree", async () => {
  const [start] = secondPage.nodes ?? [];
  expect(
    { id: start?.id, parent: start?.parent?.id },
    "the second page starts with no child of the criterion"
  ).toEqual({ id: UNDER_CRITERION, parent: "<criterion>" });
  // R7's re-read is held out, so the case reads the held read the answer is drawn over.
  holdRereadOut();
  const parent = "ask/<question>";
  const patches = answerPatches({
    body: { after: "<criterion>", parent, placement_seq: "<seq:statement-3>@2" },
    status: 200,
  });
  const { client, writes } = mount(twoPages);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(STATEMENT, "outdent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls.map((call) => call.body)).toEqual([{ after: "<criterion>", parent }]);
  expect(
    heldIds(client),
    "the statement's subtree stands right after the criterion's last block, on the second page"
  ).toEqual(placedAfter(twoPageIds, STATEMENT_SUBTREE, UNDER_CRITERION));
  expect(heldNode(client, STATEMENT)?.parent?.id).toBe("<question>");
  expect(cached(client), "the move was written into the cache").toEqual(twoPages);
});

/** The criterion's subtree, which goes on to the second page with its block of the issue's own
 *  fragment. */
const CRITERION_SUBTREE = [
  "<criterion>",
  "<statement-1>",
  "<check-shared>",
  "<result>",
  "<child-check>",
  "<plan-task>",
  "<statement-2>",
  "<check-agent>",
  ...STATEMENT_SUBTREE,
  UNDER_CRITERION,
];

// Outdent on the criterion goes under the issue, last of the spec's blocks: the server answers
// after the decision, which the second page holds. The criterion's subtree goes on to the second
// page with its block of the issue's own fragment, which moves with it: the whole subtree stands
// right after the decision's reading, and no child of the criterion is left behind.
test("a taken move of a block whose children go on to the next page takes all of them along", async () => {
  holdRereadOut();
  const parent = `issue/${KEY}`;
  const patches = answerPatches({
    body: { after: "<decision>", parent, placement_seq: "<seq:criterion>@2" },
    status: 200,
  });
  const { client, writes } = mount(twoPages);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move("<criterion>", "outdent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls.map((call) => call.body)).toEqual([{ parent }]);
  expect(
    heldIds(client),
    "the criterion's whole subtree stands right after the decision's reading"
  ).toEqual(placedAfter(twoPageIds, CRITERION_SUBTREE, "<reading>"));
  expect(heldNode(client, "<criterion>")?.parent?.id).toBe(KEY);
  expect(cached(client), "the move was written into the cache").toEqual(twoPages);
});

/** The read id of the fixture's comment on the statement, which is on the statement's text. */
const COMMENT_ON_TEXT = "<comment-on-statement-3>";

/** The fixture's two pages with the statement's comment on its text as the read gives one that
 *  no person wrote in: that comment and its block are context nodes under the statement, in the
 *  middle of the first page, right before the context nodes that end it. */
const commentOnText: TreeAnswer = {
  ...twoPages,
  nodes: (twoPages.nodes ?? []).map(
    (node): TreeAnswerNode =>
      node.id === COMMENT_ON_TEXT || node.parent?.id === COMMENT_ON_TEXT
        ? { ...node, role: "context" }
        : node
  ),
};

// Outdent on the statement goes under the question, after the criterion, on a read whose
// comment on the statement's text is context under the statement. That comment and its block are
// part of the statement's subtree, so they move with it, right after the criterion's last block
// on the second page; only the context nodes that end the first page stay where they stand.
test("a taken move takes along the context nodes under the moved block, such as a comment on its text", async () => {
  holdRereadOut();
  const parent = "ask/<question>";
  const patches = answerPatches({
    body: { after: "<criterion>", parent, placement_seq: "<seq:statement-3>@2" },
    status: 200,
  });
  const { client, writes } = mount(commentOnText);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(STATEMENT, "outdent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls.map((call) => call.body)).toEqual([{ after: "<criterion>", parent }]);
  expect(
    heldIds(client),
    "the comment on the statement's text stands with the statement, after the criterion's last block"
  ).toEqual(placedAfter(twoPageIds, STATEMENT_SUBTREE, UNDER_CRITERION));
});

const STATEMENT_SEQ = "<seq:statement-3>@3";

/** The server's second page once the statement is outdented twice, under the issue after the
 *  decision: the statement's subtree, as the first page holds it, right after the decision's
 *  reading, the statement under the issue with its next placement_seq. The page starts where the
 *  first page's cursor names, so it holds the statement again. */
const outdentedStatementSecond: TreeAnswer = {
  ...secondPage,
  nodes: (secondPage.nodes ?? []).flatMap((node) =>
    node.id === "<reading>"
      ? [
          node,
          ...firstNodes
            .filter((each) => STATEMENT_SUBTREE.includes(each.id))
            .map((each) =>
              each.id === STATEMENT
                ? {
                    ...each,
                    parent: nodeOf(secondPage, "<decision>").parent,
                    placement_seq: STATEMENT_SEQ as unknown as number,
                  }
                : each
            ),
        ]
      : [node]
  ),
};

// On the first page alone, Outdent twice on the statement: under the question after the
// criterion, then under the issue, where the server answers after the decision, which only the
// second page holds. The second answer is drawn with the statement's subtree after the last child
// of the issue the first page holds; the second page, read for the place, holds the subtree again,
// so the held read draws the first page's copy nowhere, whole, while the cache keeps both, and the
// first page's context nodes and every node of the second page stay.
test("a moved block's copy is taken out whole once the next page holds the block, and nothing else is", async () => {
  const reread = Promise.withResolvers<void>();
  const reads = answerOutdentedReads(outdentedStatementSecond, reread.promise);
  const question = "ask/<question>";
  const issue = `issue/${KEY}`;
  const patches = answerPatches(
    {
      body: { after: "<criterion>", parent: question, placement_seq: "<seq:statement-3>@2" },
      status: 200,
    },
    { body: { after: "<decision>", parent: issue, placement_seq: STATEMENT_SEQ }, status: 200 }
  );
  const { client, writes } = mount(firstPage);
  try {
    await act(async () => {
      const outcomes = await Promise.all([
        writes().move(STATEMENT, "outdent"),
        writes().move(STATEMENT, "outdent"),
      ]);
      expect(outcomes).toEqual([{ status: "taken" }, { status: "taken" }]);
    });
    expect(patches.calls.map((call) => call.body)).toEqual([
      { after: "<criterion>", parent: question },
      { parent: issue },
    ]);
    await waitFor(() =>
      expect(reads.cursors, "the reads after the outdents").toEqual([firstPage.cursor])
    );
    expect(heldIds(client), "the copy is not taken out whole, or more is").toEqual([
      ...firstNodes.flatMap((node) => (STATEMENT_SUBTREE.includes(node.id) ? [] : [node.id])),
      ...(outdentedStatementSecond.nodes ?? []).map((node) => node.id),
    ]);
    expect(heldNode(client, STATEMENT)?.parent?.id).toBe(KEY);
    expect(cached(client), "the cache holds another read than the server's two pages").toEqual(
      mergeTreePages([firstPage, outdentedStatementSecond])
    );
  } finally {
    reread.resolve();
  }
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "a read of the outline is out"
    ).toBe("idle")
  );
});

// A refused next page ends the reads for the place, and no read of the outline follows (this
// issue's R3): the paragraph stays drawn where its body asked, last of the issue's blocks the page
// holds, until a read holds it. The chain ends with no line on the row, and the refused page is
// not read again, whether its refusal or the PATCH's answer comes first.
test("a refused next page ends the reads for a move's place", async () => {
  const reads = answerOutdentedReads("refused");
  answerPatches(outdentedTo(LAST_OWN));
  const { client, writes } = mount(underQuestion);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(PAGED, "outdent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  await waitFor(() =>
    expect(reads.cursors, "the reads after the outdent").toEqual([firstPage.cursor])
  );
  await waitInAct(50);
  expect(heldNode(client, PAGED)?.parent?.id, "the paragraph left its place").toBe(KEY);
  expect(reads.cursors, "a refused page was read again").toEqual([firstPage.cursor]);
  expect(writes().busy(PAGED), "the chain is busy once the page was refused").toBe(false);
  expect(writes().lines.get(PAGED), "the row draws a line").toBeUndefined();
});

// ---------------------------------------------------------------------------------------------
// An answer that names a gone `after` (R4): a move or a placing that sends `after: null` is
// answered with the last ranked sibling of an earlier band, one that sends no `after` with the
// last ranked sibling of its own band or an earlier one, and one that names an `after` with that
// same sibling, and each can be a block an edit removed, gone, which keeps its rank and which no
// page holds. The page writes the node under the answer's `parent` at the place the body asked
// for - first in its band where the body's `after` was null, last in its band where the body
// named none - and reads the next pages only until it holds that place.
// ---------------------------------------------------------------------------------------------

/** The second block of the issue's own fragment, which Move up makes the first. */
const HEADING = "<tree/heading>";

/** A block of the spec under the issue that an edit removed, gone, which keeps its rank and which
 *  no page holds: the last ranked sibling of the spec's band there. */
const GONE_SPEC = "<gone-spec-under-issue>";

/** The server's answer to Move up on the heading: under the issue, after the gone block of the
 *  spec, which is how it answers the first place of the issue's own blocks, under the heading's
 *  next placement_seq. */
const headingFirst: Exchange = {
  body: { after: GONE_SPEC, parent: `issue/${KEY}`, placement_seq: "<seq:tree/heading>@2" },
  status: 200,
};

// Move up on the heading, on the fixture's two pages, makes it the first of the issue's own
// blocks: the body sends `after: null`, and the server answers with the gone block of the spec.
// R7's re-read is held out, so the case reads the held read the answer is drawn over: the
// heading stands first in its band, right before the paragraph, after the decision's reading, and
// not last under the issue, where a move key would be judged on an order the server never had.
test("a taken move whose answer names a gone after is written at the place its body asked for", async () => {
  holdRereadOut();
  expect(
    twoPages.nodes?.some((node) => node.id === GONE_SPEC),
    "a page holds the gone block"
  ).toBe(false);
  const patches = answerPatches(headingFirst);
  const { client, writes } = mount(twoPages);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(HEADING, "move_up");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(
    patches.calls.map((call) => call.body),
    "Move up names another place"
  ).toEqual([{ after: null, parent: `issue/${KEY}` }]);
  expect(heldIds(client), "the node stands last under its parent").toEqual(
    placedAfter(twoPageIds, [HEADING], "<reading>")
  );
  expect(heldNode(client, HEADING)?.parent?.id).toBe(KEY);
  expect(cached(client), "the move was written into the cache").toEqual(twoPages);
});

/** The fixture's two pages as a read that names a third page past them. */
const twoPagesAndMore: TreeAnswer = { ...twoPages, cursor: "<cursor:third>" };

// The same Move up on a read of the fixture's two pages that names a next page: the issue's
// children may go on past the pages loaded, and none of them is a block of the Verification
// document or of the plan, so no child of a later band shows the issue's own blocks to be all
// held. The place the body asked for, right before the paragraph, after every block of the spec
// under the issue, is on the loaded pages all the same: the chain reads no next page for it, and
// no read of the outline follows.
test("a gone after under the issue reads no page past the place the body asked for", async () => {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      return Response.json(cursor === null ? firstPage : secondPage);
    })
  );
  const patches = answerPatches(headingFirst);
  const { writes } = mount(twoPagesAndMore);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(HEADING, "move_up");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(
    patches.calls.map((call) => call.body),
    "Move up names another place"
  ).toEqual([{ after: null, parent: `issue/${KEY}` }]);
  await waitInAct(50);
  expect(cursors, "the outline was read after the move").not.toContain(null);
  expect(
    cursors.filter((cursor) => cursor !== null),
    "the chain reads a next page"
  ).toEqual([]);
});

// Outdent on the criterion, on the fixture's two pages, puts it under the issue with a body that
// names no `after`: last of the spec's blocks there. The server answers with the last ranked
// sibling of the spec's band under the issue, here the gone block of the spec, which no page
// holds. The issue holds the paragraph, a block of the issue's own fragment, a later band. R7's
// re-read is held out, so the case reads the held read the answer is drawn over: the
// criterion's whole subtree stands last in its band, right before the paragraph, after the
// decision's reading, and not last under the issue.
test("a taken move whose body names no after and whose answer names a gone after stands last in its band", async () => {
  holdRereadOut();
  const parent = `issue/${KEY}`;
  const patches = answerPatches({
    body: { after: GONE_SPEC, parent, placement_seq: "<seq:criterion>@2" },
    status: 200,
  });
  const { client, writes } = mount(twoPages);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move("<criterion>", "outdent");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(
    patches.calls.map((call) => call.body),
    "the outdent names another place"
  ).toEqual([{ parent }]);
  expect(heldIds(client), "the node stands last under its parent").toEqual(
    placedAfter(twoPageIds, CRITERION_SUBTREE, "<reading>")
  );
  expect(heldNode(client, "<criterion>")?.parent?.id).toBe(KEY);
  expect(cached(client), "the move was written into the cache").toEqual(twoPages);
});

/** A block of the issue's own fragment under the criterion that an edit removed, gone, which
 *  keeps its rank and which no page holds. */
const GONE_UNDER_CRITERION = "<gone-under-criterion>";

// A new row's placing goes with the body its row was drawn with, so its `after` can name a sibling
// gone since, which no loaded page holds: the paragraph placed under the criterion, after a block
// of the issue's own fragment gone there. The server takes it and answers with that same sibling,
// so the held read holds neither the answer's `after` nor the body's, and the node goes last under
// the criterion: right after the criterion's whole subtree, which goes on past the first page's
// context nodes to its block of the issue's own fragment on the second page.
test("a body after that no loaded page holds puts the node last under its parent, after its subtree on both pages", async () => {
  holdRereadOut();
  const body = { after: GONE_UNDER_CRITERION, parent: "<criterion>" };
  const patches = answerPatches({
    body: { ...body, placement_seq: "<seq:tree/paragraph>@2" },
    status: 200,
  });
  const { client } = mount(twoPages);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, PAGED, body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls.map((call) => call.body)).toEqual([body]);
  expect(
    heldIds(client),
    "the node stands elsewhere than right after the criterion's subtree on both pages"
  ).toEqual(placedAfter(twoPageIds, [PAGED], UNDER_CRITERION));
  expect(heldNode(client, PAGED)?.parent?.id).toBe("<criterion>");
  expect(cached(client), "the placing was written into the cache").toEqual(twoPages);
});

// ---------------------------------------------------------------------------------------------
// One order of a parent's children (R4), the server's (`siblingClass`): the conversation, then
// the ranked children by band and rank, then the unranked rest - a child issue, a constraint, a
// result, a block with no rank yet - with the issue's memo, which the walk stands first. Each
// place a taken move or placing is drawn at, each read for that place and each edge of a band
// follow it (`placement.ts`' `atOrPastBand` and `siblingPlace`).
// ---------------------------------------------------------------------------------------------

/** The issue's blocks of its own fragment but the paragraph, each read with its subtree. */
const OTHER_OWN = ["<tree/heading>", "<tree/bullet_list>", "<tree/table>", LAST_OWN];

/** `held` without the subtree of each node `ids` names: every parent comes before its children
 *  in the read, so a node goes where its parent went. */
function without(held: TreeAnswer, ids: readonly string[]): TreeAnswer {
  const out = new Set(ids);
  return {
    ...held,
    nodes: (held.nodes ?? []).filter((node) => {
      if (node.parent !== null && out.has(node.parent.id)) out.add(node.id);
      return !out.has(node.id);
    }),
  };
}

/** The fixture's two pages with no block of the issue's own fragment under the issue but the
 *  paragraph: alone in its band there, before the constraint and the child issue, which hold no
 *  rank. */
const paragraphAlone = without(twoPages, OTHER_OWN);

/** `paragraphAlone` as a read that names a third page past the two. */
const paragraphAloneAndMore: TreeAnswer = { ...paragraphAlone, cursor: "<cursor:third>" };

/** The paragraph's placing first in its band under the issue, as New row below on a block of the
 *  spec sends it, and the server's answer: after the last ranked sibling of the spec's band
 *  there, the gone block of the spec, under the paragraph's next placement_seq. */
const paragraphFirst = {
  answer: {
    body: { after: GONE_SPEC, parent: `issue/${KEY}`, placement_seq: "<seq:tree/paragraph>@2" },
    status: 200,
  },
  body: { after: null, parent: `issue/${KEY}` },
} as const;

// The paragraph's placing, first in its band under the issue, where it is the one ranked child of
// its band and no ranked child of a later band stands. R7's re-read is held out, so the case
// reads the held read the answer is drawn over: the paragraph stands right after the
// decision's subtree, before the constraint and the child issue, which the server stands after
// every ranked child, and not last under the issue.
test("a placing alone in its band stands before the parent's unranked children", async () => {
  holdRereadOut();
  const patches = answerPatches(paragraphFirst.answer);
  const { client } = mount(paragraphAlone);
  expect(heldChildIds(client, KEY), "the issue's children").toEqual([
    "<memo>",
    "<question>",
    "<message>",
    "<question-block>",
    "<decision>",
    PAGED,
    "<constraint>",
    "<child>",
  ]);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, PAGED, paragraphFirst.body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(patches.calls.map((call) => call.body)).toEqual([paragraphFirst.body]);
  const ids = (paragraphAlone.nodes ?? []).map((node) => node.id);
  expect(
    heldIds(client),
    "the paragraph stands elsewhere than right after the decision's subtree"
  ).toEqual(placedAfter(ids, [PAGED], "<reading>"));
});

// The same placing on a read that names a third page past the two: the issue's children may go
// on past the loaded pages, and no ranked child of a later band shows the paragraph's band all
// held. The constraint shows it, since the server stands it after every ranked child: the chain
// reads no next page for the place, and R7's re-read reads the first page alone.
test("an unranked child held shows the place before it held, so no next page is read for it", async () => {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      return Response.json(cursor === null ? firstPage : secondPage);
    })
  );
  answerPatches(paragraphFirst.answer);
  const { client } = mount(paragraphAloneAndMore);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, PAGED, paragraphFirst.body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  await waitInAct(50);
  expect(
    cursors.filter((cursor) => cursor !== null),
    "the chain reads a next page"
  ).toEqual([]);
});

// Move down on the paragraph, the last of its band under the issue, on that read of more pages:
// the constraint shows the issue's own blocks all held, so Move down is grey at the edge, and no
// next page is read for it.
test("an unranked child held shows a band all held, so Move down is grey at its edge", () => {
  const held = paragraphAloneAndMore;
  const verdict = verdictsOn(held, PAGED).move_down;
  expect(verdict, "Move down on the paragraph").toEqual({ kind: "grey", reason: "grey_last" });
});

/** A block of the spec under the criterion that an edit removed, gone, which keeps its rank and
 *  which no page holds. */
const GONE_SPEC_UNDER_CRITERION = "<gone-spec-under-criterion>";

/** The check of the second statement. */
const CHECK_AGENT = "<check-agent>";

/** The second statement's subtree: the statement and its check. */
const STATEMENT_2_SUBTREE = ["<statement-2>", CHECK_AGENT];

/** `ids` with the run `subtree` taken out and put back right before `anchor`. */
function placedBefore(
  ids: readonly string[],
  subtree: readonly string[],
  anchor: string
): string[] {
  const others = ids.filter((id) => !subtree.includes(id));
  const at = others.indexOf(anchor);
  return [...others.slice(0, at), ...subtree, ...others.slice(at)];
}

// A placing whose body names a sibling gone since, which no loaded page holds: the server answers
// with that same sibling, so the node goes last in its band. The block of the question, of the
// spec's band under the issue, stands right before the paragraph, the first of the issue's own
// blocks, which the constraint and the child issue follow; the second statement stands right
// before the criterion's block of the issue's own fragment. R7's re-read is held out, so each
// case reads the held read the answer is drawn over: neither node stands last under its
// parent.
test("a body after gone since puts the node last in its band, before the later band's first child", async () => {
  holdRereadOut();
  for (const { gone, next, node, parent, subtree } of [
    {
      gone: GONE_SPEC,
      next: PAGED,
      node: "<question-block>",
      parent: `issue/${KEY}`,
      subtree: ["<question-block>"],
    },
    {
      gone: GONE_SPEC_UNDER_CRITERION,
      next: UNDER_CRITERION,
      node: "<statement-2>",
      parent: "<criterion>",
      subtree: STATEMENT_2_SUBTREE,
    },
  ]) {
    const body = { after: gone, parent };
    const seq = `${String(nodeOf(twoPages, node).placement_seq)}@2`;
    const patches = answerPatches({ body: { ...body, placement_seq: seq }, status: 200 });
    const { client, view } = mount(twoPages);
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, node, body, "new_below");
    });
    expect(outcome, node).toMatchObject({ status: "taken" });
    expect(
      patches.calls.map((call) => call.body),
      node
    ).toEqual([body]);
    expect(heldIds(client), `${node} stands elsewhere than right before ${next}`).toEqual(
      placedBefore(twoPageIds, subtree, next)
    );
    view.unmount();
  }
});

/** The check's next placement_seq, once placed under the criterion. */
const CHECK_SEQ = "<seq:check-agent>@2";

/** The server's second page once the check is placed under the criterion, first of the
 *  Verification document's blocks there: the check right after the criterion's block of the
 *  issue's own fragment, under the criterion, with its next placement_seq. */
const checkUnderCriterionSecond: TreeAnswer = {
  ...secondPage,
  nodes: (secondPage.nodes ?? []).flatMap((node) =>
    node.id === UNDER_CRITERION
      ? [
          node,
          {
            ...nodeOf(firstPage, CHECK_AGENT),
            parent: node.parent,
            placement_seq: CHECK_SEQ as unknown as number,
          },
        ]
      : [node]
  ),
};

// On the first page alone, the check of the second statement is placed under the criterion, first
// of the Verification document's blocks there (`after: null`). The server answers with the last
// ranked sibling of an earlier band, the criterion's block of the issue's own fragment, the first
// node of the second page. The held read the answer is drawn over holds the check as the one
// child of the criterion of its band; the server's read holds it under the second statement, which
// shows nothing of the children before its place; but no page is read for a placing's place (this
// issue's R3), so the check stands where the first page puts it, last under the criterion.
test("a placed node shows nothing of its own place, and no next page is read for a placing's place past the loaded pages", async () => {
  const reread = Promise.withResolvers<void>();
  const reads = answerOutdentedReads(checkUnderCriterionSecond, reread.promise);
  const body = { after: null, parent: "<criterion>" };
  answerPatches({
    body: { after: UNDER_CRITERION, parent: "<criterion>", placement_seq: CHECK_SEQ },
    status: 200,
  });
  const { client } = mount(firstPage);
  try {
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, CHECK_AGENT, body, "new_under");
    });
    expect(outcome).toMatchObject({ status: "taken" });
    await waitInAct(50);
    expect(reads.cursors, "the reads after the placing").toEqual([]);
    const ids = heldIds(client);
    expect(
      ids.filter((id) => id === CHECK_AGENT),
      "the held read holds the check but once"
    ).toHaveLength(1);
    expect(heldChildIds(client, "<criterion>").at(-1), "the check stands elsewhere").toBe(
      CHECK_AGENT
    );
  } finally {
    reread.resolve();
  }
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "R7's re-read never landed"
    ).toBe("idle")
  );
});

/** The second statement's next placement_seq, once placed under the issue. */
const STATEMENT_2_SEQ = "<seq:statement-2>@2";

/** The server's second page once the second statement is placed first of the spec's blocks under
 *  the issue, right after the memo: its subtree, as the first page holds it, after the issue's
 *  conversation, right before the block of the question, the statement under the issue with its
 *  next placement_seq. */
const statementAfterMemoSecond: TreeAnswer = {
  ...secondPage,
  nodes: (secondPage.nodes ?? []).flatMap((node) =>
    node.id === "<question-block>"
      ? [
          ...firstNodes
            .filter((each) => STATEMENT_2_SUBTREE.includes(each.id))
            .map((each) =>
              each.id === "<statement-2>"
                ? {
                    ...each,
                    parent: node.parent,
                    placement_seq: STATEMENT_2_SEQ as unknown as number,
                  }
                : each
            ),
          node,
        ]
      : [node]
  ),
};

// On the first page alone, the second statement is placed first of the spec's blocks under the
// issue (`after: null`), and the server answers with the issue's memo, as it answers the first
// place of the spec's band there. The place after the memo stands where the memo stands among the
// ranked children, after the issue's conversation, though the walk stands the memo itself before
// it, and the first page holds the question alone of that conversation; no page is read for a
// placing's place (this issue's R3), so the statement stands where the first page puts it, after
// the question.
test("a place after the memo stands after the issue's conversation, and no next page is read for a placing's place", async () => {
  const reread = Promise.withResolvers<void>();
  const reads = answerOutdentedReads(statementAfterMemoSecond, reread.promise);
  const parent = `issue/${KEY}`;
  const body = { after: null, parent };
  answerPatches({ body: { after: "<memo>", parent, placement_seq: STATEMENT_2_SEQ }, status: 200 });
  const { client } = mount(firstPage);
  try {
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, "<statement-2>", body, "new_below");
    });
    expect(outcome).toMatchObject({ status: "taken" });
    await waitInAct(50);
    expect(reads.cursors, "the reads after the placing").toEqual([]);
    expect(heldChildIds(client, KEY), "the issue's children").toEqual([
      "<memo>",
      "<question>",
      "<statement-2>",
    ]);
  } finally {
    reread.resolve();
  }
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "R7's re-read never landed"
    ).toBe("idle")
  );
});

/** A node as the node routes name it: a block by its read id, any other node by
 *  `<kind>/<read id>`. */
function routeOf({ id, kind }: { readonly id: string; readonly kind: string }): string {
  return kind === "block" ? id : `${kind}/${id}`;
}

/** Each parent's children among `nodes`, by the parent's read id, in the read's order: the read's
 *  context aside. */
function siblingOrder(nodes: readonly TreeAnswerNode[]): Record<string, string[]> {
  const order: Record<string, string[]> = {};
  for (const node of nodes) {
    if (node.role === "context" || node.parent === null) continue;
    order[node.parent.id] ??= [];
    order[node.parent.id]?.push(node.id);
  }
  return order;
}

// R4's places against the fixture's own order. Each ranked block of the two pages is taken out
// and put back by the page's own placing (`placeNode`, whose answer is drawn over the held read
// as a move's is), at the place the server ordered it: under its parent, after the ranked sibling
// that stands before it, the answer's `after`, null where none does, with a body that names that
// sibling where it is of the block's own band and asks for the first place of that band where it
// is not. R7's re-read is held out, so each case reads the held read the answer is drawn over:
// it holds the fixture's order of each parent's children, and of the whole tree. The block of the
// question goes back after the memo, where the memo stands among the ranked children: after the
// issue's conversation, which the walk stands after the memo. The memo itself is left out: R2
// greys every entry on a callout (`grey_kind`), so no move and no placing of the page puts it
// anywhere.
test("each ranked block put back where the server ordered it holds the fixture's order", async () => {
  holdRereadOut();
  const tree = (twoPages.nodes ?? []).filter((node) => node.role !== "context");
  const order = siblingOrder(tree);
  const memo = nodeOf(twoPages, "<memo>");
  expect(order[KEY]?.[0], "the issue's first child").toBe(memo.id);
  const verdicts = verdictsOn(twoPages, memo.id);
  for (const [entry, verdict] of Object.entries(verdicts)) {
    expect(verdict, `${entry} on the memo`).toEqual({ kind: "grey", reason: "grey_kind" });
  }
  const blocks = tree.filter((node) => typeof node.rank === "string" && node.id !== memo.id);
  expect(
    blocks.map((node) => node.id),
    "the blocks put back"
  ).toContain("<question-block>");
  for (const block of blocks) {
    const under = block.parent;
    if (under === null) throw new Error(`${block.id} stands under no parent`);
    const ranked = tree.filter(
      (node) => node.parent?.id === under.id && typeof node.rank === "string"
    );
    const before = ranked[ranked.indexOf(block) - 1];
    const parent = routeOf(under);
    const after = before === undefined ? null : routeOf(before);
    const body = {
      after: before !== undefined && bandOf(before) === bandOf(block) ? after : null,
      parent,
    };
    const seq = `${String(block.placement_seq)}@2`;
    answerPatches({ body: { after, parent, placement_seq: seq }, status: 200 });
    const { client, view } = mount(twoPages);
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, block.id, body, "new_below");
    });
    expect(outcome, block.id).toMatchObject({ status: "taken" });
    const held = heldRead(client, KEY)?.nodes ?? [];
    expect(siblingOrder(held), `each parent's children once ${block.id} is put back`).toEqual(
      order
    );
    expect(
      held.flatMap((node) => (node.role === "context" ? [] : [node.id])),
      `the tree's order once ${block.id} is put back`
    ).toEqual(tree.map((node) => node.id));
    view.unmount();
  }
});

// On the first page alone, the check of the second statement is placed under the third
// statement, whose children are its conversation - a lens and a comment - and no ranked child:
// the server answers with no `after`, the place first of the ranked children there. That place
// stands after the statement's conversation, which may go on past the first page, where the
// statement's children do; no page is read for a placing's place (this issue's R3), so the check
// stands after the conversation the first page holds.
test("a place first of the ranked children stands after the parent's conversation, and no next page is read for a placing's place", async () => {
  const reread = Promise.withResolvers<void>();
  const reads = answerOutdentedReads(secondPage, reread.promise);
  const body = { after: null, parent: STATEMENT };
  answerPatches({ body: { ...body, placement_seq: CHECK_SEQ }, status: 200 });
  const { client } = mount(firstPage);
  try {
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, CHECK_AGENT, body, "new_under");
    });
    expect(outcome).toMatchObject({ status: "taken" });
    await waitInAct(50);
    expect(reads.cursors, "the reads after the placing").toEqual([]);
    expect(heldChildIds(client, STATEMENT), "the third statement's children").toEqual([
      "<lens>",
      COMMENT_ON_TEXT,
      CHECK_AGENT,
    ]);
  } finally {
    reread.resolve();
  }
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "R7's re-read never landed"
    ).toBe("idle")
  );
});

/** The fixture's two pages as the server reads them once the second statement is placed first of
 *  the spec's blocks under the issue: its subtree after the issue's conversation, right before the
 *  block of the question (`statementAfterMemoSecond`). */
const statementAfterMemo: TreeAnswer = {
  ...twoPages,
  nodes: [
    ...firstNodes.filter((node) => !STATEMENT_2_SUBTREE.includes(node.id)),
    ...(statementAfterMemoSecond.nodes ?? []),
  ],
};

// A placing that landed with no answer to give is let go where the read holds the node at the
// place its body asked for. The second statement placed first of the spec's blocks under the
// issue stands right after the memo by rank, as the server keeps the memo first: after the
// issue's conversation, right before the block of the question, whether the body asks for the
// first place of the band or names the memo. Right after the memo in the walk, before the
// conversation, it does not stand there.
test("a placing with no answer stands right after the memo by rank, after the issue's conversation", () => {
  const parent = `issue/${KEY}`;
  const node = nodeOf(statementAfterMemo, "<statement-2>");
  for (const after of [null, "<memo>"]) {
    expect(standsAt(statementAfterMemo, node, { after, parent }, null), `after ${after}`).toBe(
      true
    );
  }
  const nodes = statementAfterMemo.nodes ?? [];
  const others = nodes.filter((each) => !STATEMENT_2_SUBTREE.includes(each.id));
  const at = others.findIndex((each) => each.id === "<memo>") + 1;
  const afterTheMemo: TreeAnswer = {
    ...statementAfterMemo,
    nodes: [
      ...others.slice(0, at),
      ...nodes.filter((each) => STATEMENT_2_SUBTREE.includes(each.id)),
      ...others.slice(at),
    ],
  };
  expect(
    standsAt(afterTheMemo, nodeOf(afterTheMemo, "<statement-2>"), { after: null, parent }, null),
    "right after the memo in the walk"
  ).toBe(false);
});

/** `nodes` with the memo read as a block of the issue's own fragment, its `document` taken out: a
 *  callout that is the issue's first ranked child, which the walk stands first, before the
 *  conversation, where no block of the spec stands under the issue. */
function withOwnMemo(nodes: readonly TreeAnswerNode[]): TreeAnswerNode[] {
  return nodes.map((node) => (node.id === "<memo>" ? { ...node, document: undefined } : node));
}

/** The fixture's two pages with no block of the spec under the issue but the memo, read as a
 *  block of the issue's own fragment (`withOwnMemo`). */
const ownMemo: TreeAnswer = {
  ...twoPages,
  nodes: withOwnMemo(without(twoPages, ["<question-block>", "<decision>"]).nodes ?? []),
};

// The second statement placed under the issue, first of the spec's blocks there (`after: null`),
// on a read whose first block under the issue is a callout of the issue's own fragment. No block
// of the spec stands there, so the server answers with no `after`, and the statement takes the
// first rank of the issue's children. The walk stands the first child past the conversation
// first where it is a callout, and that child is now the statement: the callout stands right
// after the statement's subtree, and not first. R7's re-read is held out, so the case reads the
// held read the answer is drawn over, which holds the statement where `standsAt` reads its
// body's place.
test("a place before the memo by rank stands after the conversation, and the memo right after it", async () => {
  holdRereadOut();
  const parent = `issue/${KEY}`;
  const body = { after: null, parent };
  answerPatches({ body: { ...body, placement_seq: STATEMENT_2_SEQ }, status: 200 });
  const { client } = mount(ownMemo);
  const rest = [PAGED, ...OTHER_OWN, "<constraint>", "<child>"];
  expect(heldChildIds(client, KEY), "the issue's children").toEqual([
    "<memo>",
    "<question>",
    "<message>",
    ...rest,
  ]);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, "<statement-2>", body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  expect(heldChildIds(client, KEY), "the issue's children once the statement is placed").toEqual([
    "<question>",
    "<message>",
    "<statement-2>",
    "<memo>",
    ...rest,
  ]);
  const ids = heldIds(client);
  expect(ids.indexOf("<memo>"), "the memo stands right after the statement's subtree").toBe(
    ids.indexOf(CHECK_AGENT) + 1
  );
  const held = heldRead(client, KEY);
  if (held === undefined) throw new Error("the held read is gone");
  expect(standsAt(held, nodeOf(held, "<statement-2>"), body, null), "standsAt").toBe(true);
});

/** `ownMemo`'s first page alone: the fixture's first page, which holds no block of the spec under
 *  the issue but the memo, with the memo read as a block of the issue's own fragment. */
const ownMemoFirst: TreeAnswer = { ...firstPage, nodes: withOwnMemo(firstNodes) };

/** The server's second page once the second statement is placed first of the spec's blocks under
 *  the issue on `ownMemo`: after the issue's conversation, the statement's subtree, under the issue
 *  with its next placement_seq, then the memo, which no longer stands first, right before the
 *  paragraph. */
const beforeOwnMemoSecond: TreeAnswer = {
  ...secondPage,
  nodes: withOwnMemo(
    (without(secondPage, ["<question-block>", "<decision>"]).nodes ?? []).flatMap((node) =>
      node.id === PAGED
        ? [
            {
              ...nodeOf(firstPage, "<statement-2>"),
              parent: node.parent,
              placement_seq: STATEMENT_2_SEQ as unknown as number,
            },
            nodeOf(firstPage, CHECK_AGENT),
            nodeOf(firstPage, "<memo>"),
            node,
          ]
        : [node]
    )
  ),
};

// The same placing on `ownMemo`'s first page alone, whose issue's children go on past it: the
// first page holds no child of the issue past the place, so the place may stand past the loaded
// pages, and the memo stays first until a page shows it. No page is read for a placing's place
// (this issue's R3), and no read of the outline follows the placing, so the memo stays first.
test("a placing before the memo past the loaded pages keeps the memo first, and no next page is read for it", async () => {
  const cursors: (string | null)[] = [];
  const next = Promise.withResolvers<void>();
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor === null) return new Promise<never>(() => {});
      await next.promise;
      return Response.json(beforeOwnMemoSecond);
    })
  );
  const parent = `issue/${KEY}`;
  const body = { after: null, parent };
  answerPatches({ body: { ...body, placement_seq: STATEMENT_2_SEQ }, status: 200 });
  const { client } = mount(ownMemoFirst);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, "<statement-2>", body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  await waitInAct(50);
  expect(cursors, "the reads after the placing").toEqual([]);
  expect(heldChildIds(client, KEY), "the issue's children before the next page").toEqual([
    "<memo>",
    "<question>",
    "<statement-2>",
  ]);
  next.resolve();
  await waitInAct(50);
  expect(cursors, "a page was read for the placing's place").toEqual([]);
  expect(
    heldIds(client).filter((id) => id === "<memo>"),
    "the held read holds the memo but once"
  ).toHaveLength(1);
  expect(heldChildIds(client, KEY), "the issue's children with no next page read").toEqual([
    "<memo>",
    "<question>",
    "<statement-2>",
  ]);
});

// On `ownMemo`, Move up on the paragraph makes it the first of the issue's own blocks, before the
// memo by rank, so the walk stands the memo right after it. Move down then names the memo as
// `after`: the memo is the first child past the conversation again, so the walk stands it first,
// before the conversation. R7's re-read is held out, so the case reads the held read each answer
// is drawn over.
test("a Move down after the memo stands the memo first again", async () => {
  holdRereadOut();
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    { body: { after: null, parent, placement_seq: "<seq:tree/paragraph>@2" }, status: 200 },
    { body: { after: "<memo>", parent, placement_seq: "<seq:tree/paragraph>@3" }, status: 200 }
  );
  const { client, writes } = mount(ownMemo);
  const rest = [...OTHER_OWN, "<constraint>", "<child>"];
  await act(async () => {
    await writes().move(PAGED, "move_up");
  });
  expect(heldChildIds(client, KEY), "the issue's children once Move up is taken").toEqual([
    "<question>",
    "<message>",
    PAGED,
    "<memo>",
    ...rest,
  ]);
  await act(async () => {
    await writes().move(PAGED, "move_down");
  });
  expect(patches.calls.map((call) => call.body)).toEqual([
    { after: null, parent },
    { after: "<memo>", parent },
  ]);
  expect(heldChildIds(client, KEY), "the issue's children once Move down is taken").toEqual([
    "<memo>",
    "<question>",
    "<message>",
    PAGED,
    ...rest,
  ]);
});

// The block of the question, the first block of the spec after the memo on the fixture's two
// pages, placed first of the spec's band under the issue (`after: null`). Where an edit removed a
// block of the spec that stood before the memo, which keeps its rank, the server ranks the block
// first, before the memo, and answers with no `after`, or with that gone block where it was a
// callout. The answer names the body's parent, so the page writes the node at the place the body
// asked for, right after the memo by rank, after the issue's conversation, and the memo stays
// first (this issue's R2): the answer moves nothing the page drew. R7's re-read is held out, so
// the case reads the held read each answer is drawn over.
test("a placing whose answer names a gone block of the spec before the memo stands at its body's place, the memo first", async () => {
  holdRereadOut();
  const parent = `issue/${KEY}`;
  const body = { after: null, parent };
  for (const after of [null, GONE_SPEC]) {
    const seq = "<seq:question-block>@2";
    const patches = answerPatches({ body: { after, parent, placement_seq: seq }, status: 200 });
    const { client, view } = mount(twoPages);
    let outcome: unknown;
    await act(async () => {
      outcome = await placeNode(client, KEY, "<question-block>", body, "new_below");
    });
    expect(outcome, `answered after ${after}`).toMatchObject({ status: "taken" });
    expect(patches.calls.map((call) => call.body)).toEqual([body]);
    expect(heldChildIds(client, KEY), `the issue's children once answered after ${after}`).toEqual([
      "<memo>",
      "<question>",
      "<message>",
      "<question-block>",
      "<decision>",
      PAGED,
      ...OTHER_OWN,
      "<constraint>",
      "<child>",
    ]);
    view.unmount();
  }
});

/** The fixture's two pages with the memo read as a block of the issue's own fragment
 *  (`withOwnMemo`) and no decision: the block of the question, of the spec's band, is then the
 *  issue's first child past its conversation, so the walk stands the memo at its rank right after
 *  it. The read ends right after the memo, with the read's context, and names a third page. */
const memoAfterSpec: TreeAnswer = (() => {
  const nodes = withOwnMemo(without(twoPages, ["<decision>"]).nodes ?? []);
  const rest = nodes.filter((node) => node.id !== "<memo>");
  const at = rest.findIndex((node) => node.id === "<question-block>") + 1;
  return {
    ...twoPages,
    cursor: "<cursor:third>",
    nodes: [
      ...rest.slice(0, at),
      nodeOf({ ...twoPages, nodes }, "<memo>"),
      ...rest.slice(at).filter((node) => node.role === "context"),
    ],
  };
})();

// The block of the question, of the spec's band, placed under the issue after a block of the spec
// gone since: the server answers with that same sibling, so the place is last of the spec's band,
// right before the memo, a block of the issue's own fragment, by rank. The read ends right after
// the memo and names a third page. The block's own place shows nothing of the place: it stands in
// an earlier band than the one the place stands before. No other child past the conversation is
// held, and the issue's children may go on. The memo the read holds at its rank, right after the
// block and not first, is the one proof of the place: it shows every child of the conversation
// held, so no third page is read, and R7's re-read, which is held out, is the one read.
test("a memo held at its rank shows the place before it, so no page past it is read", async () => {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor === null) return new Promise<never>(() => {});
      return lastPage();
    })
  );
  const parent = `issue/${KEY}`;
  const body = { after: GONE_SPEC, parent };
  answerPatches({ body: { ...body, placement_seq: "<seq:question-block>@2" }, status: 200 });
  const { client } = mount(memoAfterSpec);
  expect(heldChildIds(client, KEY), "the issue's children").toEqual([
    "<question>",
    "<message>",
    "<question-block>",
    "<memo>",
  ]);
  let outcome: unknown;
  await act(async () => {
    outcome = await placeNode(client, KEY, "<question-block>", body, "new_below");
  });
  expect(outcome).toMatchObject({ status: "taken" });
  await waitInAct(50);
  expect(cursors, "the reads after the placing").toEqual([]);
  expect(heldChildIds(client, KEY), "the issue's children once the block is placed").toEqual([
    "<question>",
    "<message>",
    "<question-block>",
    "<memo>",
  ]);
});

/** `ownMemo` as a read after Move up on the paragraph, which put it before the memo by rank: the
 *  memo at its rank right after the paragraph, and the read ending right after the memo's
 *  subtree, with the read's context, naming a third page. */
const memoAtRankEnds: TreeAnswer = {
  ...ownMemo,
  cursor: "<cursor:third>",
  nodes: (ownMemo.nodes ?? []).flatMap((node, at, nodes) => {
    if (node.id === PAGED) return [node, nodeOf(ownMemo, "<memo>")];
    if (node.id === "<memo>") return [];
    return at < nodes.findIndex((each) => each.id === PAGED) || node.role === "context"
      ? [node]
      : [];
  }),
};

/** `memoAtRankEnds` on an issue with no conversation: the issue's children are the paragraph and
 *  the memo right after it, at its rank. The paragraph, no callout, is the issue's first child,
 *  so the walk moves nothing first (`memoFirst`). */
const noConversation = without(memoAtRankEnds, ["<question>", "<message>"]);

// Move down on the paragraph names the memo held at its rank right after it as `after`, on a read
// that ends right after the memo's subtree and names a third page. The place right after the memo
// by rank is the first child past the conversation, all of which that memo shows held, and the
// memo goes first again, as the walk stands it. The server's read shows the place as it stands,
// with the paragraph in it where the walk stands it, at or past the place's band, and the memo at
// its rank: on an issue with no conversation too, where the memo is the first of the issue's
// children but the paragraph. So no third page is read, and no read of the outline follows.
test("a Move down onto a memo held at its rank reads no page past it", async () => {
  const parent = `issue/${KEY}`;
  for (const [held, conversation] of [
    [memoAtRankEnds, ["<question>", "<message>"]],
    [noConversation, []],
  ] as const) {
    const cursors: (string | null)[] = [];
    answerRequests(
      http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        if (cursor === null) return new Promise<never>(() => {});
        return lastPage();
      })
    );
    const patches = answerPatches({
      body: { after: "<memo>", parent, placement_seq: "<seq:tree/paragraph>@2" },
      status: 200,
    });
    const { client, view, writes } = mount(held);
    const where = conversation.length === 0 ? "with no conversation" : "after the conversation";
    expect(heldChildIds(client, KEY), `the issue's children ${where}`).toEqual([
      ...conversation,
      PAGED,
      "<memo>",
    ]);
    let outcome: unknown;
    await act(async () => {
      outcome = await writes().move(PAGED, "move_down");
    });
    expect(outcome, where).toMatchObject({ status: "taken" });
    expect(
      patches.calls.map((call) => call.body),
      where
    ).toEqual([{ after: "<memo>", parent }]);
    expect(
      heldChildIds(client, KEY),
      `the issue's children once Move down is taken ${where}`
    ).toEqual(["<memo>", ...conversation, PAGED]);
    await waitInAct(50);
    expect(cursors, `the reads after Move down ${where}`).toEqual([]);
    view.unmount();
  }
});

/** `ownMemo` ending right after the paragraph, with the read's context, naming a third page: the
 *  issue's children `[memo, question, message, paragraph]`, the memo first as the walk stands it,
 *  before the conversation. */
const memoFirstEnds: TreeAnswer = {
  ...ownMemo,
  cursor: "<cursor:third>",
  nodes: (ownMemo.nodes ?? []).filter(
    (node, at, nodes) =>
      at <= nodes.findIndex((each) => each.id === PAGED) || node.role === "context"
  ),
};

// Move up on the paragraph, the one child of the issue past its conversation the read holds, with
// the memo the walk stands first before that conversation, on a read that ends right after the
// paragraph and names a third page, and on the same read with no conversation. The body asks for
// the first place of the issue's own blocks, before the memo by rank, and the server answers with
// no `after`. A read holds every child before a child it holds, so the paragraph held where the
// walk stands it shows the whole conversation held: the place is shown. The memo goes right after
// the paragraph, since the paragraph is then the first child past the conversation and no
// callout, no third page is read, and no read of the outline follows.
test("a Move up before a memo the walk stands first reads no page past the node", async () => {
  const parent = `issue/${KEY}`;
  for (const [held, conversation] of [
    [memoFirstEnds, ["<question>", "<message>"]],
    [without(memoFirstEnds, ["<question>", "<message>"]), []],
  ] as const) {
    const cursors: (string | null)[] = [];
    answerRequests(
      http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get("cursor");
        cursors.push(cursor);
        if (cursor === null) return new Promise<never>(() => {});
        return lastPage();
      })
    );
    const patches = answerPatches({
      body: { after: null, parent, placement_seq: "<seq:tree/paragraph>@2" },
      status: 200,
    });
    const { client, view, writes } = mount(held);
    const where = conversation.length === 0 ? "with no conversation" : "after the conversation";
    expect(heldChildIds(client, KEY), `the issue's children ${where}`).toEqual([
      "<memo>",
      ...conversation,
      PAGED,
    ]);
    let outcome: unknown;
    await act(async () => {
      outcome = await writes().move(PAGED, "move_up");
    });
    expect(outcome, where).toMatchObject({ status: "taken" });
    expect(
      patches.calls.map((call) => call.body),
      where
    ).toEqual([{ after: null, parent }]);
    expect(
      heldChildIds(client, KEY),
      `the issue's children once Move up is taken ${where}`
    ).toEqual([...conversation, PAGED, "<memo>"]);
    await waitInAct(50);
    expect(cursors, `the reads after Move up ${where}`).toEqual([]);
    view.unmount();
  }
});

/** `underQuestion` with the memo read as a block of the issue's own fragment (`withOwnMemo`): the
 *  first page alone, the paragraph under the question at the end of the issue's subtree. */
const underQuestionOwnMemo: TreeAnswer = {
  ...underQuestion,
  nodes: withOwnMemo(underQuestion.nodes ?? []),
};

/** Answers each read of the issue's tree: `page` for the cursor it is asked with, and none for
 *  R7's re-read, which is held out. Keeps each read's cursor, null where it names none. */
function answerPagesHoldingReread(page: (cursor: string) => Response | Promise<Response>): {
  readonly cursors: (string | null)[];
} {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      return cursor === null ? new Promise<never>(() => {}) : page(cursor);
    })
  );
  return { cursors };
}

/** A refusal of a next page. */
function refusedPage(): Response {
  return Response.json({ code: "UNAVAILABLE", error: "unavailable" }, { status: 503 });
}

// On the first page alone, Outdent on the paragraph puts it under the issue, answered right after
// the memo, which the walk stands first: the answer names the body's parent, so the place is the
// body's, last of the issue's blocks, which the server's read does not show, so the paragraph is
// drawn last under the issue, and the next page is read, which is refused. A read of the outline,
// as an event of the issue makes it, then answers with the paragraph where the outdent is drawn:
// that read began after the outdent was taken, so its answer drops the outdent, and the server's
// read stands the paragraph there. Move up then puts it first of the issue's own blocks, before
// the memo by rank, answered with no `after`: the paragraph, held where the server's walk stands
// it past the conversation, shows the place, so no next page is read for it, and the memo goes
// right after the paragraph. No read of the outline follows Move up.
test("a node a read of the server stands where its taken move was drawn shows the place on its next move", async () => {
  const cursors: (string | null)[] = [];
  const parent = `issue/${KEY}`;
  answerPatches(
    { body: { after: "<memo>", parent, placement_seq: OUTDENT_SEQ }, status: 200 },
    { body: { after: null, parent, placement_seq: "<seq:tree/paragraph>@3" }, status: 200 }
  );
  const { client, writes } = mount(underQuestionOwnMemo);
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor !== null) return refusedPage();
      if (cursors.filter((each) => each === null).length > 1) return new Promise<never>(() => {});
      return Response.json(heldRead(client, KEY));
    })
  );
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([firstPage.cursor]));
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  await waitFor(() =>
    expect(cursors, "the read of the outline did not go").toEqual([firstPage.cursor, null])
  );
  await waitFor(() =>
    expect(
      client.getQueryState(outlineQuery(KEY, "graph").queryKey)?.fetchStatus,
      "the read of the outline never landed"
    ).toBe("idle")
  );
  expect(heldChildIds(client, KEY), "the issue's children the read of the outline answers").toEqual(
    ["<memo>", "<question>", PAGED]
  );
  expect(heldRead(client, KEY), "the read left the outdent drawn over it").toBe(cached(client));
  await act(async () => {
    await writes().move(PAGED, "move_up");
  });
  await waitInAct(50);
  expect(cursors, "the reads after Move up").toEqual([firstPage.cursor, null]);
  expect(heldChildIds(client, KEY), "the issue's children once Move up is taken").toEqual([
    "<question>",
    PAGED,
    "<memo>",
  ]);
});

// ---------------------------------------------------------------------------------------------
// The server's facts come from the read the cache holds alone: whether a place is shown and whether
// a parent's children go on past the loaded pages are read on that read, never on the read the
// taken moves are drawn over.
// ---------------------------------------------------------------------------------------------

/** The cursor of the page past the lens, which the first page names once it ends there. */
const PAST_THE_LENS = "<cursor:past-the-lens>";

/** The fixture's first page cut right after the lens, with the read's context, naming the page
 *  past it: the third statement's children go on there. */
const endsAtLens: TreeAnswer = {
  ...firstPage,
  cursor: PAST_THE_LENS,
  nodes: firstNodes.filter(
    (node, at) =>
      at <= firstNodes.findIndex((each) => each.id === "<lens>") || node.role === "context"
  ),
};

/** The second statement's placement_seq once Move down is taken. */
const STATEMENT_2_DOWN_SEQ = "<seq:statement-2>@2";

/** The server's page past the lens once Move down put the second statement after the third: the
 *  rest of the third statement's subtree, the second statement's subtree under the criterion with
 *  its next placement_seq, then the fixture's second page, naming no page past it. */
const pastLensMoved: TreeAnswer = {
  ...secondPage,
  nodes: [
    ...firstNodes.filter((node) => STATEMENT_SUBTREE.slice(2).includes(node.id)),
    {
      ...nodeOf(firstPage, "<statement-2>"),
      placement_seq: STATEMENT_2_DOWN_SEQ as unknown as number,
    },
    nodeOf(firstPage, CHECK_AGENT),
    ...(secondPage.nodes ?? []),
  ],
};

/** The answer to Move down on the second statement: after the third, under the criterion. */
const statement2Down = {
  after: STATEMENT,
  parent: "<criterion>",
  placement_seq: STATEMENT_2_DOWN_SEQ,
} as const;

// A move to a shown place: on the first page cut right after the lens, so the third statement's
// children go on past it, Move down on the second statement is answered after the third, which the
// read holds, so the place is shown, and the statement is drawn after the third statement's held
// subtree, the last nodes the page holds. The Indent queued behind it reads whether the third
// statement's children go on from the server's walk, which stands the lens last, and not from the
// read the Move down is drawn over, which stands the second statement last: the page past the lens
// is read before the Indent goes, under the third statement, which holds no ranked child. R7's
// re-read is held out.
test("an Indent queued behind a shown Move down reads the page the server's walk leaves open", async () => {
  const { cursors } = answerPagesHoldingReread(() => Response.json(pastLensMoved));
  const sent: { readonly body: unknown; readonly cursors: readonly (string | null)[] }[] = [];
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, async ({ request }) => {
      sent.push({ body: await request.json(), cursors: [...cursors] });
      return Response.json(
        sent.length === 1
          ? statement2Down
          : { after: null, parent: STATEMENT, placement_seq: "<seq:statement-2>@3" }
      );
    })
  );
  const { writes } = mount(endsAtLens);
  await act(async () => {
    const outcomes = await Promise.all([
      writes().move("<statement-2>", "move_down"),
      writes().move("<statement-2>", "indent"),
    ]);
    expect(outcomes).toEqual([{ status: "taken" }, { status: "taken" }]);
  });
  expect(sent.map((each) => each.body)).toEqual([
    { after: STATEMENT, parent: "<criterion>" },
    { after: null, parent: STATEMENT },
  ]);
  expect(sent[1]?.cursors, "the Indent went before the page past the lens was read").toEqual([
    PAST_THE_LENS,
  ]);
});

// The same Move down, and then the page past the lens, which holds the second statement again
// where the server's walk stands it now, after the third statement's subtree. The cache holds the
// two pages as the server answered them, the statement twice; the held read draws it once, the
// server's copy, where the page holds it, with the placement_seq the page gives it.
test("a next page that holds a moved node again draws it once, the server's copy", async () => {
  answerPagesHoldingReread(() => Response.json(pastLensMoved));
  answerPatches({ body: statement2Down, status: 200 });
  const { client, writes } = mount(endsAtLens);
  await act(async () => {
    await writes().move("<statement-2>", "move_down");
  });
  await act(async () => {
    await readNextTreePage(client, KEY, "graph");
  });
  const merged = (mergeTreePages([endsAtLens, pastLensMoved]).nodes ?? []).map((node) => node.id);
  expect(
    merged.filter((id) => id === "<statement-2>"),
    "the cache holds the server's two pages"
  ).toHaveLength(2);
  expect(cached(client)?.nodes?.map((node) => node.id)).toEqual(merged);
  const stale = merged.indexOf("<statement-2>");
  expect(heldIds(client), "the held read holds the statement other than once").toEqual([
    ...merged.slice(0, stale),
    ...merged.slice(stale + 2),
  ]);
  expect<unknown>(heldNode(client, "<statement-2>")?.placement_seq).toBe(STATEMENT_2_DOWN_SEQ);
});

// Placings at places not shown: on the first page alone, with the memo read as a block of the
// issue's own fragment, the paragraph is placed under the question after a sibling gone there, a
// place the server's read does not show. The second statement is placed under the issue, first of
// the spec's blocks, a place that read does not show either: it is drawn past every child of the
// issue the page holds, the last node drawn. Then the finding is placed under the question right
// after the paragraph. No page is read for any of the three placings' places, and no read of the
// outline follows them.
test("placings at places the server's read does not show read no page for those places", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const question = "ask/<question>";
  const paragraph = { after: "<gone-under-question>", parent: question };
  const statement = { after: null, parent: `issue/${KEY}` };
  const finding = { after: PAGED, parent: question };
  answerPatches(
    { body: { ...paragraph, placement_seq: OUTDENT_SEQ }, status: 200 },
    { body: { ...statement, placement_seq: STATEMENT_2_SEQ }, status: 200 },
    { body: { ...finding, placement_seq: "<seq:finding>@2" }, status: 200 }
  );
  const { client } = mount(underQuestionOwnMemo);
  const placings = [
    [PAGED, paragraph],
    ["<statement-2>", statement],
    ["<finding>", finding],
  ] as const;
  for (const [node, body] of placings) {
    await act(async () => {
      await placeNode(client, KEY, node, body, "new_below");
    });
    await waitInAct(50);
  }
  expect(heldChildIds(client, KEY), "the issue's children once the statement is placed").toEqual([
    "<memo>",
    "<question>",
    "<statement-2>",
  ]);
  expect(cursors, "the reads after the three placings").toEqual([]);
});

/** The server's page past the first once the paragraph is outdented after the heading: the
 *  fixture's second page, which holds the message and the heading, without the paragraph. */
const secondWithoutParagraph: TreeAnswer = {
  ...secondPage,
  nodes: (secondPage.nodes ?? []).filter((node) => node.id !== PAGED),
};

// A page read after a move: on the first page alone, Outdent on the paragraph is answered after the
// heading, which the page does not hold, so the paragraph is drawn past every child of the issue
// the page holds, and the next page is read. That page holds the message and the heading, and not
// the paragraph. The held read is drawn over anew: the answer names the body's parent, so the
// paragraph stands where the body asked, last of the issue's own blocks that page holds, past the
// message. The heading is then placed first of the issue's own blocks, answered with no `after`:
// right after the decision's reading, in the server's order. R7's re-read is held out.
test("a page read after a move draws the moved node among the children that page holds", async () => {
  const page = Promise.withResolvers<void>();
  answerPagesHoldingReread(async () => {
    await page.promise;
    return Response.json(secondWithoutParagraph);
  });
  const parent = `issue/${KEY}`;
  const first = { after: null, parent };
  answerPatches(outdentedTo(HEADING), {
    body: { ...first, placement_seq: "<seq:tree/heading>@2" },
    status: 200,
  });
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  expect(heldChildIds(client, KEY), "the issue's children before the next page").toEqual([
    "<memo>",
    "<question>",
    PAGED,
  ]);
  await act(async () => {
    page.resolve();
  });
  await waitFor(() => expect(heldChildIds(client, KEY)).toContain("<message>"));
  await act(async () => {
    await placeNode(client, KEY, HEADING, first, "new_below");
  });
  expect(heldChildIds(client, KEY), "the issue's children in another order").toEqual([
    "<memo>",
    "<question>",
    "<message>",
    "<question-block>",
    "<decision>",
    HEADING,
    ...OTHER_OWN.slice(1),
    PAGED,
    "<constraint>",
    "<child>",
  ]);
});

/** A block of the plan under the issue that an edit removed, gone, which keeps its rank and which
 *  no page holds. */
const GONE_PLAN = "<gone-plan-under-issue>";

// On `memoAtRankEnds`, the plan task is placed under the issue after a block of the plan gone
// since: last of the plan's blocks, on a read that goes on past its pages, so the server's read
// does not show the place, and the task is drawn past every child the read holds, last under the
// issue; its next page is refused. Move down on the paragraph then names the memo, held at its
// rank right after it, as `after`: the place right after the memo is right before the plan task,
// the first child past the memo drawn. The plan task is no evidence of that place only because
// the server's read does not hold it under the issue; but the paragraph, held where the server's
// walk stands it, and the memo at its rank each show it. No next page is read for it, the memo
// goes first again, and the paragraph is drawn before the plan task, as the server orders the
// issue's own blocks before the plan's. R7's re-read of the placing, which is held out, is the one
// read: Move down reads none.
test("a node whose latest taken move the read does not show cancels neither the node nor a memo at its rank as evidence", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const parent = `issue/${KEY}`;
  const body = { after: GONE_PLAN, parent };
  answerPatches(
    { body: { ...body, placement_seq: "<seq:plan-task>@2" }, status: 200 },
    { body: { after: "<memo>", parent, placement_seq: "<seq:tree/paragraph>@2" }, status: 200 }
  );
  const { client, writes } = mount(memoAtRankEnds);
  await act(async () => {
    await placeNode(client, KEY, "<plan-task>", body, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "the reads after the plan task is placed").toEqual([]);
  expect(heldChildIds(client, KEY), "the issue's children once the task is placed").toEqual([
    "<question>",
    "<message>",
    PAGED,
    "<memo>",
    "<plan-task>",
  ]);
  await act(async () => {
    await writes().move(PAGED, "move_down");
  });
  await waitInAct(50);
  expect(cursors, "the reads after Move down").toEqual([]);
  expect(heldChildIds(client, KEY), "the issue's children once Move down is taken").toEqual([
    "<memo>",
    "<question>",
    "<message>",
    PAGED,
    "<plan-task>",
  ]);
});

// The proof of a place right after a child by a closed parent: on the fixture's two pages as a read
// that names a third page, the second statement is placed under a parent no loaded page holds, so
// the server's read does not show that place, and keeps the statement under the criterion, at its
// old place; the page read for it is refused. The first statement is then placed right after the
// second under the criterion, as a server answers it once another edit put the second back there.
// The second statement's latest taken move is not shown, so it is no evidence of the place right
// after it; but the criterion's children cannot go on past the loaded pages, since the server's
// walk stands the issue's last child last, past the criterion's subtree. The place is shown: no
// page is read for it, and the first statement is drawn right after the second's subtree. R7's
// re-read is held out.
test("a place right after a node whose latest taken move the read does not show is shown by a parent the server's walk has closed", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const criterion = "<criterion>";
  const away = { after: null, parent: "<gone-parent>" };
  const first = { after: "<statement-2>", parent: criterion };
  answerPatches(
    { body: { ...away, placement_seq: "<seq:statement-2>@2" }, status: 200 },
    { body: { ...first, placement_seq: "<seq:statement-1>@2" }, status: 200 }
  );
  const { client } = mount(twoPagesAndMore);
  await act(async () => {
    await placeNode(client, KEY, "<statement-2>", away, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "the reads after the second statement is placed").toEqual([]);
  await act(async () => {
    await placeNode(client, KEY, "<statement-1>", first, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "the reads after the first statement is placed").toEqual([]);
  expect(heldChildIds(client, criterion), "the criterion's children").toEqual([
    "<statement-2>",
    "<statement-1>",
    STATEMENT,
    UNDER_CRITERION,
  ]);
});

/** A comment on the third statement older than any the read holds: the one comment of the older
 *  comment page the read names (`comments_before`). */
const olderComment: TreeAnswerNode = {
  ...nodeOf(firstPage, COMMENT_ON_TEXT),
  id: "<older-comment>",
  made_at: "2025-01-01T00:00:00Z",
};

// Move up on the third statement is taken, and R7's re-read, which began after it was taken, is
// out. An older comment page is then read into Graph's read: the cache takes it by
// `setQueryData`, which is no read of the server from the first page, so the move stays drawn
// over the read, at its place and with its placement_seq, and the older comment stands in the
// third statement's subtree.
test("an older comment page leaves the taken moves drawn over the read", async () => {
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, ({ request }) =>
      new URL(request.url).searchParams.has("comments_before")
        ? Response.json({
            ...converted,
            comments_before: null,
            cursor: null,
            nodes: [olderComment],
            tuples: [],
          })
        : new Promise<never>(() => {})
    )
  );
  answerPatches(moved.move_up);
  const { client, writes } = mount({ ...converted, comments_before: "<older>" });
  await act(async () => {
    await writes().move(STATEMENT, "move_up");
  });
  const drawn = heldChildIds(client, "<criterion>");
  expect(drawn, "the criterion's children once Move up is taken").toEqual([
    "<statement-1>",
    STATEMENT,
    "<statement-2>",
    UNDER_CRITERION,
  ]);
  await act(async () => {
    await readOlderComments(client, KEY, "graph");
  });
  expect(
    cached(client)?.nodes?.some((node) => node.id === olderComment.id),
    "the older comment page was not read into the cache"
  ).toBe(true);
  expect<unknown>(heldNode(client, STATEMENT)?.placement_seq, "the move is drawn no more").toBe(
    moved.move_up.body.placement_seq
  );
  expect(heldChildIds(client, "<criterion>")).toEqual(drawn);
  expect(heldNode(client, olderComment.id)?.parent?.id).toBe(STATEMENT);
});

// A read of Graph's outline that began while a move's PATCH was out can answer with the tree as
// it stood before the move: its answer keeps the move drawn over it, and R7's re-read, asked as
// the chain ends, joins it. The next read, which begins after the move was taken, holds the move,
// and its answer drops it: the held read is then the server's read itself.
test("a read that began before a move was taken keeps the move, and the next read drops it", async () => {
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.move_up, gate: out.promise });
  const before = Promise.withResolvers<void>();
  let reads = 0;
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async () => {
      reads += 1;
      if (reads === 1) await before.promise;
      return Response.json(converted);
    })
  );
  const { queryKey } = outlineQuery(KEY, "graph");
  const { client, writes } = mount();
  let taken: Promise<unknown> | undefined;
  await act(async () => {
    taken = writes().move(STATEMENT, "move_up");
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  await waitFor(() => expect(reads, "the read was not out as the move was answered").toBe(1));
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect<unknown>(heldNode(client, STATEMENT)?.placement_seq).toBe(
    moved.move_up.body.placement_seq
  );
  await act(async () => {
    before.resolve();
  });
  await waitFor(() => expect(client.getQueryState(queryKey)?.fetchStatus).toBe("idle"));
  expect(reads, "R7's re-read did not join the read out").toBe(1);
  expect<unknown>(
    heldNode(client, STATEMENT)?.placement_seq,
    "the read that began before the move was taken dropped it"
  ).toBe(moved.move_up.body.placement_seq);
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  await waitFor(() =>
    expect(heldRead(client, KEY), "the read after the move did not drop it").toBe(cached(client))
  );
  expect(reads).toBe(2);
});

// ---------------------------------------------------------------------------------------------
// A node whose latest taken move the server's read shows is evidence of the places by it; a node's
// place in the server's read shows every child before it; and the chain plans each act on the read
// the page draws, with the server's walk's `open`, as the menu does.
// ---------------------------------------------------------------------------------------------

/** An empty page with no next page, which ends a read. */
function lastPage(): Response {
  return Response.json({ ...secondPage, nodes: [], tuples: [] });
}

// On the fixture's two pages as a read that names a third page, Move up on the table is answered
// after the heading, a place the server's read shows; Move down on the heading is then answered
// after the table. The table's own move is shown, so the table stands on the loaded pages where
// that move put it, and shows the place right after it: no page past the two is read, and no read
// of the outline follows either move.
test("a node whose taken move the server's read shows is evidence of the place right after it, so no page past it is read", async () => {
  const { cursors } = answerPagesHoldingReread(lastPage);
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    { body: { after: HEADING, parent, placement_seq: "<seq:tree/table>@2" }, status: 200 },
    { body: { after: "<tree/table>", parent, placement_seq: "<seq:tree/heading>@2" }, status: 200 }
  );
  const { writes } = mount(twoPagesAndMore);
  await act(async () => {
    await writes().move("<tree/table>", "move_up");
  });
  await act(async () => {
    await writes().move(HEADING, "move_down");
  });
  expect(patches.calls.map((call) => call.body)).toEqual([
    { after: HEADING, parent },
    { after: "<tree/table>", parent },
  ]);
  await waitInAct(50);
  expect(cursors, "the reads after the two moves").toEqual([]);
});

// The same two moves, and then Move up on the bullet list while the heading's chain could still be
// reading pages: each page past the two is held out, so a chain that read one would still be out.
// The Move up goes from where Move down left the heading, right after the table, as the page
// draws it.
test("a Move up behind two taken moves goes from where they left the nodes", async () => {
  answerPagesHoldingReread(() => new Promise<never>(() => {}));
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    { body: { after: HEADING, parent, placement_seq: "<seq:tree/table>@2" }, status: 200 },
    { body: { after: "<tree/table>", parent, placement_seq: "<seq:tree/heading>@2" }, status: 200 },
    {
      body: { after: "<tree/table>", parent, placement_seq: "<seq:tree/bullet_list>@2" },
      status: 200,
    }
  );
  const { client, writes } = mount(twoPagesAndMore);
  for (const [node, entry] of [
    ["<tree/table>", "move_up"],
    [HEADING, "move_down"],
  ] as const) {
    await act(async () => {
      await writes().move(node, entry);
    });
  }
  expect(heldChildIds(client, KEY).filter((id) => id.startsWith("<tree/"))).toEqual([
    PAGED,
    "<tree/table>",
    HEADING,
    "<tree/bullet_list>",
    LAST_OWN,
  ]);
  await act(async () => {
    await writes().move("<tree/bullet_list>", "move_up");
  });
  expect(patches.calls[2]?.body, "Move up on the bullet list").toEqual({
    after: "<tree/table>",
    parent,
  });
});

// On the first page alone, Outdent on the paragraph takes it out of the question, answered after
// the code block, which only the next page holds; that page is refused. The finding is then placed
// under the question, first of the issue's own blocks there, and answered after a block of the
// spec gone since. The server's read holds the paragraph under the question, where its walk
// stands it, which shows every child of the question before it: the place is shown although the
// paragraph has moved since, so no page is read for it, and the placing's R7 re-read is the one
// read of the outline.
test("a node a refused page leaves where the server's read stands it shows the place before it", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const question = "ask/<question>";
  const body = { after: null, parent: question };
  answerPatches(outdentedTo(LAST_OWN), {
    body: { after: "<gone-spec-under-question>", parent: question, placement_seq: "<seq:f>@2" },
    status: 200,
  });
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([firstPage.cursor]));
  await act(async () => {
    await placeNode(client, KEY, "<finding>", body, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "the reads after the outdent and the placing").toEqual([firstPage.cursor]);
});

/** The verdicts the menu draws for the node of read id `node` of an open issue now, from its own
 *  row (`row-edits.tsx`' `verdictsFor`). */
function menuVerdicts(client: QueryClient, node: string) {
  const issue = { closed: false, key: KEY };
  const asked = verdictsFor(
    client,
    { editor: undefined, issue },
    { node, row: "own", unplaced: false }
  );
  if (asked === undefined) throw new Error("the menu holds Lens alone");
  return asked.verdicts;
}

// On the first page alone, Outdent on the paragraph puts it under the issue, answered right after
// the memo, which the walk stands first: the answer names the body's parent, so the paragraph is
// drawn where the body asked, last under the issue, a place the server's read does not show, and
// the next page is read, which is refused. The menu then offers Move up first of the issue's own
// blocks, and the chain sends that body: it plans on the read the page draws. The place is not
// shown, the memo stays first, and the next page is read again, from Move up's press. No read of
// the outline follows either move.
test("after an Outdent whose next page is refused, the chain sends the Move up the menu offers", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    { body: { after: "<memo>", parent, placement_seq: OUTDENT_SEQ }, status: 200 },
    { body: { after: null, parent, placement_seq: "<seq:tree/paragraph>@3" }, status: 200 }
  );
  const { client, writes } = mount(underQuestionOwnMemo);
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([firstPage.cursor]));
  expect(heldChildIds(client, KEY), "the issue's children once the outdent is taken").toEqual([
    "<memo>",
    "<question>",
    PAGED,
  ]);
  expect(menuVerdicts(client, PAGED).move_up, "the menu's Move up").toEqual({
    body: { after: null, parent },
    kind: "move",
  });
  await act(async () => {
    await writes().move(PAGED, "move_up");
  });
  expect(patches.calls.map((call) => call.body)).toEqual([{ parent }, { after: null, parent }]);
  await waitInAct(50);
  expect(cursors, "the reads after Move up").toEqual([firstPage.cursor, firstPage.cursor]);
  expect(heldChildIds(client, KEY), "the issue's children once Move up is taken").toEqual([
    "<memo>",
    "<question>",
    PAGED,
  ]);
});

// The same Outdent, its next page refused, and then Indent or a second Outdent: the menu offers
// Indent under the memo, the ranked sibling right above the paragraph as the page draws it, and
// the chain sends that body; the menu greys a second Outdent, since the paragraph is drawn right
// under the issue, and the chain drops it with that reason and sends nothing.
test("after an Outdent whose next page is refused, the chain plans Indent and Outdent as the menu offers them", async () => {
  const parent = `issue/${KEY}`;
  for (const entry of ["indent", "outdent"] as const) {
    answerPagesHoldingReread(refusedPage);
    const patches = answerPatches(
      { body: { after: "<memo>", parent, placement_seq: OUTDENT_SEQ }, status: 200 },
      { body: { after: null, parent: "<memo>", placement_seq: "<seq:p>@3" }, status: 200 }
    );
    const { client, view, writes } = mount(underQuestionOwnMemo);
    await act(async () => {
      await writes().move(PAGED, "outdent");
    });
    const offered = menuVerdicts(client, PAGED)[entry];
    let outcome: unknown;
    await act(async () => {
      outcome = await writes().move(PAGED, entry);
    });
    if (entry === "indent") {
      expect(offered, "the menu's Indent").toEqual({
        body: { after: null, parent: "<memo>" },
        kind: "move",
      });
      expect(outcome, entry).toEqual({ status: "taken" });
      expect(patches.calls[1]?.body, "the chain's Indent").toEqual({
        after: null,
        parent: "<memo>",
      });
    } else {
      expect(offered, "the menu's second Outdent").toEqual({
        kind: "grey",
        reason: "grey_directly_under_issue",
      });
      expect(outcome, entry).toEqual({ reason: "grey_directly_under_issue", status: "dropped" });
      expect(patches.calls, "the chain sent a second Outdent").toHaveLength(1);
    }
    view.unmount();
  }
});

// On the first page alone, Outdent on the paragraph is answered after the code block, which only
// the next page holds, and that page is refused: the paragraph is drawn last under the issue, at
// the place its body asked for, which says nothing of the issue's own blocks past the page. Move
// up names the sibling that stands right before it, so the menu and the chain read that page
// first (R4); the chain's read is refused again, so Move up ends refused with R8's line and sends
// nothing.
test("a move of a node left right after a sibling past a refused page reads that page first, in the menu and in the chain", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const parent = `issue/${KEY}`;
  const patches = answerPatches(outdentedTo(LAST_OWN), {
    body: { after: null, parent, placement_seq: "<seq:tree/paragraph>@3" },
    status: 200,
  });
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([firstPage.cursor]));
  expect(menuVerdicts(client, PAGED).move_up, "the menu's Move up").toEqual({
    kind: "read_next",
  });
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(PAGED, "move_up");
  });
  expect(outcome).toMatchObject({ status: "refused" });
  expect(patches.calls, "Move up went from a place no read shows").toHaveLength(1);
  expect(cursors, "the reads after Move up").toEqual([firstPage.cursor, firstPage.cursor]);
  expect(writes().lines.get(PAGED)?.text).toContain(ANSWER_LINES.not_made);
});

/** The fixture's two pages as a read that names a third page, the second page ending with the
 *  second statement held again, moved since under the table: its newest copy is the read's last
 *  node that is no context. */
const statementHeldAgain: TreeAnswer = (() => {
  const second = secondPage.nodes ?? [];
  return {
    ...twoPagesAndMore,
    nodes: [
      ...firstNodes,
      ...second.filter((node) => node.role !== "context"),
      {
        ...nodeOf(firstPage, "<statement-2>"),
        parent: parentRefOf(nodeOf(secondPage, "<tree/table>")),
      },
      ...second.filter((node) => node.role === "context"),
    ],
  };
})();

// The server's walk stands the read's last node, the second statement's newest copy, under the
// table: the nodes whose children may go on past the loaded pages are that copy, the table and
// the issue, and not the criterion, which held the statement's first copy.
test("a node held again at the end of the read leaves open the chain of its newest parent", () => {
  expect([...openOf(statementHeldAgain)].sort()).toEqual(
    ["<statement-2>", "<tree/table>", KEY].sort()
  );
});

/** The cursor the server's first page names once the outdent has moved the paragraph off it. */
const AFTER_MOVE = "<cursor:after-move>";

// On the first page alone, Outdent on the paragraph is answered after the code block, which only
// the next page holds, so that page is read. While it is out, a read of Graph's outline begins and
// answers: it reads the one page loaded before (`readTree`), which no longer holds the paragraph
// and names another next page, so the page out lands on nothing. That read began after the move
// was taken, so it drops the move; it holds the paragraph on no page, so the chain reads on for
// the place, the page that read names, and the paragraph is drawn right after the code block.
// No read of the outline follows the move.
test("a read that drops a move but holds its node on no page leaves the chain reading for its place", async () => {
  const out = Promise.withResolvers<void>();
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor === null) {
        if (cursors.filter((each) => each === null).length > 1) return new Promise<never>(() => {});
        return Response.json({ ...firstPage, cursor: AFTER_MOVE });
      }
      if (cursor === firstPage.cursor) await out.promise;
      return Response.json(outdentedSecond);
    })
  );
  answerPatches(outdentedTo(LAST_OWN));
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
  await waitFor(() => expect(cursors, "the page read for the outdent").toEqual([firstPage.cursor]));
  act(() => readOutlinesAgain(client, KEY, ["graph"]));
  await waitFor(() => expect(cached(client)?.cursor, "the read never landed").toBe(AFTER_MOVE));
  await act(async () => {
    out.resolve();
  });
  await waitFor(() =>
    expect(cursors, "the reads after the outdent").toEqual([firstPage.cursor, null, AFTER_MOVE])
  );
  const ids = heldIds(client);
  expect(ids.indexOf(PAGED), "the paragraph stands elsewhere than right after the code block").toBe(
    ids.indexOf(LAST_OWN) + 1
  );
  expect(heldNode(client, PAGED)?.parent?.id).toBe(KEY);
});

// ---------------------------------------------------------------------------------------------
// A move that names or passes a sibling drawn at a place the server's read does not show reads the
// next page first; the child an answer names is looked up where earlier moves put it; a node leaves
// the unshown nodes once its latest move is shown; and Outdent, which names no sibling, never reads
// first.
// ---------------------------------------------------------------------------------------------

/** The cursor of the page past a read cut short. */
const REST = "<cursor:rest>";

/** `twoPages` with the paragraph under the question, at the end of the question's subtree, cut
 *  right after the heading, with the read's context, naming the page past it. */
const headingCut: TreeAnswer = (() => {
  const nodes = (twoPages.nodes ?? []).filter((node) => node.id !== PAGED);
  const at = nodes.findIndex((node) => node.id === UNDER_CRITERION) + 1;
  const question = nodeOf(twoPages, "<criterion>").parent;
  const moved = [
    ...nodes.slice(0, at),
    { ...pagedParagraph, parent: question },
    ...nodes.slice(at),
  ];
  const end = moved.findIndex((node) => node.id === HEADING);
  return {
    ...twoPages,
    cursor: REST,
    nodes: moved.filter((node, index) => index <= end || node.role === "context"),
  };
})();

/** Outdent on the paragraph of `headingCut`, answered after the code block, the last block of the
 *  issue's own fragment, which no loaded page holds: the paragraph is drawn right after the
 *  heading, at a place the server's read does not show. */
async function outdentPastTheHeading(writes: () => NodeWrites): Promise<void> {
  await act(async () => {
    await writes().move(PAGED, "outdent");
  });
}

// On `headingCut`, Outdent on the paragraph is answered after the code block, which no loaded
// page holds: the paragraph is drawn right after the heading, and the page past the two is read
// for its place, and held out. Move down on the heading names the paragraph, which the server's
// read does not show there, so the menu and the chain read that page first, and the chain joins
// the page already out: no `PATCH` goes from the guess.
test("Move down on the row above a node at a place the server's read does not show reads the next page first", async () => {
  const { cursors } = answerPagesHoldingReread(() => new Promise<never>(() => {}));
  const patches = answerPatches(outdentedTo(LAST_OWN));
  const { client, writes } = mount(headingCut);
  await outdentPastTheHeading(writes);
  expect(heldChildIds(client, KEY).slice(-2), "the issue's last children").toEqual([
    HEADING,
    PAGED,
  ]);
  expect(menuVerdicts(client, HEADING).move_down, "the menu's Move down").toEqual({
    kind: "read_next",
  });
  act(() => {
    void writes().move(HEADING, "move_down");
  });
  await waitInAct(50);
  expect(patches.calls, "Move down went from the guess").toHaveLength(1);
  expect(cursors, "the reads after Move down").toEqual([REST]);
});

// The same, with the page past the two refused: the Outdent's chain ends, and Move down on the
// heading reads that page again, which is refused again, so it ends refused with R8's line and
// sends no `PATCH`. No read of the outline follows either move.
test("Move down on the row above a node at a place a refused page leaves unshown ends with R8's line", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const patches = answerPatches(outdentedTo(LAST_OWN));
  const { writes } = mount(headingCut);
  await outdentPastTheHeading(writes);
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([REST]));
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(HEADING, "move_down");
  });
  expect(outcome).toMatchObject({ status: "refused" });
  expect(patches.calls, "Move down went from the guess").toHaveLength(1);
  expect(cursors, "the reads after Move down").toEqual([REST, REST]);
  expect(writes().lines.get(HEADING)?.text).toContain(ANSWER_LINES.not_made);
});

// The same Outdent, its page refused; the heading is then placed right after the paragraph, a
// place the server's read does not show either. Move up on the heading passes the paragraph, so
// it reads the page past the two first, which is refused, and ends with R8's line, sending no
// `PATCH`. Indent on the heading would go under the paragraph, the sibling above it, so the menu
// offers it as a read of that page too. The placing's R7 re-read is held out; the Outdent reads
// none.
test("Move up past, and Indent under, a node at a place the server's read does not show read the next page first", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const parent = `issue/${KEY}`;
  const body = { after: PAGED, parent };
  const patches = answerPatches(outdentedTo(LAST_OWN), {
    body: { ...body, placement_seq: "<seq:tree/heading>@2" },
    status: 200,
  });
  const { client, writes } = mount(headingCut);
  await outdentPastTheHeading(writes);
  await waitFor(() => expect(cursors, "the reads after the outdent").toEqual([REST]));
  await act(async () => {
    await placeNode(client, KEY, HEADING, body, "new_below");
  });
  await waitInAct(50);
  expect(heldChildIds(client, KEY).slice(-2), "the issue's last children").toEqual([
    PAGED,
    HEADING,
  ]);
  const menu = menuVerdicts(client, HEADING);
  expect(menu.move_up, "the menu's Move up").toEqual({ kind: "read_next" });
  expect(menu.indent, "the menu's Indent").toEqual({ kind: "read_next" });
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move(HEADING, "move_up");
  });
  expect(outcome).toMatchObject({ status: "refused" });
  expect(patches.calls, "Move up went from the guess").toHaveLength(2);
  expect(writes().lines.get(HEADING)?.text).toContain(ANSWER_LINES.not_made);
});

/** `twoPages` cut right after the paragraph of the bullet list's second item, with the read's
 *  context, naming the page past it. */
const listItemCut: TreeAnswer = (() => {
  const nodes = twoPages.nodes ?? [];
  const end = nodes.findIndex((node) => node.id === "<tree/bullet_list/list_item/paragraph>");
  return {
    ...twoPages,
    cursor: REST,
    nodes: nodes.filter((node, index) => index <= end || node.role === "context"),
  };
})();

// On `listItemCut`, Outdent on the bullet list's second item is answered after the bullet list, a
// place the server's read shows, so the item stands under the issue right after the list. Move
// down on the list then names the item, and is answered so: the item is looked up where the
// Outdent put it, under the issue, and its move is shown, so it is evidence of the place right
// after it and no page past the two is read. No read of the outline follows either move.
test("a node a shown move put under another parent is evidence of the place right after it there", async () => {
  const { cursors } = answerPagesHoldingReread(lastPage);
  const item = "<tree/bullet_list/list_item>";
  const parent = `issue/${KEY}`;
  const patches = answerPatches(
    { body: { after: "<tree/bullet_list>", parent, placement_seq: "<seq:item>@2" }, status: 200 },
    { body: { after: item, parent, placement_seq: "<seq:tree/bullet_list>@2" }, status: 200 }
  );
  const { writes } = mount(listItemCut);
  await act(async () => {
    await writes().move(item, "outdent");
  });
  await act(async () => {
    await writes().move("<tree/bullet_list>", "move_down");
  });
  expect(patches.calls.map((call) => call.body)).toEqual([
    { after: "<tree/bullet_list>", parent },
    { after: item, parent },
  ]);
  await waitInAct(50);
  expect(cursors, "the reads after the two moves").toEqual([]);
});

// On `underQuestion`, Outdent on the third statement puts it under the question, right after the
// criterion, a place the server's read shows; the paragraph is then placed right after the
// statement under the question. The statement is looked up where the Outdent put it, so the
// place is shown, and no page past the first is read. The placing's R7 re-read is held out; the
// Outdent reads none.
test("a placing right after a node a shown move put under another parent reads no page past it", async () => {
  const { cursors } = answerPagesHoldingReread(lastPage);
  const question = "ask/<question>";
  const body = { after: STATEMENT, parent: question };
  answerPatches(
    {
      body: { after: "<criterion>", parent: question, placement_seq: "<seq:statement-3>@2" },
      status: 200,
    },
    { body: { ...body, placement_seq: OUTDENT_SEQ }, status: 200 }
  );
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await writes().move(STATEMENT, "outdent");
  });
  await act(async () => {
    await placeNode(client, KEY, PAGED, body, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "the reads after the outdent and the placing").toEqual([]);
});

// On `twoPagesAndMore`, the heading is placed under the child issue, a place the server's read
// does not show; its page is refused. It is then placed back under the issue right after the
// paragraph, a place that read shows, so the heading leaves the nodes that are no evidence. The
// table is then placed right after the heading: the heading shows that place, and no page past
// the two is read. R7's re-read is held out.
test("a node whose latest move is shown after an earlier move was not is evidence again", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const parent = `issue/${KEY}`;
  const away = { after: null, parent: "issue/<child>" };
  const back = { after: PAGED, parent };
  const table = { after: HEADING, parent };
  answerPatches(
    { body: { ...away, placement_seq: "<seq:tree/heading>@2" }, status: 200 },
    { body: { ...back, placement_seq: "<seq:tree/heading>@3" }, status: 200 },
    { body: { ...table, placement_seq: "<seq:tree/table>@2" }, status: 200 }
  );
  const { client } = mount(twoPagesAndMore);
  const placings = [
    [HEADING, away],
    [HEADING, back],
    ["<tree/table>", table],
  ] as const;
  for (const [node, body] of placings) {
    await act(async () => {
      await placeNode(client, KEY, node, body, "new_below");
    });
    await waitInAct(50);
  }
  expect(cursors, "the reads after the three placings").toEqual([]);
});

// On `underQuestion`, the second statement is placed under the paragraph, after a sibling gone
// there: a place the server's read does not show, right after a sibling no loaded page holds;
// its page is refused. Outdent on the statement names no sibling, so it goes at once, under the
// question, without reading that page. R7's re-read is held out.
test("an Outdent of a node left right after a sibling past a refused page goes without reading it", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const question = "ask/<question>";
  const body = { after: "<gone-under-paragraph>", parent: PAGED };
  const patches = answerPatches(
    { body: { ...body, placement_seq: "<seq:statement-2>@2" }, status: 200 },
    {
      body: { after: "<criterion>", parent: question, placement_seq: "<seq:statement-2>@3" },
      status: 200,
    }
  );
  const { client, writes } = mount(underQuestion);
  await act(async () => {
    await placeNode(client, KEY, "<statement-2>", body, "new_below");
  });
  await waitInAct(50);
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move("<statement-2>", "outdent");
  });
  expect(outcome).toEqual({ status: "taken" });
  expect(patches.calls[1]?.body, "the Outdent").toEqual({ parent: question });
  expect(cursors, "the reads after the placing and the Outdent").toEqual([]);
});

/** The request header a change write names its write by (`WRITE_KEY_HEADER`), as it reaches the
 *  wire. */
const WRITE_KEY = "Dispatch-Write-Key";

/** A key as the write store mints one (`newSendKey`): a UUID. */
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

/** Whether the version of the spec the write of `key` writes, by alice with no `act`, heard now,
 *  asks for Graph's read of the issue `client` holds, as the event feed asks for an event's reads:
 *  the event's targets (`eventRefreshTargets`) with those the page's own write makes needless
 *  taken out (`api/own-writes.ts`' `dropOwnReads`). */
function ownVersionReadsGraph(client: QueryClient, key: string): boolean {
  const event = {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: 900,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: "<spec>", name: "spec", version: 9 },
    project: "CORE",
    seq: 900,
    type: "artifact.version",
    write_key: key,
  } as unknown as DispatchEvent;
  const targets = eventRefreshTargets(event, "alice");
  dropOwnReads(client, event, "alice", targets);
  const { queryKey } = outlineQuery(KEY, "graph");
  const graph = client.getQueryCache().find({ exact: true, queryKey });
  return (
    graph !== undefined &&
    targets.some(
      (target) =>
        matchQuery(target, graph) &&
        (target.when === undefined || target.when(graph.state.data, graph, client))
    )
  );
}

// This issue's R6: each change write - a move's PATCH, the DELETE and a new row's placing PATCH -
// names its write under Dispatch-Write-Key by a key of its own, the key the write store sends it
// under (`Idempotency-Key` on a PATCH), and the page records that key as its own before the
// request leaves: the version the write writes, which Dispatch can publish before it answers,
// heard by the event feed as the request reaches the server, reads no page of Graph's outline.
test("each change write records its key before it goes", async () => {
  const { client, writes } = mount();
  const sent: { method: string; key: string | null; underKey: string | null; reads: boolean }[] =
    [];
  const note = (request: Request): void => {
    const key = request.headers.get(WRITE_KEY);
    sent.push({
      key,
      method: request.method,
      reads: key === null || ownVersionReadsGraph(client, key),
      underKey: request.headers.get("Idempotency-Key"),
    });
  };
  const placing = { after: null, parent: KEY };
  answerRequests(
    http.patch(`/api/v1/issues/${KEY}/nodes/:id`, ({ request }) => {
      note(request);
      const answer = sent.length === 1 ? moved.indent.body : { ...placing, placement_seq: 2 };
      return Response.json(renamed(answer));
    }),
    http.delete(`/api/v1/issues/${KEY}/nodes/:id`, ({ request }) => {
      note(request);
      return Response.json(deleteTaken(1).body);
    })
  );
  await act(async () => {
    await writes().move(STATEMENT, "indent");
  });
  await act(async () => {
    await writes().remove("<prose-under-criterion>", 1);
  });
  await act(async () => {
    await placeNode(client, KEY, "<tree/paragraph>", placing, "new_below");
  });
  expect(sent.map(({ method }) => method)).toEqual(["PATCH", "DELETE", "PATCH"]);
  for (const [at, { key, method, reads }] of sent.entries()) {
    expect(key, `the ${method} ${at} named no write`).toMatch(UUID);
    expect(reads, `its version, heard as the ${method} ${at} went, read the outline`).toBe(false);
  }
  expect(new Set(sent.map(({ key }) => key)).size, "two writes named one key").toBe(sent.length);
  expect(sent[0]?.underKey, "the move named another key than its own").toBe(sent[0]?.key ?? "");
  expect(sent[2]?.underKey, "the placing named another key than its own").toBe(sent[2]?.key ?? "");
});

// ---------------------------------------------------------------------------------------------
// A read that names no next page leaves no node unshown, so a move next to a node whose place it
// does not show goes.
// ---------------------------------------------------------------------------------------------

// On `converted`, a read that names no next page, the third statement is placed under an ask no
// node of the read holds, so the server's read does not show its place and the statement stays
// where the read holds it, right below the second. With no next page named, `planningOf` gives no
// node as unshown, so Move down on the second statement is a move after the third, in the menu
// and in the chain, and is taken. Were the third statement unshown there, the move would be a
// read of a next page that resolves at once, asked again and again in microtasks, which no timer
// can stop: the menu's verdict is read first, so such a case stops on it. The case's own bound
// covers a wait that never settles. No read of the outline follows the placing.
test("a move next to a node a read with no next page does not show goes", async () => {
  const { cursors } = answerPagesHoldingReread(refusedPage);
  const body = { after: null, parent: "ask/<gone>" };
  const patches = answerPatches(
    { body: { ...body, placement_seq: "<seq:statement-3>@2" }, status: 200 },
    {
      body: { after: STATEMENT, parent: "<criterion>", placement_seq: "<seq:statement-2>@2" },
      status: 200,
    }
  );
  const { client, writes } = mount(converted);
  expect(nextTreeCursor(converted), "the read names a next page").toBeUndefined();
  await act(async () => {
    await placeNode(client, KEY, STATEMENT, body, "new_below");
  });
  await waitInAct(50);
  expect(cursors, "a read followed the placing").toEqual([]);
  expect(heldNode(client, STATEMENT)?.parent?.id, "the statement's parent").toBe("<criterion>");
  expect(menuVerdicts(client, "<statement-2>").move_down, "the menu's Move down").toEqual({
    body: { after: STATEMENT, parent: "<criterion>" },
    kind: "move",
  });
  let outcome: unknown;
  await act(async () => {
    outcome = await writes().move("<statement-2>", "move_down");
  });
  expect(outcome).toEqual({ status: "taken" });
  expect(patches.calls[1]?.body, "the Move down").toEqual({
    after: STATEMENT,
    parent: "<criterion>",
  });
}, 10_000);
