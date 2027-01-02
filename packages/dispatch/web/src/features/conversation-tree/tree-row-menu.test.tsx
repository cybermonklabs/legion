import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { IssueAskRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { issueAsksQuery } from "../../api/queries";
import { appKeymap } from "../../hooks/keymap";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import { answerRowId } from "./assemble";
import { IDS, KEY, sampleAsks } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  changed,
  editRow,
  fieldOf,
  nodeChanged,
  openTree,
  POST,
  R1,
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

const QUESTION = `ask/${IDS.q1}`;
const ANSWER = answerRowId(QUESTION);
const THEIR_REPLY = `comment/${IDS.reply2}`;
const ANSWER_BLOCK = "b5";

function menuActs(): (string | null)[] {
  return [...document.querySelectorAll("[data-tree-menu] [data-tree-menu-act]")].map((item) =>
    item.getAttribute("data-tree-menu-act")
  );
}

function focusedAct(): string | null | undefined {
  return document.activeElement?.getAttribute("data-tree-menu-act");
}

function said(): string | null | undefined {
  return document.querySelector("[data-tree-copied]")?.textContent;
}

function refusalOf(row: HTMLElement): string | null | undefined {
  return row.querySelector("[data-tree-refusal]")?.textContent;
}

function copyNoteOf(row: HTMLElement): string | null | undefined {
  return row.querySelector("[data-tree-copy-note]")?.textContent;
}

async function focusRow(tree: Tree, id: string): Promise<HTMLElement> {
  const row = tree.row(id);
  act(() => row.focus());
  await waitFor(() => expect(row.getAttribute("aria-selected")).toBe("true"));
  return row;
}

async function openMenu(tree: Tree, id: string): Promise<void> {
  await tree.user.click(within(tree.row(id)).getByRole("button", { name: TREE_WORDS.menu.label }));
  await screen.findByRole("menu");
}

async function copyFrom(tree: Tree, id: string): Promise<void> {
  await openMenu(tree, id);
  await tree.user.click(await screen.findByRole("menuitem", { name: TREE_WORDS.menu.copy }));
  await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
}

async function asksRead(tree: Tree): Promise<void> {
  await waitFor(() => expect(tree.client.getQueryData(issueAsksQuery(KEY).queryKey)).toBeDefined());
}

function withAnswerBlock(asks: readonly IssueAskRow[]): IssueAskRow[] {
  return asks.map((ask) =>
    ask.id === IDS.q1 && ask.answer !== null
      ? { ...ask, answer: { ...ask.answer, id: ANSWER_BLOCK } }
      : ask
  );
}

for (const [name, press] of [
  ["Shift+F10", "{Shift>}{F10}{/Shift}"],
  ["the Menu key", "{ContextMenu}"],
] as const) {
  test(`${name} on a focused row opens the row's menu with the focus on its first item, and Escape gives the row back`, () =>
    withServer(async () => {
      const tree = await openTree();
      const row = await focusRow(tree, R1);
      await tree.user.keyboard(press);
      await screen.findByRole("menu");
      expect(menuActs()[0]).toBe("write");
      await waitFor(() => expect(focusedAct()).toBe("write"));
      expect(within(row).getByRole("button", { name: TREE_WORDS.menu.label })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
      await waitFor(() => expect(document.activeElement).toBe(row));
    }));
}

test("Shift+F10 in a row's open field opens no menu, and the key help names the two keys that open one", () =>
  withServer(async () => {
    const tree = await openTree();
    const field = await editRow(tree, POST);
    await tree.user.keyboard("{Shift>}{F10}{/Shift}");
    await tree.user.keyboard("{ContextMenu}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(field);
    expect(fieldOf(tree.row(POST))).toBe(field);
    const entry = appKeymap
      .describe()
      .find((each) => each.scope === "tree" && each.label === "Open the row's menu");
    expect(entry?.keys).toEqual(["Shift+F10", "ContextMenu"]);
  }));

test("Shift+F10 or the Menu key on a control inside the selected row opens no row menu, and the control keeps the focus", () =>
  withServer(async () => {
    const tree = await openTree();
    const row = await focusRow(tree, R1);
    const button = within(row).getByRole("button", { name: TREE_WORDS.menu.label });
    act(() => button.focus());
    expect(row.getAttribute("aria-selected")).toBe("true");
    await tree.user.keyboard("{Shift>}{F10}{/Shift}");
    await tree.user.keyboard("{ContextMenu}");
    expect(screen.queryByRole("menu")).toBeNull();
    expect(document.activeElement).toBe(button);
  }));

test("Copy reference on an answer copies the reference of the answer's own block, and on its question the question's", () =>
  withServer(async (server) => {
    answerRequests(
      http.get("/api/v1/issues/:key/asks", () =>
        Response.json(withAnswerBlock(sampleAsks(server.nodes)))
      )
    );
    const tree = await openTree();
    await asksRead(tree);
    await copyFrom(tree, ANSWER);
    await waitFor(async () =>
      expect(await navigator.clipboard.readText()).toBe(
        `dispatch://${KEY}/ask/${IDS.q1}#b-${ANSWER_BLOCK}`
      )
    );
    await copyFrom(tree, QUESTION);
    await waitFor(async () =>
      expect(await navigator.clipboard.readText()).toBe(`dispatch://${KEY}/ask/${IDS.q1}`)
    );
  }));

test("an answer whose block the page does not hold offers no Copy reference", () =>
  withServer(async () => {
    const tree = await openTree();
    await asksRead(tree);
    await openMenu(tree, ANSWER);
    expect(menuActs()).toContain("zoom");
    expect(menuActs()).not.toContain("copy");
  }));

test("Copy reference stands after Zoom, so each row's menu opens on the item it opened on before", () =>
  withServer(async () => {
    const tree = await openTree();
    await openMenu(tree, R1);
    expect(menuActs()).toEqual(["write", "edit", "up", "down", "indent", "fold", "zoom", "copy"]);
    await waitFor(() => expect(focusedAct()).toBe("write"));
  }));

test("on a row a reader may only read, the menu opens on Zoom, and Enter zooms into the row and copies nothing", () =>
  withServer(async (server) => {
    server.page = { may_settle: false, may_write: false };
    const tree = await openTree();
    await openMenu(tree, THEIR_REPLY);
    expect(menuActs()).toEqual(["zoom", "copy"]);
    await waitFor(() => expect(focusedAct()).toBe("zoom"));
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(screen.getByText(TREE_WORDS.wholeTree)).toBeTruthy());
    expect(document.querySelectorAll("[data-tree-row]")).toHaveLength(1);
    expect(said()).toBe("");
  }));

test("a copy leaves the row's refusal of a move standing, and says Copied in its own place", () =>
  withServer(async () => {
    const tree = await openTree();
    await focusRow(tree, THEIR_REPLY);
    await tree.user.keyboard("{Tab}");
    await waitFor(() => expect(refusalOf(tree.row(THEIR_REPLY))).toBe(TREE_WORDS.reports.notYours));
    await copyFrom(tree, THEIR_REPLY);
    await waitFor(() => expect(said()).toBe(TREE_WORDS.notes.copied));
    expect(refusalOf(tree.row(THEIR_REPLY))).toBe(TREE_WORDS.reports.notYours);
    expect(copyNoteOf(tree.row(THEIR_REPLY))).toBeUndefined();
  }));

test("a copy the browser refuses says Copy failed in its own place on the row, beside a refusal of an edit, which stays", () =>
  withServer(async (server) => {
    const answer = Promise.withResolvers<unknown>();
    server.reply = () => answer.promise;
    const tree = await openTree();
    const field = await editRow(tree, R1);
    await tree.user.type(field, " Mine.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    changed(server, R1, "Somebody's newer words.");
    answer.reject(nodeChanged(server, R1));
    await waitFor(() => expect(refusalOf(tree.row(R1))).toBe(TREE_WORDS.notes.textChanged));
    const writeText = spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("no"));
    const execCommand = spyOn(document, "execCommand").mockReturnValue(false);
    try {
      await copyFrom(tree, R1);
      await waitFor(() => expect(copyNoteOf(tree.row(R1))).toBe(TREE_WORDS.notes.copyFailed));
      expect(refusalOf(tree.row(R1))).toBe(TREE_WORDS.notes.textChanged);
      expect(said()).toBe(TREE_WORDS.notes.copyFailed);
    } finally {
      writeText.mockRestore();
      execCommand.mockRestore();
    }
    await copyFrom(tree, R1);
    await waitFor(() => expect(said()).toBe(TREE_WORDS.notes.copied));
    expect(copyNoteOf(tree.row(R1))).toBeUndefined();
    expect(refusalOf(tree.row(R1))).toBe(TREE_WORDS.notes.textChanged);
  }));
