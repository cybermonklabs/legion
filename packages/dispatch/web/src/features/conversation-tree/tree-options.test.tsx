import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import { http } from "msw";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api, type WriteRequest } from "../../api/client";
import type { IssueAskRow } from "../../api/types";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "../writes/kinds";
import { conversationTreeKey } from "./conversation-tree-key";
import {
  answered,
  askReadOf,
  conversationPage,
  KEY,
  READER,
  sampleAsks,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import type { OptionWords } from "./tree-option-drafts";
import {
  closeTab,
  editRow,
  fieldOf,
  nodeChanged,
  noteOf,
  openTree,
  rest,
  type Sent,
  type Server,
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

const MINE = "a-ask-mine";
const QUESTION = `ask/${MINE}`;
const NARROW = "A narrow column";
const QUARTER = "A quarter of the screen";
const SHORT_PAUSE_MS = 300;
const AFTER = "comment/c-after";

interface Served {
  options: readonly OptionWords[];
}

function serveOptions(
  server: Server,
  first: readonly OptionWords[] = [{ label: NARROW }, { label: QUARTER }],
  kind: IssueAskRow["kind"] = "question"
): Served {
  const served: Served = { options: first };
  const mine = server.nodes.findIndex((node) => node.id === MINE);
  const after = treeNode({
    author: [READER],
    id: "c-after",
    kind: "comment",
    made_at: "2026-12-21T11:00:00Z",
    text: "A post after the question.",
    words_revision: "1",
  });
  server.nodes = [...server.nodes.slice(0, mine + 1), after, ...server.nodes.slice(mine + 1)];
  let made = 0;
  const asks = () =>
    sampleAsks(server.nodes).map((ask) =>
      ask.id === MINE ? { ...ask, kind, options: served.options.map((each) => ({ ...each })) } : ask
    );
  answerRequests(
    http.get("/api/v1/issues/:key/asks", () => Response.json(asks())),
    http.get("/api/v1/asks/:id", ({ params }) => {
      const read = askReadOf(asks(), String(params.id));
      return read === undefined
        ? Response.json({ code: "NOT_FOUND" }, { status: 404 })
        : Response.json(read);
    })
  );
  const before = server.reply;
  server.reply = (now: Server, request: WriteRequest) => {
    const body = request.body as {
      readonly after?: string;
      readonly body?: string;
      readonly options?: readonly OptionWords[];
      readonly words_revision?: string;
    };
    if (request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`) {
      made += 1;
      const id = `c-made-${made}`;
      const node = treeNode({
        author: [READER],
        id,
        kind: "comment",
        made_at: "2026-12-22T09:00:00Z",
        text: body.body ?? "",
        words_revision: "1",
      });
      const at = now.nodes.findIndex((each) => body.after?.endsWith(`/${each.kind}/${each.id}`));
      now.nodes = [...now.nodes.slice(0, at + 1), node, ...now.nodes.slice(at + 1)];
      return Promise.resolve({ id, words_revision: "1" });
    }
    const gone = /^\/api\/v2\/comments\/([^/?]+)(?:\?words_revision=(.+))?$/u.exec(request.path);
    if (request.method === "DELETE" && gone !== null) {
      const held = now.nodes.find((each) => each.id === gone[1]);
      if (gone[2] !== undefined && held?.words_revision !== gone[2]) {
        return Promise.reject(nodeChanged(now, `comment/${gone[1]}`));
      }
      now.nodes = now.nodes.filter((each) => each.id !== gone[1]);
      return Promise.resolve({});
    }
    if (
      request.method !== "PATCH" ||
      request.path !== `/api/v2/asks/${MINE}` ||
      body.options === undefined
    ) {
      return before(now, request);
    }
    const node = now.nodes.find((each) => each.id === MINE);
    if (node === undefined) return Promise.reject(new ApiError(404, { code: "NOT_FOUND" }));
    if (body.words_revision !== node.words_revision) {
      return Promise.reject(nodeChanged(now, QUESTION));
    }
    served.options = body.options;
    const words_revision = String(Number(node.words_revision) + 1);
    now.nodes = now.nodes.map((each) => (each === node ? { ...each, words_revision } : each));
    return Promise.resolve({ id: MINE, words_revision });
  };
  return served;
}

const listIn = (tree: Tree, list = MINE) =>
  tree.view.container.querySelector<HTMLElement>(`[data-tree-options="${list}"]`);

const optionAt = (tree: Tree, at: number, list = MINE) =>
  listIn(tree, list)?.querySelector<HTMLElement>(`[data-tree-option="${at}"]`) ?? null;

const fieldAt = (tree: Tree, at: number) =>
  listIn(tree)?.querySelector<HTMLTextAreaElement>(`[data-tree-option-field="${at}"] textarea`) ??
  null;

function drawnOptions(tree: Tree, list = MINE): string[] {
  const rows = listIn(tree, list)?.querySelectorAll("li") ?? [];
  return [...rows].flatMap((row) => {
    const field = row.querySelector<HTMLTextAreaElement>("[data-tree-option-field] textarea");
    if (field !== null) return [field.value];
    const label = row.querySelector("[data-ask-option-label] > span:last-child")?.textContent;
    return label === undefined || label === null || label === ASK_FORM_WORDS.other ? [] : [label];
  });
}

const rewords = (server: Server): Sent[] =>
  server.sent.filter(
    ({ request }) => request.method === "PATCH" && request.path === `/api/v2/asks/${MINE}`
  );

const labelsOf = (sent: Sent | undefined): string[] =>
  (
    (sent?.request.body as { readonly options?: readonly OptionWords[] } | undefined)?.options ?? []
  ).map((option) => option.label);

const revisionOf = (sent: Sent | undefined): unknown =>
  (sent?.request.body as { readonly words_revision?: unknown } | undefined)?.words_revision;

async function pressOption(tree: Tree, at: number): Promise<HTMLTextAreaElement> {
  const option = await waitFor(() => {
    const found = optionAt(tree, at);
    if (found === null) throw new Error(`the list draws no option ${at} to press`);
    return found;
  });
  await tree.user.click(option);
  return waitFor(() => {
    const field = fieldAt(tree, at);
    if (field === null) throw new Error(`a press made no field of option ${at}`);
    expect(document.activeElement).toBe(field);
    return field;
  });
}

async function wide<Value>(body: () => Promise<Value>): Promise<Value> {
  const media = spyOn(window, "matchMedia").mockImplementation(((query: string) => ({
    addEventListener: () => undefined,
    addListener: () => undefined,
    dispatchEvent: () => false,
    matches: false,
    media: query,
    onchange: null,
    removeEventListener: () => undefined,
    removeListener: () => undefined,
  })) as never);
  try {
    return await body();
  } finally {
    media.mockRestore();
  }
}

const pauseShort = <Value,>(body: () => Promise<Value>) =>
  withShortWait(POST_PAUSE_MS, SHORT_PAUSE_MS, body);

test("the author presses an option of her own stored question on a wide screen: its words become a field in their place, and at a pause the whole list is saved once, over the words revision", () =>
  wide(() =>
    pauseShort(() =>
      withServer(async (server) => {
        const served = serveOptions(server);
        const tree = await openTree(READER.id, undefined, QUESTION);
        await tree.user.click(tree.row(QUESTION));
        await waitFor(() => expect(tree.row(QUESTION).getAttribute("aria-selected")).toBe("true"));
        const opened: string[] = [];
        const watch = new MutationObserver((records) => {
          for (const record of records) {
            for (const node of record.addedNodes) {
              if (!(node instanceof Element)) continue;
              const boxes = [node, ...node.querySelectorAll("textarea")].filter(
                (each) => each.matches("textarea") && each.closest("[data-tree-options]") === null
              );
              if (boxes.length > 0) opened.push(node.tagName);
            }
          }
        });
        watch.observe(tree.row(QUESTION), { childList: true, subtree: true });
        const field = await pressOption(tree, 0);
        await rest(50);
        watch.disconnect();
        expect(opened, "the press opened the question's own words on the way").toEqual([]);
        expect(field.value).toBe(NARROW);
        expect(fieldOf(tree.row(QUESTION)), "the press opened the question's own words").toBeNull();
        expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]);
        await tree.user.keyboard(" on a phone");
        expect(drawnOptions(tree)).toEqual([`${NARROW} on a phone`, QUARTER]);
        await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
        expect(labelsOf(rewords(server)[0])).toEqual([`${NARROW} on a phone`, QUARTER]);
        expect(revisionOf(rewords(server)[0])).toBe("3");
        expect(served.options.map((option) => option.label)).toEqual([
          `${NARROW} on a phone`,
          QUARTER,
        ]);
        await rest(SHORT_PAUSE_MS * 2);
        expect(rewords(server), "one pause sent the list twice").toHaveLength(1);
      })
    )
  ));

test("Escape closes the option and saves the list at once; the question's row has the focus and the list draws the new words", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 1);
    await tree.user.keyboard(" or less");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 2_000 });
    expect(labelsOf(rewords(server)[0])).toEqual([NARROW, `${QUARTER} or less`]);
    expect(fieldAt(tree, 1)).toBeNull();
    expect(document.activeElement).toBe(tree.row(QUESTION));
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, `${QUARTER} or less`]));
  }));

test("Enter at the end of an option opens a new one under it; an emptied option and Backspace take it away, with the caret at the end of the one above", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 1);
    await tree.user.keyboard("{Enter}");
    const added = await waitFor(() => {
      const field = fieldAt(tree, 2);
      if (field === null) throw new Error("Enter opened no new option");
      return field;
    });
    expect(document.activeElement).toBe(added);
    expect(drawnOptions(tree)).toEqual([NARROW, QUARTER, ""]);
    await tree.user.keyboard("The whole width");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 2_000 });
    expect(labelsOf(rewords(server)[0])).toEqual([NARROW, QUARTER, "The whole width"]);

    const last = await pressOption(tree, 2);
    await tree.user.clear(last);
    await tree.user.keyboard("{Backspace}");
    const above = await waitFor(() => {
      const field = fieldAt(tree, 1);
      if (field === null) throw new Error("Backspace did not go to the option above");
      return field;
    });
    expect(document.activeElement).toBe(above);
    expect(above.selectionStart).toBe(QUARTER.length);
    expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 2_000 });
    expect(labelsOf(rewords(server)[1])).toEqual([NARROW, QUARTER]);
  }));

test("Enter in the middle of an option splits it in two, the caret at the start of the second", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 0);
    act(() => field.setSelectionRange(2, 2));
    await tree.user.keyboard("{Enter}");
    const second = await waitFor(() => {
      const found = fieldAt(tree, 1);
      if (found === null) throw new Error("Enter made no second option");
      return found;
    });
    expect(second.value).toBe("narrow column");
    expect(second.selectionStart).toBe(0);
    expect(drawnOptions(tree)).toEqual(["A", "narrow column", QUARTER]);
  }));

test("the option under a split keeps its own row, which still draws its words", () =>
  withServer(async (server) => {
    serveOptions(server, [
      { id: "o-narrow", label: NARROW },
      { id: "o-quarter", label: QUARTER },
    ]);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 0);
    const under = listIn(tree)?.querySelectorAll("li")[1];
    expect(under?.textContent).toContain(QUARTER);
    act(() => field.setSelectionRange(2, 2));
    await tree.user.keyboard("{Enter}");
    await waitFor(() => expect(drawnOptions(tree)).toEqual(["A", "narrow column", QUARTER]));
    expect(under?.isConnected).toBe(true);
    expect(under?.textContent).toContain(QUARTER);
  }));

test("Up and Down move between the options and leave the list at its ends: Up from the first opens the question's words, Down from the last goes to the row below", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 0);
    await tree.user.keyboard("{ArrowDown}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 1)));
    await tree.user.keyboard("{ArrowUp}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 0)));
    await tree.user.keyboard("{ArrowUp}");
    const words = await waitFor(() => {
      const found = fieldOf(tree.row(QUESTION));
      if (found === null) throw new Error("Up from the first option opened no words");
      return found;
    });
    expect(document.activeElement).toBe(words);
    expect(fieldAt(tree, 0)).toBeNull();

    await tree.user.keyboard("{ArrowDown}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 0)));
    await tree.user.keyboard("{ArrowDown}{ArrowDown}");
    await waitFor(() => expect(fieldAt(tree, 1)).toBeNull());
    expect(document.activeElement).toBe(tree.row(AFTER));
    expect(rewords(server), "moving through the list changed nothing, so sent nothing").toEqual([]);
  }));

test("Down from the last line of the question's open words goes into its first option", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const words = await editRow(tree, QUESTION);
    expect(document.activeElement).toBe(words);
    await tree.user.keyboard("{ArrowDown}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 0)));
    expect(fieldAt(tree, 0)?.value).toBe(NARROW);
  }));

test("Backspace at the start of an option makes its words a post right after the question, caret at their start; the reword waits until that post is stored, and one Undo takes it back", () =>
  withServer(async (server) => {
    const served = serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    const line = await waitFor(() => {
      const box = document.activeElement;
      if (!(box instanceof HTMLTextAreaElement) || box.value !== QUARTER) {
        throw new Error("Backspace made no line of the option's words");
      }
      return box;
    });
    expect(line.selectionStart).toBe(0);
    const lineRow = line.closest<HTMLElement>("[data-tree-row]");
    expect(lineRow?.previousElementSibling?.getAttribute("data-tree-row")).toBe(QUESTION);
    expect(drawnOptions(tree)).toEqual([NARROW]);
    await rest(100);
    expect(rewords(server), "the option went out of the list before its words were stored").toEqual(
      []
    );

    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
    const create = server.sent.findIndex(
      ({ request }) =>
        request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`
    );
    expect(create).toBeGreaterThan(-1);
    expect(server.sent[create]?.request.body).toMatchObject({ body: QUARTER });
    expect(server.sent.indexOf(rewords(server)[0] as Sent)).toBeGreaterThan(create);
    expect(labelsOf(rewords(server)[0])).toEqual([NARROW]);
    await waitFor(() => expect(tree.row("comment/c-made-1")).toBeTruthy());

    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 3_000 });
    expect(labelsOf(rewords(server)[1])).toEqual([NARROW, QUARTER]);
    await waitFor(() =>
      expect(
        server.sent.some(
          ({ request }) =>
            request.method === "DELETE" &&
            request.path === "/api/v2/comments/c-made-1?words_revision=1"
        )
      ).toBe(true)
    );
    expect(served.options.map((option) => option.label)).toEqual([NARROW, QUARTER]);
  }));

