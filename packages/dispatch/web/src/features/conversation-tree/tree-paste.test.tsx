import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { onBrowserLocks } from "../../__tests__/browser-locks";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { SendStoppedError } from "../writes/keyed-write";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import { linesOfPaste, pastedRows } from "./paste-rows";
import {
  answered,
  conversationPage,
  KEY,
  nodeId,
  READ_MARK_ANSWERS,
  READER as READS,
  treeNode,
  withShortWait,
} from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { keepLines, newLineKey, readLines } from "./tree-lines";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";

const READER = "alice";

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

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

type Body = Readonly<Record<string, unknown>>;

interface Sent {
  readonly body: Body;
  readonly key: string;
  readonly path: string;
  readonly words: string;
}

type Outcome = "stored" | "no answer" | "stored, no answer" | "held" | "refused";

const opOf = (body: Body): Body => (body.ops as readonly Body[] | undefined)?.[0] ?? body;
const wordsIn = (body: Body): string => {
  const { body: post, question, text } = opOf(body);
  return String(post ?? question ?? text ?? "");
};
const idIn = (address: unknown): string => String(address).split("/").at(-1) ?? "";

function issueOf(first: readonly ConversationNode[] = []) {
  const nodes = [...first];
  const sent: Sent[] = [];
  const held: (() => void)[] = [];
  const byKey = new Map<string, unknown>();
  const state: { outcome: (words: string) => Outcome; reads: number } = {
    outcome: () => "stored",
    reads: 0,
  };
  const create = ({ body, path }: WriteRequest): unknown => {
    const { after, under, ...given } = opOf(body as Body);
    const kind = path.endsWith("/asks")
      ? "ask"
      : path.endsWith("/comments")
        ? "comment"
        : (given.kind as "requirement" | "check");
    const id = nodeId(100 + byKey.size);
    const parent = nodes.find((node) => node.id === idIn(under)) ?? null;
    const node = treeNode(
      { author: [READS], id, kind, revision: "1", text: wordsIn(body as Body) },
      parent
    );
    const above = nodes.findIndex((each) => each.id === idIn(after));
    nodes.splice(above === -1 ? (after === undefined ? nodes.length : 0) : above + 1, 0, node);
    return kind === "comment" || kind === "ask"
      ? { id }
      : { nodes: [{ address: `dispatch://${kind}/${id}`, revision: "1" }] };
  };
  const write = (request: WriteRequest, key: string): unknown => {
    if (byKey.has(key)) return byKey.get(key);
    const op = opOf(request.body as Body);
    const isGone =
      request.method === "DELETE" || request.path.endsWith("/resolve") || op.op === "delete";
    let answer: unknown;
    if (isGone) {
      const id = op.op === "delete" ? idIn(op.node) : (request.path.split("/")[4] ?? "");
      const at = nodes.findIndex((node) => node.id === id);
      if (at === -1) throw new Error(`nothing to delete at ${request.path}`);
      nodes.splice(at, 1);
      answer = op.op === "delete" ? { nodes: [] } : {};
    } else answer = create(request);
    byKey.set(key, answer);
    return answer;
  };
  const send = async (request: WriteRequest, { key }: { readonly key: string }) => {
    const body = (request.body ?? {}) as Body;
    const words = wordsIn(body);
    sent.push({ body, key, path: `${request.method} ${request.path}`, words });
    const outcome = state.outcome(words);
    if (outcome === "no answer") throw new SendStoppedError();
    if (outcome === "refused") {
      throw new ApiError(400, { code: "BAD_REQUEST", error: "These words cannot be saved." });
    }
    if (outcome === "held") {
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      await promise;
    }
    const answer = write(request, key);
    if (outcome === "stored, no answer") throw new SendStoppedError();
    return answer;
  };
  const rows = () => {
    const under = (parent: string | undefined, depth: number): string[] =>
      nodes
        .filter((node) => node.parent?.id === parent)
        .flatMap((node) => [
          `${"  ".repeat(depth)}${node.kind} ${node.text}`,
          ...under(node.id, depth + 1),
        ]);
    return under(undefined, 0);
  };
  const times = (words: string) => sent.filter((each) => each.words === words).length;
  return { held, nodes, rows, send, sent, state, times };
}

type Issue = ReturnType<typeof issueOf>;

interface Page {
  readonly field: () => HTMLElement;
  readonly openLine: () => Promise<void>;
  readonly reload: () => Promise<void>;
  readonly row: (words: string) => HTMLElement;
  readonly user: ReturnType<typeof userEvent.setup>;
}

