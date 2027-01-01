import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import { ApiError, NetworkError } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import type { ConversationNode } from "./conversation-wire";
import { answered, KEY, READER, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  caret,
  caretIn,
  drawn,
  FIRST,
  gated,
  HELD,
  ISSUE,
  ids,
  isCreate,
  isMove,
  moveKeys,
  movesOf,
  moving,
  NOT_HELD,
  ONE,
  OTHER_READER,
  SECOND,
  selectRow,
  serverOrder,
  THIRD,
  THREE,
  TWO,
  threeRows,
  watchOrder,
} from "./tree-move-fixtures";
import { leavePage, openTree, rest, withServer } from "./tree-row-edit-fixtures";
import { TREE_WORDS } from "./tree-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

const MOVES = new Set(["up", "down", "indent", "outdent"]);
const menuMoves = () =>
  [...(screen.queryByRole("menu")?.querySelectorAll("[data-tree-menu-act]") ?? [])]
    .map((each) => each.getAttribute("data-tree-menu-act") ?? "")
    .filter((act) => MOVES.has(act));

const menuItem = (act: string) => {
  const item = screen.getByRole("menu").querySelector<HTMLElement>(`[data-tree-menu-act="${act}"]`);
  if (item === null) throw new Error(`the menu has no ${act}`);
  return item;
};

test(`${HELD}+Shift+Down moves the selected row below the row after it in the frame of the key, sends one move after that row, and the order stands after a reload and for another reader`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    expect(document.activeElement).toBe(tree.row(ONE));
    expect(tree.row(ONE).getAttribute("aria-selected")).toBe("true");
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    expect(movesOf(server)).toEqual([
      {
        after: `dispatch://${KEY}/${TWO}`,
        node: `dispatch://${KEY}/${ONE}`,
        op: "move",
        under: ISSUE,
      },
    ]);
    leavePage(tree);

    const again = await openTree(READER.id, undefined, ONE);
    expect(ids(again)).toEqual([TWO, ONE, THREE]);
    leavePage(again);
    const other = await openTree(OTHER_READER, undefined, ONE);
    expect(ids(other)).toEqual([TWO, ONE, THREE]);
  }));

test(`${HELD}+Shift+Up moves the selected row above the row before it; at the first row Up, and at the last row Down, send nothing, move nothing and say nothing`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("up"));
    await selectRow(tree, THREE);
    await tree.user.keyboard(moveKeys("down"));
    await rest(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.reports.standsNowhere);

    await tree.user.keyboard(moveKeys("up"));
    expect(ids(tree)).toEqual([ONE, THREE, TWO]);
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, THREE, TWO]));
    expect(movesOf(server)).toMatchObject([
      { after: `dispatch://${KEY}/${ONE}`, node: `dispatch://${KEY}/${THREE}`, under: ISSUE },
    ]);
  }));

test("two presses before the first move is answered move the row two places: the rows change place once per press and never go back, the second move waits for the answer to the first, and nothing is refused", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([TWO, THREE, ONE]);
    await rest(30);
    expect(movesOf(server), "the second move waits for the answer to the first").toHaveLength(1);
    await server_.land();
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]));
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
      [TWO, THREE, ONE],
    ]);
    expect(movesOf(server).map((op) => op.after)).toEqual([
      `dispatch://${KEY}/${TWO}`,
      `dispatch://${KEY}/${THREE}`,
    ]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.notes.changed);
  }));

const QUESTION = "ask/a-q";
const ANSWER = `${QUESTION}/answer`;
const RULES = ["requirement/r-one", "requirement/r-two", "requirement/r-three"];

/** An answered question of the reader's with three requirements written before its answer: the
 *  answer row stands last under it, and a requirement stands only under an answered question. */
function rulesUnderAQuestion(): ConversationNode[] {
  const question = answered(
    treeNode({
      author: [READER],
      child_count: 3,
      id: "a-q",
      kind: "ask",
      text: "Which reader holds the lease?",
      words_revision: "1",
    }),
    { at: "2026-12-20T11:00:00Z", text: "The first one." }
  );
  const rule = (id: string, text: string) =>
    treeNode({ id, kind: "requirement", revision: "1", state: "proposed", text }, question);
  return [
    question,
    rule("r-one", "The first reader holds it."),
    rule("r-two", "A second reader waits."),
    rule("r-three", "The lease ends with its reader."),
  ];
}

