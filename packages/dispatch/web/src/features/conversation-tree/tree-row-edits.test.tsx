import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import { ApiError } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import "../writes/kinds";
import { KEY, READER } from "./tree-fixtures";
import { forgetTreeLineStores, resetTreeLineStores } from "./tree-line-store";
import { readLines } from "./tree-lines";
import {
  answerOf,
  C1,
  changed,
  closeTab,
  EDITS,
  editRow,
  fieldOf,
  keptWrites,
  leavePage,
  nodeChanged,
  noteOf,
  openTree,
  opsOf,
  POST,
  R1,
  rest,
  rowOf,
  type Sent,
  stores,
  textOf,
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

for (const { kind, row: id } of EDITS) {
  test(`an edit of a saved ${kind} refused after its page was left keeps the words in the row, with its note, when the tree opens again, and sends nothing more`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const isNode = kind === "requirement" || kind === "check";
      if (isNode) {
        expect(opsOf(server.sent[0])).toEqual([
          {
            node: `dispatch://${id}`,
            op: "text",
            revision: kind === "check" ? "44" : "41",
            text: `${before} Mine.`,
          },
        ]);
      }
      leavePage(first);
      if (isNode) changed(server, id, "Somebody's newer words.");
      answer.reject(
        isNode
          ? nodeChanged(server, id)
          : new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
      );
      await rest(20);

      const again = await openTree();
      await waitFor(
        () => expect(again.row(id).textContent, "the refused words are gone").toContain(" Mine."),
        { timeout: 500 }
      );
      expect(noteOf(again.row(id))).toBe(
        isNode
          ? TREE_WORDS.notes.textChanged
          : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
      );
      expect(fieldOf(again.row(id))).toBeNull();
      expect(
        again.row(id).querySelector("[data-tree-fields]"),
        "the row keeps its by-line"
      ).not.toBeNull();
      await rest(50);
      expect(server.sent).toHaveLength(1);
    }));

  test(`an edit of a saved ${kind} that gets no answer after its page was left is neither shown to nor sent for another person who signs in; its person's next opening sends it again under its key, and Ctrl+Z takes it back once`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      leavePage(first);
      answer.reject(new SendStoppedError());
      await rest(20);
      server.reply = stores;

      const bob = await openTree("bob");
      await rest(50);
      expect(bob.row(id).textContent).not.toContain(" Mine.");
      expect(server.sent).toHaveLength(1);
      leavePage(bob);

      const again = await openTree();
      await waitFor(() => expect(server.sent, "the kept edit was not sent again").toHaveLength(2), {
        timeout: 500,
      });
      expect(server.sent[1]?.key).toBe(server.sent[0]?.key ?? "");
      expect(server.sent[1]?.login).toBe(READER.id);
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(again.row(id).textContent).toContain(" Mine.");

      act(() => again.row(id).focus());
      await again.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(textOf(server, id)).toBe(before));
      await again.user.keyboard("{Control>}z{/Control}");
      await rest(50);
      expect(server.sent).toHaveLength(3);
    }));

  test(`words typed into a saved ${kind} stand in its open field when the tab was closed with the caret in it and the tree opens again, and leaving the field saves them`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      first.view.container.remove();
      forgetTreeLineStores();

      const again = await openTree();
      const kept = await waitFor(
        () => {
          const found = fieldOf(again.row(id));
          if (found === null) throw new Error("the words typed before the tab closed are gone");
          return found;
        },
        { timeout: 500 }
      );
      expect(kept.value).toBe(`${before} Mine.`);
      expect(document.activeElement).toBe(kept);
      expect(server.sent).toHaveLength(0);
      act(() => kept.blur());
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      leavePage(first);
      await rest(20);
      expect(server.sent).toHaveLength(1);
    }));

  test(`a saved ${kind} opened and left as it was sends nothing and leaves nothing in the browser, and one emptied shows its saved words again`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await editRow(tree, id);
      expect(readLines(READER.id, KEY)).toEqual([]);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(fieldOf(tree.row(id))).toBeNull());

      const field = await editRow(tree, id);
      await tree.user.clear(field);
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(fieldOf(tree.row(id))).toBeNull());
      expect(tree.row(id).textContent).toContain(before);
      await rest(50);
      expect(server.sent, "the emptied row was sent").toEqual([]);
      expect(readLines(READER.id, KEY)).toEqual([]);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind !== "post" && each.kind !== "question"
)) {
  test(`a saved ${kind} whose edit the server answers as already stored, opened again before the tree is read again, takes the next words at the revision that edit gave`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const reads = Promise.withResolvers<void>();
      server.reply = async (each, request) => {
        await stores(each, request);
        each.reply = stores;
        each.reads = reads.promise;
        throw new ApiError(409, { code: "KEY_COMMITTED", error: "It is stored." });
      };
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await rest(20);
      const again = await editRow(tree, id);
      expect(again.value).toBe(`${before} Mine.`);
      await tree.user.type(again, " More.");
      await tree.user.keyboard("{Escape}");
      await rest(20);
      reads.resolve();
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine. More.`));
      expect(server.sent).toHaveLength(2);
      expect(noteOf(tree.row(id))).toBe("");
    }));
}

for (const [refused, writing, kinds] of [
  [POST, R1, ["post", "requirement"]],
  [R1, POST, ["requirement", "post"]],
] as const) {
  test(`a refusal of the edit of a saved ${kinds[0]} while the person writes in a ${kinds[1]} leaves the ${kinds[1]} open with its words, and the ${kinds[0]} keeps its words closed with the note`, () =>
    withServer(async (server) => {
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      const first = await editRow(tree, refused);
      await tree.user.type(first, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const writingBefore = textOf(server, writing);
      const field = await editRow(tree, writing);
      await tree.user.type(field, " Still here.");
      const isNode = refused === R1;
      if (isNode) changed(server, refused, "Somebody's newer words.");
      answer.reject(
        isNode
          ? nodeChanged(server, refused)
          : new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
      );
      await rest(50);
      const open = fieldOf(tree.row(writing));
      expect(open?.value, "the words of the open row are gone").toBe(
        `${writingBefore} Still here.`
      );
      expect(document.activeElement).toBe(open);
      expect(fieldOf(tree.row(refused)), "the refused words took the open field").toBeNull();
      expect(tree.row(refused).textContent).toContain(" Mine.");
      expect(noteOf(tree.row(refused))).toBe(
        isNode
          ? TREE_WORDS.notes.textChanged
          : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
      );
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "question"
)) {
  test(`an edit of a saved ${kind} whose send had no answer when the page was left, over which somebody saves newer words, goes out again under its key at the words it was made over when the same tab opens the tree again within five minutes; the server refuses it and keeps the newer words, and the edit's words stay in the row with the note`, () =>
    withServer(async (server) => {
      const over = server.nodes.find((node) => rowOf(node) === id)?.words_revision;
      server.reply = () => new Promise(() => undefined);
      const first = await openTree();
      const field = await editRow(first, id);
      await first.user.type(field, " Mine.");
      await first.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      leavePage(first);
      forgetTreeLineStores();
      expect(keptWrites(), "the page's store of writes keeps the edit").toEqual([]);
      changed(server, id, "Somebody's newer words.");
      server.reply = stores;

      const again = await openTree();
      await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged), {
        timeout: 500,
      });
      expect(again.row(id).textContent).toContain(" Mine.");
      await rest(50);
      expect(server.sent, "the kept edit did not go out once more").toHaveLength(2);
      expect(server.sent[1]?.key).toBe(server.sent[0]?.key ?? "");
      expect(server.sent[1]?.request).toEqual(server.sent[0]?.request);
      expect(server.sent[1]?.request.body).toMatchObject({ words_revision: over });
      await expect(answerOf(server, server.sent[1])).rejects.toMatchObject({
        code: "NODE_CHANGED",
        status: 409,
      });
      expect(textOf(server, id)).toBe("Somebody's newer words.");
      expect(keptWrites()).toEqual([]);
    }));

  test(`Ctrl+Z of an edit of a saved ${kind} goes out from the kept rows: an undo whose send had no answer when the page was left goes out again under its key when the same tab opens the tree again, the server refuses it over the newer words and keeps them, and its words stay in the row with the note`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      const field = await editRow(tree, id);
      await tree.user.type(field, " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} Mine.`));
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      server.reply = () => new Promise(() => undefined);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(server.sent).toHaveLength(2));
      leavePage(tree);
      forgetTreeLineStores();
      expect(keptWrites(), "the page's store of writes keeps the undo").toEqual([]);
      changed(server, id, "Somebody's newer words.");
      server.reply = stores;

      const again = await openTree();
      await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged), {
        timeout: 500,
      });
      expect(again.row(id).textContent).toContain(before);
      await rest(50);
      expect(server.sent, "the kept undo did not go out once more").toHaveLength(3);
      expect(server.sent[2]?.key).toBe(server.sent[1]?.key ?? "");
      expect(server.sent[2]?.request).toEqual(server.sent[1]?.request);
      await expect(answerOf(server, server.sent[2])).rejects.toMatchObject({
        code: "NODE_CHANGED",
        status: 409,
      });
      expect(textOf(server, id)).toBe("Somebody's newer words.");
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`a first edit of a saved ${kind} that gets no answer and a second one that is stored: the first is never sent again`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      const first = await editRow(tree, id);
      await tree.user.type(first, " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const second = await editRow(tree, id);
      await tree.user.type(second, " Two.");
      await tree.user.keyboard("{Escape}");
      server.reply = stores;
      answer.reject(new SendStoppedError());
      await waitFor(() => expect(textOf(server, id)).toBe(`${before} One. Two.`));
      const count = server.sent.length;
      await rest(80);
      leavePage(tree);
      const again = await openTree();
      await rest(80);
      expect(server.sent, "the first edit went out again").toHaveLength(count);
      expect(textOf(server, id)).toBe(`${before} One. Two.`);
      expect(again.row(id).textContent).toContain(" One. Two.");
      expect(readLines(READER.id, KEY)).toEqual([]);
      expect(keptWrites()).toEqual([]);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "requirement" || each.kind === "check"
)) {
  for (const meanwhile of ["nobody else changes it", "somebody else changes it"] as const) {
    test(`a saved ${kind} whose first edit is stored but not yet answered, and whose second words wait for that answer when the page is loaded again: ${meanwhile}, and after the load the second words ${meanwhile === "nobody else changes it" ? "go out at the revision the read brings" : "stand in the row with the note"}`, () =>
      withServer(async (server) => {
        const before = textOf(server, id);
        const held = Promise.withResolvers<void>();
        server.reply = async (now, request) => {
          const answer = await stores(now, request);
          await held.promise;
          return answer;
        };
        const first = await openTree();
        await first.user.type(await editRow(first, id), " One.");
        await first.user.keyboard("{Escape}");
        await waitFor(() => expect(textOf(server, id)).toBe(`${before} One.`));
        await first.user.type(await editRow(first, id), " Two.");
        await first.user.keyboard("{Escape}");
        await rest(50);
        expect(server.sent, "the second words did not wait for the first answer").toHaveLength(1);
        leavePage(first);
        forgetTreeLineStores();
        if (meanwhile === "somebody else changes it") changed(server, id, "Somebody's words.");
        const read = server.nodes.find((node) => rowOf(node) === id)?.revision;
        server.reply = stores;

        const again = await openTree();
        if (meanwhile === "nobody else changes it") {
          await waitFor(() => expect(textOf(server, id)).toBe(`${before} One. Two.`));
          expect(opsOf(server.sent.at(-1)).map((op) => op.revision)).toEqual([read]);
          await waitFor(() => expect(noteOf(again.row(id))).toBe(""));
        } else {
          await waitFor(() => expect(noteOf(again.row(id))).toBe(TREE_WORDS.notes.textChanged));
          expect(textOf(server, id)).toBe("Somebody's words.");
        }
        expect(again.row(id).textContent).toContain(`${before} One. Two.`);
        const count = server.sent.length;
        await rest(50);
        expect(server.sent).toHaveLength(count);
      }));
  }
}

