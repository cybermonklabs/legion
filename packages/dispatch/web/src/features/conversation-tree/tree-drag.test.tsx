import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import { KEY, READER } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  gated,
  ISSUE,
  ids,
  movesOf,
  moving,
  ONE,
  OTHER_READER,
  serverOrder,
  THREE,
  TWO,
  threeRows,
} from "./tree-move-fixtures";
import { leavePage, openTree, type Tree, withServer } from "./tree-row-edit-fixtures";

const ROW_PX = 24;
const BULLET_X = 30;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const real = HTMLElement.prototype.getBoundingClientRect;

afterEach(() => {
  HTMLElement.prototype.getBoundingClientRect = real;
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

function rect(y: number, height: number): DOMRect {
  return {
    bottom: y + height,
    height,
    left: 0,
    right: 600,
    toJSON: () => ({}),
    top: y,
    width: 600,
    x: 0,
    y,
  };
}

function laidOut(tree: Tree): void {
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    if (this.getAttribute("role") === "tree") return rect(0, ROW_PX * ids(tree).length);
    const id = this.getAttribute("data-tree-row");
    if (id === null || this.getAttribute("role") !== "treeitem") return real.call(this);
    return rect(ids(tree).indexOf(id) * ROW_PX, ROW_PX);
  };
}

const middleOf = (tree: Tree, id: string) => ids(tree).indexOf(id) * ROW_PX + ROW_PX / 2;

function bulletOf(tree: Tree, id: string): HTMLElement {
  const bullet = tree.view.container.querySelector<HTMLElement>(`[data-tree-bullet="${id}"]`);
  if (bullet === null) throw new Error(`no bullet on ${id}`);
  return bullet;
}

const dropLine = (tree: Tree) => tree.view.container.querySelector("[data-tree-drop-line]");

async function press(tree: Tree, id: string, keys = "[MouseLeft>]"): Promise<void> {
  await tree.user.pointer({
    coords: { clientX: BULLET_X, clientY: middleOf(tree, id) },
    keys,
    target: bulletOf(tree, id),
  });
}

const moveTo = (tree: Tree, x: number, y: number) =>
  tree.user.pointer({ coords: { clientX: x, clientY: y } });

async function dragTo(tree: Tree, id: string, x: number, y: number): Promise<void> {
  await press(tree, id);
  await moveTo(tree, BULLET_X, middleOf(tree, id) + 2);
  await moveTo(tree, x, y);
  await tree.user.pointer({ keys: "[/MouseLeft]" });
}

test("a mouse drag of the first row's bullet below the last row draws it there in the first paint, sends one move after that row, opens no menu, and the order stands after a reload and for another reader", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    const gate = gated(server);
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await dragTo(tree, ONE, BULLET_X, 3 * ROW_PX - 2);
    expect(ids(tree), "the first paint after the drop").toEqual([TWO, THREE, ONE]);
    expect(screen.queryByRole("menu"), "the click that ends a drag opened the menu").toBeNull();
    expect(dropLine(tree), "the drop line stayed after the drop").toBeNull();
    await gate.land();
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]));
    expect(movesOf(server)).toEqual([
      {
        after: `dispatch://${KEY}/${THREE}`,
        node: `dispatch://${KEY}/${ONE}`,
        op: "move",
        under: ISSUE,
      },
    ]);
    leavePage(tree);
    const again = await openTree(READER.id, undefined, ONE);
    expect(ids(again)).toEqual([TWO, THREE, ONE]);
    leavePage(again);
    const other = await openTree(OTHER_READER, undefined, ONE);
    expect(ids(other)).toEqual([TWO, THREE, ONE]);
  }));

test("a drag to the right of the row above puts the dragged row under it, one step in", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await dragTo(tree, THREE, BULLET_X + 14, 2 * ROW_PX - 4);
    expect(tree.row(THREE).getAttribute("aria-level"), "the first paint after the drop").toBe("2");
    await waitFor(() => expect(movesOf(server)).toHaveLength(1));
    expect(
      movesOf(server)[0],
      "first under the row above: after names the new parent"
    ).toMatchObject({
      after: `dispatch://${KEY}/${TWO}`,
      node: `dispatch://${KEY}/${THREE}`,
      under: `dispatch://${KEY}/${TWO}`,
    });
  }));