test("a requirement moved twice before the first answer sends the second move with the revision the first answer gave, so the server takes both", () =>
  withServer(async (server) => {
    server.nodes = rulesUnderAQuestion();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const [one, two, three] = RULES as [string, string, string];
    await selectRow(tree, one);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree)).toEqual([QUESTION, two, three, one, ANSWER]);
    await tree.user.keyboard(moveKeys("down"));
    expect(ids(tree), "no row passes the answer").toEqual([QUESTION, two, three, one, ANSWER]);
    await server_.land();
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([QUESTION, two, three, one]));
    expect(movesOf(server).map((op) => op.revision)).toEqual(["1", "2"]);
    await rest(100);
    expect(ids(tree)).toEqual([QUESTION, two, three, one, ANSWER]);
    expect(tree.view.container.textContent).not.toContain(TREE_WORDS.notes.changed);
  }));

test("in the field of a saved row, the key moves the row in the frame of the key, before the server answers, with the same field holding the focus, the words and the selection; the answer and the read after it move nothing", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    const field = await caretIn(tree, TWO, 4, 10);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([SECOND, FIRST, THIRD]);
    expect(document.activeElement).toBe(field);
    expect(caret()).toEqual({ at: 4, row: TWO, to: 10 });
    expect(movesOf(server)).toHaveLength(1);
    await server_.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
    ]);
    expect(document.activeElement).toBe(field);
    expect(caret()).toEqual({ at: 4, row: TWO, to: 10 });
    expect(field.value).toBe(SECOND);
  }));

test("a move the server refuses puts the row back, and its field keeps the words not yet saved, the focus and the selection", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const server_ = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    const field = await caretIn(tree, TWO, SECOND.length);
    await tree.user.keyboard(" More");
    act(() => field.setSelectionRange(2, 6));
    await tree.user.keyboard(moveKeys("up"));
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    await server_.refuse(new ApiError(403, { code: "FORBIDDEN", error: "Not yours." }));
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO, THREE]));
    await rest(50);
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe(`${SECOND} More`);
    expect(caret()).toEqual({ at: 2, row: TWO, to: 6 });
    expect(serverOrder(server)).toEqual([ONE, TWO, THREE]);
  }));

/** Whether the tree took each arrow key the page heard from now on, read once the key has gone
 *  through the whole page. */
function heardArrows(): { readonly taken: boolean[]; readonly stop: () => void } {
  const taken: boolean[] = [];
  const listen = (event: KeyboardEvent) => {
    if (event.key.startsWith("Arrow")) taken.push(event.defaultPrevented);
  };
  window.addEventListener("keydown", listen);
  return { stop: () => window.removeEventListener("keydown", listen), taken };
}

test("in a field, the key is the field's where the row cannot move that way: it is not taken, and nothing moves or is sent; where the row can move, it is taken", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, ONE, 3);
    const heard = heardArrows();
    await tree.user.keyboard(moveKeys("up"));
    await rest(50);
    expect(heard.taken, "Up at the first row is not taken").toEqual([false]);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
    expect(caret()).toEqual({ at: 3, row: ONE, to: 3 });

    await tree.user.keyboard(moveKeys("down"));
    heard.stop();
    expect(heard.taken, "Down at the first row is taken").toEqual([false, true]);
    expect(ids(tree)).toEqual([TWO, ONE, THREE]);
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
  }));

test(`Ctrl+Shift+Arrow, and ${NOT_HELD}+Shift+Arrow, are left to the field and to the page: nothing takes them, moves or is sent`, () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, TWO, 3);
    const heard = heardArrows();
    for (const way of ["up", "down"] as const) {
      await tree.user.keyboard(moveKeys(way, "Control"));
      await tree.user.keyboard(moveKeys(way, NOT_HELD));
    }
    expect(heard.taken).toEqual([false, false, false, false]);
    await selectRow(tree, TWO);
    await tree.user.keyboard(moveKeys("up", "Control"));
    await tree.user.keyboard(moveKeys("down", NOT_HELD));
    heard.stop();
    await rest(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
  }));

test("while a move cannot reach the server the row stays where the key put it and a second press waits; when the network is back both land in order and no row goes back", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    let offline = true;
    const reply = moving();
    server.reply = (given, request) =>
      offline && isMove(request)
        ? Promise.reject(new NetworkError(request.path, new TypeError("Failed to fetch")))
        : reply(given, request);
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    const watch = watchOrder(tree);
    await tree.user.keyboard(moveKeys("down"));
    await tree.user.keyboard(moveKeys("down"));
    await waitFor(() => expect(movesOf(server).length).toBeGreaterThan(0));
    await rest(100);
    expect(ids(tree)).toEqual([TWO, THREE, ONE]);
    expect(new Set(movesOf(server).map((op) => op.after)), "only the first move was tried").toEqual(
      new Set([`dispatch://${KEY}/${TWO}`])
    );
    offline = false;
    act(() => {
      window.dispatchEvent(new Event("online"));
    });
    // The write store tries again no sooner than 1 s after the failed try, on the page's own
    // clock, even when the network is back, so this waits on that clock.
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]), {
      timeout: 10_000,
    });
    await rest(100);
    watch.stop();
    expect(watch.orders).toEqual([
      [ONE, TWO, THREE],
      [TWO, ONE, THREE],
      [TWO, THREE, ONE],
    ]);
  }));

