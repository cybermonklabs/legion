import { afterEach, expect, spyOn, test } from "bun:test";
import { useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";

import { jump, onFakeClock, settle } from "../../../__tests__/fake-clock";
import { installFakeLiveSockets } from "../../../__tests__/live-socket-harness";
import { api } from "../../../api/client";
import { useEventFeed } from "../../../api/event-feed";
import { tellFeedEvent } from "../../../api/feed-listeners";
import { liveSocketFor } from "../../../api/live-socket";
import { holdOpenInRoom } from "../../../api/own-writes";
import type { DispatchEvent } from "../../../api/types";
import { issueDetails, KEY } from "../decisions-filter/decisions-fixtures";
import { buildIssueTree, type TreeNode } from "../issue-tree";
import { waitInAct } from "../outline-fixtures";
import { ANSWER_LINES } from "../page-words";
import { outlineQuery, type TreeAnswer } from "../tree-read/tree-read";
import {
  answerPatches,
  childIdsIn,
  fixture,
  graphWrapper,
  nodeOf,
  renamed,
  signedIn,
  typeNewRowIn,
} from "./graph-edit-fixtures";
import {
  drawNewRow,
  dropNewRow,
  heldWithNewRows,
  NEW_ROW_READ_MS,
  type NewRowAsk,
  newRowLine,
  queueNewRowMove,
  subscribeRefusedPlacings,
  typeNewRow,
  useNewRows,
  withPendingChanges,
} from "./new-rows";
import { drawnRead, heldRead, type MoveOutcome, serverRead, useNodeWrites } from "./node-writes";
import { ownPathTo } from "./own-path";
import { addPending, changesOf } from "./pending-changes";
import { openOf, placementOf } from "./placement";

/**
 * A new row's node read with the prose read (this issue's R3, its Design's "A new row's node"),
 * and a new row's placing refused (R2): `graph-edit/new-rows.ts`.
 *
 * Every read and answer a case reads is the server's own, from `__fixtures__/graph-edit.json`: the
 * converted issue's tree read Graph holds, and the prose read (`GET .../tree?kind=prose`) the
 * fixture's server answered once a paragraph was typed into the issue's own fragment
 * (`fixture.prose`), which holds that paragraph's node, `<typed-prose>`, with a rank and a
 * `placement_seq`, under the issue. Each case's new row is that paragraph's: New row under the
 * criterion, whose placing `PATCH` the fixture also captured (`fixture.moved.after_gone`).
 *
 * Each case hands the events of the issue to the page as its one live feed hands each event it
 * reads to the readers that listen (`api/feed-listeners.ts`' `tellFeedEvent`); the last three run
 * the page's own feed (`useEventFeed`) over a socket it opens. The interface this file expects of
 * `new-rows.ts`:
 *
 * - `drawNewRow(client, issue, ask)` and `typeNewRow(client, issue, blockId, words)`: a row is
 *   drawn, then typed in. While a typed row's node holds no rank, each `artifact.version` of the
 *   issue's tree artifact (`TreeAnswer.tree`) the feed hears, whoever wrote it, and each
 *   `artifact.indexed` that names it, sends one prose read:
 *   `api.getIssueTree(key, { kind: ["prose"] })`, a plain request.
 * - the prose read is also sent each `NEW_ROW_READ_MS` of the page's clock from the first
 *   character, for at most 2 minutes, while the last prose read - Graph's held read before one -
 *   names the tree artifact among `owed_documents`.
 * - from a row's first character until no typed row of the issue waits for its node - its placing
 *   sent, the row dropped (`dropNewRow`) or unsent, or past its 2 minutes - the tree artifact is
 *   held open in the page's room (`api/own-writes.ts`' `holdOpenInRoom`), whether or not a row's
 *   editor holds it.
 * - the first prose read that holds the node with a rank and a `placement_seq` sends the placing
 *   `PATCH` under that `placement_seq`, and the taken answer writes the node, as the prose read gave
 *   it, into Graph's held read at the body's place (`heldRead`); Graph's read in the cache is not
 *   changed, and no read of the outline goes.
 * - `queueNewRowMove(client, issue, node, press)` keeps a move pressed on a new row before its
 *   placing went, drawn at once in the read the verdicts read (`heldWithNewRows`), and presses it
 *   on the node's chain after the placing.
 * - a refused placing draws the node where the server keeps it - under the parent the prose read
 *   gives it, last of the issue's own blocks - with the row's line, which counts the moves pressed
 *   on the row that were not sent; a new row made from it sends no placing, and is drawn where the
 *   server keeps its block, with `ANSWER_LINES.saved_not_placed` (`newRowLine`).
 */

const converted = renamed(fixture.tree.converted.person.body) as unknown as TreeAnswer;
const prose = renamed(fixture.prose.body) as unknown as TreeAnswer;

/** The paragraph typed into the issue's own fragment, by the block id the page chose for it, which
 *  the fixture's prose read holds with a rank and a `placement_seq`. */
const TYPED = "<typed-prose>";
const CRITERION = "<criterion>";
const STATEMENT_2 = "<statement-2>";
const STATEMENT_3 = "<statement-3>";

/** The id the outline draws the row of the node of read id `id` by (`tree-nodes.ts`'
 *  `treeIdOfNode`): a block of one of the issue's documents its address inside the issue, its
 *  document's slug and its block id; any other node its own read id. */
function rowIdOf(id: string): string {
  const node = nodeOf(converted, id);
  return node.document === undefined || node.document === null
    ? node.id
    : `${node.document.slug}#b-${node.block_id}`;
}

const STATEMENT_2_ROW = rowIdOf(STATEMENT_2);
const STATEMENT_3_ROW = rowIdOf(STATEMENT_3);

/** The issue's tree artifact, the issue room's own fragment. */
const TREE = converted.tree ?? "";

/** The prose read before the block index has read the room's write: it holds no node of the typed
 *  paragraph, and names the tree artifact among the documents whose index it owes. */
const owing: TreeAnswer = {
  ...prose,
  nodes: (prose.nodes ?? []).filter((node) => node.id !== TYPED),
  owed_documents: [{ artifact_id: TREE, version: 2 }],
};

/** The prose read once the index has read it, owing nothing: the fixture's own. */
const indexed = prose;

/** New row under the criterion, as the node menu makes it on Graph's read: first among the
 *  criterion's own-fragment children, right after its statements. */
function underCriterion(blockId = TYPED): NewRowAsk {
  const verdict = placementOf({
    closed: false,
    held: converted,
    node: CRITERION,
    open: openOf(converted),
    placeUnread: false,
    unplaced: false,
    unshown: new Set(),
  }).new_under;
  if (verdict.kind !== "new") throw new Error("New row under is not offered on the criterion");
  return {
    blockId,
    entry: "new_under",
    from: CRITERION,
    parent: CRITERION,
    place: verdict.place,
    under: CRITERION,
  };
}

/** Each tree read a case's page sent, by what it named: the prose read (`kind=prose`), or a read of
 *  the outline - Graph's, with no kind, view or cursor, or a next page of it. */
interface TreeReads {
  readonly prose: () => number;
  readonly outline: () => number;
}

/** Answers each tree read: the prose read with the next of `proseAnswers` (the last one again once
 *  they run out), and any other with Graph's read as the fixture holds it. Counts each. */
function answerTreeReads(...proseAnswers: readonly TreeAnswer[]): TreeReads {
  const sent = { outline: 0, prose: 0 };
  const left = [...proseAnswers];
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation(async (_key, query = {}) => {
      if (query.kind?.includes("prose") === true) {
        sent.prose += 1;
        return left.length > 1 ? (left.shift() ?? owing) : (left[0] ?? owing);
      }
      sent.outline += 1;
      return converted;
    })
  );
  return { outline: () => sent.outline, prose: () => sent.prose };
}

