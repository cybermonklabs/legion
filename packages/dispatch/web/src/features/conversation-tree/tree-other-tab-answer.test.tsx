import { afterEach, beforeAll, expect, test } from "bun:test";
import { act } from "@testing-library/react";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../../writes.generated";
import { keptLinesEntry } from "./kept-lines";
import { KEY, READER } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import {
  changed,
  editRow,
  openTree,
  POST,
  R1,
  rest,
  rowOf,
  textOf,
  withServer,
} from "./tree-row-edit-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  resetTreeLineStores();
});

type Served = Parameters<Parameters<typeof withServer>[0]>[0];
type Opened = Awaited<ReturnType<typeof openTree>>;

const THEIRS = "Words of the other tab.";
const ANSWERED = `${keptLinesEntry(READER.id, KEY)}:answered`;

const otherTabSaves = (server: Served, id: string) => {
  changed(server, id, THEIRS);
  const node = server.nodes.find((each) => rowOf(each) === id);
  const revision = node?.words_revision ?? node?.revision;
  window.localStorage.setItem(ANSWERED, JSON.stringify([[id, { revision, text: THEIRS }]]));
};
const hear = async () => {
  act(() => {
    window.dispatchEvent(new StorageEvent("storage", { key: ANSWERED }));
  });
  await rest(100);
};
const edit = async (tree: Opened, id: string, words: string) => {
  await editRow(tree, id);
  await tree.user.paste(words);
  await tree.user.keyboard("{Escape}");
  await rest(180);
};
const undo = async (tree: Opened, id: string) => {
  act(() => tree.row(id).focus());
  await tree.user.keyboard("{Control>}z{/Control}");
  await rest(180);
};

for (const id of [POST, R1]) {
  test(`Ctrl+Z after another tab saved ${id} does not write the words from before over that save`, () =>
    withServer(async (server) => {
      const tree = await openTree();
      await edit(tree, id, " Mine.");
      otherTabSaves(server, id);
      await hear();
      await undo(tree, id);
      expect(textOf(server, id)).toBe(THEIRS);
    }));

  test(`Ctrl+Z after an edit over the words another tab saved in ${id} puts those words back`, () =>
    withServer(async (server) => {
      const tree = await openTree();
      otherTabSaves(server, id);
      await hear();
      await edit(tree, id, " Mine.");
      await undo(tree, id);
      expect(textOf(server, id)).toBe(THEIRS);
    }));
}
