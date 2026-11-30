import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { hashKey, type QueryClient } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import { useSyncExternalStore } from "react";

import { onFakeClock, settle } from "../../../__tests__/fake-clock";
import { answerRequests } from "../../../__tests__/network";
import { stopTheLateWrite } from "../../../__tests__/stop-late-write";
import { api, NetworkError } from "../../../api/client";
import { tellFeedEvent } from "../../../api/feed-listeners";
import type { DispatchEvent } from "../../../api/types";
import { issueDetails, KEY } from "../decisions-filter/decisions-fixtures";
import { buildIssueTree } from "../issue-tree";
import { waitInAct } from "../outline-fixtures";
import { ANSWER_LINES } from "../page-words";
import { treeRows } from "../tree-fold";
import { placeOfRow, rowKeyOf } from "../tree-keys";
import {
  outlineQuery,
  readOlderComments,
  type TreeAnswer,
  type TreeAnswerNode,
} from "../tree-read/tree-read";
import {
  answerDeletes,
  answerPatches,
  childIdsIn,
  type Exchange,
  fixture,
  graphWrapper,
  idsIn,
  mountNodeWrites,
  nodeOf,
  renamed,
  signedIn,
  typeNewRowIn,
} from "./graph-edit-fixtures";
import {
  heldWithNewRows,
  type NewRowAsk,
  queueNewRowMove,
  useNewRows,
  withPendingChanges,
} from "./new-rows";
import {
  type DeleteOutcome,
  drawnPlanningOf,
  drawnRead,
  heldRead,
  type MoveOutcome,
  serverRead,
  useDrawnTree,
  useNodeWriteLine,
  useNodeWrites,
} from "./node-writes";
import { changesOf, subscribeChanges } from "./pending-changes";
import { openOf, placementOf } from "./placement";

/**
 * Each change of Graph's outline drawn at its press, before its answer (this issue's R1 and R2,
 * the Design's "The pending changes" and "Moves"): `graph-edit/pending-changes.ts`, the store of
 * each change from its press until its answer, and the read the outline draws, Graph's held read
 * with those changes drawn over it (`node-writes.ts`' `drawnRead`).
 *
 * Every read and answer a case reads is the server's own, from `__fixtures__/graph-edit.json`,
 * answered at `fetch` (`answerRequests`), and each write's answer is held in a promise the case
 * settles itself, so it reads the drawn read before the answer and again after it. Where a case
 * says a row is drawn no second time, it records where the node is drawn at each change of the
 * store (`subscribeChanges`): its place at the press, and the same place at the answer, never the
 * held place between them and never two copies of it. Once every answer is in, the drawn read is
 * the held read itself.
 *
 * The interface this file expects:
 *
 * - `drawnRead(client, issue): TreeAnswer | undefined` in `node-writes.ts`: Graph's held read
 *   (`heldRead`) with each pending change of the issue drawn over it, the held read itself where
 *   none is pending.
 * - `subscribeChanges(client, listener: (issue: string) => void): () => void` in
 *   `pending-changes.ts`: the listener hears each change of an issue's pending and taken changes,
 *   once a change, until the answer is called.
 * - `useNodeWrites(issue).move(node, entry, row?)`, which draws the move at its press, and
 *   `remove(node, expectedCount)`, which takes the node's row and its held subtree out of the
 *   drawing at its press, but each node Dispatch keeps (an ask, an `:::ask` block, a comment, a
 *   message, a document, a child issue), which stays drawn under the node's parent, at its place.
 * - `useDrawnTree(issue, answer)` and `useNodeWriteLine(issue, node)`, the read and the line a
 *   row of Graph draws: where a case says a refusal is drawn in the render of its answer, it
 *   renders them and records each render (`recordRenders`).
 */

const converted = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
const moved = fixture.moved;
const refused = fixture.refused;
const deleted = fixture.deleted;

/** The answer of a taken `DELETE` of the statement, as the fixture's capture of one shapes it,
 *  with the count the dry run answered, which the confirm names: the capture's own delete
 *  confirmed the count a write under the node had moved it to (`409 DELETE_COUNT_MOVED`). */
const takenDelete: Exchange = { body: deleted.dry_run.body, status: deleted.taken.status };

/** The statement the fixture's own moves move: the third of the criterion. */
const STATEMENT = "<statement-3>";
const CRITERION = "<criterion>";
const STATEMENT_2 = "<statement-2>";

/** Where the drawn read draws the statement: at its held place, under the criterion; moved up,
 *  before the second statement; indented, first under the second statement; and nowhere. */
const HELD_PLACE = `1× under ${CRITERION}: <statement-1>, ${STATEMENT_2}, ${STATEMENT}, <prose-under-criterion>`;
const MOVED_UP = `1× under ${CRITERION}: <statement-1>, ${STATEMENT}, ${STATEMENT_2}, <prose-under-criterion>`;
const INDENTED = `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`;
const deletedAfter = renamed(deleted.tree_after.body) as unknown as TreeAnswer;

/** Answers each read of the issue's tree: the first of `pages` where it names no cursor, the page
 *  it names otherwise, once `gate` settles where one is given, and `older`, where one is given, to
 *  a read of the older comment page (`comments_before`). Keeps the `comments_before` of each read
 *  of that page, and the cursor of each other read, null where it names none. */
function answerTreeReads(
  pages: readonly TreeAnswer[] = [converted],
  gate?: Promise<void>,
  older?: TreeAnswer
): { readonly cursors: (string | null)[]; readonly olderPages: string[] } {
  const cursors: (string | null)[] = [];
  const olderPages: string[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      const query = new URL(request.url).searchParams;
      const before = query.get("comments_before");
      if (before !== null && older !== undefined) {
        olderPages.push(before);
        return Response.json(older);
      }
      const cursor = query.get("cursor");
      cursors.push(cursor);
      if (cursor !== null) await gate;
      return Response.json(cursor === null ? pages[0] : pages[1]);
    })
  );
  return { cursors, olderPages };
}

/** Answers each read of the issue's tree with `answer` once `gate` settles, and keeps each read's
 *  cursor, null where it names none. */
function answerTreeReadsWith(
  answer: TreeAnswer,
  gate: Promise<void>
): { readonly cursors: (string | null)[] } {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      cursors.push(new URL(request.url).searchParams.get("cursor"));
      await gate;
      return Response.json(answer);
    })
  );
  return { cursors };
}

/** The page's hook under the page's query client and router, with `held` as Graph's read. */
function mount(held: TreeAnswer = converted) {
  return mountNodeWrites(held);
}

/** The node `id` as `read` holds it, where it holds it. */
function nodeIn(read: TreeAnswer | undefined, id: string): TreeAnswerNode | undefined {
  return read?.nodes?.find((node) => node.id === id);
}

/** Where `read` draws the node `id`: how many copies of it the read holds, the parent of its first
 *  copy, and that parent's children in the read's order. Strings, never nodes, are compared. */
function placeIn(read: TreeAnswer | undefined, id: string): string {
  const copies = (read?.nodes ?? []).filter((node) => node.id === id).length;
  const parent = nodeIn(read, id)?.parent?.id ?? "-";
  return `${copies}× under ${parent}: ${childIdsIn(read, parent).join(", ")}`;
}

const NO_PLACE = placeIn(undefined, STATEMENT);

/** Where the drawn read draws the node `id` now. */
function drawnPlace(client: QueryClient, id: string): string {
  return placeIn(drawnRead(client, KEY), id);
}

/** Records where the drawn read draws the node `id` at each change of the issue's store, until
 *  the case ends. */
function placesOnEachChange(client: QueryClient, id: string): string[] {
  const places: string[] = [];
  stops.push(
    subscribeChanges(client, (issue) => {
      if (issue === KEY) places.push(drawnPlace(client, id));
    })
  );
  return places;
}

/**
 * Renders what a row of the node `id` draws of Graph: the read Graph draws (`useDrawnTree`) over
 * Graph's read as `client`'s cache holds it, told of each write of it, and the row's line
 * (`useNodeWriteLine`). Records, at each render, where that read draws the node (`placeIn`) and,
 * after a bar, the line, where the row draws one; answers the record, render by render.
 */
function recordRenders(client: QueryClient, id: string): string[] {
  const renders: string[] = [];
  const outline = hashKey(outlineQuery(KEY, "graph").queryKey);
  const subscribe = (changed: () => void) =>
    client.getQueryCache().subscribe((event) => {
      if (event.query.queryHash === outline) changed();
    });
  renderHook(
    () => {
      const read = useSyncExternalStore(subscribe, () => serverRead(client, KEY));
      const drawn = useDrawnTree(KEY, read);
      const line = useNodeWriteLine(KEY, id);
      renders.push(
        line === undefined ? placeIn(drawn, id) : `${placeIn(drawn, id)} | ${line.text}`
      );
    },
    { wrapper: graphWrapper(client) }
  );
  return renders;
}

/** `read` as the server reads it once another writer moved the node `id`, and what stands under
 *  it, first under `parent`, with `placementSeq`: the parent named as the read names it on a child
 *  it holds already, every other node as `read` holds it. */