// What a case put up, ended once it is over: the reads it answered and the page it drew.
const spies: { mockRestore(): void }[] = [];
const ends: (() => void)[] = [];
afterEach(() => {
  for (const end of ends.splice(0)) end();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** The page over a client signed in as alice that holds Graph's read `held` (the fixture's where
 *  none is given): its new rows and its node writes, and Graph's read observed as Graph observes
 *  it; with the page's own event feed (`useEventFeed`) up over a socket it opens, where `feed` says
 *  so. Answers how the page hears an event of the live feed: from that feed's socket, or, with no
 *  feed drawn, as the feed hands each event it reads to the readers that listen (`tellFeedEvent`). */
function drawPage({
  feed = false,
  held = converted,
}: {
  readonly feed?: boolean;
  readonly held?: TreeAnswer;
} = {}) {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, held);
  const usePage = () => {
    useQuery(outlineQuery(KEY, "graph"));
    return { rows: useNewRows(KEY), writes: useNodeWrites({ closed: false, key: KEY }) };
  };
  const useFedPage = () => {
    useEventFeed();
    return usePage();
  };
  const sockets = feed ? installFakeLiveSockets() : undefined;
  const view = renderHook(feed ? useFedPage : usePage, {
    wrapper: graphWrapper(client),
  });
  ends.push(() => view.unmount());
  if (sockets === undefined) {
    const hear = (event: DispatchEvent) => act(() => tellFeedEvent(client, event));
    return { client, hear, view };
  }
  const socket = sockets.latest();
  act(() => socket.open());
  const { sub } = socket.subscribed("events");
  act(() => socket.receive({ replay_complete: true, since: "1", sub, type: "events_start" }));
  ends.push(() => {
    liveSocketFor(client).close();
    sockets.restore();
  });
  const hear = (event: DispatchEvent) =>
    act(() => socket.receive({ event, id: String(event.id), sub, type: "event" }));
  return { client, hear, view };
}