const withPage = (issue: Issue, body: (page: Page) => Promise<void>) =>
  onBrowserLocks(() => onPage(issue, body));

async function onPage(issue: Issue, body: (page: Page) => Promise<void>): Promise<void> {
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([])),
    http.get("/api/v1/issues/:key/collaborators", () => Response.json([]))
  );
  const get = spyOn(api, "get").mockImplementation((async (path: string) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    issue.state.reads += 1;
    return conversationPage([...issue.nodes]);
  }) as never);
  const send = spyOn(api, "send").mockImplementation(issue.send as never);
  const open = async () => {
    const client = new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false, retryDelay: 0 } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: READER });
    const view = render(
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} />
        </KeymapProvider>
      </QueryClientProvider>
    );
    await waitFor(() => expect(document.querySelector("[role=tree]")).not.toBeNull());
    await act(() => Bun.sleep(5));
    return view;
  };
  let view = await open();
  const user = userEvent.setup();
  const field = () => screen.getByRole("textbox", { name: TREE_WORDS.fieldLabel });
  try {
    await body({
      field,
      openLine: async () => {
        if (screen.queryByRole("textbox", { name: TREE_WORDS.fieldLabel }) === null) {
          await user.click(screen.getByRole("button", { name: TREE_WORDS.blankLine }));
        }
        await waitFor(() => expect(document.activeElement).toBe(field()));
      },
      reload: async () => {
        view.unmount();
        resetTreeLineStores();
        view = await open();
      },
      row: (words) => {
        const found = [...document.querySelectorAll<HTMLElement>("[data-tree-row]")].find((each) =>
          each.textContent.includes(words)
        );
        if (found === undefined) throw new Error(`the tree draws no row with "${words}"`);
        return found;
      },
      user,
    });
  } finally {
    view.unmount();
    await act(() => Bun.sleep(0));
    get.mockRestore();
    send.mockRestore();
  }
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

const unsavedWords = () =>
  readLines(READER, KEY)
    .filter((line) => line.stored === undefined)
    .map((line) => line.text);
const noteOf = (row: HTMLElement) => row.querySelector("[data-tree-unsaved]")?.textContent ?? "";

test("a Spec pasted into an empty line becomes rows, each stored once in its place, a question with its options", async () => {
  const issue = issueOf();
  await withPage(issue, async ({ openLine, user }) => {
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(issue.nodes).toHaveLength(SPEC_ROWS.length));
    expect(issue.rows()).toEqual(SPEC_ROWS);
    expect(issue.sent).toHaveLength(SPEC_ROWS.length);
    expect(issue.sent.find(({ path }) => path.endsWith("/asks"))?.body.options).toEqual([
      { description: "It was taken first.", label: "Oldest" },
      { label: "Newest" },
    ]);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    expect(screen.queryByText(/:::/u), "no row shows raw markup").toBeNull();
  });
});

test("a pasted paragraph that is only the name of a kind is words, and holds up nothing", async () => {
  const issue = issueOf();
  await withPage(issue, async ({ openLine, user }) => {
    await openLine();
    await user.paste("First.\n\n#question\n\nLast.");
    await waitFor(() =>
      expect(issue.rows()).toEqual(["comment First.", "comment #question", "comment Last."])
    );
  });
});

test("the rows of a paste stand in sight before the first of them is saved, the question with its options", async () => {
  const issue = issueOf();
  issue.state.outcome = () => "held";
  await withPage(issue, async ({ openLine, row, user }) => {
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(issue.sent).toHaveLength(1));
    for (const each of SPEC_ROWS) {
      const words = each.trim().replace(/^\w+ /u, "");
      expect(row(words), words).toBeTruthy();
    }
    expect(
      [...row("Which photo comes first?").querySelectorAll("[data-tree-options] li")].map(
        (each) => each.textContent
      )
    ).toEqual(["Oldest: It was taken first.", "Newest"]);
    expect(issue.nodes).toEqual([]);
  });
});

test("rows pasted into a line with words follow it, and one Undo takes them back and leaves that line", async () => {
  const issue = issueOf();
  await withPage(issue, async ({ openLine, user }) => {
    await openLine();
    await user.keyboard("My own words.");
    await user.paste(FIVE);
    await waitFor(() => expect(issue.nodes).toHaveLength(6));
    expect(issue.rows()).toEqual(["comment My own words.", ...FIVE_ROWS]);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(issue.rows()).toEqual(["comment My own words."]));
    await act(() => Bun.sleep(20));
    expect(issue.sent.filter(({ path }) => path.startsWith("DELETE"))).toHaveLength(5);
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(issue.rows()).toEqual([]));
  });
});