function movedFirstUnder(
  read: TreeAnswer,
  id: string,
  parent: string,
  placementSeq: unknown
): TreeAnswer {
  const nodes = read.nodes ?? [];
  const at = nodes.findIndex((node) => node.id === id);
  const inside = new Set([id]);
  let end = at + 1;
  while (end < nodes.length && inside.has(nodes[end]?.parent?.id ?? "")) {
    inside.add(nodes[end]?.id ?? "");
    end += 1;
  }
  const [top, ...below] = nodes.slice(at, end);
  const rest = [...nodes.slice(0, at), ...nodes.slice(end)];
  const under = rest.findIndex((node) => node.id === parent);
  const ref = rest.find((node) => node.parent?.id === parent)?.parent;
  if (top === undefined || under < 0 || ref === undefined) {
    throw new Error(`the read holds no ${id}, or no ${parent} with a child under it`);
  }
  const placed = {
    ...top,
    parent: ref,
    placement_seq: placementSeq as TreeAnswerNode["placement_seq"],
  };
  return {
    ...read,
    nodes: [...rest.slice(0, under + 1), placed, ...below, ...rest.slice(under + 1)],
  };
}

const stops: (() => void)[] = [];

afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

/** A case's reads of the tree are answered; one that reads none counts none. */
beforeEach(() => {
  answerTreeReads();
});

// R1: Indent draws the statement under the statement above it at its press, first among that
// statement's children, while its PATCH is out; the held read keeps the server's place until the
// answer, which draws it there no second time.
test("an indent is drawn under its new parent before its PATCH answers", async () => {
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.indent, gate: out.promise });
  const { client, writes } = mount();
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(INDENTED);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id, "the held read moved").toBe(
    CRITERION
  );
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual(moved.indent.request.body);
  expect(drawnPlace(client, STATEMENT), "the indent left before its answer").toBe(INDENTED);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(INDENTED);
  expect(drawnRead(client, KEY), "a pending change is still drawn").toBe(heldRead(client, KEY));
});

/** The key of the row of the node of read id `id` and of each row below it, in the order the
 *  outline draws them over the read Graph draws now (`drawnRead`), and the place each of those
 *  rows stands at, which is what a row's key held before this issue (the control). */
function subtreeRows(
  client: QueryClient,
  id: string
): { readonly keys: string[]; readonly places: string[]; readonly shared: string[] } {
  const read = drawnRead(client, KEY);
  if (read === undefined) throw new Error("the client holds no read of Graph");
  const rows = treeRows(buildIssueTree({ issue: issueDetails(), tree: read }));
  const at = rows.findIndex((row) => row.kind === "node" && row.node.readId === id);
  if (at < 0) throw new Error(`the outline draws no row of ${id}`);
  const level = rows[at]?.level ?? 0;
  const below = rows.findIndex((row, index) => index > at && row.level <= level);
  const subtree = rows.slice(at, below < 0 ? rows.length : below);
  // A row under a node that sits under more than one parent is told apart by its place, and a
  // move draws its rows under other keys: the fixture's check under two statements, and the
  // result below it, are those rows (`tree-fold.ts`' `shared`).
  const own = subtree.filter((row) => row.kind === "node" && row.shared !== true);
  return {
    keys: own.map(rowKeyOf),
    places: own.map(placeOfRow),
    shared: subtree.filter((row) => row.kind === "node" && row.shared === true).map(rowKeyOf),
  };
}

// R1 of this issue: the rows of the subtree a move takes with it keep the keys they had, so the
// outline draws those rows again with new props and React keeps each row's element, the editor
// and the caret in one of them and the focus on it (`TreeRows.tsx`, `tree-keys.ts`' `rowKeyOf`).
// The control is the key as the trail held it, which the same move gives every row of the
// subtree anew: with that key the case fails.
test("a pending move under a new parent gives each row of the moved subtree the key it had before the move", async () => {
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.indent, gate: out.promise });
  const { client, writes } = mount();
  const before = subtreeRows(client, STATEMENT);
  expect(before.keys.length, "the statement draws no subtree").toBeGreaterThan(1);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(INDENTED);
  const after = subtreeRows(client, STATEMENT);
  expect(after.keys, "the moved subtree's rows are drawn under other keys").toEqual(before.keys);
  expect(
    after.places,
    "the control: with the trail in the key the move draws every row of the subtree anew"
  ).not.toEqual(before.places);
  // The rows under a node that sits under more than one parent are told apart by their place,
  // and the move draws each of them under another key.
  expect(
    after.shared,
    "the fixture draws no node of the subtree at more than one place"
  ).not.toEqual([]);
  expect(after.shared, "a row told apart by its place kept its key").not.toEqual(before.shared);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await act(async () => {
    out.resolve();
    await taken;
  });
});

// R1: Outdent draws the statement under its old parent's parent, right after the old parent, at
// its press. The statement stands under the second statement once the fixture's Indent is taken,
// and its Outdent goes back under the criterion, after the second statement.
test("an outdent is drawn under the old parent's parent before its PATCH answers", async () => {
  const out = Promise.withResolvers<void>();
  const patches = answerPatches(moved.indent, { ...moved.outdent, gate: out.promise });
  const { client, writes } = mount();
  await act(async () => {
    await writes().move(STATEMENT, "indent");
  });
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id).toBe(STATEMENT_2);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "outdent");
  });
  expect(drawnPlace(client, STATEMENT), "the outdent was not drawn at its press").toBe(HELD_PLACE);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id, "the held read moved").toBe(
    STATEMENT_2
  );
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  expect(patches.calls[1]?.body).toEqual(moved.outdent.request.body);
  expect(drawnPlace(client, STATEMENT), "the outdent left before its answer").toBe(HELD_PLACE);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(HELD_PLACE);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R1: Move up draws the statement before the sibling above it at its press, and Move down after