test("a read of the tree that leaves before a reword and lands after it keeps the reword's revision: Undo after Backspace saves the list", () =>
  withServer(async (server) => {
    const served = serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    spyOn(api, "get").mockImplementation((async () => {
      const read = conversationPage(server.nodes);
      await Bun.sleep(150);
      return read;
    }) as never);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
    await waitFor(() => expect(tree.row("comment/c-made-1")).toBeTruthy());
    await rest(400);

    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 3_000 });
    expect(rewords(server).map(revisionOf)).toEqual(["3", "4"]);
    await waitFor(() =>
      expect(served.options.map((option) => option.label)).toEqual([NARROW, QUARTER])
    );
  }));

test("an option with a description stays an option on Backspace at its start, so the description is not lost", () =>
  withServer(async (server) => {
    serveOptions(server, [{ label: NARROW }, { description: "Half of it.", label: QUARTER }]);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await rest(50);
    expect(document.activeElement).toBe(fieldAt(tree, 1));
    expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]);
    await tree.user.keyboard("!{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 2_000 });
    expect(rewords(server)[0]?.request.body).toMatchObject({
      options: [{ label: NARROW }, { description: "Half of it.", label: `!${QUARTER}` }],
    });
  }));

async function lineAfterQuestion(tree: Tree): Promise<HTMLTextAreaElement> {
  await editRow(tree, QUESTION);
  await tree.user.keyboard("{Enter}");
  return waitFor(() => {
    const box = document.activeElement;
    const row = box?.closest("[data-tree-row]");
    if (!(box instanceof HTMLTextAreaElement) || row?.previousElementSibling === null) {
      throw new Error("Enter opened no line after the question");
    }
    expect(row?.previousElementSibling?.getAttribute("data-tree-row")).toBe(QUESTION);
    return box;
  });
}