test("rows pasted while a stored row is written stand after that row, which keeps its words", async () => {
  const mine = treeNode({
    author: [READS],
    id: nodeId(1),
    kind: "comment",
    text: "Stored before.",
    words_revision: "1",
  });
  const last = treeNode({ author: [READS], id: nodeId(2), kind: "comment", text: "Last row." });
  const issue = issueOf([mine, last]);
  await withPage(issue, async ({ row, user }) => {
    const stored = () => row("Stored before.");
    act(() => stored().focus());
    await waitFor(() => expect(stored().getAttribute("aria-selected")).toBe("true"));
    await user.keyboard("e");
    await waitFor(() =>
      expect(stored().querySelector("textarea")).toBe(document.activeElement as HTMLTextAreaElement)
    );
    await user.paste(FIVE);
    await waitFor(() => expect(issue.nodes).toHaveLength(7));
    expect(issue.rows()).toEqual(["comment Stored before.", ...FIVE_ROWS, "comment Last row."]);
    expect(issue.sent).toHaveLength(5);
  });
});

test("Ctrl+Shift+V, and a paste into a line already made a question, put the text in the one line", async () => {
  const issue = issueOf();
  await withPage(issue, async ({ field, openLine, user }) => {
    await openLine();
    await user.keyboard("{Control>}{Shift>}v{/Shift}{/Control}");
    await user.paste(FIVE);
    expect((field() as HTMLTextAreaElement).value).toBe(FIVE);
    await user.clear(field());
    await user.keyboard("#question ");
    await user.paste(FIVE);
    expect((field() as HTMLTextAreaElement).value).toBe(FIVE);
    expect(issue.sent).toEqual([]);
  });
});

test("a pasted row that is refused stays in sight with its words and its reason, the rows after it are saved, and a reload sends nothing twice", async () => {
  const issue = issueOf();
  issue.state.outcome = (words) => (words === "Second." ? "refused" : "stored");
  const others = FIVE_ROWS.filter((words) => words !== "comment Second.");
  await withPage(issue, async ({ openLine, reload, row, user }) => {
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(issue.nodes).toHaveLength(4));
    expect(issue.rows()).toEqual(others);
    expect(noteOf(row("Second."))).toContain("These words cannot be saved.");
    issue.state.outcome = () => "stored";
    await reload();
    expect(noteOf(row("Second."))).toContain("These words cannot be saved.");
    expect(issue.rows()).toEqual(others);
    expect(issue.sent).toHaveLength(5);
    expect(unsavedWords()).toEqual(["Second."]);
  });
});

for (const [words, outcome] of [
  ["First.", "stored, no answer"],
  ["Second.", "stored, no answer"],
  ["Second.", "no answer"],
] as const) {
  test(`the pasted row "${words}" with "${outcome}" holds the rows after it in sight, and after a reload each row stands once in its place`, async () => {
    const issue = issueOf();
    const at = FIVE_ROWS.indexOf(`comment ${words}`);
    issue.state.outcome = (each) => (each === words ? outcome : "stored");
    await withPage(issue, async ({ openLine, reload, row, user }) => {
      await openLine();
      await user.paste(FIVE);
      await waitFor(() => expect(noteOf(row(words))).not.toBe(""));
      expect(issue.sent.map((each) => `comment ${each.words}`)).toEqual(FIVE_ROWS.slice(0, at + 1));
      for (const each of FIVE_ROWS) expect(row(each.replace("comment ", ""))).toBeTruthy();
      issue.state.outcome = (each) => (each === words ? "held" : "stored");
      await onShortWaits(async () => {
        await reload();
        await act(() => Bun.sleep(SHORT_MS * 6));
        expect(issue.rows().filter((each) => FIVE_ROWS.indexOf(each) > at)).toEqual([]);
        issue.state.outcome = () => "stored";
        for (const release of issue.held) release();
        await waitFor(() => expect(unsavedWords()).toEqual([]));
      });
      expect(issue.rows()).toEqual(FIVE_ROWS);
      const keys = issue.sent.filter((each) => each.words === words).map(({ key }) => key);
      expect(keys.length, "the row is asked for again").toBeGreaterThan(1);
      expect(new Set(keys).size, "with the key it had").toBe(1);
    });
  });
}