let eventId = 10;

/** An `artifact.version` event of `artifact` by `actor`, as the live feed delivers it. */
function versionOf(artifact: string, actor = "alice"): DispatchEvent {
  eventId += 1;
  return {
    actor: { id: actor, kind: "user" },
    created_at: "2026-01-01T00:00:00Z",
    id: eventId,
    issue_key: KEY,
    notify: true,
    payload: { artifact_id: artifact, name: "tree", version: 2 },
    project: "CORE",
    seq: eventId,
    type: "artifact.version",
  } as unknown as DispatchEvent;
}

/** An `artifact.indexed` event that names `artifacts`, as the live feed delivers it. */
function indexedOf(artifacts: readonly string[]): DispatchEvent {
  eventId += 1;
  return {
    actor: { id: "dispatch", kind: "system" },
    created_at: "2026-01-01T00:00:00Z",
    id: eventId,
    issue_key: KEY,
    notify: false,
    payload: { artifact_ids: artifacts },
    project: "CORE",
    seq: eventId,
    type: "artifact.indexed",
  } as unknown as DispatchEvent;
}

// R3: a typed row's node is read with the prose read, sent on the version the room's write
// publishes for the tree artifact, and with no read of Graph's outline and no next page. That read
// holds the node with a rank and a placement_seq, which sends the one placing PATCH under that
// placement_seq; its taken answer writes the node, as the prose read gave it, into Graph's held
// read at the body's place - first among the criterion's own-fragment children, though the answer
// names a gone block as `after` - and the row leaves the store. Graph's read in the cache is not
// changed, and the outline is read neither before nor after the answer.
test("a new row's node is read with the prose read and no outline page", async () => {
  const reads = answerTreeReads(indexed);
  const placed = fixture.moved.after_gone;
  const patches = answerPatches(placed).calls;
  const { client, hear, view } = drawPage();
  const ask = underCriterion();
  expect(ask.place.body, "the fixture's placing went with another body").toEqual(
    placed.request.body
  );
  typeNewRowIn(client, ask);
  await waitInAct(50);
  expect(reads.prose(), "the first character sent a prose read").toBe(0);
  hear(versionOf(TREE));
  await waitFor(() => expect(patches).toHaveLength(1));
  expect(reads.prose(), "the version sent other than one prose read").toBe(1);
  const written = (indexed.nodes ?? []).find((node) => node.id === TYPED);
  expect(patches[0]).toEqual({
    body: ask.place.body,
    id: TYPED,
    ifMatch: `"${String(written?.placement_seq)}"`,
  });
  await waitFor(() => expect(view.result.current.rows, "the placed row stayed").toEqual([]));
  const held = heldRead(client, KEY);
  expect(childIdsIn(held, CRITERION), "the node stands elsewhere under the criterion").toEqual([
    "<statement-1>",
    "<statement-2>",
    "<statement-3>",
    TYPED,
    "<prose-under-criterion>",
  ]);
  expect<unknown>(held?.nodes?.find((node) => node.id === TYPED)?.placement_seq).toBe(
    renamed(placed.body).placement_seq
  );
  expect(serverRead(client, KEY), "the placing was written into the cache").toBe(converted);
  await waitInAct(100);
  expect(reads.outline(), "a read of the outline went for the new row").toBe(0);
  expect(reads.prose(), "a prose read went once the node was placed").toBe(1);
});