// the sibling below it, each before its answer.
test("move up and move down are drawn at their new places before their answers", async () => {
  const up = Promise.withResolvers<void>();
  const down = Promise.withResolvers<void>();
  const patches = answerPatches(
    { ...moved.move_up, gate: up.promise },
    { ...moved.move_down, gate: down.promise }
  );
  const { client, writes } = mount();
  expect(drawnPlace(client, STATEMENT)).toBe(HELD_PLACE);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "move_up");
  });
  expect(drawnPlace(client, STATEMENT), "Move up was not drawn at its press").toBe(MOVED_UP);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual(moved.move_up.request.body);
  expect(placeIn(heldRead(client, KEY), STATEMENT), "the held read moved").toBe(HELD_PLACE);
  await act(async () => {
    up.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(MOVED_UP);
  act(() => {
    taken = writes().move(STATEMENT, "move_down");
  });
  expect(drawnPlace(client, STATEMENT), "Move down was not drawn at its press").toBe(HELD_PLACE);
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  expect(patches.calls[1]?.body).toEqual(moved.move_down.request.body);
  expect(placeIn(heldRead(client, KEY), STATEMENT), "the held read moved").toBe(MOVED_UP);
  await act(async () => {
    down.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(HELD_PLACE);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R1: two moves pressed with no pause are each drawn at their press, the second from the place
// the first left: Outdent pressed right after Indent goes from under the second statement back
// under the criterion, after the second statement, and not under the question. The second PATCH
// goes once the first answer came, with its placement_seq, and neither answer draws the row again.
test("two moves pressed with no pause are each drawn from the place the one before left", async () => {
  const first = Promise.withResolvers<void>();
  const second = Promise.withResolvers<void>();
  const patches = answerPatches(
    { ...moved.indent, gate: first.promise },
    { ...moved.outdent, gate: second.promise }
  );
  const { client, writes } = mount();
  const places = placesOnEachChange(client, STATEMENT);
  let both: Promise<MoveOutcome[]> | undefined;
  act(() => {
    const indent = writes().move(STATEMENT, "indent");
    expect(drawnPlace(client, STATEMENT), "Indent was not drawn at its press").toBe(INDENTED);
    const outdent = writes().move(STATEMENT, "outdent");
    both = Promise.all([indent, outdent]);
  });
  expect(drawnPlace(client, STATEMENT), "Outdent was not drawn from where Indent left it").toBe(
    HELD_PLACE
  );
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await waitInAct(50);
  expect(patches.calls, "Outdent went before Indent's answer").toHaveLength(1);
  first.resolve();
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  expect(patches.calls[1]).toEqual({
    body: moved.outdent.request.body,
    id: STATEMENT,
    ifMatch: moved.outdent.request.if_match,
  });
  expect(drawnPlace(client, STATEMENT)).toBe(HELD_PLACE);
  await act(async () => {
    second.resolve();
    await both;
  });
  expect(places, "a change drew the statement elsewhere").toEqual([
    INDENTED,
    HELD_PLACE,
    HELD_PLACE,
    HELD_PLACE,
  ]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R1: three ranked siblings - the criterion's three statements, A B C - and three moves pressed
// with every answer held: Move down A, Move down A again, Move down B. The read the page plans its
// writes on (`drawnRead`) stands them B A C, then B C A, then C B A; at each press the rows Graph
// draws stand them in that read's order, though the third press moves B, which the first two
// presses' places stood A after. Each node's acts wait in its own chain, so A's first move and B's
// go out at once, and A's second once A's first is answered.
test("moves of two siblings pressed while their answers are held draw the siblings in the drawn read's order at each press", async () => {
  const [A, B, C] = ["<statement-1>", STATEMENT_2, STATEMENT];
  const siblings = new Set([A, B, C]);
  const out = Promise.withResolvers<void>();
  const criterion = (after: string, seq: string): Exchange => ({
    body: { after, parent: CRITERION, placement_seq: seq },
    gate: out.promise,
    status: 200,
  });
  answerPatches(
    criterion(B, "<seq:statement-1@2>"),
    criterion(C, "<seq:statement-2@2>"),
    criterion(C, "<seq:statement-1@3>")
  );
  const { client, writes } = mount();
  const rows = () =>
    graphRows(client).flatMap((row) => {
      const id = row.slice(row.indexOf(" ") + 1);
      return siblings.has(id) ? [id] : [];
    });
  expect(rows(), "the siblings are not drawn A B C").toEqual([A, B, C]);
  const taken: Promise<MoveOutcome>[] = [];
  for (const [node, order] of [
    [A, [B, A, C]],
    [A, [B, C, A]],
    [B, [C, B, A]],
  ] as const) {
    act(() => {
      taken.push(writes().move(node, "move_down"));
    });
    const read = childIdsIn(drawnRead(client, KEY), CRITERION).filter((id) => siblings.has(id));
    expect(read, `the read after Move down ${node}`).toEqual([...order]);
    expect(rows(), `the rows drawn after Move down ${node}`).toEqual([...order]);
  }
  await act(async () => {
    out.resolve();
    await Promise.all(taken);
  });
  expect(drawnRead(client, KEY), "a move is pending still").toBe(heldRead(client, KEY));
});

// R1, R3: Outdent of a paragraph that stands under the question at the end of the first page puts
// it under the issue, last in the issue's own blocks, which go on past that page. It is drawn at
// its press after the last row the page draws, at its new level, and the next page is read from
// the press, not after the answer. Once that page lands the row stands right after the issue's
// last own block, which the page holds, and the answer draws it there no second time and reads
// nothing more: each page is read once.
test("a move to a place past the loaded pages is drawn after the last row and reads the next pages from the press", async () => {
  const PAGED = "<tree/paragraph>";
  const LAST_OWN = "<tree/code_block>";
  const firstPage = renamed(fixture.paged.pages[0]?.body) as unknown as TreeAnswer;
  const secondPage = renamed(fixture.paged.pages[1]?.body) as unknown as TreeAnswer;
  const firstNodes = firstPage.nodes ?? [];
  const contextAt = firstNodes.findIndex((node) => node.role === "context");
  const pagedParagraph = nodeOf(secondPage, PAGED);
  // The first page as the page held it before the outdent: the paragraph under the question, at
  // the end of the issue's subtree on that page.
  const underQuestion: TreeAnswer = {
    ...firstPage,
    nodes: [
      ...firstNodes.slice(0, contextAt),
      { ...pagedParagraph, parent: nodeOf(firstPage, CRITERION).parent },
      ...firstNodes.slice(contextAt),
    ],
  };
  // The server's second page once it took the outdent: the paragraph right after the code block.
  const outdentedSecond: TreeAnswer = {
    ...secondPage,
    nodes: (secondPage.nodes ?? [])
      .filter((node) => node.id !== PAGED)
      .flatMap((node) => (node.id === LAST_OWN ? [node, pagedParagraph] : [node])),
  };
  const page = Promise.withResolvers<void>();
  const reads = answerTreeReads([firstPage, outdentedSecond], page.promise);
  const out = Promise.withResolvers<void>();
  const answer = {
    body: { after: LAST_OWN, parent: `issue/${KEY}`, placement_seq: "<seq:tree/paragraph>@2" },
    status: 200,
  };
  const patches = answerPatches({ ...answer, gate: out.promise });
  const { client, writes } = mount(underQuestion);
  const rows = () =>
    (drawnRead(client, KEY)?.nodes ?? []).flatMap((node) =>
      node.role === "context" ? [] : [node.id]
    );
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(PAGED, "outdent");
  });
  expect(nodeIn(drawnRead(client, KEY), PAGED)?.parent?.id, "the outdent was not drawn").toBe(KEY);
  expect(rows().at(-1), "the outdent was not drawn after the last row").toBe(PAGED);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual({ parent: `issue/${KEY}` });
  await waitFor(() =>
    expect(reads.cursors, "the next page was not read from the press").toEqual([firstPage.cursor])
  );
  await act(async () => {
    page.resolve();
    await waitFor(() => expect(rows()).toContain(LAST_OWN));
  });
  const after = rows();
  expect(
    after.filter((id) => id === PAGED),
    "the paragraph is drawn twice"
  ).toHaveLength(1);
  expect(after.indexOf(PAGED), "the paragraph does not stand after the last own block").toBe(
    after.indexOf(LAST_OWN) + 1
  );
  const places = placesOnEachChange(client, PAGED);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(rows(), "the answer drew the paragraph again").toEqual(after);
  expect(places).toEqual([drawnPlace(client, PAGED)]);
  await waitInAct(50);
  expect(reads.cursors, "a page was read twice, or the outline again").toEqual([firstPage.cursor]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

/** The rows Graph draws now, in order, each by its level and the read id of its node - the issue's
 *  key for the issue's own: the tree built from the held read (`heldRead`) with each change pressed
 *  and not answered yet drawn over it, at the place the read the page draws gives it
 *  (`new-rows.ts`' `withPendingChanges`), as the outline draws it (`IssueTree.tsx`). */
function graphRows(client: QueryClient): string[] {
  const root = buildIssueTree({ issue: issueDetails(), tree: heldRead(client, KEY) });
  const drawn = withPendingChanges(root, changesOf(client, KEY).pending, drawnRead(client, KEY));
  return treeRows(drawn).map((row) =>
    row.kind === "node"
      ? `${row.level} ${row.node.readId ?? row.node.id}`
      : `${row.level} ${row.left} more`
  );
}

/** The long issue's question; a comment on it, placed nowhere (a post); a reply of the newest
 *  comment page whose head comment stands on an older one; the first statement of the spec under
 *  the issue; and a new prose row under the post (`longIssue`). */
const QUESTION = "<question>";
const POST = "<post>";
const REPLY = "<reply-to-older-post>";
const STATEMENT_1 = "<statement-1>";
const ROW = `${KEY}/tree#<row-under-post>`;

/** A long issue, as the cases below read it: Graph's first page of it, with the new prose row
 *  under a post (`firstPage`); the server's answer to the row's Outdent, which names the issue's
 *  last ranked block, past that page, as `after` (`answer`); and the server's next page once it
 *  took that Outdent (`secondPage`). */
function longIssue(): {
  readonly answer: Exchange;
  readonly firstPage: TreeAnswer;
  readonly secondPage: TreeAnswer;
} {
  const underIssue = nodeOf(converted, QUESTION).parent;
  const { anchor: _anchor, ...comment } = nodeOf(converted, "<comment-on-statement-3>");
  const commentBlock = nodeOf(converted, "comment/<comment-on-statement-3>#b1");
  const commentRef = (id: string) => ({
    first_line: comment.text,
    id,
    kind: "comment",
    supertag: "comment",
  });
  // A comment on the issue, on no text and placed nowhere, under `parent`, with its block.
  const post = (id: string, parent: TreeAnswerNode["parent"]): TreeAnswerNode[] => [
    { ...comment, id, parent, placement_seq: null },
    { ...commentBlock, id: `comment/${id}#b1`, parent: commentRef(id) },
  ];
  // A statement of the spec under the issue, with nothing under it.
  const block = (id: string): TreeAnswerNode => ({ ...nodeOf(converted, id), parent: underIssue });
  const typed = nodeOf(renamed(fixture.prose.body) as unknown as TreeAnswer, "<typed-prose>");
  const row: TreeAnswerNode = {
    ...typed,
    block_id: "<row-under-post>",
    id: ROW,
    parent: commentRef(POST),
    placement_seq: "<seq:row-under-post>" as unknown as number,
  };
  const context = (converted.nodes ?? []).filter((node) => node.role === "context");
  const firstPage: TreeAnswer = {
    ...converted,
    comments_before: `${typed.made_at},${REPLY}`,
    cursor: "<cursor:page-2>",
    nodes: [
      nodeOf(converted, KEY),
      nodeOf(converted, QUESTION),
      nodeOf(converted, `ask/${QUESTION}#b1`),
      nodeOf(converted, `ask/${QUESTION}#b2`),
      ...post(REPLY, commentRef("<older-post>")),
      ...post(POST, underIssue),
      row,
      block(STATEMENT_1),
      block(STATEMENT_2),
      ...context,
    ],
    remaining: 2,
  };
  const answer = {
    body: { after: STATEMENT, parent: `issue/${KEY}`, placement_seq: "<seq:row-under-post>@2" },
    status: 200,
  };
  // The server's next page once it took the outdent: the issue's last own block, then the row.
  const secondPage: TreeAnswer = {
    ...converted,
    nodes: [
      block(STATEMENT),
      { ...row, parent: underIssue, placement_seq: answer.body.placement_seq as unknown as number },
      ...context,
    ],
  };
  return { answer, firstPage, secondPage };
}

// R1, R2: Graph's read of a long issue is its first page, shaped as such a page is: the posts the
// issue placed, by their placement_seq; a reply of the newest comment page whose head comment
// stands on an older one, where the server's walk stands that head among the posts, and where the
// outline draws it; the posts placed nowhere; then the issue's own ranked blocks, which go on past
// that page. A new prose row under a post is outdented under the issue: its old parent is no block
// of its document, so the body names no sibling, and the server puts it last of the issue's own
// blocks, past the loaded pages. It is drawn at its press as the last row the page draws, at its
// new level, after the reply; the server's answer, which names a sibling past that page, draws it
// nowhere else, and the next page draws its row above it: no row moves.
test("an outdent from under a post of a long issue is drawn after the issue's last row the page holds, and its answer moves nothing", async () => {
  const { answer, firstPage, secondPage } = longIssue();
  const page = Promise.withResolvers<void>();
  const reads = answerTreeReads([firstPage, secondPage], page.promise);
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...answer, gate: out.promise });
  const { client, writes } = mount(firstPage);
  const issueRows = [`1 ${KEY}`, `2 ${QUESTION}`, `2 ${REPLY}`, `2 ${POST}`];
  expect(graphRows(client), "the row is not drawn under the post, or the reply after it").toEqual([
    ...issueRows,
    `3 ${ROW}`,
    `2 ${STATEMENT_1}`,
    `2 ${STATEMENT_2}`,
  ]);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(ROW, "outdent");
  });
  const pressed = graphRows(client);
  expect(pressed, "the outdent was not drawn as the last row, at its level").toEqual([
    ...issueRows,
    `2 ${STATEMENT_1}`,
    `2 ${STATEMENT_2}`,
    `2 ${ROW}`,
  ]);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual({ parent: `issue/${KEY}` });
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(graphRows(client), "the answer drew the row again").toEqual(pressed);
  await act(async () => {
    page.resolve();
    await waitFor(() => expect(graphRows(client)).toContain(`2 ${STATEMENT}`));
  });
  expect(graphRows(client), "the next page did not draw its row above the row").toEqual([
    ...issueRows,
    `2 ${STATEMENT_1}`,
    `2 ${STATEMENT_2}`,
    `2 ${STATEMENT}`,
    `2 ${ROW}`,
  ]);
  expect(reads.cursors, "a page was read twice, or the outline again").toEqual([firstPage.cursor]);
});

const LAST_OWN = "<tree/code_block>";
const LATER_BAND = `${KEY}/tree#<verification-prose>`;

/** Verification prose has a rank in that document's band but no `document` on the wire.
 *  The tree read only includes document positions for typed blocks. */
function longIssueAtBandEnd() {
  const long = longIssue();
  const parent = nodeOf(long.firstPage, STATEMENT_2).parent;
  const lastOwn = { ...nodeOf(converted, LAST_OWN), parent, rank: "2V" };
  const later = { ...lastOwn, block_id: "<verification-prose>", id: LATER_BAND, rank: "3V" };
  const row = nodeOf(long.secondPage, ROW);
  const placed = { ...row, rank: "2k" };
  const answer = {
    body: { after: LAST_OWN, parent: `issue/${KEY}`, placement_seq: row.placement_seq },
    status: 200,
  };
  const { firstPage } = long;
  const secondPage: TreeAnswer = {
    ...long.secondPage,
    nodes: [lastOwn, placed, later],
  };
  // A new first-page read sees the row at the server's position, with no stale copy under the post.
  const fresh: TreeAnswer = {
    ...firstPage,
    cursor: null,
    nodes: [...(firstPage.nodes ?? []).filter((node) => node.id !== ROW), lastOwn, placed, later],
    remaining: 0,
  };
  return { answer, firstPage, fresh, lastOwn, later, secondPage };
}

async function outdentToLaterBandEnd() {
  const { answer, firstPage, fresh, secondPage } = longIssueAtBandEnd();
  const page = Promise.withResolvers<void>();
  const reads = answerTreeReads([firstPage, secondPage], page.promise);
  const reply = Promise.withResolvers<void>();
  const patches = answerPatches({ ...answer, gate: reply.promise });
  const { client, writes } = mount(firstPage);
  const before = graphRows(client);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(ROW, "outdent");
  });
  const pressed = graphRows(client);
  expect(pressed, "the press does not draw the row last at its new level").toEqual([
    ...before.filter((row) => row !== `3 ${ROW}`),
    `2 ${ROW}`,
  ]);
  await waitFor(() =>
    expect(patches.calls.map((call) => call.body)).toEqual([{ parent: `issue/${KEY}` }])
  );
  await waitFor(() => expect(reads.cursors).toEqual([firstPage.cursor]));
  await act(async () => {
    reply.resolve();
    expect(await taken).toEqual({ status: "taken" });
  });
  expect(graphRows(client), "the answer changes the drawn rows").toEqual(pressed);
  await act(async () => {
    page.resolve();
    await waitFor(() => expect(graphRows(client)).toContain(`2 ${LATER_BAND}`));
  });
  expect(reads.cursors).toEqual([firstPage.cursor]);
  return { client, fresh };
}

test("an outdent with no sibling moves from the end of the loaded rows to the end of its band", async () => {
  const { client } = await outdentToLaterBandEnd();
  expect(
    graphRows(client).slice(-3),
    "the page does not draw the row at its band boundary"
  ).toEqual([`2 ${LAST_OWN}`, `2 ${ROW}`, `2 ${LATER_BAND}`]);
});

test("a first-page read after an outdent with no sibling keeps every row in place", async () => {
  const { client, fresh } = await outdentToLaterBandEnd();
  const before = graphRows(client);
  const reads = answerTreeReads([fresh]);
  await act(async () => {
    const query = outlineQuery(KEY, "graph");
    await client.fetchQuery({ ...query, staleTime: 0 });
  });
  expect(reads.cursors).toEqual([null]);
  expect(changesOf(client, KEY).taken).toEqual([]);
  expect(graphRows(client), "the first-page read moves a row").toEqual(before);
});

test("an outdent with no sibling is drawn at its band's end at the press when that end is loaded", async () => {
  const { answer, firstPage, lastOwn, later, secondPage } = longIssueAtBandEnd();
  const held = { ...firstPage, nodes: [...(firstPage.nodes ?? []), lastOwn, later] };
  const reads = answerTreeReads([held, { ...secondPage, nodes: [] }]);
  const reply = Promise.withResolvers<void>();
  // The answer can name a gone sibling. It must not change the place drawn at the press.
  const patches = answerPatches({
    ...answer,
    body: { ...answer.body, after: "<gone-own-block>" },
    gate: reply.promise,
  });
  const { client, writes } = mount(held);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(ROW, "outdent");
  });
  const pressed = graphRows(client);
  expect(pressed.slice(-3), "the press does not draw the row at its band boundary").toEqual([
    `2 ${LAST_OWN}`,
    `2 ${ROW}`,
    `2 ${LATER_BAND}`,
  ]);
  await waitFor(() =>
    expect(patches.calls.map((call) => call.body)).toEqual([{ parent: `issue/${KEY}` }])
  );
  await act(async () => {
    reply.resolve();
    expect(await taken).toEqual({ status: "taken" });
  });
  expect(graphRows(client)).toEqual(pressed);
  expect(reads.cursors).toEqual([]);
});

