import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { onBrowserLocks } from "../../__tests__/browser-locks";
import type { WriteRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import { KEY, READER } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { readLines } from "./tree-lines";
import {
  caretIn,
  drawn,
  FIRST,
  ids,
  isCreate,
  moving,
  ONE,
  own,
  SECOND,
  selectRow,
  THIRD,
  THREE,
  TWO,
  threeRows,
} from "./tree-move-fixtures";
import {
  nodeChanged,
  openTree,
  rest,
  type Server,
  type Tree,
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

const WORDS = "Ship it today.";
const SPLIT = [FIRST, "Ship it", "today."];
const PASTED = "A.\n\nB.";
const WITH_PASTE = [...SPLIT, "A.", "B."];

type Turn = (request: WriteRequest) => Promise<void> | undefined;

const deleted = (request: WriteRequest) =>
  request.method === "DELETE"
    ? /^\/api\/v2\/comments\/([^/?]+)(?:\?.*)?$/u.exec(request.path)?.[1]
    : undefined;

function cutting(turn: Turn): Server["reply"] {
  const others = moving(turn);
  return async (server, request) => {
    const gone = deleted(request);
    if (gone === undefined) return others(server, request);
    const id = decodeURIComponent(gone);
    const named = new URL(request.path, "http://dispatch.test").searchParams.get("words_revision");
    const held = server.nodes.find((node) => node.id === id);
    if (named !== null && held?.words_revision !== named) {
      throw nodeChanged(server, `comment/${id}`);
    }
    server.nodes = server.nodes.filter((node) => node.id !== id);
    return null;
  };
}

const sentKinds = (server: Server) =>
  server.sent.map(({ request }) => {
    if (isCreate(request)) return "create";
    if (request.method === "PATCH" && request.path.startsWith("/api/v1/comments/")) return "edit";
    return deleted(request) === undefined ? "other" : "delete";
  });

const serverWords = (server: Server) => server.nodes.map((node) => node.text);

const taken = (tree: Tree): string[] =>
  ids(tree).filter((id) => tree.row(id).getAttribute("aria-selected") === "true");

async function undo(tree: Tree) {
  act(() => tree.row(TWO).focus());
  await tree.user.keyboard("{Control>}z{/Control}");
}

for (const [when, held] of [
  ["while the server holds the new row's create", true],
  ["once the new row is stored", false],
] as const) {
  test(`rows pasted at the end of the new row of a split ${when}: one Ctrl+Z takes back the paste's rows and both rows of the split stand, the next joins the split again, and a third sends nothing`, () =>
    onBrowserLocks(() =>
      withServer(async (server) => {
        server.nodes = [own("c-one", FIRST), own("c-two", WORDS)];
        const gate = Promise.withResolvers<void>();
        if (!held) gate.resolve();
        server.reply = cutting((request) => (isCreate(request) ? gate.promise : undefined));
        const tree = await openTree(READER.id, undefined, ONE);
        await caretIn(tree, TWO, 7);
        await tree.user.keyboard("{Enter}");
        await waitFor(() =>
          expect(sentKinds(server)).toEqual(held ? ["create"] : ["create", "edit"])
        );
        if (!held) {
          await waitFor(() => expect(serverWords(server)).toEqual(SPLIT), { timeout: 5000 });
        }
        const box = document.activeElement;
        if (!(box instanceof HTMLTextAreaElement)) throw new Error("the new row has no field");
        expect(box.value).toBe("today.");
        act(() => box.setSelectionRange(box.value.length, box.value.length));
        await tree.user.paste(PASTED);
        await waitFor(() => expect(drawn(tree)).toEqual(WITH_PASTE));
        gate.resolve();
        await waitFor(() => expect(serverWords(server)).toEqual(WITH_PASTE), { timeout: 5000 });
        await waitFor(() => expect(drawn(tree)).toEqual(WITH_PASTE));
        await rest(100);
        const sent = server.sent.length;
        expect(sentKinds(server).filter((kind) => kind !== "create")).toEqual(["edit"]);
        expect(sent, "the new row, the shorter words and the two pasted rows").toBe(4);

        await undo(tree);
        await waitFor(() => expect(drawn(tree), "the paste's rows go first").toEqual(SPLIT));
        await waitFor(() => expect(serverWords(server)).toEqual(SPLIT), { timeout: 5000 });
        expect(sentKinds(server).slice(sent)).toEqual(["delete", "delete"]);

        await undo(tree);
        await waitFor(() => expect(drawn(tree)).toEqual([FIRST, WORDS]));
        await waitFor(() => expect(serverWords(server)).toEqual([FIRST, WORDS]), {
          timeout: 5000,
        });
        expect(server.nodes.map((node) => node.id)).toEqual(["c-one", "c-two"]);
        expect(sentKinds(server).slice(sent)).toEqual(["delete", "delete", "edit", "delete"]);

        await undo(tree);
        await rest(50);
        expect(server.sent.length, "the paste and the split were two steps").toBe(sent + 4);
      })
    ));
}

test("a paste while several rows are taken sends nothing, adds or changes no row, and every row stays taken", () =>
  onBrowserLocks(() =>
    withServer(async (server) => {
      server.nodes = threeRows();
      const tree = await openTree(READER.id, undefined, ONE);
      await selectRow(tree, ONE);
      await tree.user.keyboard("{Shift>}{ArrowDown}{/Shift}");
      expect(taken(tree)).toEqual([ONE, TWO]);
      await tree.user.paste(PASTED);
      await rest(50);
      expect(server.sent).toEqual([]);
      expect(serverWords(server)).toEqual([FIRST, SECOND, THIRD]);
      expect(ids(tree)).toEqual([ONE, TWO, THREE]);
      expect(drawn(tree)).toEqual([FIRST, SECOND, THIRD]);
      expect(readLines(READER.id, KEY)).toEqual([]);
      expect(taken(tree)).toEqual([ONE, TWO]);
      expect(document.activeElement).toBe(tree.row(ONE));
    })
  ));