function wordsSent(sent: Sent): string {
  const body = sent.request.body as { readonly body?: string; readonly question?: string };
  return body.body ?? body.question ?? "";
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "question"
)) {
  test(`a saved ${kind} edited three times, with the first answer held and the tree left for another page and opened again before the third edit, shows the second words when it comes back and ends with the third words on the server; no send of the second words comes after the third`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const held = Promise.withResolvers<void>();
      server.reply = async (now, request) => {
        server.reply = stores;
        await held.promise;
        return stores(now, request);
      };
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await tree.user.type(await editRow(tree, id), " Two.");
      await tree.user.keyboard("{Escape}");
      const second = `${before} One. Two.`;
      leavePage(tree);

      const back = await openTree(READER.id, tree.client);
      expect(back.row(id).textContent).toContain(second);
      const field = await editRow(back, id);
      expect(field.value).toBe(second);
      await back.user.type(field, " Three.");
      await back.user.keyboard("{Escape}");
      const third = `${second} Three.`;
      await rest(50);
      held.resolve();
      await waitFor(() => expect(textOf(server, id)).toBe(third));
      await rest(50);
      const words = server.sent.map(wordsSent);
      expect(words.lastIndexOf(second), "the second words went out after the third").toBeLessThan(
        Math.max(words.indexOf(third), 0)
      );
      expect(textOf(server, id)).toBe(third);
    }));
}

