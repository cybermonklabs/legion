import { afterEach, expect, spyOn, test } from "bun:test";
import type { IssueAskRow } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { onBrowserLocks } from "../../__tests__/browser-locks";
import { installCountingStorage } from "../../__tests__/counting-storage";
import { answerRequests } from "../../__tests__/network";
import { ApiError, type WriteRequest } from "../../api/client";
import { issueAsksQuery } from "../../api/queries";
import { SendStoppedError } from "../writes/keyed-write";
import { isRemoved } from "./assemble";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { keptLinesEntry } from "./kept-lines";
import { linesOfPaste, pastedRows } from "./paste-rows";
import {
  answered,
  IDS,
  KEY,
  nodeId,
  READER,
  sampleAsks,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { RETRY_MS, resetTreeLineStores } from "./tree-line-store";
import { keepLines, type Line, newLineKey, readLines } from "./tree-lines";
import {
  editRow,
  leavePage,
  noteOf,
  openTree,
  rest,
  rowOf,
  type Server,
  stores,
  type Tree,
  withServer,
} from "./tree-row-edit-fixtures";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";

const SPEC = `# Photo log

The log keeps each photo.

## Needs

:::requirement{#r-1}
**R1.** The log keeps its order.
:::

- Oldest first
  - by the time it was taken

:::ask{#q-1 urgency="med" multiple="false" state="open"}
Which photo comes first?

- Oldest: It was taken first.
- Newest
:::

## Checks

:::check{#k-1 serves="dispatch://CORE-1/spec#b-r-1" negative_control="Write two out of order."}
Read the log back.
:::`;

const SPEC_ROWS = [
  "comment Photo log",
  "  comment The log keeps each photo.",
  "  comment Needs",
  "    requirement **R1.** The log keeps its order.",
  "      check Read the log back.",
  "    comment Oldest first",
  "      comment by the time it was taken",
  "    ask Which photo comes first?",
  "  comment Checks",
];

const FIVE = "First.\n\nSecond.\n\nThird.\n\nFourth.\n\nFifth.";
const FIVE_ROWS = ["First.", "Second.", "Third.", "Fourth.", "Fifth."].map(
  (words) => `comment ${words}`
);
const HEAD = "# Head\n\nOne.\n\nTwo.";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

type Body = Readonly<Record<string, unknown>>;

type Outcome = "stored" | "no answer" | "stored, no answer" | "held" | "refused";

const wordsOf = ({ body }: WriteRequest): string => {
  const given = (body ?? {}) as Body;
  const { body: post, question, text } = (given.ops as readonly Body[] | undefined)?.[0] ?? given;
  return String(post ?? question ?? text ?? "");
};

function rowsUnder(nodes: readonly ConversationNode[], parent?: string, depth = 0): string[] {
  return nodes
    .filter((node) => node.parent?.id === parent && !isRemoved(node.state))
    .flatMap((node) => [
      `${"  ".repeat(depth)}${node.kind} ${node.text}`,
      ...rowsUnder(nodes, node.id, depth + 1),
    ]);
}

const rowWith = (words: string) =>
  [...document.querySelectorAll<HTMLElement>("[data-tree-row]")].find((each) =>
    each.textContent.includes(words)
  );
const unsavedNote = (words: string) =>
  rowWith(words)?.querySelector("[data-tree-unsaved]")?.textContent ?? "";
const unsavedWords = () =>
  readLines(READER.id, KEY)
    .filter((line) => line.stored === undefined)
    .map((line) => line.text);
const deletes = ({ sent }: Server) => sent.filter(({ request }) => request.method === "DELETE");
const seen = (node: Node): string =>
  node instanceof Element
    ? node.getAttribute("aria-hidden") === "true"
      ? ""
      : [...node.childNodes].map(seen).join("")
    : (node.textContent ?? "");
const SPEC_QUESTION = "Which photo comes first?";
const specOptionsSeen = () =>
  waitFor(() => {
    const lists = within(rowWith(SPEC_QUESTION) ?? document.createElement("div"))
      .queryAllByRole("list")
      .map((list) => ({
        name: list.getAttribute("aria-label"),
        options: within(list)
          .getAllByRole("listitem")
          .map((item) => seen(item).trim()),
      }));
    const options = lists.flatMap((list) => list.options);
    expect(options, "every option's words are drawn").not.toContain("");
    expect(options.join(" "), "the description is drawn").toContain("It was taken first.");
    return lists;
  });
const storedRow = (server: Server, words: string) =>
  rowOf(server.nodes.find(({ text }) => text === words) as ConversationNode);

async function openRowWith(user: UserEvent, field: () => HTMLTextAreaElement, words: string) {
  const line = rowWith(words);
  if (line === undefined) throw new Error(`no row holds ${words}`);
  act(() => line.focus());
  await waitFor(() => expect(line.getAttribute("aria-selected")).toBe("true"));
  await user.keyboard("{Enter}");
  await waitFor(() => expect(document.activeElement).toBe(field()));
}

interface Page {
  readonly field: () => HTMLTextAreaElement;
  readonly held: ((outcome?: Outcome) => void)[];
  readonly openLine: () => Promise<void>;
  readonly reload: () => Promise<void>;
  readonly replyWith: (outcome: (words: string) => Outcome) => void;
  readonly rows: () => string[];
  readonly server: Server;
  readonly times: (words: string) => number;
  readonly tree: () => Tree;
  readonly user: UserEvent;
}

interface Opening {
  readonly asks?: readonly IssueAskRow[];
  readonly first?: readonly ConversationNode[];
  readonly kept?: readonly Line[];
}

const withPage = (body: (page: Page) => Promise<void>, opening?: Opening) =>
  onBrowserLocks(() => onPage(body, opening));

function onPage(
  body: (page: Page) => Promise<void>,
  { asks, first = [], kept = [] }: Opening = {}
): Promise<void> {
  return withServer(async (server) => {
    server.nodes = [...first];
    answerRequests(
      http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
      ...(asks === undefined
        ? []
        : [http.get("/api/v1/issues/:key/asks", () => Response.json(asks))])
    );
    let outcome: (words: string) => Outcome = () => "stored";
    const held: Page["held"] = [];
    server.reply = async (_, request) => {
      const asked = outcome(wordsOf(request));
      const release = Promise.withResolvers<Outcome | undefined>();
      if (asked === "held") held.push(release.resolve);
      const then = asked === "held" ? ((await release.promise) ?? "stored") : asked;
      if (then === "no answer") throw new SendStoppedError();
      if (then === "refused") {
        throw new ApiError(400, { code: "BAD_REQUEST", error: "These words cannot be saved." });
      }
      const answer = await stores(server, request);
      if (then === "stored, no answer") throw new SendStoppedError();
      return answer;
    };
    if (kept.length > 0) keepLines(READER.id, KEY, kept);
    const open = async () => {
      const opened = await openTree(READER.id, undefined, null);
      if (server.reads !== undefined) return opened;
      await waitFor(() =>
        expect(opened.view.container.querySelector("[role=tree]")).not.toBeNull()
      );
      await rest(5);
      return opened;
    };
    let tree = await open();
    const user = userEvent.setup();
    const field = () =>
      screen.getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.fieldLabel });
    await body({
      field,
      held,
      openLine: async () => {
        if (screen.queryByRole("textbox", { name: TREE_WORDS.fieldLabel }) === null) {
          await user.click(screen.getByRole("button", { name: TREE_WORDS.blankLine }));
        }
        await waitFor(() => expect(document.activeElement).toBe(field()));
      },
      reload: async () => {
        leavePage(tree);
        resetTreeLineStores();
        tree = await open();
      },
      replyWith: (next) => {
        outcome = next;
      },
      rows: () => rowsUnder(server.nodes),
      server,
      times: (words) => server.sent.filter(({ request }) => wordsOf(request) === words).length,
      tree: () => tree,
      user,
    });
  });
}

