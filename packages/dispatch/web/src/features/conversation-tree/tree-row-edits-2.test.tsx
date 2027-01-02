import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import "../../writes.generated";
import { writesOf } from "../writes/useWrites";
import { plainWrite } from "../writes/write-kind";
import { nodeOperationsRequest } from "./conversation-wire";
import {
  keptLinesEntry,
  LINE_SAVES_MS,
  lineSavesAnswered,
  rowLineKey,
  unsentLines,
} from "./kept-lines";
import { IDS, KEY, READER, treeNode } from "./tree-fixtures";
import { forgetTreeLineStores, resetTreeLineStores, treeLineStore } from "./tree-line-store";
import { editRequest, keepLines, readLines, type StoredNode } from "./tree-lines";
import {
  answerOf,
  C1,
  changed,
  EDITS,
  editRow,
  fieldOf,
  keptWrites,
  leavePage,
  nodesWithMyQuestion,
  noteOf,
  openTree,
  opsOf,
  POST,
  R1,
  rest,
  rowOf,
  type Server,
  stores,
  type Tree,
  textOf,
  treeClient,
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

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "requirement"
)) {
  test(`a saved ${kind} whose send was stopped on its way and stored only after the read that followed the loss loses its note when the try two seconds later gets the stored answer under the same key`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const late = Promise.withResolvers<void>();
      const answers = new Map<string, Promise<unknown>>();
      server.reply = (now, request) => {
        const key = server.sent.at(-1)?.key ?? "";
        const held = answers.get(key);
        if (held !== undefined) return held;
        answers.set(
          key,
          late.promise.then(() => stores(now, request))
        );
        return Promise.reject(new SendStoppedError());
      };
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
      await onFakeClock(async () => {
        await userOnFakeClock().type(field, "{Escape}", { skipClick: true });
        await tick(1_000, 50);
        expect(noteOf(tree.row(id)), "the read before the save was stored ended the note").toBe(
          unanswered
        );
        late.resolve();
        await tick(500, 50);
        expect(textOf(server, id)).toBe(`${before} Mine.`);
        expect(noteOf(tree.row(id)), "the note went before the second try").toBe(unanswered);
        await tick(1_000, 50);
        expect(noteOf(tree.row(id))).toBe("");
      });
      expect(server.sent.map((sent) => sent.key)).toEqual([
        server.sent[0]?.key ?? "",
        server.sent[0]?.key ?? "",
      ]);
      expect(tree.row(id).textContent).toContain(`${before} Mine.`);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "requirement" || each.kind === "check"
)) {
  test(`an edit of a saved ${kind} refused because somebody else stored the same words meanwhile loses its note at the read after the refusal, and nothing more is sent`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      changed(server, id, `${before} Mine.`);
      const read = Promise.withResolvers<void>();
      server.reads = read.promise;
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.textChanged));
      read.resolve();
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(""));
      await rest(50);
      expect(server.sent).toHaveLength(1);
      expect(tree.row(id).textContent).toContain(`${before} Mine.`);
    }));
}

test("a requirement saved as new words and emptied back to its old ones while that save is out, whose send is stopped and stored only after the read that followed, ends with the old words on the server and in the row and no note", () =>
  withServer(async (server) => {
    const old = textOf(server, R1);
    const late = Promise.withResolvers<void>();
    const stopped = Promise.withResolvers<void>();
    const answers = new Map<string, Promise<unknown>>();
    server.reply = (now, request) => {
      const key = server.sent.at(-1)?.key ?? "";
      const held = answers.get(key);
      if (held !== undefined) return held;
      if (answers.size > 0) return stores(now, request);
      answers.set(
        key,
        late.promise.then(() => stores(now, request))
      );
      return stopped.promise.then(() => Promise.reject(new SendStoppedError()));
    };
    const tree = await openTree();
    await tree.user.type(await editRow(tree, R1), " New.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    await tree.user.clear(await editRow(tree, R1));
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(fieldOf(tree.row(R1))).toBeNull());
    expect(tree.row(R1).textContent).toContain(old);
    stopped.resolve();
    await rest(100);
    late.resolve();
    await waitFor(() => expect(server.sent).toHaveLength(3), { timeout: 3_000 });
    expect(server.sent[1]?.key, "the stopped save was not tried again under its key").toBe(
      server.sent[0]?.key ?? ""
    );
    expect(opsOf(server.sent[2])).toEqual([
      { node: `dispatch://${R1}`, op: "text", revision: "42", text: old },
    ]);
    await waitFor(() => expect(textOf(server, R1)).toBe(old));
    await rest(50);
    expect(noteOf(tree.row(R1))).toBe("");
    expect(tree.row(R1).textContent).toContain(old);
    expect(tree.row(R1).textContent).not.toContain(" New.");
  }));

