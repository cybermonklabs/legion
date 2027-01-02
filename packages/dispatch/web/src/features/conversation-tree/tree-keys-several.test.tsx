import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { http } from "msw";
import { holdFrames } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import { ApiError, type WriteRequest } from "../../api/client";
import { appKeymap } from "../../hooks/keymap";
import * as nearCards from "../../lib/near-cards";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import type { ConversationNode } from "./conversation-wire";
import { SELECTED_FILL } from "./TreeRow";
import { KEY, READER, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  FIRST,
  gated,
  HELD,
  ISSUE,
  ids,
  isMove,
  moveKeys,
  movesOf,
  moving,
  ONE,
  own,
  SECOND,
  selectRow,
  serverOrder,
  THIRD,
  THREE,
  TWO,
  threeRows,
} from "./tree-move-fixtures";
import {
  noteOf,
  openTree,
  rest,
  type Server,
  stores,
  type Tree,
  withServer,
} from "./tree-row-edit-fixtures";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

const FOUR = "comment/c-four";
const FOURTH = "The fourth row.";

const TAKE_NEXT = "{Shift>}{ArrowDown}{/Shift}";
const TAKE_ABOVE = "{Shift>}{ArrowUp}{/Shift}";

function fourRows(): ConversationNode[] {
  return [...threeRows(), own("c-four", FOURTH)];
}

const taken = (tree: Tree): string[] =>
  ids(tree).filter((id) => tree.row(id).getAttribute("aria-selected") === "true");

const moveRequests = (server: Server) => server.sent.filter(({ request }) => isMove(request));

const parentOf = (server: Server, row: string) => {
  const node = server.nodes.find((each) => `${each.kind}/${each.id}` === row);
  return node?.parent === null || node?.parent?.kind === "issue" ? null : node?.parent?.id;
};

test("Shift+Down takes in the row below and Shift+Up gives it back; each taken row has the ground of the selected row, the focus stays on the first, Escape keeps only the first, and the next Escape leaves the tree", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    expect(
      tree.view.container.querySelector('[role="tree"]')?.getAttribute("aria-multiselectable")
    ).toBe("true");
    await selectRow(tree, ONE);
    await tree.user.keyboard(TAKE_NEXT);
    expect(taken(tree)).toEqual([ONE, TWO]);
    expect(tree.row(TWO).className).toContain(SELECTED_FILL);
    expect(tree.row(THREE).className).not.toContain(SELECTED_FILL);
    expect(document.activeElement).toBe(tree.row(ONE));
    await tree.user.keyboard(TAKE_NEXT);
    expect(taken(tree)).toEqual([ONE, TWO, THREE]);
    await tree.user.keyboard(TAKE_NEXT);
    expect(taken(tree), "the last row stops it").toEqual([ONE, TWO, THREE]);
    await tree.user.keyboard(TAKE_ABOVE);
    expect(taken(tree)).toEqual([ONE, TWO]);
    expect(appKeymap.conflicts()).toEqual([]);
    await tree.user.keyboard("{Escape}");
    expect(taken(tree)).toEqual([ONE]);
    expect(document.activeElement).toBe(tree.row(ONE));
    await tree.user.keyboard("{Escape}");
    expect(
      tree.view.container.querySelector('[role="tree"]')?.contains(document.activeElement)
    ).toBe(false);

    await selectRow(tree, THREE);
    await tree.user.keyboard(TAKE_ABOVE);
    await tree.user.keyboard(TAKE_ABOVE);
    expect(taken(tree), "from the last row Shift+Up takes in the rows above").toEqual([
      ONE,
      TWO,
      THREE,
    ]);
    await tree.user.keyboard("{ArrowUp}");
    expect(taken(tree), "a plain arrow selects one row again").toEqual([TWO]);
    expect(server.sent).toEqual([]);
  }));