// R3: the version of the tree artifact sends the prose read whoever wrote it: a settlement's
// version names the latest editor, or another editor, so a version by another actor sends it too.
// A version of another document sends none, and no version reads the outline.
test("a version of the tree document by another actor sends the prose read", async () => {
  const reads = answerTreeReads(owing);
  const { client, hear } = drawPage();
  typeNewRowIn(client, underCriterion());
  hear(versionOf("<spec>", "bob"));
  await waitInAct(50);
  expect(reads.prose(), "a version of another document sent a prose read").toBe(0);
  hear(versionOf(TREE, "bob"));
  await waitFor(() => expect(reads.prose()).toBe(1));
  hear(versionOf(TREE, "<agent>"));
  await waitFor(() => expect(reads.prose(), "each version sends one prose read").toBe(2));
  await waitInAct(50);
  expect(reads.outline(), "a version read the outline for the new row").toBe(0);
});

// R3: while a new row waits, an `artifact.indexed` that names the tree artifact - the block
// index's reconcile tick caught up on it - sends the prose read; one that names other documents
// alone sends none.
test("an artifact.indexed that names the tree document while a new row waits sends the prose read", async () => {
  const reads = answerTreeReads(owing);
  const { client, hear } = drawPage();
  typeNewRowIn(client, underCriterion());
  hear(indexedOf(["<spec>", "<verification>"]));
  await waitInAct(50);
  expect(reads.prose(), "an index of other documents sent a prose read").toBe(0);
  hear(indexedOf(["<spec>", TREE]));
  await waitFor(() => expect(reads.prose()).toBe(1));
  await waitInAct(50);
  expect(reads.outline(), "an index read the outline for the new row").toBe(0);
});

// R3: each 30 s of the page's clock from the first character, the prose read goes while the read
// the page holds owes the tree artifact's index: none at 30 s, where Graph's read owes nothing and
// no prose read has answered; then, the version's prose read owing it, one at 60 s and one at 90
// s; none at the 2 minutes or past them.
test("the 30 s tick sends the prose read while the read owes the tree document's index and stops after 2 minutes", async () => {
  await onFakeClock(async () => {
    const reads = answerTreeReads(owing);
    const { client, hear, view } = drawPage();
    typeNewRowIn(client, underCriterion());
    await settle();
    await jump(NEW_ROW_READ_MS);
    expect(reads.prose(), "a tick read for a read that owes nothing").toBe(0);
    hear(versionOf(TREE));
    await settle();
    expect(reads.prose(), "the version sent no prose read").toBe(1);
    for (const [period, count] of [
      [2, 2],
      [3, 3],
    ] as const) {
      await jump(NEW_ROW_READ_MS);
      expect(reads.prose(), `the read of the period ending at ${period * 30} s`).toBe(count);
    }
    for (const period of [4, 5, 6]) {
      await jump(NEW_ROW_READ_MS);
      expect(reads.prose(), `a read in the period ending at ${period * 30} s`).toBe(3);
    }
    expect(view.result.current.rows[0]?.stage, "the row was not waited out").toBe("waited");
    expect(reads.outline(), "a tick read the outline").toBe(0);
  });
});