test("one Undo takes a move by the key back: the row goes back to its place on the server and in the tree", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.keyboard(moveKeys("down"));
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, ONE, THREE]));
    await rest(50);
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, TWO, THREE]));
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO, THREE]));
    expect(movesOf(server)).toHaveLength(2);
    expect(movesOf(server)[1]).toMatchObject({
      after: ISSUE,
      node: `dispatch://${KEY}/${ONE}`,
      under: ISSUE,
    });
  }));

test("a new row being written moves up and down past the rows beside it, and past another new row, with its words and caret; it is made where it was left, and stands there after a reload", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, THREE, THIRD.length);
    await tree.user.keyboard("{Enter}One new.{Enter}Two new.");
    expect(drawn(tree)).toEqual([FIRST, SECOND, THIRD, "One new.", "Two new."]);
    const line = caret().row;
    expect(line).not.toBeNull();
    act(() => (document.activeElement as HTMLTextAreaElement).setSelectionRange(1, 3));

    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, THIRD, "Two new.", "One new."]);
    expect(caret()).toEqual({ at: 1, row: line, to: 3 });
    await tree.user.keyboard(moveKeys("up"));
    await tree.user.keyboard(moveKeys("up"));
    expect(drawn(tree)).toEqual([FIRST, "Two new.", SECOND, THIRD, "One new."]);
    expect(caret()).toEqual({ at: 1, row: line, to: 3 });
    await tree.user.keyboard(moveKeys("down"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, "Two new.", THIRD, "One new."]);

    await tree.user.keyboard("{Escape}");
    await waitFor(
      () =>
        expect(server.nodes.map((node) => node.text)).toEqual([
          FIRST,
          SECOND,
          "Two new.",
          THIRD,
          "One new.",
        ]),
      { timeout: 5000 }
    );
    leavePage(tree);
    const again = await openTree(READER.id, undefined, ONE);
    await waitFor(() =>
      expect(drawn(again)).toEqual([FIRST, SECOND, "Two new.", THIRD, "One new."])
    );
  }));

test("a saved row's menu offers Move up and Move down where the row may take them, in the order up, down, indent, outdent, and its Move down moves the row", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await selectRow(tree, ONE);
    await tree.user.click(
      within(tree.row(ONE)).getByRole("button", { name: TREE_WORDS.menu.label })
    );
    await waitFor(() => expect(menuMoves()).toEqual(["down"]));
    await tree.user.keyboard("{Escape}");
    await tree.user.click(
      within(tree.row(TWO)).getByRole("button", { name: TREE_WORDS.menu.label })
    );
    await waitFor(() => expect(menuMoves()).toEqual(["up", "down", "indent"]));
    expect(menuItem("up").textContent).toContain(TREE_WORDS.menu.up);
    await tree.user.click(menuItem("down"));
    expect(ids(tree)).toEqual([ONE, THREE, TWO]);
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, THREE, TWO]));
  }));

test("the bullet of a new row being written opens a menu of its moves; Move up moves it, the field gets the focus back, and the row is not made while the menu is open", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    await caretIn(tree, THREE, THIRD.length);
    await tree.user.keyboard("{Enter}A new row.");
    const line = caret().row;
    if (line === null) throw new Error("Enter opened no new row");
    const field = document.activeElement;
    const bullet = tree.view.container.querySelector<HTMLElement>(
      `[data-tree-bullet="${CSS.escape(line)}"]`
    );
    if (bullet === null) throw new Error("the new row draws no bullet");
    await tree.user.click(bullet);
    await waitFor(() => expect(menuMoves()).toEqual(["up", "indent"]));
    await tree.user.click(menuItem("up"));
    expect(drawn(tree)).toEqual([FIRST, SECOND, "A new row.", THIRD]);
    await waitFor(() => expect(document.activeElement).toBe(field));
    expect(server.sent.filter(({ request }) => isCreate(request))).toEqual([]);
  }));