test("Enter opens a new row beside the selected post; Escape in it puts the empty row away and gives the post back, and an Escape before the next frame leaves the tree, where the focus stays after that frame", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    const list = tree.view.container.querySelector('[role="tree"]');
    await selectRow(tree, THREE);
    await tree.user.keyboard("{Enter}");
    await waitFor(() =>
      expect(document.activeElement?.getAttribute("aria-label")).toBe(TREE_WORDS.fieldLabel)
    );
    const frames = holdFrames();
    await tree.user.keyboard("{Escape}");
    expect(document.activeElement).toBe(tree.row(THREE));
    await tree.user.keyboard("{Escape}");
    expect(list?.contains(document.activeElement)).toBe(false);
    await frames();
    expect(list?.contains(document.activeElement), "the frame takes no focus back").toBe(false);
    expect(server.sent).toEqual([]);
  }));

test(`${HELD}+Shift+Down on two taken rows moves both below the row after them in the frame of the key and in one write; they stay taken, and one Undo brings both back in one write`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([THREE, ONE, TWO]);
    expect(taken(tree)).toEqual([ONE, TWO]);
    expect(document.activeElement).toBe(tree.row(ONE));
    await waitFor(() => expect(serverOrder(server)).toEqual([THREE, ONE, TWO]));
    expect(moveRequests(server)).toHaveLength(1);
    expect(movesOf(server)).toMatchObject([
      { after: `dispatch://${KEY}/${THREE}`, node: `dispatch://${KEY}/${ONE}`, under: ISSUE },
      { after: `dispatch://${KEY}/${ONE}`, node: `dispatch://${KEY}/${TWO}`, under: ISSUE },
    ]);
    await rest(50);

    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, TWO, THREE]));
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO, THREE]));
    expect(moveRequests(server)).toHaveLength(2);
    expect(movesOf(server).slice(2)).toMatchObject([
      { after: ISSUE, node: `dispatch://${KEY}/${ONE}`, under: ISSUE },
      { after: `dispatch://${KEY}/${ONE}`, node: `dispatch://${KEY}/${TWO}`, under: ISSUE },
    ]);
  }));

test("Tab on two taken rows puts both last under the row above them in one write, and Shift+Tab puts both back out after it", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, TWO);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard("{Tab}");
    await waitFor(() =>
      expect([TWO, THREE].map((row) => parentOf(server, row))).toEqual(["c-one", "c-one"])
    );
    expect(moveRequests(server)).toHaveLength(1);
    expect(serverOrder(server)).toEqual([ONE, TWO, THREE]);
    await rest(50);
    expect(taken(tree)).toEqual([TWO, THREE]);

    await tree.user.keyboard("{Shift>}{Tab}{/Shift}");
    await waitFor(() =>
      expect([TWO, THREE].map((row) => parentOf(server, row))).toEqual([null, null])
    );
    expect(moveRequests(server)).toHaveLength(2);
    expect(serverOrder(server)).toEqual([ONE, TWO, THREE]);
  }));

test("a block moved before the answer to an earlier move of one of its rows is drawn in the block's order at once, and lands so", () =>
  withServer(async (server) => {
    server.nodes = fourRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, TWO);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([ONE, THREE, TWO, FOUR]);
    await selectRow(tree, THREE);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([ONE, FOUR, THREE, TWO]);
    await server_.land();
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, FOUR, THREE, TWO]));
    await rest(100);
    expect(ids(tree)).toEqual([ONE, FOUR, THREE, TWO]);
  }));

test("if one of the taken rows may not take the act, none does: nothing moves, nothing is sent, and no row says a word", () =>
  withServer(async (server) => {
    server.nodes = [
      own("c-one", FIRST),
      own("c-two", SECOND),
      treeNode({
        author: [{ ...READER, id: "second-reader" }],
        id: "c-three",
        kind: "comment",
        revision: "1",
        text: THIRD,
        words_revision: "1",
      }),
    ];
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, TWO);
    await tree.user.keyboard(TAKE_NEXT);
    for (const keys of ["{Tab}", moveKeys("up"), "{Delete}", "{Backspace}"]) {
      await tree.user.keyboard(keys);
    }
    await selectRow(tree, ONE);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard(moveKeys("up"));
    await tree.user.keyboard("{Shift>}{Tab}{/Shift}");
    await rest(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(server.sent).toEqual([]);
    expect([ONE, TWO, THREE].map((row) => noteOf(tree.row(row)))).toEqual(["", "", ""]);
  }));