// R2: Move down pressed on the new row before its placing goes is drawn at once - after the
// paragraph under the criterion, in the read the verdicts read - and a new row made below it waits
// for its placing. The placing is refused: the node is drawn where the server keeps it, under the
// issue after the issue's own blocks, with the refusal's line, which counts the Move down it did
// not send; the new row made below it sends no placing, and is drawn where the server keeps its
// block, with the line that says so. Nothing reads the outline.
test("a refused placing draws the new row where the server keeps it and takes out the changes pressed on it after the placing", async () => {
  const reads = answerTreeReads(indexed);
  const patches = answerPatches(fixture.refused.INVALID_POINTER).calls;
  const { client, hear, view } = drawPage();
  const heard: string[] = [];
  ends.push(
    subscribeRefusedPlacings(client, KEY, (node, blockId) => heard.push(`${node} ${blockId}`))
  );
  const ask = underCriterion();
  typeNewRowIn(client, ask);
  let moved: Promise<MoveOutcome> | undefined;
  act(() => {
    moved = queueNewRowMove(client, KEY, TYPED, {
      closed: false,
      entry: "move_down",
      row: "own",
      zoomRoot: undefined,
    });
  });
  expect(moved, "the Move down was not kept with the new row").toBeDefined();
  const verdictRead = () =>
    heldWithNewRows(drawnRead(client, KEY) ?? converted, view.result.current.rows);
  expect(childIdsIn(verdictRead(), CRITERION).slice(-2), "Move down was not drawn at once").toEqual(
    ["<prose-under-criterion>", TYPED]
  );
  const below = placementOf({
    closed: false,
    held: verdictRead(),
    node: TYPED,
    open: openOf(converted),
    placeUnread: false,
    unplaced: true,
    unshown: new Set(),
  }).new_below;
  if (below.kind !== "new") throw new Error("New row below is not offered on the new row");
  const made: NewRowAsk = {
    blockId: "<typed-prose-2>",
    entry: "new_below",
    from: TYPED,
    parent: CRITERION,
    place: below.place,
    under: CRITERION,
  };
  act(() => {
    drawNewRow(client, KEY, made);
    typeNewRow(client, KEY, made.blockId, "B");
  });
  hear(versionOf(TREE));
  await waitFor(() => expect(patches).toHaveLength(1));
  expect(patches[0]?.body, "the first PATCH was not the placing").toEqual(ask.place.body);
  let outcome: MoveOutcome | undefined;
  await act(async () => {
    outcome = await moved;
  });
  expect(outcome, "the Move down went").toEqual({ status: "dropped" });
  await waitFor(() => expect(view.result.current.writes.lines.get(TYPED)).toBeDefined());
  expect(view.result.current.writes.lines.get(TYPED)?.text).toBe(
    `${ANSWER_LINES.refused_invalid_pointer} 1 ${ANSWER_LINES.dropped_move}`
  );
  expect(heard).toEqual([`${TYPED} ${TYPED}`]);
  const drawn = drawnRead(client, KEY);
  const typedNode = drawn?.nodes?.find((node) => node.id === TYPED);
  expect(typedNode?.parent?.id, "the node stands elsewhere than under the issue").toBe(KEY);
  const underIssue = childIdsIn(drawn, KEY);
  expect(underIssue.indexOf(TYPED), "the node stands elsewhere among the issue's").toBe(
    underIssue.indexOf("<tree/code_block>") + 1
  );
  expect(childIdsIn(drawn, CRITERION), "the node is still drawn under the criterion").not.toContain(
    TYPED
  );
  const rows = view.result.current.rows;
  expect(rows.map((row) => `${row.blockId} ${row.stage}`)).toEqual(["<typed-prose-2> unsent"]);
  expect(newRowLine(rows, "<typed-prose-2>")).toBe(ANSWER_LINES.saved_not_placed);
  expect(rows[0]?.moved?.under, "the new row made below it stands elsewhere").toContain(KEY);
  await waitInAct(100);
  expect(patches, "a PATCH went after the refusal").toHaveLength(1);
  expect(reads.outline(), "the refusal read the outline").toBe(0);
});