// R2: the same Outdent on a first page that holds the issue's memo at its rank, right after the
// posts, where the server read it: a callout of the spec, the issue's first child past its
// conversation. The answer names a sibling past that page, so the server's read does not show its
// place, and the memo stays where the read holds it: the press draws the outdented row alone
// elsewhere, and the answer draws no row again. The next page, read from the press, lands after
// the answer and holds its place: the read the page draws keeps the memo where the server's read
// holds it, so the page draws its own row above the outdented one and moves no other row.
test("a taken answer whose place is past the loaded pages leaves the issue's memo where the read holds it, and when the next page lands", async () => {
  const MEMO = "<memo>";
  const long = longIssue();
  const nodes = long.firstPage.nodes ?? [];
  const at = nodes.findIndex((node) => node.id === STATEMENT_1);
  const firstPage: TreeAnswer = {
    ...long.firstPage,
    nodes: [...nodes.slice(0, at), nodeOf(converted, MEMO), ...nodes.slice(at)],
  };
  const page = Promise.withResolvers<void>();
  answerTreeReads([firstPage, long.secondPage], page.promise);
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...long.answer, gate: out.promise });
  const { client, writes } = mount(firstPage);
  const issueRows = [`1 ${KEY}`, `2 ${QUESTION}`, `2 ${REPLY}`, `2 ${POST}`];
  const ranked = [`2 ${MEMO}`, `2 ${STATEMENT_1}`, `2 ${STATEMENT_2}`];
  expect(graphRows(client), "the memo is not drawn at its rank, after the posts").toEqual([
    ...issueRows,
    `3 ${ROW}`,
    ...ranked,
  ]);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(ROW, "outdent");
  });
  const pressed = graphRows(client);
  expect(pressed, "a row other than the outdented one moved at the press").toEqual([
    ...issueRows,
    ...ranked,
    `2 ${ROW}`,
  ]);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  let outcome: MoveOutcome | undefined;
  await act(async () => {
    out.resolve();
    outcome = await taken;
  });
  expect(outcome, "the outdent was not taken").toEqual({ status: "taken" });
  expect(graphRows(client), "the answer moved the memo, or drew a row again").toEqual(pressed);
  await act(async () => {
    page.resolve();
    await waitFor(() => expect(graphRows(client)).toContain(`2 ${STATEMENT}`));
  });
  expect(graphRows(client), "the next page moved the memo, or another row").toEqual([
    ...issueRows,
    ...ranked,
    `2 ${STATEMENT}`,
    `2 ${ROW}`,
  ]);
});