test("when the tree opens, the last row with kept words stands open in its own place with its by-line; another row's kept words go out once the read shows it still holds what they were made on, and a row changed since keeps them with the note: they go out once at the revision they were made on, and the server refuses them and keeps the newer words", () =>
  withServer(async (server) => {
    const post = textOf(server, POST);
    const rule = textOf(server, R1);
    const check = textOf(server, C1);
    const negative = server.nodes.find((node) => rowOf(node) === C1)?.attributes.negative_control;
    changed(server, C1, "Somebody's newer words.");
    const plain = await openTree();
    const drawnBefore = drawnRows(plain);
    leavePage(plain);
    resetTreeLineStores();
    keepLines(READER.id, KEY, [
      {
        after: null,
        key: `line:row:${R1}`,
        kind: "requirement",
        parent: null,
        savedText: rule,
        stored: { id: IDS.r1, kind: "requirement", revision: "41" },
        text: `${rule} Kept.`,
      },
      {
        after: null,
        key: `line:row:${C1}`,
        kind: "check",
        negative,
        parent: null,
        savedNegative: negative,
        savedText: check,
        stored: { id: IDS.c1, kind: "check", revision: "44" },
        text: `${check} Kept.`,
      },
      {
        after: null,
        key: `line:row:${POST}`,
        kind: "post",
        parent: null,
        savedText: post,
        stored: { id: IDS.post, kind: "comment" },
        text: `${post} Kept.`,
      },
    ]);
    const tree = await openTree();
    const field = await waitFor(
      () => {
        const found = fieldOf(tree.row(POST));
        if (found === null) throw new Error("the post's kept words are not open in its own row");
        return found;
      },
      { timeout: 500 }
    );
    expect(field.value).toBe(`${post} Kept.`);
    expect(tree.row(POST).querySelector("[data-tree-fields]")).not.toBeNull();
    expect(drawnRows(tree)).toEqual(drawnBefore);
    await waitFor(() => expect(textOf(server, R1)).toBe(`${rule} Kept.`));
    await waitFor(() => expect(noteOf(tree.row(C1))).toBe(TREE_WORDS.notes.textChanged));
    expect(tree.row(C1).textContent).toContain(`${check} Kept.`);
    await rest(50);
    expect(server.sent.map(opsOf)).toEqual([
      [{ node: `dispatch://${R1}`, op: "text", revision: "41", text: `${rule} Kept.` }],
      [{ node: `dispatch://${C1}`, op: "text", revision: "44", text: `${check} Kept.` }],
    ]);
    await expect(answerOf(server, server.sent[1])).rejects.toMatchObject({
      code: "NODE_CHANGED",
      status: 409,
    });
    expect(textOf(server, C1)).toBe("Somebody's newer words.");
    expect(textOf(server, POST)).toBe(post);
  }));

function drawnRows(tree: Tree): string[] {
  return [...tree.view.container.querySelectorAll("[data-tree-row]")].map(
    (each) => each.getAttribute("data-tree-row") ?? ""
  );
}