test("Tab on a new line right after the author's open question makes it the last option of the question, open at its end", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await lineAfterQuestion(tree);
    await tree.user.keyboard("The whole width{Tab}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 2)));
    expect(drawnOptions(tree)).toEqual([NARROW, QUARTER, "The whole width"]);
    expect(fieldAt(tree, 2)?.selectionStart).toBe("The whole width".length);
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 2_000 });
    expect(labelsOf(rewords(server)[0])).toEqual([NARROW, QUARTER, "The whole width"]);
    expect(
      server.sent.some(({ request }) => request.method === "POST"),
      "the line went out as a post too"
    ).toBe(false);
  }));

test("#option typed at the end of a line right after the question makes it an option; the chip offers it while the tag is typed", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await lineAfterQuestion(tree);
    await tree.user.keyboard("The whole width #opt");
    const chip = await waitFor(() => {
      const found = [...tree.view.container.querySelectorAll("[data-tree-kinds] button")].find(
        (button) => button.textContent === TREE_WORDS.optionTag
      );
      if (found === undefined) throw new Error("no #option chip");
      return found;
    });
    expect(chip).toBeTruthy();
    await tree.user.keyboard("ion");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 2)));
    expect(drawnOptions(tree)).toEqual([NARROW, QUARTER, "The whole width"]);
  }));

