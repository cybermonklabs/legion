import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { issueCollaboratorsPage } from "../../__tests__/search-fixture";
import type { WriteRequest } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import "../writes/kinds";
import { KEY, onShortWait, READER } from "./tree-fixtures";
import { POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import { readLines } from "./tree-lines";
import {
  changed,
  EDITS,
  editRow,
  fieldOf,
  noteOf,
  openTree,
  POST,
  R1,
  rest,
  type Server,
  stores,
  type Tree,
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

const SHORT_PAUSE_MS = 100;

test("one Ctrl+Z after the words of a saved post were saved at each pause and when the row was left puts back the words from before the row was opened, and the next one those of the opening before", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const tree = await openTree();
      await editRow(tree, POST);
      await tree.user.paste(" One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      await editRow(tree, POST);
      for (const [words, stored] of [
        [" Two.", "One. Two."],
        [" Three.", "One. Two. Three."],
      ] as const) {
        await tree.user.paste(words);
        await waitFor(() => expect(textOf(server, POST)).toBe(`${before} ${stored}`));
        await rest(50);
      }
      await tree.user.paste(" Four.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, POST)).toBe(`${before} One. Two. Three. Four.`);
      for (const words of [`${before} One.`, before]) {
        act(() => tree.row(POST).focus());
        await tree.user.keyboard("{Control>}z{/Control}");
        await waitFor(() => expect(textOf(server, POST)).toBe(words));
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      }
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

for (const saved of ["when it was left", "at a pause and left with no new letter"] as const) {
  test(`Ctrl+Z takes back the openings of two saved rows in the order they were typed when the first row was saved ${saved} and opened again after the second`, () =>
    onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
      withServer(async (server) => {
        const post = textOf(server, POST);
        const requirement = textOf(server, R1);
        const tree = await openTree();
        await editRow(tree, POST);
        await tree.user.paste(" One.");
        if (saved !== "when it was left") {
          await waitFor(() => expect(textOf(server, POST)).toBe(`${post} One.`));
          await rest(50);
        }
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        await tree.user.type(await editRow(tree, R1), " Two.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        await editRow(tree, POST);
        await tree.user.paste(" Three.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        expect([textOf(server, POST), textOf(server, R1)]).toEqual([
          `${post} One. Three.`,
          `${requirement} Two.`,
        ]);
        for (const words of [
          [`${post} One.`, `${requirement} Two.`],
          [`${post} One.`, requirement],
          [post, requirement],
        ]) {
          act(() => tree.row(POST).focus());
          await tree.user.keyboard("{Control>}z{/Control}");
          await waitFor(() => expect([textOf(server, POST), textOf(server, R1)]).toEqual(words));
          await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        }
      })
    ));
}

test("an edit of a saved post whose words went back to those from before at the next pause leaves nothing for Ctrl+Z, so the next Ctrl+Z takes back the edit of the row before", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const requirement = textOf(server, R1);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, R1), " Two.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      const field = await editRow(tree, POST);
      await tree.user.type(field, "!");
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before}!`));
      await rest(50);
      await tree.user.keyboard("{Backspace}");
      await waitFor(() => expect(textOf(server, POST)).toBe(before));
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      act(() => tree.row(POST).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await waitFor(() =>
        expect([textOf(server, POST), textOf(server, R1)]).toEqual([before, requirement])
      );
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

function holdReplies(server: Server): () => void {
  const answer = Promise.withResolvers<void>();
  server.reply = async (given, request) => {
    await answer.promise;
    return stores(given, request);
  };
  return () => {
    server.reply = stores;
    answer.resolve();
  };
}

async function typeOn(tree: Tree, id: string, words: string): Promise<void> {
  const field = fieldOf(tree.row(id));
  if (field === null) throw new Error(`the field of ${id} is closed`);
  await tree.user.type(field, words);
}

async function undoOnce(tree: Tree, server: Server, id: string): Promise<void> {
  const sent = server.sent.length;
  act(() => tree.row(id).focus());
  await tree.user.keyboard("{Control>}z{/Control}");
  await waitFor(() => expect(server.sent.length).toBeGreaterThan(sent));
  await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
}

function loseOneAnswer(server: Server): void {
  server.reply = async (given, request) => {
    server.reply = stores;
    await stores(given, request);
    throw new SendStoppedError();
  };
}

function loseOneRequest(server: Server): void {
  server.reply = () => {
    server.reply = stores;
    return Promise.reject(new SendStoppedError());
  };
}

for (const lost of ["first", "last"] as const) {
  test(`one Ctrl+Z gives back a whole opening of a saved post when the answer to its ${lost} save is lost and a read shows its words`, () =>
    onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
      withServer(async (server) => {
        const before = textOf(server, POST);
        const tree = await openTree();
        await editRow(tree, POST);
        if (lost === "first") loseOneAnswer(server);
        await tree.user.paste(" One.");
        await rest(350);
        if (lost === "last") loseOneAnswer(server);
        await tree.user.paste(" Two.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        await rest(120);
        expect(textOf(server, POST)).toBe(`${before} One. Two.`);
        await undoOnce(tree, server, POST);
        expect(textOf(server, POST)).toBe(before);
      })
    ));
}

for (const { kind, row: id } of EDITS) {
  test(`one Ctrl+Z after a saved ${kind} was opened again and typed in once the save of the words of the opening before got no answer takes back the later opening only`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      loseOneRequest(server);
      await tree.user.type(await editRow(tree, id), " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await rest(50);
      await tree.user.type(await editRow(tree, id), " Two.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, id)).toBe(`${before} One. Two.`);
      await undoOnce(tree, server, id);
      expect(textOf(server, id)).toBe(`${before} One.`);
      expect(noteOf(tree.row(id))).toBe("");
    }));

  test(`one Ctrl+Z after a saved ${kind} was opened and typed in once a Ctrl+Z got no answer takes back that opening only`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      const sent = server.sent.length;
      loseOneRequest(server);
      act(() => tree.row(id).focus());
      await tree.user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(server.sent.length).toBeGreaterThan(sent));
      await rest(50);
      await tree.user.type(await editRow(tree, id), " Two.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, id)).toBe(`${before} Two.`);
      await undoOnce(tree, server, id);
      expect(textOf(server, id)).toBe(before);
      expect(noteOf(tree.row(id))).toBe("");
    }));
}

test("one Ctrl+Z after an opening of a saved post whose words went back to those from before at a pause and changed again takes back that opening only, and keeps the words of the opening before", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const tree = await openTree();
      await editRow(tree, POST);
      await tree.user.paste(" One.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      await editRow(tree, POST);
      await tree.user.paste(" Two.");
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before} One. Two.`));
      await rest(50);
      await tree.user.keyboard("{Backspace>5/}");
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before} One.`));
      await rest(50);
      await tree.user.paste(" Three.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, POST)).toBe(`${before} One. Three.`);
      await undoOnce(tree, server, POST);
      expect(textOf(server, POST)).toBe(`${before} One.`);
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

for (const { kind, row: id } of EDITS) {
  for (const typed of ["after", "before"] as const) {
    test(`one Ctrl+Z after a saved ${kind} was opened again before the answer to the words of the opening before, and typed in ${typed} that answer, takes back the later opening only`, () =>
      withServer(async (server) => {
        const before = textOf(server, id);
        const release = holdReplies(server);
        const tree = await openTree();
        await tree.user.type(await editRow(tree, id), " One.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(server.sent).toHaveLength(1));
        await editRow(tree, id);
        if (typed === "before") await typeOn(tree, id, " Two.");
        release();
        await waitFor(() => expect(textOf(server, id)).toStartWith(`${before} One.`));
        await rest(50);
        if (typed === "after") await typeOn(tree, id, " Two.");
        await tree.user.keyboard("{Escape}");
        await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
        expect(textOf(server, id)).toBe(`${before} One. Two.`);
        await undoOnce(tree, server, id);
        expect(textOf(server, id)).toBe(`${before} One.`);
        expect(noteOf(tree.row(id))).toBe("");
      }));
  }
}

test("one Ctrl+Z after a saved post was opened again while the save of a pause was out, and the last words of the opening before went out after that, takes back the later opening only", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const release = holdReplies(server);
      const tree = await openTree();
      await editRow(tree, POST);
      await tree.user.paste(" One.");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      await tree.user.paste(" Two.");
      await tree.user.keyboard("{Escape}");
      await editRow(tree, POST);
      release();
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before} One. Two.`));
      await rest(50);
      await typeOn(tree, POST, " Three.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, POST)).toBe(`${before} One. Two. Three.`);
      await undoOnce(tree, server, POST);
      expect(textOf(server, POST)).toBe(`${before} One. Two.`);
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

test("each opening of a saved post goes back with one Ctrl+Z of its own also when the row was opened twice more and typed in while the save of a pause was out", () =>
  onShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, () =>
    withServer(async (server) => {
      const before = textOf(server, POST);
      const tree = await openTree();
      await editRow(tree, POST);
      await tree.user.paste(" One.");
      await waitFor(() => expect(textOf(server, POST)).toBe(`${before} One.`));
      await rest(50);
      const release = holdReplies(server);
      await tree.user.paste(" Two.");
      await waitFor(() => expect(server.sent).toHaveLength(2));
      await tree.user.keyboard("{Escape}");
      for (const words of [" Three.", " Four."]) {
        await editRow(tree, POST);
        await tree.user.paste(words);
        await tree.user.keyboard("{Escape}");
      }
      release();
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, POST)).toBe(`${before} One. Two. Three. Four.`);
      for (const words of [" One. Two. Three.", " One. Two.", ""]) {
        await undoOnce(tree, server, POST);
        expect(textOf(server, POST)).toBe(`${before}${words}`);
      }
      expect(noteOf(tree.row(POST))).toBe("");
    })
  ));