for (const [browser, on] of [
  ["", withPage],
  [", in a browser without locks", onPage],
] as const) {
  test(`a reload in the middle of a paste loses no row and stores none twice${browser}`, async () => {
    const issue = issueOf();
    let answers = 0;
    issue.state.outcome = () => {
      answers += 1;
      return answers < 4 ? "stored" : answers === 4 ? "stored, no answer" : "held";
    };
    await on(issue, async ({ openLine, reload, user }) => {
      await openLine();
      await user.paste(SPEC);
      await waitFor(() => expect(answers).toBeGreaterThanOrEqual(5));
      const before = issue.nodes.length;
      expect(before).toBeLessThan(SPEC_ROWS.length);
      issue.state.outcome = () => "stored";
      await onShortWaits(async () => {
        await reload();
        await waitFor(() => expect(unsavedWords()).toEqual([]));
      });
      expect(issue.nodes).toHaveLength(SPEC_ROWS.length);
      expect(issue.rows()).toEqual(SPEC_ROWS);
    });
  });
}

test("with no network a paste asks for one row, and after a reload with a network all of them are stored in order", async () => {
  const issue = issueOf();
  issue.state.outcome = () => "no answer";
  await withPage(issue, async ({ openLine, reload, user }) => {
    await openLine();
    await user.paste(FIVE);
    await act(() => Bun.sleep(50));
    expect(new Set(issue.sent.map(({ words }) => words))).toEqual(new Set(["First."]));
    expect(unsavedWords()).toEqual(["First.", "Second.", "Third.", "Fourth.", "Fifth."]);
    issue.state.outcome = () => "stored";
    const waits = await onShortWaits(async () => {
      await reload();
      await waitFor(() => expect(unsavedWords()).toEqual([]));
    });
    expect(issue.rows()).toEqual(FIVE_ROWS);
    expect(waits, "the page waits once for the whole paste").toEqual({
      forEachRow: 0,
      forThePaste: 1,
    });
  });
});

test("rows of a paste that no request was made for yet are sent when the page opens", async () => {
  const issue = issueOf();
  const typed = { at: Date.now(), by: "closed", left: true } as const;
  const rows = pastedRows(FIVE, ["post"]) ?? [];
  const lines = linesOfPaste(rows, { after: null, parent: null }, newLineKey);
  keepLines(
    READER,
    KEY,
    lines.map((line) => ({ ...line, pasted: "line:closed", typed }))
  );
  await onShortWaits(() =>
    withPage(issue, () => waitFor(() => expect(unsavedWords()).toEqual([])))
  );
  expect(issue.rows()).toEqual(FIVE_ROWS);
});

test("one Undo takes back every row of a paste but a question that was answered, a row that someone wrote under, and what holds them", async () => {
  const issue = issueOf();
  await withPage(issue, async ({ openLine, user }) => {
    await openLine();
    await user.paste(SPEC);
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    const at = (words: string) => issue.nodes.findIndex((node) => node.text === words);
    const asked = at("Which photo comes first?");
    issue.nodes[asked] = answered(issue.nodes[asked] as ConversationNode, { selected: ["Oldest"] });
    const item = issue.nodes[at("by the time it was taken")] as ConversationNode;
    issue.nodes.push(treeNode({ id: nodeId(900), kind: "comment", text: "By whose clock?" }, item));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() =>
      expect(issue.rows()).toEqual([
        "comment Photo log",
        "  comment Needs",
        "    comment Oldest first",
        "      comment by the time it was taken",
        "        comment By whose clock?",
        "    ask Which photo comes first?",
      ])
    );
  });
});

test("an Undo while the rows of a paste are still going out sends no more of them and takes back the one on its way", async () => {
  const issue = issueOf();
  issue.state.outcome = (words) => (words === "Third." ? "held" : "stored");
  await withPage(issue, async ({ openLine, user }) => {
    await openLine();
    await user.paste(FIVE);
    await waitFor(() => expect(issue.held).toHaveLength(1));
    await user.keyboard("{Control>}z{/Control}");
    await waitFor(() => expect(issue.rows()).toEqual([]));
    issue.held[0]?.();
    await waitFor(() => expect(issue.times("Third.")).toBe(1));
    await waitFor(() => expect(unsavedWords()).toEqual([]));
    await waitFor(() => expect(issue.rows()).toEqual([]));
    expect(issue.times("Fourth.") + issue.times("Fifth.")).toBe(0);
    expect(issue.sent.filter(({ path }) => path.startsWith("DELETE"))).toHaveLength(3);
  });
});