function posting(server: Server, refused: ReadonlySet<string>): void {
  answerRequests(
    http.get("/api/v1/comments/:id", ({ params }) => {
      const node = server.nodes.find((each) => each.kind === "comment" && each.id === params.id);
      return node === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json({
            comment: { body: node.text, id: node.id, mentions: [] },
            replaced_session: null,
            replies: [],
          });
    })
  );
  let made = 0;
  server.reply = async (given, request: WriteRequest) => {
    const gone = /^\/api\/v2\/comments\/([^/]+)$/u.exec(request.path)?.[1];
    if (request.method === "DELETE" && gone !== undefined) {
      if (refused.has(gone)) {
        throw new ApiError(403, { code: "NOT_AUTHOR", error: "Only its author may delete it." });
      }
      given.nodes = given.nodes.filter((node) => node.id !== gone);
      return {};
    }
    if (request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`) {
      const { after, body } = request.body as { readonly after?: string; readonly body: string };
      made += 1;
      const node = own(`c-again-${made}`, body);
      const at = given.nodes.findIndex((each) => `dispatch://${KEY}/comment/${each.id}` === after);
      given.nodes = [...given.nodes.slice(0, at + 1), node, ...given.nodes.slice(at + 1)];
      return { id: node.id, words_revision: "1" };
    }
    return stores(given, request);
  };
}

const deletes = (server: Server) =>
  server.sent
    .filter(({ request }) => request.method === "DELETE")
    .map(({ request }) => request.path);

test("Delete on three taken posts sends one delete for each; the one the server refuses stays at its place with the refusal under its words, the others stay deleted, and one Undo brings back both that were deleted", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    posting(server, new Set(["c-two"]));
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard("{Delete}");
    await waitFor(() =>
      expect(deletes(server).sort()).toEqual([
        "/api/v2/comments/c-one",
        "/api/v2/comments/c-three",
        "/api/v2/comments/c-two",
      ])
    );
    await waitFor(() => expect(noteOf(tree.row(TWO))).toContain("Only its author may delete it."));
    await waitFor(() => expect(server.nodes.map((node) => node.text)).toEqual([SECOND]));
    expect(ids(tree)).toContain(TWO);
    await rest(100);

    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(server.nodes.map((node) => node.text)).toEqual([FIRST, SECOND, THIRD])
    );
    await rest(100);
    await tree.user.keyboard("{Control>}z{/Control}");
    await rest(100);
    expect(
      server.nodes.map((node) => node.text),
      "one Undo took back the whole Delete"
    ).toEqual([FIRST, SECOND, THIRD]);
  }));

type Held = ReturnType<typeof Promise.withResolvers<void>>;

function holdDeleteOf(server: Server, id: string): Held {
  const held = Promise.withResolvers<void>();
  const reply = server.reply;
  server.reply = async (given, request) => {
    if (request.method === "DELETE" && request.path === `/api/v2/comments/${id}`) {
      await held.promise;
    }
    return reply(given, request);
  };
  return held;
}

async function deleteTwoHoldingTheSecond(server: Server): Promise<{
  readonly held: Held;
  readonly tree: Tree;
}> {
  server.nodes = threeRows();
  posting(server, new Set());
  const held = holdDeleteOf(server, "c-two");
  const tree = await openTree(READER.id, undefined, ONE);
  await selectRow(tree, ONE);
  await tree.user.keyboard(TAKE_NEXT);
  await tree.user.keyboard("{Delete}");
  await waitFor(() =>
    expect(deletes(server).sort()).toEqual(["/api/v2/comments/c-one", "/api/v2/comments/c-two"])
  );
  await waitFor(() => expect(server.nodes.map((node) => node.text)).toEqual([SECOND, THIRD]));
  await waitFor(() => expect(ids(tree)).not.toContain(ONE));
  act(() => tree.row(THREE).focus());
  await tree.user.keyboard("{Control>}z{/Control}");
  await rest(100);
  return { held, tree };
}