const SHORT_MS = 20;

async function onShortWaits(
  body: () => Promise<void>
): Promise<{ readonly forThePaste: number; readonly forEachRow: number }> {
  const random = spyOn(Math, "random").mockReturnValue(0);
  try {
    let forThePaste = 0;
    const { armed } = await withShortWait(WATCHER_MARGIN_MS, SHORT_MS, async () => {
      forThePaste = (await withShortWait(WATCHER_SETTLE_MS, SHORT_MS, body)).armed;
    });
    return { forEachRow: armed, forThePaste };
  } finally {
    random.mockRestore();
  }
}

test("a Spec pasted into an empty line becomes rows, each stored once in its place, a question with its options", () =>
  withPage(async ({ openLine, rows, server, user }) => {
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(server.nodes).toHaveLength(SPEC_ROWS.length));
    expect(rows()).toEqual(SPEC_ROWS);
    expect(server.sent).toHaveLength(SPEC_ROWS.length);
    expect(
      server.sent.find(({ request }) => request.path.endsWith("/asks"))?.request.body
    ).toHaveProperty("options", [
      { description: "It was taken first.", label: "Oldest" },
      { label: "Newest" },
    ]);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    expect(screen.queryByText(/:::/u), "no row shows raw markup").toBeNull();
  }));