// R1 and R3: Tab pressed on a new row before its placing goes after the placing, on the node's
// chain, and reads no page of Graph's read. That read names a next page and holds no node of the
// row, which the prose read gives: the row stands right after the heading under the issue, and Tab
// puts it first under the heading, a place that read shows. The Tab's place is read on the node
// as the taken placing holds it, so once its answer is taken no next page is read for it.
test("a Tab pressed on a new row before its placing reads no next page once taken", async () => {
  const HEADING = "<tree/heading>";
  const paged: TreeAnswer = { ...converted, cursor: "<cursor:next>", remaining: 1 };
  const cursors: string[] = [];
  const never = Promise.withResolvers<TreeAnswer>().promise;
  spies.push(
    spyOn(api, "getIssueTree").mockImplementation((_key, query = {}) => {
      if (query.kind?.includes("prose") === true) return Promise.resolve(indexed);
      if (query.cursor !== undefined) cursors.push(query.cursor);
      return never;
    })
  );
  const below = placementOf({
    closed: false,
    held: paged,
    node: HEADING,
    open: openOf(paged),
    placeUnread: false,
    unplaced: false,
    unshown: new Set(),
  }).new_below;
  if (below.kind !== "new") throw new Error("New row below is not offered on the heading");
  const ask: NewRowAsk = {
    blockId: TYPED,
    entry: "new_below",
    from: HEADING,
    parent: KEY,
    place: below.place,
    under: KEY,
  };
  const indented = { after: null, parent: HEADING };
  const patches = answerPatches(
    { body: { ...ask.place.body, placement_seq: "<seq:typed-prose>@2" }, status: 200 },
    { body: { ...indented, placement_seq: "<seq:typed-prose>@3" }, status: 200 }
  ).calls;
  const { client, hear } = drawPage({ held: paged });
  typeNewRowIn(client, ask);
  let tab: Promise<MoveOutcome> | undefined;
  act(() => {
    tab = queueNewRowMove(client, KEY, TYPED, {
      closed: false,
      entry: "indent",
      row: "own",
      zoomRoot: undefined,
    });
  });
  expect(tab, "Tab was not kept with the new row").toBeDefined();
  hear(versionOf(TREE));
  await waitFor(() => expect(patches).toHaveLength(2));
  expect(patches.map((each) => each.body)).toEqual([ask.place.body, indented]);
  let outcome: MoveOutcome | undefined;
  await act(async () => {
    outcome = await tab;
  });
  expect(outcome).toEqual({ status: "taken" });
  expect(childIdsIn(heldRead(client, KEY), HEADING), "the node stands elsewhere").toEqual([TYPED]);
  await waitInAct(100);
  expect(cursors, "a next page was read for the new row's node").toEqual([]);
});

// R3 and the Design's "Versions of the room": while a new row waits, a version of the tree artifact
// the reader wrote through the room the page holds open - no write key, the signed-in reader as
// its actor with no `act` - sends the prose read, as every version of the tree artifact does, and
// reads no page of the outline. The new row's editor holds the tree artifact open in the room, as
// a row editing a block of a document holds it (`IssuePresetPanels.tsx`' `useOutlineEditing`). The
// page's own event feed (`useEventFeed`) hears the version as the new rows' subscription does.
test("while a new row waits, a version of the tree document written by the reader sends the prose read and no outline page", async () => {
  const reads = answerTreeReads(owing);
  const { client, hear } = drawPage({ feed: true });
  ends.push(holdOpenInRoom(client, KEY, TREE));
  typeNewRowIn(client, underCriterion());
  hear(versionOf(TREE, "alice"));
  await waitFor(() => expect(reads.prose(), "the reader's version sent no prose read").toBe(1));
  await waitInAct(1_500);
  expect(reads.prose(), "the reader's version sent other than one prose read").toBe(1);
  expect(reads.outline(), "the reader's version read the outline").toBe(0);
});

// R3 and the Design's "Versions of the room": the reader types a new row and leaves it with
// Escape, so the row's editor ends and lets its record of the tree artifact go before the room
// settles and the server publishes the version. The new row holds the tree artifact open in the
// room itself from its first character while it waits for its placing, so that version - no write
// key, the signed-in reader as its actor with no `act` - sends the prose read and reads no page of
// the outline.
test("a version of the tree document written by the reader after the new row's editor ends sends the prose read and no outline page", async () => {
  const reads = answerTreeReads(owing);
  const { client, hear } = drawPage({ feed: true });
  const editor = holdOpenInRoom(client, KEY, TREE);
  typeNewRowIn(client, underCriterion());
  editor();
  hear(versionOf(TREE, "alice"));
  await waitFor(() => expect(reads.prose(), "the reader's version sent no prose read").toBe(1));
  await waitInAct(1_500);
  expect(reads.prose(), "the reader's version sent other than one prose read").toBe(1);
  expect(reads.outline(), "the reader's version read the outline").toBe(0);
});