for (const { kind, row: id } of EDITS.filter(
  (each) => each.kind === "post" || each.kind === "requirement"
)) {
  test(`a saved ${kind} whose edit was stored but whose answer was lost loses its note at the first read made after the loss, before the next try`, () =>
    withServer(async (server) => {
      server.reply = async (now, request) => {
        server.reply = stores;
        await stores(now, request);
        throw new SendStoppedError();
      };
      const tree = await openTree();
      const read = Promise.withResolvers<void>();
      server.reads = read.promise;
      await tree.user.type(await editRow(tree, id), " Mine.");
      const mine = fieldOf(tree.row(id))?.value ?? "";
      await tree.user.keyboard("{Escape}");
      const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(unanswered));
      read.resolve();
      await rest(100);
      expect(noteOf(tree.row(id))).toBe("");
      expect(tree.row(id).textContent).toContain(mine);
      expect(server.sent).toHaveLength(1);
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`Ctrl+Z on a saved ${kind} that shows refused words sends nothing and keeps the words with their note; once the row is emptied, Ctrl+Z puts back the words from before its last stored edit, and never over words somebody else has stored since`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      const isNode = kind === "requirement" || kind === "check";
      const theirs = "Somebody's newer words.";
      if (isNode) changed(server, id, theirs);
      else {
        server.reply = () =>
          Promise.reject(
            new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." })
          );
      }
      await tree.user.type(await editRow(tree, id), " Twice.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() =>
        expect(noteOf(tree.row(id))).toBe(
          isNode
            ? TREE_WORDS.notes.textChanged
            : TREE_WORDS.notes.textUnsaved("This row takes no edit.")
        )
      );
      server.reply = stores;
      const sent = server.sent.length;
      const stored = textOf(server, id);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await rest(50);
      expect(server.sent, "the undo went to words the row does not show").toHaveLength(sent);
      expect(textOf(server, id)).toBe(stored);
      expect(tree.row(id).textContent).toContain(`${before} Mine. Twice.`);

      await tree.user.clear(await editRow(tree, id));
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      if (!isNode) {
        await waitFor(() => expect(textOf(server, id)).toBe(before));
        return;
      }
      await waitFor(() => expect(noteOf(tree.row(id))).toBe(TREE_WORDS.notes.undoChanged));
      await rest(50);
      expect(server.sent, "the undo replaced somebody else's words").toHaveLength(sent);
      expect(textOf(server, id)).toBe(theirs);
      expect(tree.row(id).textContent).toContain(theirs);
    }));

  test(`Ctrl+Z twice after two edits of a saved ${kind} puts back the words between them and then the first ones`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      for (const more of [" Mine.", " Twice."]) {
        await tree.user.type(await editRow(tree, id), more);
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(textOf(server, id)).toBe(`${before} Mine. Twice.`);
      for (const words of [`${before} Mine.`, before]) {
        act(() => tree.row(id).focus());
        await tree.user.keyboard("{Control>}z{/Control}");
        await waitFor(() => expect(textOf(server, id)).toBe(words));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(noteOf(tree.row(id))).toBe("");
    }));
}