// R1, R2: the same long issue, with the new prose row under the reply whose head comment stands on
// an older comment page. Outdent puts the row under that head, which no page holds: the body names
// the head alone, and the server puts the row under it, after its replies. The tree read stands a
// node whose parent no page holds where the read stands it, at the top level (`tree-nodes.ts`'
// `walkOf`), and the read stands the row right after the subtree of the reply it left: the press
// draws it there, at the reply's level, where the menu greys a second Outdent and says the row's
// comment is on an older page of comments; neither the answer nor the next page draws it
// elsewhere, and no older comment page is read for it. The reader's read of the older comment
// page then brings the head comment, which the page orders after the question and before the
// post, by when each was made: the reply and the row stand under it from then on, a level deeper,
// the row right after the reply, as the server's read stands a comment's replies before its
// ranked blocks.
test("an outdent from under a reply whose head comment stands on an older comment page is drawn right after the reply, and its answer and the pages move it nowhere", async () => {
  const OLDER = "<older-post>";
  const long = longIssue();
  // The head comment is a minute newer than the question, and the reply and the post a minute newer
  // than the head.
  const made = Date.parse(nodeOf(long.firstPage, QUESTION).made_at ?? "");
  const headMade = new Date(made + 60_000).toISOString();
  const replyMade = new Date(made + 120_000).toISOString();
  const head = nodeOf(long.firstPage, REPLY).parent;
  const replyBlock = nodeOf(long.firstPage, `comment/${REPLY}#b1`);
  const row: TreeAnswerNode = { ...nodeOf(long.firstPage, ROW), parent: replyBlock.parent };
  const nodes = (long.firstPage.nodes ?? []).flatMap((node): TreeAnswerNode[] => {
    if (node.id === ROW) return [];
    if (node.id === REPLY || node.id === POST) return [{ ...node, made_at: replyMade }];
    return node === replyBlock ? [node, row] : [node];
  });
  const firstPage: TreeAnswer = { ...long.firstPage, nodes };
  const secondPage: TreeAnswer = {
    ...long.secondPage,
    nodes: (long.secondPage.nodes ?? []).filter((node) => node.id !== ROW),
  };
  const answer = {
    body: { after: null, parent: `comment/${OLDER}`, placement_seq: "<seq:row-under-post>@2" },
    status: 200,
  };
  // The older comment page as the server answers it once it took the outdent: the head comment,
  // its block, and the row under it.
  const olderPage: TreeAnswer = {
    ...converted,
    comments_before: null,
    cursor: null,
    nodes: [
      { ...nodeOf(long.firstPage, POST), id: OLDER, made_at: headMade },
      { ...nodeOf(long.firstPage, `comment/${POST}#b1`), id: `comment/${OLDER}#b1`, parent: head },
      { ...row, parent: head, placement_seq: answer.body.placement_seq as unknown as number },
    ],
    tuples: [],
  };
  const page = Promise.withResolvers<void>();
  const reads = answerTreeReads([firstPage, secondPage], page.promise, olderPage);
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...answer, gate: out.promise });
  const { client, writes } = mount(firstPage);
  const below = [`2 ${POST}`, `2 ${STATEMENT_1}`, `2 ${STATEMENT_2}`];
  expect(graphRows(client), "the row is not drawn under the reply").toEqual([
    `1 ${KEY}`,
    `2 ${QUESTION}`,
    `2 ${REPLY}`,
    `3 ${ROW}`,
    ...below,
  ]);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(ROW, "outdent");
  });
  const pressed = graphRows(client);
  expect(pressed, "the outdent was not drawn right after the reply, at its level").toEqual([
    `1 ${KEY}`,
    `2 ${QUESTION}`,
    `2 ${REPLY}`,
    `2 ${ROW}`,
    ...below,
  ]);
  const planning = drawnPlanningOf(client, KEY, ROW);
  if (planning === undefined) throw new Error("the page draws no read of the issue");
  const second = placementOf({ ...planning, closed: false, node: ROW, unplaced: false }).outdent;
  expect(second, "a second Outdent is not greyed for the head comment's older page").toEqual({
    kind: "grey",
    reason: "grey_head_on_older_page",
  });
  expect(second.kind === "grey" ? ANSWER_LINES[second.reason] : undefined, "the menu's line").toBe(
    "Its comment is on an older page of comments; read the older comments first."
  );
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual({ parent: `comment/${OLDER}` });
  let outcome: MoveOutcome | undefined;
  await act(async () => {
    out.resolve();
    outcome = await taken;
  });
  expect(outcome, "the outdent was not taken").toEqual({ status: "taken" });
  expect(graphRows(client), "the answer drew the row again").toEqual(pressed);
  await act(async () => {
    page.resolve();
    await waitFor(() => expect(graphRows(client)).toContain(`2 ${STATEMENT}`));
  });
  expect(graphRows(client), "the next page moved the row").toEqual([...pressed, `2 ${STATEMENT}`]);
  expect(reads.olderPages, "an older comment page was read for the row").toEqual([]);
  await act(async () => {
    await readOlderComments(client, KEY, "graph");
  });
  expect(graphRows(client), "the head comment does not hold the reply, then the row").toEqual([
    `1 ${KEY}`,
    `2 ${QUESTION}`,
    `2 ${OLDER}`,
    `3 ${REPLY}`,
    `3 ${ROW}`,
    ...below,
    `2 ${STATEMENT}`,
  ]);
  expect<unknown>(reads.olderPages, "the older comment page was not read once").toEqual([
    firstPage.comments_before,
  ]);
  expect(reads.cursors, "a page was read twice, or the outline again").toEqual([firstPage.cursor]);
});