test("Ctrl+Z after Tab made a line an option takes the option out and gives the line back", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await lineAfterQuestion(tree);
    await tree.user.keyboard("The whole width{Tab}");
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 2)));
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 2_000 });
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 2_000 });
    expect(labelsOf(rewords(server)[1])).toEqual([NARROW, QUARTER]);
    await waitFor(() =>
      expect(tree.row(QUESTION).nextElementSibling?.textContent).toContain("The whole width")
    );
    await waitFor(() =>
      expect(
        server.sent.find(
          ({ request }) =>
            request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`
        )?.request.body
      ).toMatchObject({ body: "The whole width" })
    );
  }));

const MADE = "comment/c-made-1";
const MADE_CHANGED = "Changed in another tab before the Undo landed.";

const changeMade = (server: Server) => {
  server.nodes = server.nodes.map((node) =>
    node.id === "c-made-1" ? { ...node, text: MADE_CHANGED, words_revision: "2" } : node
  );
};

const deletesOf = (server: Server): string[] =>
  server.sent
    .filter(({ request }) => request.method === "DELETE")
    .map(({ request }) => request.path);

async function optionMadeAPostAndUndone(tree: Tree, server: Server): Promise<void> {
  const field = await pressOption(tree, 1);
  act(() => field.setSelectionRange(0, 0));
  await tree.user.keyboard("{Backspace}");
  await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW]));
  await tree.user.keyboard("{Escape}");
  await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
  await waitFor(() => expect(tree.row(MADE)).toBeTruthy());
  await tree.user.keyboard("{Control>}z{/Control}");
  await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 3_000 });
}

test("a post Undo takes back into the options keeps the words another tab wrote meanwhile: once the page has read them no delete goes, and the post says why", () =>
  withServer(async (server) => {
    serveOptions(server);
    let gate: ReturnType<typeof Promise.withResolvers<void>> | undefined;
    const serve = server.reply;
    server.reply = async (now, request) => {
      if (request.method === "PATCH" && request.path === `/api/v2/asks/${MINE}`) {
        await gate?.promise;
      }
      return serve(now, request);
    };
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW]));
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
    await waitFor(() => expect(tree.row(MADE)).toBeTruthy());
    gate = Promise.withResolvers<void>();
    await tree.user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 3_000 });
    changeMade(server);
    await act(() => tree.client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
    await rest(50);
    gate.resolve();
    await waitFor(() => expect(tree.row(MADE).textContent).toContain(MADE_CHANGED), {
      timeout: 3_000,
    });
    await waitFor(() => expect(noteOf(tree.row(MADE))).toBe(TREE_WORDS.notes.changed));
    await rest(300);
    expect(deletesOf(server)).toEqual([]);
    expect(server.nodes.find((node) => node.id === "c-made-1")?.text).toBe(MADE_CHANGED);
  }));

test("the delete of a post Undo takes back into the options names the words revision it took, so a change the page has not read yet is refused and the post shows again with its new words", () =>
  withServer(async (server) => {
    serveOptions(server);
    const serve = server.reply;
    server.reply = (now, request) => {
      if (request.method === "DELETE") changeMade(now);
      return serve(now, request);
    };
    const tree = await openTree(READER.id, undefined, QUESTION);
    await optionMadeAPostAndUndone(tree, server);
    await waitFor(
      () => expect(deletesOf(server)).toEqual(["/api/v2/comments/c-made-1?words_revision=1"]),
      { timeout: 3_000 }
    );
    await waitFor(() => expect(tree.row(MADE).textContent).toContain(MADE_CHANGED), {
      timeout: 3_000,
    });
    expect(noteOf(tree.row(MADE))).toBe(TREE_WORDS.notes.changed);
    expect(server.nodes.find((node) => node.id === "c-made-1")?.text).toBe(MADE_CHANGED);
  }));

const DRAFT = " on a phone";
const MADE_EDIT = "/api/v1/comments/c-made-1";

const readAgainNow = async (tree: Tree) => {
  await act(() => tree.client.invalidateQueries({ queryKey: conversationTreeKey(KEY) }));
  await rest(50);
};

function madeEditsUnanswered(server: Server): () => void {
  const serve = server.reply;
  const stored = Promise.withResolvers<void>();
  server.reply = async (now, request) => {
    if (request.method === "POST") await stored.promise;
    if (request.method === "PATCH" && request.path === MADE_EDIT)
      return new Promise(() => undefined);
    return serve(now, request);
  };
  return () => stored.resolve();
}

async function openPostWithDraft(server: Server): Promise<Tree> {
  const store = madeEditsUnanswered(server);
  const tree = await openTree(READER.id, undefined, QUESTION);
  const field = await pressOption(tree, 1);
  act(() => field.setSelectionRange(0, 0));
  await tree.user.keyboard("{Backspace}");
  await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW]));
  await tree.user.keyboard("{Escape}");
  await waitFor(() =>
    expect(server.sent.some(({ request }) => request.method === "POST")).toBe(true)
  );
  await tree.user.keyboard("{Enter}");
  const box = await waitFor(() => {
    const open = document.activeElement;
    if (!(open instanceof HTMLTextAreaElement) || open.value !== QUARTER) {
      throw new Error("Enter opened no field of the new post");
    }
    return open;
  });
  act(() => box.setSelectionRange(QUARTER.length, QUARTER.length));
  await tree.user.keyboard(DRAFT);
  store();
  await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
  changeMade(server);
  await readAgainNow(tree);
  return tree;
}

async function draftIsTheOptionAndThePostStays(tree: Tree, server: Server): Promise<void> {
  await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 3_000 });
  expect(labelsOf(rewords(server)[1])).toEqual([NARROW, `${QUARTER}${DRAFT}`]);
  await waitFor(() => expect(tree.row(MADE).textContent).toContain(MADE_CHANGED), {
    timeout: 3_000,
  });
  expect(noteOf(tree.row(MADE))).toBe(TREE_WORDS.notes.changed);
  await rest(300);
  expect(
    deletesOf(server).filter((path) => path !== "/api/v2/comments/c-made-1?words_revision=1")
  ).toEqual([]);
  expect(server.nodes.find((node) => node.id === "c-made-1")?.text).toBe(MADE_CHANGED);
}

test("Undo that takes back into the options a post still open with a draft over its first words, after the page read another tab's words: the draft is the option, and the post keeps the other tab's words", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openPostWithDraft(server);
    act(() => tree.row(QUESTION).focus());
    await waitFor(() =>
      expect(server.sent.some(({ request }) => request.path === MADE_EDIT)).toBe(true)
    );
    await tree.user.keyboard("{Control>}z{/Control}");
    await draftIsTheOptionAndThePostStays(tree, server);
  }));

test("Tab on a post still open with a draft over its first words, after the page read another tab's words: the draft is the option, and the post keeps the other tab's words", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openPostWithDraft(server);
    await tree.user.keyboard("{Tab}");
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, `${QUARTER}${DRAFT}`]));
    await tree.user.keyboard("{Escape}");
    await draftIsTheOptionAndThePostStays(tree, server);
  }));

test("Undo that takes back into the options a post opened again with a draft, after the page read another tab's words: the draft is the option, and the post keeps the other tab's words", () =>
  withServer(async (server) => {
    serveOptions(server);
    madeEditsUnanswered(server)();
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW]));
    await tree.user.keyboard("{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1), { timeout: 3_000 });
    await waitFor(() => expect(tree.row(MADE)).toBeTruthy());
    const box = await editRow(tree, MADE);
    act(() => box.setSelectionRange(box.value.length, box.value.length));
    await tree.user.keyboard(DRAFT);
    changeMade(server);
    await readAgainNow(tree);
    await tree.user.keyboard("{Escape}");
    await waitFor(() =>
      expect(server.sent.some(({ request }) => request.path === MADE_EDIT)).toBe(true)
    );
    await tree.user.keyboard("{Control>}z{/Control}");
    await draftIsTheOptionAndThePostStays(tree, server);
  }));

test("a refused reword shows why under the option, and the words typed stay in the list", () =>
  withServer(async (server) => {
    serveOptions(server);
    const before = server.reply;
    server.reply = (now, request) =>
      request.method === "PATCH" && request.path === `/api/v2/asks/${MINE}`
        ? Promise.reject(
            new ApiError(409, { code: "ASK_NOT_OPEN", error: "The question is not open." })
          )
        : before(now, request);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 0);
    await tree.user.keyboard(" on a phone{Escape}");
    const note = await waitFor(() => {
      const found = listIn(tree)?.querySelector("[data-tree-option-note]");
      if (found === null || found === undefined) throw new Error("no note under the option");
      return found;
    });
    expect(note.textContent).not.toBe("");
    expect(drawnOptions(tree)).toEqual([`${NARROW} on a phone`, QUARTER]);
    await rest(100);
    expect(rewords(server), "a refused list was sent again with no new key").toHaveLength(1);
  }));

test("the author's approval draws its options as words no press opens", () =>
  withServer(async (server) => {
    serveOptions(server, [{ label: NARROW }, { label: QUARTER }], "approval");
    const tree = await openTree(READER.id, undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    expect(optionAt(tree, 0), "an approval's options were drawn to be written in").toBeNull();
    await tree.user.click(listIn(tree)?.querySelector("li") as HTMLElement);
    expect(listIn(tree)?.querySelector("[data-tree-option-field]") ?? null).toBeNull();
  }));

test("the author's answered question draws its options as words no press opens", () =>
  withServer(async (server) => {
    serveOptions(server);
    server.nodes = server.nodes.map((node) =>
      node.id === MINE ? answered(node, { selected: [NARROW] }) : node
    );
    const tree = await openTree(READER.id, undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    expect(
      optionAt(tree, 0),
      "an answered question's options were drawn to be written in"
    ).toBeNull();
  }));

test("another reader reads the author's answered question, and a press on its options opens nothing", () =>
  withServer(async (server) => {
    serveOptions(server);
    server.nodes = server.nodes.map((node) =>
      node.id === MINE ? answered(node, { selected: [NARROW] }) : node
    );
    const tree = await openTree("bob", undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    expect(optionAt(tree, 0), "another reader's options were drawn to be written in").toBeNull();
    await tree.user.click(listIn(tree)?.querySelector("li") as HTMLElement);
    expect(listIn(tree)?.querySelector("[data-tree-option-field]") ?? null).toBeNull();
  }));

test("another reader's options keep the size of the answer form below 80rem, and only the author's, which a press makes a field, take the field's 16 px", () =>
  withServer(async (server) => {
    serveOptions(server);
    server.nodes = server.nodes.map((node) =>
      node.id === MINE ? answered(node, { selected: [NARROW] }) : node
    );
    const tree = await openTree("bob", undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    expect(
      listIn(tree)?.hasAttribute("data-tree-options-writes"),
      "another reader's options were drawn at 16 px"
    ).toBe(false);
  }));

test("the author's own open options take the field's 16 px below 80rem", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(tree)).toEqual([NARROW, QUARTER]));
    expect(
      listIn(tree)?.hasAttribute("data-tree-options-writes"),
      "the author's options were not drawn at 16 px"
    ).toBe(true);
  }));

test("options typed and not yet saved when the tab closes are drawn again after a reload and saved then", () =>
  withServer(async (server) => {
    const served = serveOptions(server);
    const reply = server.reply;
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 0);
    await tree.user.keyboard(" on a phone");
    closeTab(tree, server);
    server.reply = reply;
    const again = await openTree(READER.id, undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(again)).toEqual([`${NARROW} on a phone`, QUARTER]));
    await waitFor(() => expect(rewords(server).length).toBeGreaterThan(0), { timeout: 3_000 });
    expect(labelsOf(rewords(server).at(-1))).toEqual([`${NARROW} on a phone`, QUARTER]);
    await waitFor(() =>
      expect(served.options.map((option) => option.label)).toEqual([
        `${NARROW} on a phone`,
        QUARTER,
      ])
    );
  }));

test("a question written as a new line sends the options written under it in its create", () =>
  withServer(async (server) => {
    serveOptions(server);
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    const before = server.reply;
    server.reply = async (now, request) => {
      if ((request.body as { readonly body?: string } | undefined)?.body === "First line")
        await held;
      return before(now, request);
    };
    const tree = await openTree(READER.id, undefined, AFTER);
    await editRow(tree, AFTER);
    await tree.user.keyboard("{Enter}First line{Enter}");
    await tree.user.keyboard("Which width? #question ");
    await waitFor(() => {
      const box = document.activeElement;
      expect(box?.closest("[data-tree-kind]")?.getAttribute("data-tree-kind")).toBe("question");
    });
    await tree.user.keyboard("{Enter}");
    await tree.user.keyboard("{Tab}");
    await tree.user.keyboard(`${NARROW}{Escape}`);
    const asks = () =>
      server.sent.filter(
        ({ request }) => request.method === "POST" && request.path === `/api/v2/issues/${KEY}/asks`
      );
    await rest(100);
    expect(asks(), "the question went out before the line above it was stored").toEqual([]);
    act(() => release());
    await waitFor(() => expect(asks()).toHaveLength(1), { timeout: 3_000 });
    expect(asks()[0]?.request.body).toMatchObject({
      options: [{ label: NARROW }],
      question: "Which width?",
    });
  }));

test("a tap on an option of the selected question opens the option, not the question's words", () =>
  withServer(async (server) => {
    serveOptions(server);
    const tree = await openTree(READER.id, undefined, QUESTION);
    act(() => tree.row(QUESTION).focus());
    await waitFor(() => expect(tree.row(QUESTION).getAttribute("aria-selected")).toBe("true"));
    const option = await waitFor(() => {
      const found = optionAt(tree, 1);
      if (found === null) throw new Error("the list draws no option to tap");
      return found;
    });
    await tree.user.pointer({ keys: "[TouchA]", target: option });
    await waitFor(() => expect(document.activeElement).toBe(fieldAt(tree, 1)));
    expect(fieldOf(tree.row(QUESTION)), "the tap opened the question's words").toBeNull();
  }));

test("a reword the network loses is sent again, and the words stay in the list meanwhile", () =>
  withServer(async (server) => {
    const served = serveOptions(server);
    const before = server.reply;
    let lost = 0;
    server.reply = (now, request) => {
      if (request.method === "PATCH" && request.path === `/api/v2/asks/${MINE}` && lost === 0) {
        lost += 1;
        return Promise.reject(new TypeError("Failed to fetch"));
      }
      return before(now, request);
    };
    const tree = await openTree(READER.id, undefined, QUESTION);
    await pressOption(tree, 0);
    await tree.user.keyboard(" on a phone{Escape}");
    await waitFor(() => expect(rewords(server)).toHaveLength(1));
    expect(drawnOptions(tree)).toEqual([`${NARROW} on a phone`, QUARTER]);
    await waitFor(() => expect(rewords(server)).toHaveLength(2), { timeout: 5_000 });
    expect(labelsOf(rewords(server)[1])).toEqual([`${NARROW} on a phone`, QUARTER]);
    await waitFor(() =>
      expect(served.options.map((option) => option.label)).toEqual([
        `${NARROW} on a phone`,
        QUARTER,
      ])
    );
    await waitFor(() =>
      expect(listIn(tree)?.querySelector("[data-tree-option-note]") ?? null).toBeNull()
    );
  }));

test("a reload between the two writes of Backspace at the start of an option loses no words: the post is stored, then the list without it", () =>
  withServer(async (server) => {
    const served = serveOptions(server);
    const reply = server.reply;
    server.reply = (now, request) =>
      request.method === "POST" ? new Promise(() => undefined) : reply(now, request);
    const tree = await openTree(READER.id, undefined, QUESTION);
    const field = await pressOption(tree, 1);
    act(() => field.setSelectionRange(0, 0));
    await tree.user.keyboard("{Backspace}");
    await waitFor(() => {
      const box = document.activeElement;
      expect(box instanceof HTMLTextAreaElement ? box.value : "").toBe(QUARTER);
    });
    await tree.user.keyboard("{Escape}");
    await waitFor(() =>
      expect(server.sent.some(({ request }) => request.method === "POST")).toBe(true)
    );
    expect(rewords(server), "the list went out before the post was stored").toEqual([]);
    closeTab(tree, server);
    server.reply = reply;
    const again = await openTree(READER.id, undefined, QUESTION);
    await waitFor(() => expect(drawnOptions(again)).toEqual([NARROW]));
    await waitFor(
      () =>
        expect(server.nodes.some((node) => node.text === QUARTER && node.kind === "comment")).toBe(
          true
        ),
      { timeout: 15_000 }
    );
    await waitFor(() => expect(served.options.map((option) => option.label)).toEqual([NARROW]), {
      timeout: 5_000,
    });
    const create = server.sent.findIndex(
      ({ request }) =>
        request.method === "POST" && request.path === `/api/v2/issues/${KEY}/comments`
    );
    const reword = server.sent.findIndex(
      ({ request }) => request.method === "PATCH" && request.path === `/api/v2/asks/${MINE}`
    );
    expect(create).toBeGreaterThan(-1);
    expect(reword).toBeGreaterThan(create);
  }));