test("Reject of a requirement whose only check shows refused words keeps those words, and Ctrl+Z brings the check back with them and their note", () =>
  withServer(async (server) => {
    const before = textOf(server, C1);
    const refusal = TREE_WORDS.notes.textUnsaved("This row takes no edit.");
    server.reply = () =>
      Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "This row takes no edit." }));
    const tree = await openTree();
    await tree.user.type(await editRow(tree, C1), " Mine.");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(noteOf(tree.row(C1))).toBe(refusal));
    server.reply = stores;
    await tree.user.click(
      within(tree.row(R1)).getByRole("button", { name: TREE_WORDS.acts.reject })
    );
    await waitFor(() => expect(server.sent).toHaveLength(2));
    expect(opsOf(server.sent[1]).map((op) => [op.node, op.op])).toEqual([
      [`dispatch://${R1}`, "delete"],
      [`dispatch://${C1}`, "delete"],
    ]);
    const stateOf = (row: string) =>
      tree.row(row).querySelector("[data-tree-state]")?.getAttribute("data-tree-state");
    await waitFor(() => expect(stateOf(C1)).toBe("rejected"));
    await rest(50);
    act(() => tree.row(R1).focus());
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(server.sent).toHaveLength(3));
    expect(opsOf(server.sent[2]).map((op) => [op.node, op.op])).toEqual([
      [`dispatch://${R1}`, "restore"],
      [`dispatch://${C1}`, "restore"],
    ]);
    await waitFor(() => expect(stateOf(C1)).toBe("proposed"));
    expect(tree.row(C1).textContent, "the refused words are gone").toContain(`${before} Mine.`);
    expect(noteOf(tree.row(C1))).toBe(refusal);
    await rest(50);
    expect(server.sent).toHaveLength(3);
    expect(textOf(server, C1)).toBe(before);
  }));