const remade = (server: Server) =>
  server.sent.filter(
    ({ request }) => request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`
  );

test("one Undo pressed while one delete of two taken posts is still out waits for it, then brings back both posts", () =>
  withServer(async (server) => {
    const { held } = await deleteTwoHoldingTheSecond(server);
    expect(remade(server), "the Undo went before the group's last delete was answered").toEqual([]);
    held.resolve();
    await waitFor(() => expect(remade(server)).toHaveLength(2), { timeout: 3000 });
    await waitFor(() =>
      expect(server.nodes.map((node) => node.text)).toEqual([FIRST, SECOND, THIRD])
    );
  }));

test("one Undo pressed while one delete of two taken posts is still out, which the server then refuses, brings back the deleted post alone; the refused one keeps its words and says why", () =>
  withServer(async (server) => {
    const { held, tree } = await deleteTwoHoldingTheSecond(server);
    held.reject(new ApiError(403, { code: "NOT_AUTHOR", error: "Only its author may delete it." }));
    await waitFor(() => expect(noteOf(tree.row(TWO))).toContain("Only its author may delete it."));
    await waitFor(() =>
      expect(server.nodes.map((node) => node.text)).toEqual([FIRST, SECOND, THIRD])
    );
    await rest(300);
    expect(remade(server)).toHaveLength(1);
    expect(server.nodes.map((node) => node.text)).toEqual([FIRST, SECOND, THIRD]);
    expect(tree.row(TWO).textContent).toContain(SECOND);
  }));

test("Delete on two taken requirements sends both in one write, and one Undo restores both in one write", () =>
  withServer(async (server) => {
    const question = treeNode({
      author: [READER],
      child_count: 2,
      id: "a-q",
      kind: "ask",
      text: "Which reader holds the lease?",
      words_revision: "1",
    });
    const rule = (id: string, text: string) =>
      treeNode(
        { author: [READER], id, kind: "requirement", revision: "1", state: "proposed", text },
        question
      );
    server.nodes = [
      question,
      rule("r-one", "The first reader holds it."),
      rule("r-two", "A second reader waits."),
    ];
    const tree = await openTree(READER.id, undefined, "ask/a-q");
    await selectRow(tree, "requirement/r-one");
    await tree.user.keyboard(TAKE_NEXT);
    await tree.user.keyboard("{Delete}");
    await waitFor(() =>
      expect(
        server.nodes.filter((node) => node.state === "rejected").map((node) => node.id)
      ).toEqual(["r-one", "r-two"])
    );
    expect(server.sent).toHaveLength(1);
    await rest(100);
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(
        server.nodes.filter((node) => node.state === "proposed").map((node) => node.id)
      ).toEqual(["r-one", "r-two"])
    );
    expect(server.sent).toHaveLength(2);
  }));

async function drawnAgain(press: () => Promise<void>): Promise<string[]> {
  const spy = spyOn(nearCards, "useCardNear");
  try {
    await press();
    await rest(20);
    return spy.mock.calls.map((call) => String(call[1]));
  } finally {
    spy.mockRestore();
  }
}

const manyRows = (count: number): ConversationNode[] =>
  Array.from({ length: count }, (_, at) =>
    own(`c-${String(at).padStart(3, "0")}`, `Row ${at} of the long tree.`)
  );

for (const count of [17, 600]) {
  test(`at ${count} rows, Shift+Down and Escape draw again only the row they take in or give back`, () =>
    withServer(async (server) => {
      server.nodes = manyRows(count);
      server.reply = moving();
      const tree = await openTree(READER.id, undefined, "comment/c-000");
      await selectRow(tree, "comment/c-000");
      const started = performance.now();
      const takenIn = await drawnAgain(() => tree.user.keyboard(TAKE_NEXT));
      const tookMs = performance.now() - started;
      expect(taken(tree)).toEqual(["comment/c-000", "comment/c-001"]);
      expect(takenIn).toEqual(["comment/c-001"]);
      const givenBack = await drawnAgain(() => tree.user.keyboard("{Escape}"));
      expect(givenBack).toEqual(["comment/c-001"]);
      console.info(`several-rows press at ${count} rows: ${tookMs.toFixed(1)} ms`);
    }));
}