test("a second tab of the same browser follows an edit of a saved row: it shows the words typed in the first, takes up a change made there, and the words are saved once", () =>
  withServer(async (server) => {
    const before = textOf(server, POST);
    const first = await openTree();
    const field = await editRow(first, POST);
    await first.user.type(field, " Mine.");
    first.view.container.remove();
    forgetTreeLineStores();

    const second = await openTree();
    const shown = await waitFor(
      () => {
        const found = fieldOf(second.row(POST));
        if (found === null) throw new Error("the second tab does not show the words of the first");
        return found;
      },
      { timeout: 500 }
    );
    expect(shown.value).toBe(`${before} Mine.`);
    await second.user.type(shown, " More.");
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) }));
    });
    await waitFor(() => expect(fieldOf(first.row(POST))?.value).toBe(`${before} Mine. More.`));
    act(() => shown.blur());
    await waitFor(() => expect(textOf(server, POST)).toBe(`${before} Mine. More.`));
    await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) }));
    });
    leavePage(first);
    leavePage(second);
    await rest(20);
    expect(server.sent).toHaveLength(1);
  }));

test("a second tab of the same browser draws the words of a requirement saved in the first before its own read of the tree comes back, and opens the row on them", () =>
  withServer(async (server) => {
    const before = textOf(server, R1);
    const first = await openTree();
    const field = await editRow(first, R1);
    await first.user.type(field, " Mine.");
    forgetTreeLineStores();
    const second = await openTree();
    act(() => field.blur());
    await waitFor(() => expect(textOf(server, R1)).toBe(`${before} Mine.`));
    const reads = Promise.withResolvers<void>();
    server.reads = reads.promise;
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER.id, KEY) }));
    });
    leavePage(first);
    await waitFor(() => expect(second.row(R1).textContent).toContain(`${before} Mine.`));
    const again = await editRow(second, R1);
    expect(again.value).toBe(`${before} Mine.`);
    await second.user.type(again, " More.");
    act(() => again.blur());
    await waitFor(() => expect(textOf(server, R1)).toBe(`${before} Mine. More.`));
    expect(noteOf(second.row(R1))).toBe("");
    reads.resolve();
  }));

test("letters typed in a new row under a proposal, while a second tab stores that row, stay in the row: none of them accepts or deletes the proposal", () =>
  withServer(async (server) => {
    const lost = () => Promise.reject(new SendStoppedError());
    server.reply = lost;
    const tree = await openTree();
    act(() => tree.row(C1).focus());
    await waitFor(() => expect(tree.row(C1).getAttribute("aria-selected")).toBe("true"));
    await tree.user.keyboard("{Enter}");
    const newRow = () =>
      tree.view.container.querySelector<HTMLTextAreaElement>("[data-tree-line] textarea");
    const field = await waitFor(() => {
      const found = newRow();
      if (found === null) throw new Error("Enter opened no row to write in");
      return found;
    });
    await tree.user.type(field, "Begun.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    await rest(5);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(newRow()?.value).toBe("Begun."));

    server.nodes = [
      ...server.nodes,
      treeNode({ author: [READER], id: "stored", kind: "comment", text: "Begun." }),
    ];
    const entry = keptLinesEntry(READER.id, KEY);
    act(() => {
      window.localStorage.removeItem(entry);
      window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    });
    await tree.user.keyboard(" a r");
    await rest(20);
    expect(server.sent.slice(1).map(({ request }) => request)).toEqual([]);
    expect(newRow()?.value).toBe("Begun. a r");
    expect(document.activeElement).toBe(newRow());

    server.reply = () => Promise.resolve({ id: "stored" });
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(3));
    expect(server.sent[1]?.key).toBe(server.sent[0]?.key as string);
    expect(server.sent[2]?.request).toMatchObject({
      body: { body: "Begun. a r" },
      method: "PATCH",
    });
  }));

test("Enter in a new row that a second tab deleted opens the next row in its place", () =>
  withServer(async (server) => {
    const tree = await openTree();
    act(() => tree.row(C1).focus());
    await waitFor(() => expect(tree.row(C1).getAttribute("aria-selected")).toBe("true"));
    const lines = () => [
      ...tree.view.container.querySelectorAll<HTMLTextAreaElement>("[data-tree-line] textarea"),
    ];
    const placed = () => {
      const items = tree.view.getAllByRole("treeitem");
      const at = items.findIndex((item) => item.contains(lines()[0] ?? null));
      return [at, items[at]?.getAttribute("aria-level")];
    };
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(lines()).toHaveLength(1));
    await tree.user.keyboard("Begun.");
    const place = placed();
    expect(place[0]).toBeGreaterThan(0);
    const entry = keptLinesEntry(READER.id, KEY);
    act(() => {
      window.localStorage.removeItem(entry);
      window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    });
    expect(lines().map(({ value }) => value)).toEqual(["Begun."]);
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(lines().map(({ value }) => value)).toEqual([""]));
    expect(placed()).toEqual(place);
    await tree.user.keyboard("Next.{Escape}");
    await waitFor(() => expect(server.sent).toHaveLength(1));
    expect(server.sent[0]?.request.body).toMatchObject({
      after: `dispatch://${C1}`,
      body: "Next.",
      under: `dispatch://${C1}`,
    });
  }));