test("a requirement whose edit was stored but whose answer was lost, opened again and typed on before the read ends its note, sends the next words at the revision the stored edit gave, and no note says that somebody changed it", () =>
  withServer(async (server) => {
    const before = textOf(server, R1);
    server.reply = async (now, request) => {
      server.reply = stores;
      await stores(now, request);
      throw new SendStoppedError();
    };
    const tree = await openTree();
    const read = Promise.withResolvers<void>();
    server.reads = read.promise;
    await tree.user.type(await editRow(tree, R1), " Mine.");
    await tree.user.keyboard("{Escape}");
    const unanswered = TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer);
    await waitFor(() => expect(noteOf(tree.row(R1))).toBe(unanswered));
    const field = await editRow(tree, R1);
    await tree.user.type(field, " Twice.");
    read.resolve();
    await rest(100);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(textOf(server, R1)).toBe(`${before} Mine. Twice.`));
    expect(opsOf(server.sent.at(-1))).toEqual([
      { node: `dispatch://${R1}`, op: "text", revision: "42", text: `${before} Mine. Twice.` },
    ]);
    await rest(50);
    expect(noteOf(tree.row(R1))).toBe("");
  }));

for (const { kind, row: id } of EDITS) {
  test(`words typed into a saved ${kind} that somebody deletes while the tab is closed stand in an open field when the tree opens again, say why they are not saved once the field is left, and leave the keys working`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const first = await openTree();
      await first.user.type(await editRow(first, id), " Mine.");
      closeTab(first, server);
      server.nodes = server.nodes.filter((node) => rowOf(node) !== id);
      server.reply = () =>
        Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "This row was deleted." }));

      const line = `line:row:${id}`;
      const again = await openTree(READER.id, undefined, line);
      const field = within(again.row(line)).getByRole<HTMLTextAreaElement>("textbox", {
        name: TREE_WORDS.fieldLabel,
      });
      expect(field.value).toBe(`${before} Mine.`);
      expect(document.activeElement).toBe(field);
      await rest(100);
      await again.user.keyboard("{Escape}");
      await waitFor(() =>
        expect(again.row(line).textContent).toContain(
          TREE_WORDS.notes.textUnsaved("This row was deleted.")
        )
      );
      expect(again.row(line).textContent).toContain(`${before} Mine.`);
      expect(again.row(line).getAttribute("aria-selected")).toBe("true");
      await again.user.keyboard("j");
      expect(again.row(line).getAttribute("aria-selected"), "j moved nothing").toBe("false");
      const sent = server.sent.length;
      await act(() => again.client.invalidateQueries());
      await rest(50);
      expect(server.sent, "the refused words were sent again").toHaveLength(sent);
      expect(again.row(line).textContent).toContain(`${before} Mine.`);
    }));
}