test("a pasted paragraph that is only the name of a kind is words, and holds up nothing", () =>
  withPage(async ({ openLine, rows, user }) => {
    await openLine();
    await user.paste("First.\n\n#question\n\nLast.");
    await waitFor(() =>
      expect(rows()).toEqual(["comment First.", "comment #question", "comment Last."])
    );
  }));

test("the rows of a paste stand in sight before the first of them is saved, the question with its options", () =>
  withPage(async ({ openLine, replyWith, server, user }) => {
    replyWith(() => "held");
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(server.sent).toHaveLength(1));
    for (const each of SPEC_ROWS) {
      const words = each.trim().replace(/^\w+ /u, "");
      expect(rowWith(words), words).toBeDefined();
    }
    expect((await specOptionsSeen()).flatMap(({ options }) => options)).toEqual([
      "Oldest It was taken first.",
      "Newest",
      "Other",
    ]);
    expect(server.nodes).toEqual([]);
  }));

for (const [what, typed] of [
  ["words", "My own words."],
  ["only a word after #", "#topic"],
] as const) {
  test(`rows pasted into a line with ${what} follow it, and one Undo takes them back and leaves that line`, () =>
    withPage(async ({ openLine, rows, server, user }) => {
      await openLine();
      await user.keyboard(typed);
      await user.paste(FIVE);
      await waitFor(() => expect(unsavedWords()).toEqual([]));
      expect(rows()).toEqual([`comment ${typed}`, ...FIVE_ROWS]);
      await user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(rows()).toEqual([`comment ${typed}`]));
      await rest(20);
      expect(deletes(server)).toHaveLength(5);
      await user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(rows()).toEqual([]));
    }));
}

test("rows pasted while a stored row is written stand after that row, which keeps its words", () => {
  const mine = treeNode({
    author: [READER],
    id: nodeId(1),
    kind: "comment",
    text: "Stored before.",
    words_revision: "1",
  });
  const last = treeNode({ author: [READER], id: nodeId(2), kind: "comment", text: "Last row." });
  return withPage(
    async ({ rows, server, tree, user }) => {
      const box = await editRow(tree(), rowOf(mine));
      await waitFor(() => expect(document.activeElement).toBe(box));
      await user.paste(FIVE);
      await waitFor(() => expect(server.nodes).toHaveLength(7));
      expect(rows()).toEqual(["comment Stored before.", ...FIVE_ROWS, "comment Last row."]);
      expect(server.sent).toHaveLength(5);
    },
    { first: [mine, last] }
  );
});

test("Ctrl+Shift+V, and a paste into a line already made a question, put the text in the one line", () =>
  withPage(async ({ field, openLine, server, user }) => {
    await openLine();
    await user.keyboard("{Control>}{Shift>}v{/Shift}{/Control}");
    await user.paste(FIVE);
    expect(field().value).toBe(FIVE);
    await user.clear(field());
    await user.keyboard("#question ");
    await user.paste(FIVE);
    expect(field().value).toBe(FIVE);
    expect(server.sent).toEqual([]);
  }));