test("while a row is dragged a line shows where it would go, and Escape ends the drag: nothing moves, nothing is sent and no menu opens", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await press(tree, ONE);
    await moveTo(tree, BULLET_X, middleOf(tree, ONE) + 2);
    await moveTo(tree, BULLET_X, 3 * ROW_PX - 2);
    expect(dropLine(tree), "no drop line while the row was dragged").not.toBeNull();
    await tree.user.keyboard("{Escape}");
    expect(dropLine(tree), "the drop line stayed after Escape").toBeNull();
    await tree.user.pointer({ keys: "[/MouseLeft]" });
    await Bun.sleep(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
    expect(screen.queryByRole("menu")).toBeNull();
  }));

test("a press on the bullet that does not move opens the row's menu, as before", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await tree.user.click(bulletOf(tree, TWO));
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeNull());
    expect(movesOf(server)).toEqual([]);
  }));

test("a touch drag on a bullet moves nothing", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await press(tree, ONE, "[TouchA>]");
    await moveTo(tree, BULLET_X, 3 * ROW_PX - 2);
    expect(dropLine(tree)).toBeNull();
    await tree.user.pointer({ keys: "[/TouchA]" });
    await Bun.sleep(50);
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    expect(movesOf(server)).toEqual([]);
  }));

test("in a zoomed row a drag left of its branch shows no line and moves nothing, as Shift+Tab does there", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await dragTo(tree, TWO, BULLET_X + 14, ROW_PX - 4);
    await waitFor(() => expect(movesOf(server)).toHaveLength(1));
    await waitFor(() => expect(tree.row(TWO).getAttribute("aria-level")).toBe("2"));
    act(() => tree.row(ONE).focus());
    await tree.user.keyboard(".");
    await waitFor(() => expect(ids(tree)).toEqual([ONE, TWO]));
    await press(tree, TWO);
    await moveTo(tree, BULLET_X, middleOf(tree, TWO) + 2);
    await moveTo(tree, BULLET_X - 14, 2 * ROW_PX - 2);
    expect(dropLine(tree), "a line outside the zoomed row").toBeNull();
    await tree.user.pointer({ keys: "[/MouseLeft]" });
    await Bun.sleep(50);
    expect(ids(tree), "the row left the zoomed row").toEqual([ONE, TWO]);
    expect(movesOf(server)).toHaveLength(1);
  }));

test("a finger lifted while the mouse drags a row ends nothing: the row moves when the mouse button is released", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await press(tree, ONE);
    await moveTo(tree, BULLET_X, middleOf(tree, ONE) + 2);
    await moveTo(tree, BULLET_X, 3 * ROW_PX - 2);
    for (const type of ["pointermove", "pointerup", "pointercancel"]) {
      act(() => {
        window.dispatchEvent(
          new PointerEvent(type, { clientX: 0, clientY: 0, pointerId: 22, pointerType: "touch" })
        );
      });
    }
    expect(dropLine(tree), "the finger ended the drag").not.toBeNull();
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    await tree.user.pointer({ keys: "[/MouseLeft]" });
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]));
    expect(movesOf(server)).toHaveLength(1);
  }));

test("one Undo takes a drop back: the row goes back to its place on the server and in the tree", () =>
  withServer(async (server) => {
    server.nodes = threeRows();
    server.reply = moving();
    const tree = await openTree(READER.id, undefined, ONE);
    laidOut(tree);
    await dragTo(tree, ONE, BULLET_X, 3 * ROW_PX - 2);
    await waitFor(() => expect(serverOrder(server)).toEqual([TWO, THREE, ONE]));
    await tree.user.keyboard("{Control>}z{/Control}");
    expect(ids(tree)).toEqual([ONE, TWO, THREE]);
    await waitFor(() => expect(serverOrder(server)).toEqual([ONE, TWO, THREE]));
  }));