async function withHeldPauses(body: (endPauses: () => void) => Promise<void>): Promise<void> {
  const held = new Map<unknown, () => void>();
  const { clearTimeout: clear, setTimeout: arm } = window;
  window.setTimeout = ((run: () => void, ms?: number) => {
    const timer = arm.call(window, run, ms);
    if (ms === POST_PAUSE_MS) held.set(timer, run);
    return timer;
  }) as typeof window.setTimeout;
  window.clearTimeout = ((timer?: number) => {
    held.delete(timer);
    clear.call(window, timer);
  }) as typeof window.clearTimeout;
  try {
    await body(() => {
      const pauses = [...held];
      for (const [timer] of pauses) window.clearTimeout(timer as number);
      act(() => {
        for (const [, run] of pauses) run();
      });
    });
  } finally {
    Object.assign(window, { clearTimeout: clear, setTimeout: arm });
  }
}

test("a saved post sends nothing at its pause while its calendar is open", async () => {
  await withHeldPauses((endPauses) =>
    withServer(async (server) => {
      answerRequests(
        http.get("/api/v2/issues/:key/collaborators", ({ params }) =>
          Response.json(issueCollaboratorsPage(String(params.key)))
        ),
        http.get("/api/v2/users", () =>
          Response.json({ items: [], limit: 200, offset: 0, total: 0 })
        )
      );
      const before = textOf(server, POST);
      const tree = await openTree();
      const field = await editRow(tree, POST);
      await tree.user.paste(" Due ");
      await tree.user.keyboard("@date");
      await tree.user.keyboard("{Enter}");
      const calendar = await waitFor(() => {
        const found = document.querySelector<HTMLElement>('[aria-label="Pick a date"]');
        if (found === null) throw new Error("Enter opened no calendar");
        return found;
      });
      endPauses();
      await rest(20);
      expect(server.sent, "half of the words went out behind the calendar").toEqual([]);
      expect(fieldOf(tree.row(POST))).toBe(field);
      await tree.user.type(within(calendar).getByLabelText("Date", { exact: true }), "2027-01-04");
      await tree.user.click(within(calendar).getByRole("button", { name: "Insert date" }));
      await waitFor(() => expect(document.querySelector('[aria-label="Pick a date"]')).toBeNull());
      endPauses();
      await waitFor(() => expect(server.sent).toHaveLength(1));
      expect(textOf(server, POST)).toStartWith(`${before} Due `);
      expect(textOf(server, POST)).not.toContain("@date");
    })
  );
});