test("paragraphs pasted into the reader's own stored open question while it is written stay words in it, and no row is sent", () => {
  const mine = treeNode({
    author: [READER],
    id: nodeId(3),
    kind: "ask",
    text: "Which photo comes first?",
    words_revision: "1",
  });
  return withPage(
    async ({ rows, server, tree, user }) => {
      const box = await editRow(tree(), rowOf(mine));
      await waitFor(() => expect(document.activeElement).toBe(box));
      await user.paste(FIVE);
      expect(box.value).toBe(`Which photo comes first?${FIVE}`);
      await rest(50);
      expect(server.sent.filter(({ request }) => request.method === "POST")).toEqual([]);
      expect(rows()).toEqual(["ask Which photo comes first?"]);
    },
    { first: [mine] }
  );
});

const ANSWERED_AT = "2026-12-20T11:00:00Z";
const blockAsk = (at: string): IssueAskRow[] =>
  sampleAsks([
    answered(treeNode({ id: "a-ask-9", kind: "ask", text: "Which photo comes first?" }), {
      at,
      by: { id: "bob", kind: "user" },
      selected: ["Oldest"],
      text: "It was taken first.",
    }),
  ]).map((ask) => ({ ...ask, block_id: "q-9" }));

for (const [says, asks, answer] of [
  [
    "its answer from the page's asks stands under it",
    blockAsk(ANSWERED_AT),
    ["Oldest\n\nIt was taken first."],
  ],
  ["with no ask of that block it stands alone", [], []],
  [
    "an ask of that block answered at another time gives it no answer",
    blockAsk("2026-12-21T09:00:00Z"),
    [],
  ],
] as const) {
  test(`a pasted answered question whose block holds no answer: ${says}`, () =>
    withPage(
      async ({ openLine, rows, tree, user }) => {
        await waitFor(() =>
          expect<unknown>(tree().client.getQueryData(issueAsksQuery(KEY).queryKey)).toEqual(asks)
        );
        await openLine();
        await user.paste(
          `The log keeps each photo.\n\n:::ask{#q-9 state="answered" answered_by="bob" answered_at="${ANSWERED_AT}"}\nWhich photo comes first?\n:::`
        );
        await waitFor(() => expect(unsavedWords()).toEqual([]));
        expect(rows()).toEqual([
          "comment The log keeps each photo.",
          "comment Which photo comes first?",
          ...answer.map((words) => `  comment ${words}`),
        ]);
      },
      { asks }
    ));
}

test("a pasted row that is refused stays in sight with its words and its reason, the rows after it are saved, and a reload sends nothing twice", () =>
  withPage(async ({ openLine, reload, replyWith, rows, server, user }) => {
    replyWith((words) => (words === "Second." ? "refused" : "stored"));
    const others = FIVE_ROWS.filter((words) => words !== "comment Second.");
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(server.nodes).toHaveLength(4));
    expect(rows()).toEqual(others);
    expect(unsavedNote("Second.")).toContain("These words cannot be saved.");
    replyWith(() => "stored");
    await reload();
    expect(unsavedNote("Second.")).toContain("These words cannot be saved.");
    expect(rows()).toEqual(others);
    expect(server.sent).toHaveLength(5);
    expect(unsavedWords()).toEqual(["Second."]);
  }));

for (const [words, outcome] of [
  ["First.", "stored, no answer"],
  ["Second.", "stored, no answer"],
  ["Second.", "no answer"],
] as const) {
  test(`the pasted row "${words}" with "${outcome}" holds the rows after it in sight, and after a reload each row stands once in its place`, () =>
    withPage(async ({ held, openLine, reload, replyWith, rows, server, user }) => {
      const at = FIVE_ROWS.indexOf(`comment ${words}`);
      replyWith((each) => (each === words ? outcome : "stored"));
      await openLine();
      await user.paste(FIVE);
      await waitFor(() => expect(unsavedNote(words)).not.toBe(""));
      expect(server.sent.map(({ request }) => `comment ${wordsOf(request)}`)).toEqual(
        FIVE_ROWS.slice(0, at + 1)
      );
      for (const each of FIVE_ROWS) expect(rowWith(each.replace("comment ", ""))).toBeDefined();
      replyWith((each) => (each === words ? "held" : "stored"));
      await onShortWaits(async () => {
        await reload();
        await rest(SHORT_MS * 6);
        expect(rows().filter((each) => FIVE_ROWS.indexOf(each) > at)).toEqual([]);
        replyWith(() => "stored");
        for (const release of held) release();
        await waitFor(() => expect(unsavedWords()).toEqual([]));
      });
      expect(rows()).toEqual(FIVE_ROWS);
      const keys = server.sent
        .filter(({ request }) => wordsOf(request) === words)
        .map(({ key }) => key);
      expect(keys.length, "the row is asked for again").toBeGreaterThan(1);
      expect(new Set(keys).size, "with the key it had").toBe(1);
    }));
}