// R2: a taken answer that names the place the press drew changes no drawing: at each change of the
// store the statement stands under the second statement, first among its children, once.
test("a taken answer at the drawn place draws the row no second time", async () => {
  const out = Promise.withResolvers<void>();
  answerPatches({ ...moved.indent, gate: out.promise });
  const { client, writes } = mount();
  const places = placesOnEachChange(client, STATEMENT);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  await waitInAct(50);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(places, "the row was drawn elsewhere, or twice").toEqual([INDENTED, INDENTED]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R2: Move up of a paragraph of the issue's own fragment that stands second among the criterion's
// blocks of that fragment makes it the first (`after: null`). The server answers with the last
// ranked block of an earlier band under the criterion, a statement an edit of the spec deleted,
// which no read holds (the fixture's `after_gone` capture). The answer names the body's parent,
// so the row stays at the body's place, where the press drew it, and takes the answer's
// placement_seq.
test("a taken answer whose after names a sibling the page does not hold keeps the row at the body's place", async () => {
  const TYPED = "<typed-prose>";
  const PROSE = "<prose-under-criterion>";
  const prose = renamed(fixture.prose.body) as unknown as TreeAnswer;
  const nodes = converted.nodes ?? [];
  const at = nodes.findIndex((node) => node.id === PROSE);
  // The fixture's typed paragraph as the page holds it once placed under the criterion, right
  // after the criterion's other paragraph of the issue's own fragment.
  const typed = { ...nodeOf(prose, TYPED), parent: nodeOf(converted, PROSE).parent };
  const held: TreeAnswer = {
    ...converted,
    nodes: [...nodes.slice(0, at + 1), typed, ...nodes.slice(at + 1)],
  };
  const out = Promise.withResolvers<void>();
  const patches = answerPatches({ ...moved.after_gone, gate: out.promise });
  const { client, writes } = mount(held);
  expect(childIdsIn(held, CRITERION).slice(-2)).toEqual([PROSE, TYPED]);
  const places = placesOnEachChange(client, TYPED);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(TYPED, "move_up");
  });
  const first = `1× under ${CRITERION}: <statement-1>, ${STATEMENT_2}, ${STATEMENT}, ${TYPED}, ${PROSE}`;
  expect(drawnPlace(client, TYPED), "Move up was not drawn at its press").toBe(first);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]).toEqual({
    body: moved.after_gone.request.body,
    id: TYPED,
    ifMatch: moved.after_gone.request.if_match,
  });
  expect(
    held.nodes?.some((node) => node.id === moved.after_gone.body.after),
    "the page holds the gone sibling"
  ).toBe(false);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(places, "the answer drew the row elsewhere").toEqual([first, first]);
  expect<unknown>(nodeIn(drawnRead(client, KEY), TYPED)?.placement_seq).toBe(
    moved.after_gone.body.placement_seq
  );
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R2: an answer that names another parent than the move's body - another writer changed the tree
// first - moves the row once, from where the press drew it to the answer's place: the Indent
// drawn under the second statement goes under the criterion, right after the first statement.
test("a taken answer under another parent moves the row once to that place", async () => {
  const out = Promise.withResolvers<void>();
  answerPatches({ ...moved.indent, body: moved.move_up.body, gate: out.promise });
  const { client, writes } = mount();
  const places = placesOnEachChange(client, STATEMENT);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  await waitInAct(50);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(places).toEqual([INDENTED, MOVED_UP]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R2: a refusal takes its own node's pending change out of the drawing and no other: the
// heading's Move up is refused and the heading stands back where the held read holds it, second
// among the issue's blocks of its fragment, with its line, while the statement's Indent, still
// out, stays drawn under the second statement, where its answer draws it no second time.
test("a refusal of one node's move leaves another node's pending move drawn", async () => {
  const HEADING = "<tree/heading>";
  const no = Promise.withResolvers<void>();
  const out = Promise.withResolvers<void>();
  answerPatches(
    { ...refused.INVALID_POINTER, gate: no.promise },
    { ...moved.indent, gate: out.promise }
  );
  const { client, writes } = mount();
  const ownBlocks = (read: TreeAnswer | undefined) =>
    childIdsIn(read, KEY).filter((id) => id.startsWith("<tree/"));
  const held = ownBlocks(converted);
  const headingFirst = [HEADING, ...held.filter((id) => id !== HEADING)];
  expect(held.indexOf(HEADING), "the heading is no second block").toBe(1);
  let up: Promise<MoveOutcome> | undefined;
  let indent: Promise<MoveOutcome> | undefined;
  act(() => {
    up = writes().move(HEADING, "move_up");
    indent = writes().move(STATEMENT, "indent");
  });
  expect(ownBlocks(drawnRead(client, KEY)), "Move up was not drawn at its press").toEqual(
    headingFirst
  );
  expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(INDENTED);
  await act(async () => {
    no.resolve();
    expect(await up).toMatchObject({ status: "refused" });
  });
  expect(ownBlocks(drawnRead(client, KEY)), "the refused row is not back").toEqual(held);
  expect(writes().lines.get(HEADING)?.text).toContain(ANSWER_LINES.refused_invalid_pointer);
  expect(drawnPlace(client, STATEMENT), "the refusal took the other move out").toBe(INDENTED);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id).toBe(CRITERION);
  await act(async () => {
    out.resolve();
    expect(await indent).toMatchObject({ status: "taken" });
  });
  expect(drawnPlace(client, STATEMENT)).toBe(INDENTED);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

/** Graph's read as the server holds it once another writer's Indent took the statement under the
 *  second statement: what the read after the fixture's 412 answers, whose If-Match named the
 *  placement_seq the page read before that Indent. */
const indentedByAnother = movedFirstUnder(
  converted,
  STATEMENT,
  STATEMENT_2,
  moved.indent.body.placement_seq
);

// R1: Delete, at the confirm's press, takes the statement's row out of the drawing and the rows of
// its held subtree the delete takes - its lens, with the lens's risk and finding - while its one
// DELETE is out, with the confirm's count and the placement_seq the held read gives the node. The
// comment on the statement, with its block, is a node Dispatch keeps: it stays drawn under the
// criterion, at the statement's place, until the one read of the loaded pages after the answer
// draws it where the server holds it, under the issue. The held read keeps the statement until
// the answer, and the answer draws nothing again.
test("a delete takes the row and its held subtree out of the drawing before its answer", async () => {
  const COMMENT = "<comment-on-statement-3>";
  const taken = [STATEMENT, "<lens>", "<risk>", "<finding>"];
  const kept = ["<statement-1>", STATEMENT_2, COMMENT, "<prose-under-criterion>"];
  const out = Promise.withResolvers<void>();
  const deletes = answerDeletes({ ...takenDelete, gate: out.promise });
  const read = Promise.withResolvers<void>();
  const reads = answerTreeReadsWith(deletedAfter, read.promise);
  const { client, writes } = mount();
  const count = deleted.dry_run.body.count;
  let removed: Promise<DeleteOutcome> | undefined;
  act(() => {
    removed = writes().remove(STATEMENT, count);
  });
  for (const id of taken) {
    expect(idsIn(drawnRead(client, KEY)), `${id} was not taken out at the press`).not.toContain(id);
  }
  expect(
    childIdsIn(drawnRead(client, KEY), CRITERION),
    "the comment does not stand where the statement stood"
  ).toEqual(kept);
  expect(childIdsIn(drawnRead(client, KEY), COMMENT)).toEqual(childIdsIn(converted, COMMENT));
  expect(idsIn(heldRead(client, KEY)), "the held read let the statement go").toContain(STATEMENT);
  await waitFor(() => expect(deletes.calls).toHaveLength(1));
  expect(deletes.calls[0]).toEqual({
    expected: String(count),
    id: STATEMENT,
    ifMatch: '"<seq:statement-3>"',
  });
  await waitInAct(50);
  for (const id of taken) {
    expect(idsIn(drawnRead(client, KEY)), `${id} was drawn again before the answer`).not.toContain(
      id
    );
  }
  expect(reads.cursors, "the delete read the outline before its answer").toEqual([]);
  const places = placesOnEachChange(client, COMMENT);
  await act(async () => {
    out.resolve();
    expect(await removed).toEqual({ status: "taken" });
  });
  expect(places, "the answer drew the comment elsewhere").toEqual([
    placeIn(drawnRead(client, KEY), COMMENT),
  ]);
  expect(childIdsIn(drawnRead(client, KEY), CRITERION)).toEqual(kept);
  expect(drawnRead(client, KEY), "a pending change is still drawn").toBe(heldRead(client, KEY));
  await waitFor(() => expect(reads.cursors).toEqual([null]));
  read.resolve();
  await waitFor(() => expect(nodeIn(drawnRead(client, KEY), COMMENT)?.parent?.id).toBe(KEY));
  expect(idsIn(drawnRead(client, KEY))).not.toContain(STATEMENT);
  expect(drawnRead(client, KEY)).toBe(serverRead(client, KEY));
});

// R2: a 412 takes the move's pending change out of the drawing in the render of its refusal: the
// first render after the answer draws the statement back at its held place, under the criterion,
// with the line that says it moved since the page read it, and no render after it draws the row
// elsewhere or without its line. The one read of the loaded pages the 412 sends is held.
test("a 412 draws the row at its held place in the render of the refusal", async () => {
  const no = Promise.withResolvers<void>();
  const patches = answerPatches({ ...refused.PRECONDITION_FAILED, gate: no.promise });
  const reads = answerTreeReadsWith(indentedByAnother, Promise.withResolvers<void>().promise);
  const { client, writes } = mount();
  const renders = recordRenders(client, STATEMENT);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]).toEqual({
    body: refused.PRECONDITION_FAILED.request.body,
    id: STATEMENT,
    ifMatch: refused.PRECONDITION_FAILED.request.if_match,
  });
  expect(renders.at(-1), "the indent was not drawn at its press").toBe(INDENTED);
  const before = renders.length;
  await act(async () => {
    no.resolve();
    expect(await taken).toMatchObject({ status: "refused" });
  });
  const back = `${HELD_PLACE} | ${ANSWER_LINES.refused_precondition_failed}`;
  expect(renders[before], "the render of the refusal did not draw the row back").toBe(back);
  await waitFor(() => expect(reads.cursors, "the 412 read no page").toEqual([null]));
  await waitInAct(50);
  const since = renders.slice(before);
  expect(since, "a render after the refusal drew the row elsewhere").toEqual(since.map(() => back));
  expect(reads.cursors, "the 412 read the loaded pages more than once").toEqual([null]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

// R2: the one read of the loaded pages after a 412 draws the statement where the server holds it,
// under the second statement, where another writer's Indent took it: the row moves once, from
// its held place, where the refusal drew it with its line, to that place, and no further.
test("after a 412 the row moves once when the tree read answers", async () => {
  const no = Promise.withResolvers<void>();
  answerPatches({ ...refused.PRECONDITION_FAILED, gate: no.promise });
  const read = Promise.withResolvers<void>();
  const reads = answerTreeReadsWith(indentedByAnother, read.promise);
  const { client, writes } = mount();
  const renders = recordRenders(client, STATEMENT);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "indent");
  });
  await act(async () => {
    no.resolve();
    await taken;
  });
  await waitFor(() => expect(reads.cursors).toEqual([null]));
  const line = ANSWER_LINES.refused_precondition_failed;
  const before = renders.length;
  expect(renders.at(-1)).toBe(`${HELD_PLACE} | ${line}`);
  read.resolve();
  await waitFor(() => expect(renders.at(-1)).toBe(`${INDENTED} | ${line}`));
  await waitInAct(50);
  const moves = renders
    .slice(before - 1)
    .filter((each, at, all) => at === 0 || each !== all[at - 1]);
  expect(moves, "the row moved more than once").toEqual([
    `${HELD_PLACE} | ${line}`,
    `${INDENTED} | ${line}`,
  ]);
  expect(reads.cursors, "the read went more than once").toEqual([null]);
  expect(drawnRead(client, KEY)).toBe(serverRead(client, KEY));
});

// R2, and R8 of the node menu's part: a 409 NODE_GONE or a 404 takes the row out of the drawing in
// the render of the refusal, and sends one read of the loaded pages, which draws the tree the
// server holds - no such node in it, here the read after the statement's delete - and no read
// follows it.
test("NODE_GONE and 404 drop the row and read the loaded pages once", async () => {
  for (const [exchange, words] of [
    [refused.NODE_GONE, ANSWER_LINES.refused_node_gone],
    [refused.NOT_FOUND, ANSWER_LINES.refused_not_found],
  ] as const) {
    const code = exchange.body.code;
    const no = Promise.withResolvers<void>();
    const patches = answerPatches({ ...exchange, gate: no.promise });
    const read = Promise.withResolvers<void>();
    const reads = answerTreeReadsWith(deletedAfter, read.promise);
    const { client, view, writes } = mount();
    const renders = recordRenders(client, STATEMENT);
    let taken: Promise<MoveOutcome> | undefined;
    act(() => {
      taken = writes().move(STATEMENT, "indent");
    });
    await waitFor(() => expect(patches.calls, code).toHaveLength(1));
    expect(renders.at(-1), code).toBe(INDENTED);
    const before = renders.length;
    await act(async () => {
      no.resolve();
      expect(await taken, code).toMatchObject({ status: "refused" });
    });
    expect(renders[before], `${code}: the render of the refusal drew the row`).toBe(
      `${NO_PLACE} | ${words}`
    );
    expect(idsIn(heldRead(client, KEY)), code).not.toContain(STATEMENT);
    await waitFor(() => expect(reads.cursors, code).toEqual([null]));
    read.resolve();
    await waitFor(() => expect(drawnRead(client, KEY), code).toBe(serverRead(client, KEY)));
    await waitInAct(50);
    expect(reads.cursors, `${code}: the loaded pages were read more than once`).toEqual([null]);
    expect(
      renders.slice(before).filter((each) => !each.startsWith(NO_PLACE)),
      `${code}: a render drew the row again`
    ).toEqual([]);
    view.unmount();
  }
});

// R2: a refused move takes each later move of its node out of the drawing and sends none: the
// statement's Indent, Outdent and Indent again, pressed with no pause, are drawn one from the
// other, under the second statement at the end; the Indent's refusal draws the row back at its
// held place, and its line says two moves were not sent.
test("a refused move drops the later moves of the node", async () => {
  const no = Promise.withResolvers<void>();
  const patches = answerPatches({ ...refused.INVALID_POINTER, gate: no.promise });
  const { client, writes } = mount();
  let all: Promise<MoveOutcome[]> | undefined;
  act(() => {
    all = Promise.all([
      writes().move(STATEMENT, "indent"),
      writes().move(STATEMENT, "outdent"),
      writes().move(STATEMENT, "indent"),
    ]);
  });
  expect(drawnPlace(client, STATEMENT), "the moves were not drawn at their press").toBe(INDENTED);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  let outcomes: MoveOutcome[] = [];
  await act(async () => {
    no.resolve();
    outcomes = (await all) ?? [];
  });
  expect(outcomes).toMatchObject([
    { status: "refused" },
    { status: "dropped" },
    { status: "dropped" },
  ]);
  expect(drawnPlace(client, STATEMENT), "the row is not back at its held place").toBe(HELD_PLACE);
  expect(drawnRead(client, KEY), "a dropped move is still drawn").toBe(heldRead(client, KEY));
  expect(writes().lines.get(STATEMENT)?.text).toBe(
    `${ANSWER_LINES.refused_invalid_pointer} 2 ${ANSWER_LINES.dropped_moves}`
  );
  await waitInAct(50);
  expect(patches.calls, "a dropped move was sent").toHaveLength(1);
});

// R2: a later delete of the node does not depend on the refused move: it stays queued and drawn,
// the statement's rows out of the drawing before the refusal and after it, and goes once the
// refusal is in, with the placement_seq the held read gives the node, as its own press confirmed.
// The read of the loaded pages after it, for the comment on the statement, answers the tree after
// the delete.
test("a refused move keeps a later delete of the node", async () => {
  answerTreeReadsWith(deletedAfter, Promise.resolve());
  const no = Promise.withResolvers<void>();
  const patches = answerPatches({ ...refused.INVALID_POINTER, gate: no.promise });
  const out = Promise.withResolvers<void>();
  const deletes = answerDeletes({ ...takenDelete, gate: out.promise });
  const { client, writes } = mount();
  const count = deleted.dry_run.body.count;
  let indent: Promise<MoveOutcome> | undefined;
  let removed: Promise<DeleteOutcome> | undefined;
  act(() => {
    indent = writes().move(STATEMENT, "indent");
    removed = writes().remove(STATEMENT, count);
  });
  expect(drawnPlace(client, STATEMENT), "the delete was not drawn at its press").toBe(NO_PLACE);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(deletes.calls, "the delete went before the move's answer").toEqual([]);
  await act(async () => {
    no.resolve();
    expect(await indent).toMatchObject({ status: "refused" });
  });
  expect(drawnPlace(client, STATEMENT), "the refusal drew the deleted row again").toBe(NO_PLACE);
  expect(writes().lines.get(STATEMENT)?.text).toBe(ANSWER_LINES.refused_invalid_pointer);
  await waitFor(() => expect(deletes.calls).toHaveLength(1));
  expect(deletes.calls[0]).toEqual({
    expected: String(count),
    id: STATEMENT,
    ifMatch: '"<seq:statement-3>"',
  });
  await act(async () => {
    out.resolve();
    expect(await removed).toEqual({ status: "taken" });
  });
  expect(drawnPlace(client, STATEMENT)).toBe(NO_PLACE);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});

/** A connection that fails at each attempt: what a write meets that gets no answer. */
const down = new NetworkError(`/api/v1/issues/${KEY}/nodes/x`, new TypeError("Failed to fetch"));

// R2, and R8 of the node menu's part: a PATCH that gets no answer - each attempt fails at the
// connection until the reader stops it once it is late, as the shell's indicator does - is a
// refusal: the row stands back at its held place, with the line that the change was not made, and
// a press on the line makes the change again, drawn at its press, which the server then takes.
test("a move that gets no answer puts the row back and its line makes the change again", async () => {
  const send = spyOn(api, "send").mockRejectedValue(down);
  try {
    await onFakeClock(async () => {
      const { client, writes } = mount();
      let taken: Promise<MoveOutcome> | undefined;
      act(() => {
        taken = writes().move(STATEMENT, "indent");
      });
      expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(INDENTED);
      await stopTheLateWrite(client);
      expect(await taken).toMatchObject({ status: "refused" });
      expect(drawnPlace(client, STATEMENT), "the row is not back at its held place").toBe(
        HELD_PLACE
      );
      expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
      const line = writes().lines.get(STATEMENT);
      expect(line?.text).toContain(ANSWER_LINES.not_made);
      expect(line?.again?.moves, "the line makes no move again").toBe(true);
      send.mockResolvedValue(moved.indent.body as never);
      let again: Promise<MoveOutcome | DeleteOutcome> | undefined;
      act(() => {
        again = line?.again?.act();
      });
      expect(drawnPlace(client, STATEMENT), "the line's press was not drawn").toBe(INDENTED);
      await settle();
      expect(await again).toEqual({ status: "taken" });
      expect(send.mock.calls.at(-1)?.[0]).toMatchObject({
        body: moved.indent.request.body,
        method: "PATCH",
      });
      expect(drawnPlace(client, STATEMENT)).toBe(INDENTED);
      expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
    });
  } finally {
    send.mockRestore();
  }
});

// R2, and R8 of the node menu's part: a DELETE that gets no answer is a refusal too: the
// statement's rows are drawn again, with the line that the change was not made, and a press on
// the line makes the delete again with the count its confirm named, its rows out of the drawing at
// that press.
test("a delete that gets no answer draws its rows again and its line makes the change again", async () => {
  answerTreeReadsWith(converted, Promise.withResolvers<void>().promise);
  const send = spyOn(api, "send").mockRejectedValue(down);
  const count = deleted.dry_run.body.count;
  try {
    await onFakeClock(async () => {
      const { client, writes } = mount();
      let removed: Promise<DeleteOutcome> | undefined;
      act(() => {
        removed = writes().remove(STATEMENT, count);
      });
      expect(drawnPlace(client, STATEMENT), "the delete was not drawn at its press").toBe(NO_PLACE);
      await stopTheLateWrite(client);
      expect(await removed).toMatchObject({ status: "refused" });
      expect(drawnRead(client, KEY), "the rows are not drawn again").toBe(heldRead(client, KEY));
      expect(childIdsIn(drawnRead(client, KEY), STATEMENT)).toEqual(
        childIdsIn(converted, STATEMENT)
      );
      const line = writes().lines.get(STATEMENT);
      expect(line?.text).toContain(ANSWER_LINES.not_made);
      expect(line?.again?.moves, "the line makes a move again").toBe(false);
      send.mockResolvedValue(takenDelete.body as never);
      let again: Promise<MoveOutcome | DeleteOutcome> | undefined;
      act(() => {
        again = line?.again?.act();
      });
      expect(drawnPlace(client, STATEMENT), "the line's press was not drawn").toBe(NO_PLACE);
      await settle();
      expect(await again).toEqual({ status: "taken" });
      expect(send.mock.calls.at(-1)?.[0]).toMatchObject({ method: "DELETE" });
      expect(String(send.mock.calls.at(-1)?.[0]?.path)).toContain(`expected_count=${count}`);
      expect(drawnPlace(client, STATEMENT)).toBe(NO_PLACE);
    });
  } finally {
    send.mockRestore();
  }
});

// R2: a refused delete draws its rows again in the render of its refusal: a 409 PARENT_CONTENDED
// with its line, and a 409 DELETE_COUNT_MOVED with none, its outcome naming the count the delete
// takes now, which the confirm opens with again (`row-edits.tsx`' `DeleteConfirm`). Neither reads
// the tree.
test("a refused delete draws its rows again, and DELETE_COUNT_MOVED opens the confirm with the new count", async () => {
  const reads = answerTreeReads();
  const contended = Promise.withResolvers<void>();
  const counted = Promise.withResolvers<void>();
  const deletes = answerDeletes(
    { ...deleted.refused.PARENT_CONTENDED, gate: contended.promise },
    { ...deleted.refused.DELETE_COUNT_MOVED, gate: counted.promise }
  );
  const { client, writes } = mount();
  const renders = recordRenders(client, STATEMENT);
  const count = deleted.dry_run.body.count;
  let removed: Promise<DeleteOutcome> | undefined;
  act(() => {
    removed = writes().remove(STATEMENT, count);
  });
  expect(renders.at(-1), "the delete was not drawn at its press").toBe(NO_PLACE);
  let before = renders.length;
  await act(async () => {
    contended.resolve();
    expect(await removed).toMatchObject({
      line: { text: ANSWER_LINES.refused_parent_contended },
      status: "refused",
    });
  });
  expect(renders[before], "the render of the refusal did not draw the rows").toBe(
    `${HELD_PLACE} | ${ANSWER_LINES.refused_parent_contended}`
  );
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
  act(() => {
    removed = writes().remove(STATEMENT, count);
  });
  expect(renders.at(-1), "the second delete was not drawn at its press").toBe(NO_PLACE);
  before = renders.length;
  await act(async () => {
    counted.resolve();
    expect(await removed).toEqual({
      count: deleted.refused.DELETE_COUNT_MOVED.body.count,
      status: "count_moved",
    });
  });
  expect(renders[before], "the render of the count's refusal did not draw the rows").toBe(
    HELD_PLACE
  );
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
  expect(childIdsIn(drawnRead(client, KEY), STATEMENT)).toEqual(childIdsIn(converted, STATEMENT));
  expect(deletes.calls.map((each) => each.expected)).toEqual([String(count), String(count)]);
  await waitInAct(50);
  expect(reads.cursors, "a refused delete read the tree").toEqual([]);
});

// ---------------------------------------------------------------------------------------------
// A new row whose placing has not gone (R1): the changes pressed on it are drawn at once, and go
// after its placing, in press order. The new row is the paragraph the fixture's server indexed
// once typed into the issue's own fragment, which its prose read holds (`fixture.prose`), here
// under the read id the tree read gives a block of the issue's own fragment, `<KEY>/tree#<block>`.
// ---------------------------------------------------------------------------------------------

const TYPED = "<typed-prose>";
const TYPED_READ = `${KEY}/tree#${TYPED}`;
const BELOW = "<typed-prose-below>";
const UNDER = "<typed-prose-under>";

/** The prose read once the index has read the room's writes: the fixture's node of the typed
 *  paragraph, and a copy of it for each of the two rows made from it, each under the read id of a
 *  block of the issue's own fragment, its block id and a placement_seq of its own. */
function proseOfThree(): TreeAnswer {
  const read = renamed(fixture.prose.body) as unknown as TreeAnswer;
  const typed = nodeOf(read, TYPED);
  const copy = (blockId: string): TreeAnswerNode => ({
    ...typed,
    block_id: blockId,
    id: `${KEY}/tree#${blockId}`,
    placement_seq: `<seq:${blockId}>` as unknown as number,
  });
  const nodes = (read.nodes ?? []).map((node) => (node.id === TYPED ? copy(TYPED) : node));
  return { ...read, nodes: [...nodes, copy(BELOW), copy(UNDER)] };
}

/** The tree artifact's version the room's writes publish, as the live feed delivers it. */
function treeVersion(): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: 3,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: converted.tree, name: "tree", version: 2 },
    project: "CORE",
    seq: 3,
    type: "artifact.version",
  } as unknown as DispatchEvent;
}