for (const key of ["{Enter}", "e"]) {
  test(`a new row that was saved and holds more words in another tab opens with ${key === "e" ? "e" : "Enter"} in this one, and its words are saved once when it is left`, () =>
    withServer(async (server) => {
      const tree = await openTree();
      const entry = keptLinesEntry(READER.id, KEY);
      const begun = "Begun in the other tab";
      const node = server.nodes.find((each) => rowOf(each) === POST);
      if (node === undefined) throw new Error("the fixture holds no post");
      server.nodes = [...server.nodes, { ...node, id: "c-new", text: begun }];
      const line = {
        after: null,
        key: "line:new",
        kind: "post",
        parent: null,
        savedText: begun,
        stored: { id: "c-new", kind: "comment" },
        text: `${begun}, and more.`,
      };
      act(() => {
        window.localStorage.setItem(entry, JSON.stringify([line]));
        window.dispatchEvent(new StorageEvent("storage", { key: entry }));
      });
      const shown = await waitFor(() => {
        const row = tree.view
          .getAllByRole("treeitem")
          .find((each) => each.textContent?.includes(line.text));
        if (row === undefined) throw new Error("this tab does not show the words of the other");
        return row;
      });
      act(() => shown.focus());
      await tree.user.keyboard(key);
      const field = await tree.view.findByDisplayValue(line.text, {}, { timeout: 500 });
      expect(document.activeElement).toBe(field);
      act(() => field.blur());
      await waitFor(() => expect(textOf(server, "comment/c-new")).toBe(line.text));
      await rest(20);
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS) {
  for (const way of ["closed", "open"] as const) {
    test(`words typed into a saved ${kind}, whose row somebody else changed while ${way === "closed" ? "the tab was closed" : "it was open"}, do not replace the newer words when the row is left: the server refuses them, they stay with the note, and they go out once their person changes them`, () =>
      withServer(async (server) => {
        const before = textOf(server, id);
        const theirs = "Somebody's newer words.";
        const closed: Tree[] = [];
        let tree = await openTree();
        await tree.user.type(await editRow(tree, id), " Mine.");
        if (way === "closed") {
          closed.push(tree);
          tree.view.container.remove();
          forgetTreeLineStores();
          changed(server, id, theirs);
          tree = await openTree();
          await waitFor(() => expect(fieldOf(tree.row(id))?.value).toBe(`${before} Mine.`));
          await rest(100);
        } else {
          changed(server, id, theirs);
          await act(() => tree.client.invalidateQueries());
        }
        act(() => fieldOf(tree.row(id))?.blur());
        await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.textChanged), {
          timeout: 2_000,
        });
        await act(() => tree.client.invalidateQueries());
        await rest(50);
        expect(noteOf(tree.row(id)), "the next read took the note away").toBe(
          TREE_WORDS.notes.textChanged
        );
        expect(textOf(server, id), "the newer words were replaced").toBe(theirs);
        expect(tree.row(id).textContent).toContain(`${before} Mine.`);
        expect(server.sent, "the words went out more than once").toHaveLength(1);
        await expect(answerOf(server, server.sent[0])).rejects.toMatchObject({
          code: "NODE_CHANGED",
          status: 409,
        });

        for (const each of closed) leavePage(each);
        await rest(20);
        expect(textOf(server, id), "the closed tab sent its words").toBe(theirs);
        await tree.user.type(await editRow(tree, id), " Still.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine. Still.`));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        expect(noteOf(tree.row(id))).toBe("");
      }));
  }
}

for (const { kind, row: id } of EDITS) {
  test(`a saved ${kind} opened in one tab is not seen by a second tab until a letter is typed, and the second tab never takes away a letter it has not read`, () => {
    const node = nodesWithMyQuestion().find((each) => rowOf(each) === id);
    if (node === undefined) throw new Error(`the fixture holds no ${id}`);
    const [type, held] = id.split("/") as [StoredNode["kind"], string];
    const line = {
      after: null,
      key: rowLineKey(id),
      kind,
      parent: null,
      savedText: node.text,
      stored: { id: held, kind: type },
      text: node.text,
    };
    const entry = keptLinesEntry(READER.id, KEY);
    const heard = () => window.dispatchEvent(new StorageEvent("storage", { key: entry }));
    const first = treeLineStore(READER.id, KEY);
    forgetTreeLineStores();
    const second = treeLineStore(READER.id, KEY);
    const textIn = (store: typeof first) => store.snapshot().lines.map((each) => each.text);

    first.open(line);
    heard();
    expect(textIn(first)).toEqual([node.text]);
    expect(textIn(second), "a row with nothing unsaved reached the second tab").toEqual([]);

    first.type(line.key, "N");
    heard();
    expect(textIn(second)).toEqual(["N"]);

    first.type(line.key, node.text);
    heard();
    expect(textIn(first), "the first tab lost its open row").toEqual([node.text]);
    expect(textIn(second)).toEqual([]);

    first.type(line.key, "Ne");
    second.drop([line.key]);
    heard();
    expect(textIn(first), "the second tab took the letters away").toEqual(["Ne"]);
    expect(textIn(second)).toEqual(["Ne"]);
  });
}

for (const { kind, row: id } of EDITS) {
  test(`signing out asks about words of a saved ${kind} that are not saved: while the field is open, after a save without an answer and after a refusal, and not once they are saved; it waits for a save on its way, for two seconds at most`, () =>
    withServer(async (server) => {
      const asked = [{ key: expect.any(String), label: `Words in the conversation of ${KEY}` }];
      const held = Promise.withResolvers<never>();
      server.reply = () => held.promise;
      const tree = await openTree();
      expect(unsentLines(READER.id)).toEqual([]);
      const field = await editRow(tree, id);
      expect(unsentLines(READER.id), "an open field with nothing typed").toEqual([]);
      await tree.user.type(field, " Mine.");
      expect(unsentLines(READER.id), "typed, not left").toEqual(asked);
      expect(unsentLines("bob"), "another person").toEqual([]);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await onFakeClock(async () => {
        let ended = false;
        void lineSavesAnswered(READER.id)?.then(() => {
          ended = true;
        });
        await tick(LINE_SAVES_MS - 100, 50);
        expect(ended, "the wait ended before its two seconds").toBe(false);
        await tick(200, 50);
        expect(ended, "the wait went on after its two seconds").toBe(true);
      });
      expect(unsentLines(READER.id), "still on its way").toEqual(asked);
      const answered = lineSavesAnswered(READER.id);
      await act(async () => held.reject(new SendStoppedError()));
      const refusedAt = Date.now();
      await act(async () => answered);
      expect(Date.now() - refusedAt, "an answer ends the wait").toBeLessThan(LINE_SAVES_MS / 2);
      expect(unsentLines(READER.id), "without an answer").toEqual(asked);

      leavePage(tree);
      forgetTreeLineStores();
      server.reply = () =>
        Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." }));
      const again = await openTree();
      await waitFor(() =>
        expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textUnsaved("This row takes no edit."))
      );
      expect(unsentLines(READER.id), "refused").toEqual(asked);

      server.reply = stores;
      await again.user.type(await editRow(again, id), " Again.");
      await again.user.keyboard("{Escape}");
      await waitFor(() => expect(textOf(server, id)).toContain("Mine. Again."));
      await waitFor(() => expect(unsentLines(READER.id)).toEqual([]));
    }));
}

const EARLIER_KEY = "0b5a8c1e-6f2d-4a37-9c84-1d7e3f5b2a60";

function keptByAnEarlierPage(server: Server, row: string, text: string): void {
  const [kind = "", id = ""] = row.split("/");
  const revision = server.nodes.find((node) => rowOf(node) === row)?.revision ?? "";
  const request =
    editRequest({ id, kind: kind as StoredNode["kind"] }, text) ??
    nodeOperationsRequest(KEY, [{ node: `dispatch://${row}`, op: "text", revision, text }]);
  window.sessionStorage.setItem(
    `dispatch.write:${EARLIER_KEY}`,
    JSON.stringify({
      carried: request.method,
      detail: null,
      issue: KEY,
      key: EARLIER_KEY,
      keyed: true,
      kind: plainWrite.name,
      label: "Save the words",
      login: READER.id,
      made: "saved",
      presentation: "indicator",
      pressedAt: Date.now() - 1_000,
      request,
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
}

async function reloaded(): Promise<Tree> {
  const client = treeClient(READER.id);
  writesOf(client).resume(READER.id);
  return openTree(READER.id, client);
}

for (const { kind, row: id } of EDITS) {
  const isNode = kind === "requirement" || kind === "check";

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer ${isNode ? "goes out once, at its own revision and under its key" : "stands in the row with the note, is not sent by itself, and is stored once the person opens the row and leaves it"}`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      keptByAnEarlierPage(server, id, mine);
      const tree = await reloaded();
      if (!isNode) {
        await waitFor(
          () =>
            expect(noteOf(tree.row(id))).toBe(
              TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
            ),
          { timeout: 500 }
        );
        expect(tree.row(id).textContent).toContain(mine);
        expect(fieldOf(tree.row(id)), "the row took the caret").toBeNull();
        await act(() => tree.client.invalidateQueries());
        await rest(50);
        expect(server.sent).toEqual([]);
        expect((await editRow(tree, id)).value).toBe(mine);
        await tree.user.keyboard("{Escape}");
      }
      await waitFor(() => expect(textOf(server, id)).toBe(mine), { timeout: 500 });
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]), { timeout: 500 });
      await rest(50);
      expect(server.sent).toHaveLength(1);
      if (isNode) expect(server.sent[0]?.key).toBe(EARLIER_KEY);
      expect(noteOf(tree.row(id))).toBe("");
      expect(tree.row(id).textContent).toContain(mine);
      expect(keptWrites()).toEqual([]);
    }));

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer, over which somebody saved newer words, does not replace them and stays in the row with a note`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      const revision = server.nodes.find((node) => rowOf(node) === id)?.revision;
      keptByAnEarlierPage(server, id, mine);
      changed(server, id, "Somebody's newer words.");
      const tree = await reloaded();
      await waitFor(
        () =>
          expect(noteOf(tree.row(id))).toBe(
            isNode
              ? TREE_WORDS.notes.textChanged
              : TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
          ),
        { timeout: 500 }
      );
      await rest(50);
      expect(tree.row(id).textContent).toContain(mine);
      expect(textOf(server, id)).toBe("Somebody's newer words.");
      if (isNode) {
        expect(server.sent.map((sent) => sent.key)).toEqual([EARLIER_KEY]);
        expect(opsOf(server.sent[0])).toEqual([
          { node: `dispatch://${id}`, op: "text", revision, text: mine },
        ]);
        await expect(answerOf(server, server.sent[0])).rejects.toMatchObject({
          code: "NODE_CHANGED",
          status: 409,
        });
      } else expect(server.sent).toEqual([]);
      expect(keptWrites()).toEqual([]);
    }));

  test(`an edit of a saved ${kind} that a page of an earlier build kept without an answer, though it was stored, leaves no note and nothing kept`, () =>
    withServer(async (server) => {
      const mine = `${textOf(server, id)} Mine.`;
      keptByAnEarlierPage(server, id, mine);
      changed(server, id, mine);
      const tree = await reloaded();
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]), { timeout: 500 });
      await rest(50);
      expect(tree.row(id).textContent).toContain(mine);
      expect(noteOf(tree.row(id))).toBe("");
      expect(server.sent).toEqual([]);
    }));
}