for (const [browser, on] of [
  ["", withPage],
  [", in a browser without locks", onPage],
] as const) {
  test(`a reload in the middle of a paste loses no row and stores none twice${browser}`, () =>
    on(async ({ openLine, reload, replyWith, rows, server, user }) => {
      let answers = 0;
      replyWith(() => {
        answers += 1;
        return answers < 4 ? "stored" : answers === 4 ? "stored, no answer" : "held";
      });
      await openLine();
      await user.paste(SPEC);
      await waitFor(() => expect(answers).toBeGreaterThanOrEqual(5));
      expect(server.nodes.length).toBeLessThan(SPEC_ROWS.length);
      replyWith(() => "stored");
      await onShortWaits(async () => {
        await reload();
        await waitFor(() => expect(unsavedWords()).toEqual([]));
      });
      expect(server.nodes).toHaveLength(SPEC_ROWS.length);
      expect(rows()).toEqual(SPEC_ROWS);
    }));
}

test("rows pasted under a stored row wait after a reload for a late first read of the tree, and then all stand under it in order", () => {
  const needs = treeNode({
    id: IDS.r1,
    kind: "requirement",
    revision: "1",
    state: "settled",
    text: "The log keeps its order.",
  });
  return withPage(
    async ({ field, reload, replyWith, rows, server, tree, user }) => {
      act(() => tree().row(rowOf(needs)).focus());
      await waitFor(() =>
        expect(tree().row(rowOf(needs)).getAttribute("aria-selected")).toBe("true")
      );
      await user.keyboard("{Enter}");
      await waitFor(() => expect(document.activeElement).toBe(field()));
      replyWith((words) => (words === "First." ? "no answer" : "stored"));
      await user.paste(FIVE);
      await waitFor(() => expect(server.sent).toHaveLength(1));
      const firstKey = server.sent[0]?.key;
      replyWith(() => "stored");
      const late = Promise.withResolvers<void>();
      server.reads = late.promise;
      await onShortWaits(async () => {
        await reload();
        await rest(SHORT_MS * 10);
        expect(
          server.sent.filter(({ key }) => key !== firstKey),
          "nothing new is sent before the tree comes"
        ).toEqual([]);
        expect(readLines(READER.id, KEY).flatMap(({ failed }) => failed ?? [])).toEqual([]);
        server.reads = undefined;
        late.resolve();
        await waitFor(() => expect(unsavedWords()).toEqual([]));
      });
      expect(screen.queryByText(TREE_WORDS.notes.nowhere)).toBeNull();
      expect(rows()).toEqual([
        "requirement The log keeps its order.",
        ...FIVE_ROWS.map((each) => `  ${each}`),
      ]);
    },
    { first: [needs] }
  );
});

test("with no network a paste asks for one row, and after a reload with a network all of them are stored in order", () =>
  withPage(async ({ openLine, reload, replyWith, rows, server, user }) => {
    replyWith(() => "no answer");
    await openLine();
    await user.paste(FIVE);
    await rest(50);
    expect(new Set(server.sent.map(({ request }) => wordsOf(request)))).toEqual(
      new Set(["First."])
    );
    expect(unsavedWords()).toEqual(["First.", "Second.", "Third.", "Fourth.", "Fifth."]);
    replyWith(() => "stored");
    const waits = await onShortWaits(async () => {
      await reload();
      await waitFor(() => expect(unsavedWords()).toEqual([]));
    });
    expect(rows()).toEqual(FIVE_ROWS);
    expect(waits, "the page waits once for the whole paste").toEqual({
      forEachRow: 0,
      forThePaste: 1,
    });
  }));

