import { afterEach, beforeEach, expect, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../../__tests__/network";
import { KEY } from "../decisions-filter/decisions-fixtures";
import { waitInAct } from "../outline-fixtures";
import { ANSWER_LINES } from "../page-words";
import { outlineQuery, type TreeAnswer, type TreeAnswerNode } from "../tree-read/tree-read";
import { fixture, nodeOf, renamed, signedIn } from "./graph-edit-fixtures";
import {
  drawnRead,
  heldRead,
  type MoveOutcome,
  type NodeWrites,
  useNodeWrites,
} from "./node-writes";
import { subscribeChanges } from "./pending-changes";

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
 * - `useNodeWrites(issue).move(node, entry, row?)`, which draws the move at its press.
 */

const converted = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
const moved = fixture.moved;
const refused = fixture.refused;

/** The statement the fixture's own moves move: the third of the criterion. */
const STATEMENT = "<statement-3>";
const CRITERION = "<criterion>";
const STATEMENT_2 = "<statement-2>";

/** One answer of a write, as the route sent it, held until `gate` settles where it has one. */
interface Exchange {
  readonly status: number;
  readonly body: unknown;
  readonly gate?: Promise<void>;
}

/** One `PATCH` as it reached the wire. */
interface Patch {
  readonly id: string;
  readonly ifMatch: string | null;
  readonly body: unknown;
}

/** Answers each `PATCH` of a node of the issue with the next of `answers`, held until its `gate`
 *  settles, and keeps each request as it came. */
function answerPatches(...answers: readonly Exchange[]): { readonly calls: Patch[] } {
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

/** Answers each read of the issue's tree: the first of `pages` where it names no cursor, the page
 *  it names otherwise, once `gate` settles where one is given. Keeps each read's cursor, null
 *  where it names none. */
function answerTreeReads(
  pages: readonly TreeAnswer[] = [converted],
  gate?: Promise<void>
): { readonly cursors: (string | null)[] } {
  const cursors: (string | null)[] = [];
  answerRequests(
    http.get(`/api/v1/issues/${KEY}/tree`, async ({ request }) => {
      const cursor = new URL(request.url).searchParams.get("cursor");
      cursors.push(cursor);
      if (cursor !== null) await gate;
      return Response.json(cursor === null ? pages[0] : pages[1]);
    })
  );
  return { cursors };
}

/** The page's hook under the page's query client and router, with `held` as Graph's read. */
function mount(held: TreeAnswer = converted) {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      QueryClientProvider,
      { client },
      createElement(MemoryRouter, { initialEntries: [`/issues/${KEY}/graph`] }, children)
    );
  const view = renderHook(() => useNodeWrites({ closed: false, key: KEY }), { wrapper });
  return { client, view, writes: (): NodeWrites => view.result.current };
}

/** The node `id` as `read` holds it, where it holds it. */
function nodeIn(read: TreeAnswer | undefined, id: string): TreeAnswerNode | undefined {
  return read?.nodes?.find((node) => node.id === id);
}

/** The read ids of the children of `parent` in `read`, in the read's order. */
function childrenIn(read: TreeAnswer | undefined, parent: string): string[] {
  return (read?.nodes ?? []).flatMap((node) => (node.parent?.id === parent ? [node.id] : []));
}

/** Where `read` draws the node `id`: how many copies of it the read holds, the parent of its first
 *  copy, and that parent's children in the read's order. Strings, never nodes, are compared. */
function placeIn(read: TreeAnswer | undefined, id: string): string {
  const copies = (read?.nodes ?? []).filter((node) => node.id === id).length;
  const parent = nodeIn(read, id)?.parent?.id ?? "-";
  return `${copies}× under ${parent}: ${childrenIn(read, parent).join(", ")}`;
}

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
  const indented = `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`;
  expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(indented);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id, "the held read moved").toBe(
    CRITERION
  );
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual(moved.indent.request.body);
  expect(drawnPlace(client, STATEMENT), "the indent left before its answer").toBe(indented);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(indented);
  expect(drawnRead(client, KEY), "a pending change is still drawn").toBe(heldRead(client, KEY));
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
  const outdented = `1× under ${CRITERION}: <statement-1>, ${STATEMENT_2}, ${STATEMENT}, <prose-under-criterion>`;
  expect(drawnPlace(client, STATEMENT), "the outdent was not drawn at its press").toBe(outdented);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id, "the held read moved").toBe(
    STATEMENT_2
  );
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  expect(patches.calls[1]?.body).toEqual(moved.outdent.request.body);
  expect(drawnPlace(client, STATEMENT), "the outdent left before its answer").toBe(outdented);
  await act(async () => {
    out.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(outdented);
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
  const held = `1× under ${CRITERION}: <statement-1>, ${STATEMENT_2}, ${STATEMENT}, <prose-under-criterion>`;
  const movedUp = `1× under ${CRITERION}: <statement-1>, ${STATEMENT}, ${STATEMENT_2}, <prose-under-criterion>`;
  expect(drawnPlace(client, STATEMENT)).toBe(held);
  let taken: Promise<MoveOutcome> | undefined;
  act(() => {
    taken = writes().move(STATEMENT, "move_up");
  });
  expect(drawnPlace(client, STATEMENT), "Move up was not drawn at its press").toBe(movedUp);
  await waitFor(() => expect(patches.calls).toHaveLength(1));
  expect(patches.calls[0]?.body).toEqual(moved.move_up.request.body);
  expect(placeIn(heldRead(client, KEY), STATEMENT), "the held read moved").toBe(held);
  await act(async () => {
    up.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(movedUp);
  act(() => {
    taken = writes().move(STATEMENT, "move_down");
  });
  expect(drawnPlace(client, STATEMENT), "Move down was not drawn at its press").toBe(held);
  await waitFor(() => expect(patches.calls).toHaveLength(2));
  expect(patches.calls[1]?.body).toEqual(moved.move_down.request.body);
  expect(placeIn(heldRead(client, KEY), STATEMENT), "the held read moved").toBe(movedUp);
  await act(async () => {
    down.resolve();
    await taken;
  });
  expect(drawnPlace(client, STATEMENT)).toBe(held);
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
  const indented = `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`;
  const outdented = `1× under ${CRITERION}: <statement-1>, ${STATEMENT_2}, ${STATEMENT}, <prose-under-criterion>`;
  let both: Promise<MoveOutcome[]> | undefined;
  act(() => {
    const indent = writes().move(STATEMENT, "indent");
    expect(drawnPlace(client, STATEMENT), "Indent was not drawn at its press").toBe(indented);
    const outdent = writes().move(STATEMENT, "outdent");
    both = Promise.all([indent, outdent]);
  });
  expect(drawnPlace(client, STATEMENT), "Outdent was not drawn from where Indent left it").toBe(
    outdented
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
  expect(drawnPlace(client, STATEMENT)).toBe(outdented);
  await act(async () => {
    second.resolve();
    await both;
  });
  expect(places, "a change drew the statement elsewhere").toEqual([
    indented,
    outdented,
    outdented,
    outdented,
  ]);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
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
  const indented = `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`;
  expect(places, "the row was drawn elsewhere, or twice").toEqual([indented, indented]);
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
  expect(childrenIn(held, CRITERION).slice(-2)).toEqual([PROSE, TYPED]);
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
  expect(places).toEqual([
    `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`,
    `1× under ${CRITERION}: <statement-1>, ${STATEMENT}, ${STATEMENT_2}, <prose-under-criterion>`,
  ]);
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
    childrenIn(read, KEY).filter((id) => id.startsWith("<tree/"));
  const held = ownBlocks(converted);
  const headingFirst = [HEADING, ...held.filter((id) => id !== HEADING)];
  expect(held.indexOf(HEADING), "the heading is no second block").toBe(1);
  const indented = `1× under ${STATEMENT_2}: ${STATEMENT}, <check-agent>`;
  let up: Promise<MoveOutcome> | undefined;
  let indent: Promise<MoveOutcome> | undefined;
  act(() => {
    up = writes().move(HEADING, "move_up");
    indent = writes().move(STATEMENT, "indent");
  });
  expect(ownBlocks(drawnRead(client, KEY)), "Move up was not drawn at its press").toEqual(
    headingFirst
  );
  expect(drawnPlace(client, STATEMENT), "the indent was not drawn at its press").toBe(indented);
  await act(async () => {
    no.resolve();
    expect(await up).toMatchObject({ status: "refused" });
  });
  expect(ownBlocks(drawnRead(client, KEY)), "the refused row is not back").toEqual(held);
  expect(writes().lines.get(HEADING)?.text).toContain(ANSWER_LINES.refused_invalid_pointer);
  expect(drawnPlace(client, STATEMENT), "the refusal took the other move out").toBe(indented);
  expect(nodeIn(heldRead(client, KEY), STATEMENT)?.parent?.id).toBe(CRITERION);
  await act(async () => {
    out.resolve();
    expect(await indent).toMatchObject({ status: "taken" });
  });
  expect(drawnPlace(client, STATEMENT)).toBe(indented);
  expect(drawnRead(client, KEY)).toBe(heldRead(client, KEY));
});