// R1: Indent pressed on a new row before its placing goes draws it under the statement above it
// at once, and New row below and New row under made from it are drawn at once right after it and
// under it - each in the read the node menu's verdicts read - with nothing sent. Once the prose
// read holds the three nodes, the row's placing goes first, then its Indent once the placing is
// taken, and the two rows made from it once both are, each naming the row by its node's read id.
test("a new row's indent, new row below and new row under are drawn at once and go after its placing", async () => {
  const prose = proseOfThree();
  const read = spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) =>
    query.kind?.includes("prose") === true ? prose : converted
  );
  const out = Promise.withResolvers<void>();
  const patches = answerPatches(
    { ...moved.after_gone, gate: out.promise },
    { body: { after: null, parent: STATEMENT, placement_seq: "<seq:typed@3>" }, status: 200 },
    {
      body: { after: TYPED_READ, parent: STATEMENT, placement_seq: `<seq:${BELOW}>@2` },
      status: 200,
    },
    { body: { after: null, parent: TYPED_READ, placement_seq: `<seq:${UNDER}>@2` }, status: 200 }
  );
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, converted);
  const view = renderHook(
    () => ({ rows: useNewRows(KEY), writes: useNodeWrites({ closed: false, key: KEY }) }),
    { wrapper: graphWrapper(client) }
  );
  stops.push(() => {
    view.unmount();
    read.mockRestore();
  });

  const verdictRead = () =>
    heldWithNewRows(drawnRead(client, KEY) ?? converted, view.result.current.rows);
  const verdicts = (node: string) =>
    placementOf({
      closed: false,
      held: verdictRead(),
      node,
      open: openOf(converted),
      placeUnread: false,
      unplaced: true,
      unshown: new Set(),
    });
  const made = (blockId: string, entry: "new_below" | "new_under"): NewRowAsk => {
    const verdict = verdicts(TYPED)[entry];
    if (verdict.kind !== "new") throw new Error(`${entry} is not offered on the new row`);
    return {
      blockId,
      entry,
      from: TYPED,
      parent: CRITERION,
      place: verdict.place,
      under: CRITERION,
    };
  };
  const under = placementOf({
    closed: false,
    held: converted,
    node: CRITERION,
    open: openOf(converted),
    placeUnread: false,
    unplaced: false,
    unshown: new Set(),
  }).new_under;
  if (under.kind !== "new") throw new Error("New row under is not offered on the criterion");
  const row: NewRowAsk = {
    blockId: TYPED,
    entry: "new_under",
    from: CRITERION,
    parent: CRITERION,
    place: under.place,
    under: CRITERION,
  };
  typeNewRowIn(client, row);
  let indented: Promise<MoveOutcome> | undefined;
  act(() => {
    indented = queueNewRowMove(client, KEY, TYPED, {
      closed: false,
      entry: "indent",
      row: "own",
      zoomRoot: undefined,
    });
  });
  expect(nodeIn(verdictRead(), TYPED)?.parent?.id, "the indent was not drawn at once").toBe(
    STATEMENT
  );
  typeNewRowIn(client, made(BELOW, "new_below"));
  typeNewRowIn(client, made(UNDER, "new_under"));
  const drawn = verdictRead();
  expect(nodeIn(drawn, BELOW)?.parent?.id, "New row below was not drawn under the parent").toBe(
    STATEMENT
  );
  const siblings = childIdsIn(drawn, STATEMENT);
  expect(siblings.indexOf(BELOW), "New row below was not drawn right after the row").toBe(
    siblings.indexOf(TYPED) + 1
  );
  expect(childIdsIn(drawn, TYPED), "New row under was not drawn under the row").toEqual([UNDER]);
  await waitInAct(50);
  expect(patches.calls, "a change of a new row went before its prose read").toEqual([]);

  // The page's one live feed hands the version to the readers that listen.
  act(() => tellFeedEvent(client, treeVersion()));
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  await waitInAct(50);
  expect(patches.calls, "a change went before the row's placing was taken").toHaveLength(1);
  await act(async () => {
    out.resolve();
    expect(await indented).toEqual({ status: "taken" });
  });
  await waitFor(() => expect(patches.calls).toHaveLength(4));
  expect(patches.calls.map(({ body, id }) => ({ body, id }))).toEqual([
    { body: row.place.body, id: TYPED_READ },
    { body: { after: null, parent: STATEMENT }, id: TYPED_READ },
    { body: { after: TYPED_READ, parent: STATEMENT }, id: `${KEY}/tree#${BELOW}` },
    { body: { after: null, parent: TYPED_READ }, id: `${KEY}/tree#${UNDER}` },
  ]);
  await waitFor(() => expect(view.result.current.rows, "a placed row stayed").toEqual([]));
  const held = heldRead(client, KEY);
  expect(childIdsIn(held, STATEMENT).slice(-2)).toEqual([TYPED_READ, `${KEY}/tree#${BELOW}`]);
  expect(childIdsIn(held, TYPED_READ)).toEqual([`${KEY}/tree#${UNDER}`]);
});