test("rows of a paste that no request was made for yet are sent when the page opens", async () => {
  const typed = { at: Date.now(), by: "closed", left: true } as const;
  const pasted = linesOfPaste(
    pastedRows(FIVE, ["post"]) ?? [],
    { after: null, parent: null },
    newLineKey
  );
  await onShortWaits(() =>
    withPage(
      async ({ rows }) => {
        await waitFor(() => expect(unsavedWords()).toEqual([]));
        expect(rows()).toEqual(FIVE_ROWS);
      },
      { kept: pasted.map((line) => ({ ...line, pasted: "line:closed", typed })) }
    )
  );
});

test("one Undo takes back every row of a paste but a question that was answered, a row that someone wrote under, and what holds them", () =>
  withPage(async ({ openLine, rows, server, user }) => {
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    const at = (words: string) => server.nodes.findIndex((node) => node.text === words);
    const asked = at("Which photo comes first?");
    server.nodes[asked] = answered(server.nodes[asked] as ConversationNode, {
      selected: ["Oldest"],
    });
    const item = server.nodes[at("by the time it was taken")] as ConversationNode;
    server.nodes.push(
      treeNode({ id: nodeId(900), kind: "comment", text: "By whose clock?" }, item)
    );
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(rows()).toEqual([
        "comment Photo log",
        "  comment Needs",
        "    comment Oldest first",
        "      comment by the time it was taken",
        "        comment By whose clock?",
        "    ask Which photo comes first?",
      ])
    );
  }));

test("an Undo while the rows of a paste are still going out sends no more of them and takes back the one on its way", () =>
  withPage(async ({ held, openLine, replyWith, rows, server, times, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(held).toHaveLength(1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rows()).toEqual([]));
    held[0]?.();
    await waitFor(() => expect(times("Third.")).toBe(1));
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    await waitFor(() => expect(rows()).toEqual([]));
    expect(times("Fourth.") + times("Fifth.")).toBe(0);
    expect(deletes(server)).toHaveLength(3);
  }));

test("an Undo while a pasted row on its way is then refused leaves that row out of sight", () =>
  withPage(async ({ held, openLine, replyWith, rows, times, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(held).toHaveLength(1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rows()).toEqual([]));
    held[0]?.("refused");
    await rest(SHORT_MS * 5);
    expect(rowWith("Third."), "the refused row").toBeUndefined();
    expect(unsavedWords()).toEqual([]);
    expect(times("Fourth.") + times("Fifth.")).toBe(0);
  }));

test("a waiting pasted row the person wrote in keeps its words through the paste's Undo, and has an Undo of its own once stored", () =>
  withPage(async ({ field, held, openLine, replyWith, rows, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(held).toHaveLength(1));
    await openRowWith(user, field, "Fourth.");
    await user.keyboard(" Mine.{Escape}");
    await user.keyboard("{Control>}z{/Control}");
    held[0]?.();
    await waitFor(() => expect(rows()).toEqual(["comment Fourth. Mine."]));
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rows()).toEqual([]));
  }));

test("a stored pasted row the person writes in keeps its words through the paste's Undo", () =>
  withPage(async ({ held, openLine, replyWith, rows, server, tree, user }) => {
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    const second = storedRow(server, "Second.");
    await waitFor(() => expect(tree().row(second)).toBeTruthy());
    replyWith((words) => (words === "Second. Mine." ? "held" : "stored"));
    const box = await editRow(tree(), second);
    await user.type(box, " Mine.");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(held).toHaveLength(1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rows()).toEqual(["comment Second."]));
    held[0]?.();
    await waitFor(() => expect(rows()).toEqual(["comment Second. Mine."]));
  }));

test("a pasted row stored while the person has it open, and then written in, keeps its words through the paste's Undo", () =>
  withPage(async ({ field, held, openLine, replyWith, rows, server, tree, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(held).toHaveLength(1));
    await openRowWith(user, field, "Fourth.");
    held[0]?.();
    await waitFor(() => expect(rows()).toEqual(FIVE_ROWS));
    await user.keyboard(" Mine.{Escape}");
    await waitFor(() => expect(tree().row(storedRow(server, "Fourth. Mine."))).toBeTruthy());
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(rows()).toEqual(["comment Fourth. Mine."]));
  }));