// The hold of the tree artifact ends with the last wait: while one of two typed rows still waits,
// the other dropped and no editor holding the artifact, the reader's version reads no page of the
// outline; once neither waits, the reader's version reads the outline, and sends no prose read.
test("the new rows of an issue hold the tree document open in the room until none of them waits", async () => {
  const reads = answerTreeReads(owing);
  const { client, hear } = drawPage({ feed: true });
  const second = "<typed-prose-2>";
  typeNewRowIn(client, underCriterion());
  typeNewRowIn(client, underCriterion(second));
  act(() => dropNewRow(client, KEY, TYPED));
  hear(versionOf(TREE, "alice"));
  await waitFor(() => expect(reads.prose(), "the reader's version sent no prose read").toBe(1));
  await waitInAct(1_500);
  expect(reads.outline(), "the reader's version read the outline while a row waits").toBe(0);
  act(() => dropNewRow(client, KEY, second));
  hear(versionOf(TREE, "alice"));
  await waitFor(() =>
    expect(reads.outline(), "the reader's version once no row waits read no outline").toBe(1)
  );
  expect(reads.prose(), "a prose read went once no row waits").toBe(1);
});

// Once a new row's placing has gone - its prose read answered and its placing PATCH was sent - no
// row waits for its node anymore, so the tree artifact is no longer held open in the room by the
// new rows: a version of the tree document by the reader, with no row editing it, reads the
// outline again.
test("once a new row's placing has gone, a version of the tree document by the reader reads the outline again", async () => {
  const reads = answerTreeReads(indexed);
  const patches = answerPatches(fixture.moved.after_gone).calls;
  const { client, hear } = drawPage({ feed: true });
  typeNewRowIn(client, underCriterion());
  hear(versionOf(TREE, "alice"));
  await waitFor(() => expect(patches, "the placing PATCH did not go").toHaveLength(1));
  await waitInAct(1_500);
  expect(reads.outline(), "the placing read the outline").toBe(0);
  hear(versionOf(TREE, "alice"));
  await waitFor(() =>
    expect(
      reads.outline(),
      "a version of the tree document after the placing went did not read the outline"
    ).toBe(1)
  );
  expect(reads.prose(), "a prose read went after the placing").toBe(1);
});

/** Each node of the tree under `node`, it included, by its id, its own rows alone: a node drawn
 *  at more than one place is the node of its own placement. */
function nodesById(node: TreeNode, into = new Map<string, TreeNode>()): Map<string, TreeNode> {
  into.set(node.id, node);
  for (const child of node.children) if (!child.transcluded) nodesById(child, into);
  return into;
}

/** The ids of the nodes from the root of `tree` down to the node `id`, it included. */
function above(tree: TreeNode, id: string): string[] {
  return (ownPathTo(tree, id) ?? []).map((each) => each.id);
}

// R1: a move pressed is drawn over the tree the page built from Graph's held read
// (`withPendingChanges`), and no tree is built again: the moved node, with everything under it,
// is the object the build made, and so is every node the move's places are not above. The nodes
// made anew are the issue and the nodes above the place the move left and the place it goes to,
// whose children and counts change - here the third statement's Indent under the second, which
// the menu's own verdict names (`placementOf`).
test("a pending move draws the moved subtree's nodes as the same objects", () => {
  const client = signedIn();
  client.setQueryData(outlineQuery(KEY, "graph").queryKey, converted);
  const root = buildIssueTree({ issue: issueDetails(), tree: converted });
  const verdict = placementOf({
    closed: false,
    held: converted,
    node: STATEMENT_3,
    open: openOf(converted),
    placeUnread: false,
    unplaced: false,
    unshown: new Set(),
  }).indent;
  if (verdict.kind !== "move") throw new Error("Indent is not offered on the third statement");
  addPending(client, KEY, {
    body: verdict.body,
    entry: "indent",
    kind: "place",
    node: STATEMENT_3,
    provisional: false,
  });
  const drawn = withPendingChanges(root, changesOf(client, KEY).pending, drawnRead(client, KEY));
  const moved = ownPathTo(root, STATEMENT_3_ROW);
  const under = ownPathTo(drawn, STATEMENT_3_ROW);
  expect(under?.at(-2)?.id, "the press did not draw the statement under the second statement").toBe(
    STATEMENT_2_ROW
  );
  expect(under?.at(-1), "the moved node was made anew").toBe(moved?.at(-1));
  const before = nodesById(root);
  const after = nodesById(drawn);
  const copied = [...after].flatMap(([id, node]) => (before.get(id) === node ? [] : [id]));
  const paths = new Set([
    ...above(root, STATEMENT_3_ROW).slice(0, -1),
    ...above(root, STATEMENT_2_ROW),
  ]);
  expect(copied.sort(), "these nodes were made anew").toEqual([...paths].sort());
  expect(after.size, "the move dropped or added a node").toBe(before.size);
});