for (const { kind, row: id } of EDITS) {
  test(`the words of a saved ${kind} put back in an opening after an edit that got no answer go back with one Ctrl+Z of their own, and that edit with the next one`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      server.reply = () => Promise.reject(new SendStoppedError());
      await tree.user.type(await editRow(tree, id), " Not this.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(noteOf(tree.row(id))).not.toBe(""));
      const field = await editRow(tree, id);
      await tree.user.clear(field);
      await tree.user.paste(`${before} Mine.`);
      server.reply = stores;
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      expect(textOf(server, id)).toBe(`${before} Mine.`);
      for (const words of [" Mine. Not this.", " Mine.", ""]) {
        await undoOnce(tree, server, id);
        expect(textOf(server, id)).toBe(`${before}${words}`);
      }
    }));
}

for (const { kind, row: id } of EDITS) {
  test(`the late answer of an edit of a saved ${kind} does not take newer words of the row away until the next read`, () =>
    withServer(async (server) => {
      const before = textOf(server, id);
      const answer = Promise.withResolvers<unknown>();
      server.reply = () => answer.promise;
      const tree = await openTree();
      await tree.user.type(await editRow(tree, id), " Mine.");
      await tree.user.keyboard("{Escape}");
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const request = server.sent[0]?.request as WriteRequest;
      const mine = await stores(server, request);
      expect(textOf(server, id)).toBe(`${before} Mine.`);
      changed(server, id, "Somebody's newer words.");
      await act(() => tree.client.invalidateQueries());

      const reads = Promise.withResolvers<void>();
      server.reads = reads.promise;
      answer.resolve(mine);
      await waitFor(() => expect(readLines(READER.id, KEY)).toEqual([]));
      await rest(20);
      expect(tree.row(id).textContent).toContain("Somebody's newer words.");
      expect(tree.row(id).textContent).not.toContain("Mine.");
      reads.resolve();
      await rest(20);
      expect(tree.row(id).textContent).toContain("Somebody's newer words.");
      expect(server.sent).toHaveLength(1);
    }));
}