test("Escape on a cleared pasted row that waits sends the rows after it without a new read of the tree", () =>
  withPage(async ({ field, held, openLine, replyWith, server, times, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(held).toHaveLength(1));
    await openRowWith(user, field, "Fourth.");
    await user.clear(field());
    held[0]?.();
    await waitFor(() =>
      expect(rowWith("Third.")?.getAttribute("data-tree-row")).toBe(storedRow(server, "Third."))
    );
    await rest(SHORT_MS);
    const late = Promise.withResolvers<void>();
    server.reads = late.promise;
    await user.keyboard("{Escape}");
    await waitFor(() => expect(times("Fifth.")).toBe(1));
    expect(times("Fourth.")).toBe(0);
    server.reads = undefined;
    late.resolve();
  }));

test("an Undo while a pasted row's answer was lost takes that row back too once it turns out stored", () =>
  withPage(async ({ held, openLine, replyWith, rows, times, user }) => {
    replyWith((words) => (words === "Third." ? "held" : "stored"));
    await withShortWait(RETRY_MS[0], SHORT_MS * 15, async () => {
      await openLine();
      await user.paste(FIVE);
      await waitFor(() => expect(held).toHaveLength(1));
      replyWith(() => "stored");
      held[0]?.("stored, no answer");
      await rest(SHORT_MS);
      expect(unsavedNote("Third."), "the answer is lost").not.toBe("");
      await user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(rows()).toEqual([]), { timeout: 2_000 });
    });
    expect(times("Third."), "the row is asked for again").toBe(2);
    expect(unsavedWords()).toEqual([]);
  }));

test("a reply written under a pasted row while the Undo runs keeps that row and the rows holding it", () =>
  withPage(async ({ held, openLine, replyWith, rows, server, tree, user }) => {
    await openLine();
    await user.paste(HEAD);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    expect(rows()).toEqual(["comment Head", "  comment One.", "  comment Two."]);
    replyWith((words) => (words === "" && held.length === 0 ? "held" : "stored"));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(held).toHaveLength(1));
    const one = server.nodes.find(({ text }) => text === "One.") as ConversationNode;
    server.nodes.push(treeNode({ id: nodeId(901), kind: "comment", text: "A reply." }, one));
    await act(() => tree().client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    held[0]?.();
    await rest(SHORT_MS * 5);
    expect(rows()).toEqual(["comment Head", "  comment One.", "    comment A reply."]);
    expect(deletes(server)).toHaveLength(1);
  }));

test("an Undo while a pasted row's answer was lost takes back the rows that held only it once it turns out stored", () =>
  withPage(async ({ held, openLine, replyWith, rows, user }) => {
    replyWith((words) => (words === "One." ? "held" : "stored"));
    await withShortWait(RETRY_MS[0], SHORT_MS * 15, async () => {
      await openLine();
      await user.paste(HEAD);
      await waitFor(() => expect(held).toHaveLength(1));
      replyWith(() => "stored");
      held[0]?.("stored, no answer");
      await waitFor(() => expect(unsavedNote("One."), "the answer is lost").not.toBe(""));
      await user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(rows()).toEqual([]), { timeout: 2_000 });
    });
  }));

const TWENTY = Array.from({ length: 20 }, (_, at) => `Row ${at + 1}.`);

function countedStore() {
  const storage = installCountingStorage(
    Object.fromEntries(
      Object.keys(window.localStorage).map((name) => [
        name,
        window.localStorage.getItem(name) ?? "",
      ])
    )
  );
  const reads: string[] = [];
  const { getItem } = window.localStorage;
  window.localStorage.getItem = (name: string) => {
    reads.push(name);
    return getItem(name);
  };
  return { ...storage, reads };
}

test("one Undo of a paste whose rows wait writes the browser's store once, not once for each row", () =>
  withPage(async ({ held, openLine, replyWith, user }) => {
    replyWith((each) => (each === TWENTY[0] ? "held" : "stored"));
    await openLine();
    await user.paste(TWENTY.join("\n\n"));
    await waitFor(() => expect(held).toHaveLength(1));
    const storage = countedStore();
    try {
      await user.keyboard("{Control>}z{/Control}");
      await waitFor(() => expect(unsavedWords()).toEqual([TWENTY[0]]));
      const entry = keptLinesEntry(READER.id, KEY);
      expect(storage.writes.filter(([name]) => name === entry)).toHaveLength(1);
    } finally {
      storage.restore();
    }
  }));

test("a read of the tree while the rows of a paste wait reads the browser's store a few times, not once for each row", () =>
  withPage(async ({ held, openLine, replyWith, tree, user }) => {
    replyWith((each) => (each === TWENTY[0] ? "held" : "stored"));
    await openLine();
    await user.paste(TWENTY.join("\n\n"));
    await waitFor(() => expect(held).toHaveLength(1));
    await rest(SHORT_MS);
    const storage = countedStore();
    try {
      await act(() => tree().client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
      const entry = keptLinesEntry(READER.id, KEY);
      expect(storage.reads.filter((name) => name === entry).length).toBeLessThan(5);
    } finally {
      storage.restore();
    }
  }));

test("an Undo of a paste whose every stored row the person wrote in takes nothing back and says why", () =>
  withPage(async ({ held, openLine, replyWith, rows, server, tree, user }) => {
    await openLine();
    await user.paste("First.\n\nSecond.");
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    replyWith((words) => (words.endsWith(" Mine.") ? "held" : "stored"));
    for (const words of ["First.", "Second."]) {
      const id = storedRow(server, words);
      await waitFor(() => expect(tree().row(id)).toBeTruthy());
      await user.type(await editRow(tree(), id), " Mine.");
      await user.keyboard("{Escape}");
    }
    await waitFor(() => expect(held).toHaveLength(2));
    const ids = [storedRow(server, "First."), storedRow(server, "Second.")];
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(ids.map((id) => noteOf(tree().row(id)))).toEqual([
        TREE_WORDS.notes.undoChanged,
        TREE_WORDS.notes.undoChanged,
      ])
    );
    for (const release of held) release();
    await waitFor(() => expect(rows()).toEqual(["comment First. Mine.", "comment Second. Mine."]));
    expect(deletes(server)).toEqual([]);
  }));

test("an Undo of a row the reader made, once someone wrote under it, keeps that row and says why", () =>
  withPage(async ({ openLine, rows, server, tree, user }) => {
    await openLine();
    await user.keyboard("Mine.{Escape}");
    await waitFor(() => expect(rows()).toEqual(["comment Mine."]));
    const mine = server.nodes.find(({ text }) => text === "Mine.") as ConversationNode;
    const id = storedRow(server, "Mine.");
    server.nodes.push(treeNode({ id: nodeId(902), kind: "comment", text: "A reply." }, mine));
    await act(() => tree().client.refetchQueries({ queryKey: conversationTreeKey(KEY) }));
    await user.keyboard("{Control>}z{/Control}");
    await rest(SHORT_MS * 5);
    expect(rows()).toEqual(["comment Mine.", "  comment A reply."]);
    expect(deletes(server)).toEqual([]);
    await waitFor(() => expect(noteOf(tree().row(id))).toBe(TREE_WORDS.notes.undoChanged));
  }));

test("the options of a pasted question not saved yet are drawn as they are once it is saved", () =>
  withPage(async ({ held, openLine, replyWith, server, user }) => {
    answerRequests(
      http.get("/api/v1/issues/:key/asks", () => {
        const asked = server.sent.find(({ request }) => request.path.endsWith("/asks"));
        const { options } = (asked?.request.body ?? {}) as Body;
        return Response.json(sampleAsks(server.nodes).map((ask) => ({ ...ask, options })));
      })
    );
    replyWith((words) => (words === SPEC_QUESTION ? "held" : "stored"));
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(held).toHaveLength(1));
    const unsaved = await specOptionsSeen();
    held[0]?.();
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    const saved = await specOptionsSeen();
    expect(unsaved, "the options before the question is saved").toEqual(saved);
  }));
