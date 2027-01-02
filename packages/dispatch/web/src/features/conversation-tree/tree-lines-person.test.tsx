import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderHookResult, render, renderHook, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, StrictMode } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { AnswerNotKeptError, ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { draftStoresSignedOut } from "../conversation/unsent-drafts";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import ConversationTreeTab from "./ConversationTreeTab";
import type { ConversationNode } from "./conversation-wire";
import { keptLinesEntry, rowLineKey } from "./kept-lines";
import {
  conversationPage,
  IDS,
  KEY,
  onShortWait,
  READ_MARK_ANSWERS,
  READER,
  treeNode,
} from "./tree-fixtures";
import {
  forgetTreeLineStores,
  type LinesPage,
  NEW_POST_PAUSE_MS,
  POST_PAUSE_MS,
  RETRY_MS,
  resetTreeLineStores,
  treeLineStore,
} from "./tree-line-store";
import { keepLines, type Line, type LineKind, readLines, rowLine } from "./tree-lines";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";
import { type TreeLines, useTreeLines } from "./useTreeLines";

const opened = new Set<{ shut: boolean }>();

const served = new Set<{ readonly nodes: readonly ConversationNode[] }>();

afterEach(() => {
  window.localStorage.clear();
  for (const shown of opened) shown.shut = true;
  opened.clear();
  served.clear();
});

interface Sent {
  readonly words: string;
  readonly key: string;
  readonly login: string | undefined;
  readonly method: string;
  readonly path: string;
  readonly under: string | undefined;
  readonly wordsAt: string | undefined;
}

type Answer = () => Promise<unknown>;

const lost: Answer = async () => {
  await Bun.sleep(1);
  throw new SendStoppedError();
};

const refused =
  (status: number, code: string): Answer =>
  async () => {
    await Bun.sleep(1);
    throw new ApiError(status, { code, error: "signed in as bob" });
  };

interface SentBody {
  readonly body?: string;
  readonly question?: string;
  readonly under?: string;
  readonly ops?: readonly { readonly text?: string }[];
  readonly words_revision?: string;
}

interface HeldWords {
  readonly revision: number;
  readonly text: string;
}

const WORDS_EDITS = [
  ["comment", /^\/api\/v1\/comments\/([^/]+)$/u],
  ["ask", /^\/api\/v2\/asks\/([^/]+)$/u],
] as const;

function editedWords({ method, path }: { readonly method: string; readonly path: string }) {
  if (method !== "PATCH") return undefined;
  for (const [kind, route] of WORDS_EDITS) {
    const id = route.exec(path)?.[1];
    if (id !== undefined) return `dispatch://${kind}/${decodeURIComponent(id)}`;
  }
  return undefined;
}

function server(answer: Answer) {
  const sent: Sent[] = [];
  const refusedAt: Sent[] = [];
  const state = { answer };
  const written = new Map<string, HeldWords>();
  const answered = new Map<string, unknown>();
  const held = (address: string): HeldWords | undefined => {
    let now = written.get(address);
    for (const { nodes } of served) {
      for (const node of nodes) {
        const at = node.words_revision;
        if (`dispatch://${node.kind}/${node.id}` !== address || at === undefined) continue;
        if (Number(at) > (now?.revision ?? 0)) now = { revision: Number(at), text: node.text };
      }
    }
    return now;
  };
  const send = spyOn(api, "send").mockImplementation((async (
    request: { readonly body: SentBody; readonly method: string; readonly path: string },
    bounds: { readonly key: string; readonly login?: string }
  ) => {
    const words = request.body.body ?? request.body.question ?? request.body.ops?.[0]?.text ?? "";
    const one = {
      key: bounds.key,
      login: bounds.login,
      method: request.method,
      path: request.path,
      under: request.body.under,
      words,
      wordsAt: request.body.words_revision,
    };
    sent.push(one);
    if (answered.has(bounds.key)) return answered.get(bounds.key);
    let given = await state.answer();
    const address = editedWords(request);
    if (address !== undefined) {
      const now = held(address);
      const at = request.body.words_revision;
      if (at !== undefined && now !== undefined && at !== String(now.revision)) {
        refusedAt.push(one);
        throw new ApiError(409, {
          code: "NODE_CHANGED",
          current_words_revision: String(now.revision),
          error: "The words changed since that words_revision.",
          node: address,
        } as never);
      }
      if (typeof given === "object" && given !== null) {
        const revision = (now?.revision ?? Number(at ?? 1)) + 1;
        written.set(address, { revision, text: words });
        given = { ...given, words_revision: String(revision) };
      }
    }
    answered.set(bounds.key, given);
    return given;
  }) as never);
  return {
    refusedAt,
    restore: () => send.mockRestore(),
    sent,
    state,
    wordsOf: (address: string) => held(address)?.text,
  };
}

interface Shown {
  readonly at: number;
}

type View = RenderHookResult<TreeLines, Shown>;

let readings = 0;

const READ_MS = 5;

function open(
  login: string,
  {
    nodes = [],
    onCreated,
    strict = false,
  }: {
    readonly nodes?: ConversationNode[];
    readonly onCreated?: Parameters<typeof useTreeLines>[0]["onCreated"];
    readonly strict?: boolean;
  } = {}
) {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  const tree = { nodes };
  served.add(tree);
  const treeNow = { current: assembleTree(tree.nodes) };
  const reads = { count: 0 };
  readings += 1;
  const shown = { at: readings, shut: false };
  opened.add(shown);
  const readAgain = () => {
    reads.count += 1;
    setTimeout(() => {
      if (shown.shut) return;
      treeNow.current = assembleTree(tree.nodes);
      readings += 1;
      shown.at = readings;
      act(() => view.rerender({ at: shown.at }));
    }, READ_MS);
  };
  const view: View = renderHook(
    ({ at }: Shown) =>
      useTreeLines({ issueKey: KEY, login, onCreated, readAgain, readAt: at, treeNow }),
    {
      initialProps: { at: shown.at },
      wrapper: ({ children }: { readonly children: ReactNode }) => {
        const shownTree = <QueryClientProvider client={client}>{children}</QueryClientProvider>;
        return strict ? <StrictMode>{shownTree}</StrictMode> : shownTree;
      },
    }
  );
  const unmount = view.unmount;
  view.unmount = () => {
    shown.shut = true;
    unmount();
  };
  return { client, reads, tree, view };
}

function writeOne(view: View, words: string, kind: LineKind = "post"): string {
  let key = "";
  act(() => {
    key = view.result.current.open({ after: null, parent: null }, kind);
  });
  act(() => view.result.current.type(key, words));
  act(() => view.result.current.leave(key));
  return key;
}

function writeUnder(view: View, parent: string, words: string): string {
  let key = "";
  act(() => {
    key = view.result.current.open({ after: null, parent });
  });
  act(() => view.result.current.type(key, words));
  act(() => view.result.current.leave(key));
  return key;
}

const wordsOf = (view: View) => view.result.current.lines.map((line) => line.text);

const rest = (ms: number) => act(() => Bun.sleep(ms));

const SHORT_WAIT_MS = 500;

const onShortRetry = (body: () => Promise<void>) => onShortWait(RETRY_MS[0], SHORT_WAIT_MS, body);

const SHORT_WATCH_MS = 100;

const onShortWatch = async (body: () => Promise<void>) => {
  const noSpread = spyOn(Math, "random").mockReturnValue(0);
  try {
    await onShortWait(WATCHER_MARGIN_MS, SHORT_WATCH_MS, () =>
      onShortWait(WATCHER_SETTLE_MS, SHORT_WATCH_MS, body)
    );
  } finally {
    noSpread.mockRestore();
  }
};

test("a line whose send got no answer and a draft never sent are shown to their own person alone: bob sees and sends neither, and alice finds both and sends the first again as herself under its first key", async () => {
  const { restore, sent, state } = server(lost);
  try {
    const alice = open("alice");
    writeOne(alice.view, "Alice's line.");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.login).toBe("alice");
    act(() => {
      const draft = alice.view.result.current.open({ after: null, parent: null });
      alice.view.result.current.type(draft, "Alice's draft.");
    });
    alice.view.unmount();

    const bob = open("bob");
    await rest(20);
    expect(wordsOf(bob.view)).toEqual([]);
    expect(sent).toHaveLength(1);
    bob.view.unmount();

    state.answer = () => Promise.resolve({ id: "c1" });
    const again = open("alice");
    expect(wordsOf(again.view).sort()).toEqual(["Alice's draft.", "Alice's line."]);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toEqual(sent[0] as Sent);
    await rest(20);
    expect(sent, "the draft goes out only when its person leaves it").toHaveLength(2);
    again.view.unmount();
  } finally {
    restore();
  }
});

for (const [what, answer] of [
  ["got no answer", lost],
  [
    "was refused",
    () => Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "It takes no post." })),
  ],
] as const) {
  test(`a draft never sent stands in the open field when the tree opens again, also when a line whose send ${what} stands after it`, async () => {
    const { restore, sent, state } = server(answer);
    const place = { after: "comment/c0", parent: null };
    try {
      const first = open("alice");
      let asked = "";
      let draft = "";
      act(() => {
        asked = first.view.result.current.open(place);
      });
      act(() => first.view.result.current.type(asked, "Asked to save."));
      act(() => first.view.result.current.leave(asked));
      await waitFor(() => expect(sent).toHaveLength(1));
      await waitFor(() => expect(first.view.result.current.lines[0]?.failed).toBeDefined());
      act(() => {
        draft = first.view.result.current.open(place);
      });
      act(() => first.view.result.current.type(draft, "Never sent."));
      expect(wordsOf(first.view)).toEqual(["Never sent.", "Asked to save."]);
      first.view.unmount();

      state.answer = () => Promise.resolve({ id: "c1" });
      const again = open("alice");
      expect(again.view.result.current.live, "the draft stands in the open field").toBe(draft);
      if (answer === lost) {
        await waitFor(() => expect(sent).toHaveLength(2));
        expect(sent[1]).toEqual(sent[0] as Sent);
      }
      act(() => again.view.result.current.leave(draft));
      await waitFor(() => expect(sent.map((one) => one.words)).toContain("Never sent."));
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

for (const last of ["the edit", "the send"] as const) {
  test(`an edit of a saved row never sent and a line whose send got no answer, ${last} last: when the tree opens again, the edit stands in the open field, never in a closed row with nothing said`, async () => {
    const saved = treeNode({
      author: [READER],
      id: "c-saved",
      kind: "comment",
      text: "Saved.",
      words_revision: "1",
    });
    const row = assembleTree([saved]).rows.get("comment/c-saved");
    const line = row === undefined ? undefined : rowLine(row);
    if (line === undefined) throw new Error("the saved post makes no line");
    const { restore, sent, state } = server(lost);
    try {
      const first = open("alice", { nodes: [saved] });
      writeOne(first.view, "Asked to save.");
      await waitFor(() => expect(sent).toHaveLength(1));
      act(() => first.view.result.current.reopen(line.key));
      act(() => first.view.result.current.write(line, "Saved. Mine."));
      expect(wordsOf(first.view)).toEqual(["Asked to save.", "Saved. Mine."]);
      first.view.unmount();
      if (last === "the send") keepLines("alice", KEY, [...readLines("alice", KEY)].reverse());
      forgetTreeLineStores();

      state.answer = () => Promise.resolve({ id: "c1" });
      const again = open("alice", { nodes: [saved] });
      const standing = again.view.result.current.live;
      await waitFor(() =>
        expect(sent.filter((one) => one.words === "Asked to save.")).toHaveLength(2)
      );
      expect(standing, "the edit stands in the open field").toBe(line.key);
      expect(again.view.result.current.lines.find((each) => each.key === line.key)?.text).toBe(
        "Saved. Mine."
      );
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("a row that was sent and has no more words does not open when the tree opens again: it goes out by itself", async () => {
  const { restore, sent, state } = server(lost);
  try {
    const alice = open("alice");
    writeOne(alice.view, "Alice's line.");
    await waitFor(() => expect(sent).toHaveLength(1));
    alice.view.unmount();

    state.answer = () => Promise.resolve({ id: "c1" });
    const again = open("alice");
    expect(again.view.result.current.live).toBeNull();
    await waitFor(() => expect(again.view.result.current.lines[0]?.stored?.id).toBe("c1"));
    expect(sent[1]).toEqual(sent[0] as Sent);
    again.view.unmount();
  } finally {
    restore();
  }
});

for (const [status, code] of [
  [409, "LOGIN_CHANGED"],
  [401, "UNAUTHORIZED"],
] as const) {
  test(`a send refused as ${code} leaves the line and its key as they were, sends nothing more, and asks who is signed in`, async () => {
    const { restore, sent, state } = server(refused(status, code));
    try {
      const alice = open("alice");
      writeOne(alice.view, "Alice's line.");
      const whoami = () => alice.client.getQueryState(["whoami"])?.isInvalidated;
      expect(whoami()).toBe(false);
      await waitFor(() => expect(whoami()).toBe(true));
      await rest(50);
      expect(sent).toHaveLength(1);
      expect(alice.view.result.current.lines[0]?.failed).toBeUndefined();
      alice.view.unmount();

      state.answer = () => Promise.resolve({ id: "c1" });
      const again = open("alice");
      expect(wordsOf(again.view)).toEqual(["Alice's line."]);
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(sent[1]?.key).toBe(sent[0]?.key as string);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("a person's lines leave at their sign-out, another person's stay, and an answer that comes after it brings none back", async () => {
  const late = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(lost);
  try {
    const bob = open("bob");
    writeOne(bob.view, "Bob's line.");
    await waitFor(() => expect(sent).toHaveLength(1));
    bob.view.unmount();

    state.answer = () => late.promise;
    const alice = open("alice");
    writeOne(alice.view, "Alice's line.");
    await waitFor(() => expect(sent).toHaveLength(2));
    alice.view.unmount();
    draftStoresSignedOut(alice.client, "alice");
    late.resolve({ id: "c1" });
    await rest(20);

    const kept = Object.values({ ...window.localStorage }).join("\n");
    expect(kept).toContain("Bob's line.");
    expect(kept).not.toContain("Alice's line.");
  } finally {
    restore();
  }
});

test("an answer that comes after its page was left keeps the lines written since", async () => {
  const late = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(() => late.promise);
  try {
    const first = open("alice");
    writeOne(first.view, "The first line.");
    await waitFor(() => expect(sent).toHaveLength(1));
    first.view.unmount();

    state.answer = lost;
    const second = open("alice");
    writeOne(second.view, "The second line.");
    await waitFor(() => expect(sent).toHaveLength(3));
    second.view.unmount();
    late.resolve({ id: "c1" });
    await rest(20);

    const third = open("alice");
    expect(wordsOf(third.view)).toEqual(["The first line.", "The second line."]);
    third.view.unmount();
  } finally {
    restore();
  }
});

for (const [what, answer] of [
  ["got no answer", lost],
  ["was refused", refused(403, "FORBIDDEN")],
] as const) {
  test(`an edit of a stored line that ${what} is not sent again at once`, async () => {
    const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
    try {
      const alice = open("alice");
      const key = await storedLine(alice, "The line.");
      state.answer = answer;
      act(() => alice.view.result.current.type(key, "The line, in other words."));
      act(() => alice.view.result.current.leave(key));
      await rest(200);
      expect(sent.map(({ method }) => method)).toEqual(["POST", "PATCH"]);
      expect(alice.view.result.current.lines[0]?.failed).toBeDefined();
      alice.view.unmount();
    } finally {
      restore();
    }
  });
}

async function storedLine(
  { tree, view }: Pick<ReturnType<typeof open>, "tree" | "view">,
  words: string,
  kind: "post" | "question" = "post"
): Promise<string> {
  const key = writeOne(view, words, kind);
  tree.nodes = [madeRow(kind, words, "c1")];
  await waitFor(() =>
    expect(view.result.current.lines[0]?.stored).toMatchObject({
      id: "c1",
      kind: kind === "post" ? "comment" : "ask",
    })
  );
  await rest(READ_MS * 3);
  return key;
}

function rewrite(view: View, key: string, words: string): void {
  act(() => view.result.current.type(key, words));
  act(() => view.result.current.leave(key));
}

for (const [what, answer] of [
  ["got no answer", lost],
  ["met its own earlier send, still running", refused(409, "KEY_IN_FLIGHT")],
] as const) {
  test(`a new line that ${what} is tried again later under its first key`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(answer);
      try {
        const alice = open("alice");
        writeOne(alice.view, "The line.");
        await waitFor(() => expect(sent).toHaveLength(1));
        state.answer = () => Promise.resolve({ id: "c1" });
        await waitFor(() => expect(sent).toHaveLength(2), { timeout: 5_000 });
        expect(sent[1]).toEqual(sent[0] as Sent);
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.stored).toEqual({ id: "c1", kind: "comment" })
        );
        alice.view.unmount();
      } finally {
        restore();
      }
    }));

  test(`an edit that ${what} is tried again later under its first key`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
      try {
        const alice = open("alice");
        const key = await storedLine(alice, "The line.");
        state.answer = answer;
        rewrite(alice.view, key, "The line, in other words.");
        await waitFor(() => expect(sent).toHaveLength(2));
        state.answer = () => Promise.resolve({ id: "c1" });
        await waitFor(() => expect(sent).toHaveLength(3), { timeout: 5_000 });
        expect(sent[2]).toEqual(sent[1] as Sent);
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.savedText).toBe("The line, in other words.")
        );
        await rest(50);
        expect(sent).toHaveLength(3);
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

for (const [what, answer] of [
  ["got no answer", lost],
  ["met another person's sign-in", refused(409, "LOGIN_CHANGED")],
] as const) {
  test(`an edit that ${what} goes out again under its first key when its person opens the page again`, async () => {
    const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
    try {
      const alice = open("alice");
      const key = await storedLine(alice, "Alice's line.");
      state.answer = answer;
      rewrite(alice.view, key, "Alice's other words.");
      await waitFor(() => expect(sent).toHaveLength(2));
      await rest(20);
      alice.view.unmount();

      const bob = open("bob");
      await rest(20);
      expect(sent).toHaveLength(2);
      bob.view.unmount();

      state.answer = () => Promise.resolve({ id: "c1" });
      const again = open("alice");
      expect(wordsOf(again.view)).toEqual(["Alice's other words."]);
      await waitFor(() => expect(sent).toHaveLength(3));
      expect(sent[2]).toEqual(sent[1] as Sent);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("a refused edit is not sent again when the page opens, and other words go out under a key of their own", async () => {
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const alice = open("alice");
    const key = await storedLine(alice, "The line.");
    state.answer = refused(403, "FORBIDDEN");
    rewrite(alice.view, key, "Refused words.");
    await waitFor(() => expect(alice.view.result.current.lines[0]?.failed).toBeDefined());
    alice.view.unmount();

    state.answer = () => Promise.resolve({ id: "c1" });
    const again = open("alice", { nodes: [madeRow("post", "The line.", "c1")] });
    await rest(20);
    expect(sent).toHaveLength(2);
    rewrite(again.view, key, "Other words.");
    await waitFor(() => expect(sent).toHaveLength(3));
    expect(sent[2]?.words).toBe("Other words.");
    expect(sent[2]?.key).not.toBe(sent[1]?.key as string);
    again.view.unmount();
  } finally {
    restore();
  }
});

test("words written after an edit that got no answer go out after that edit is sent again under its first key, also when they are the saved ones, so the edit arriving late writes over nothing", async () => {
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const alice = open("alice");
    const key = await storedLine(alice, "The line.");
    state.answer = lost;
    rewrite(alice.view, key, "Other words.");
    await waitFor(() => expect(sent).toHaveLength(2));
    await rest(20);
    state.answer = () => Promise.resolve({ id: "c1" });
    rewrite(alice.view, key, "The line.");
    await waitFor(() => expect(sent).toHaveLength(4));
    expect(sent[2]).toEqual(sent[1] as Sent);
    expect(sent[3]?.words).toBe("The line.");
    expect(sent[3]?.key).not.toBe(sent[1]?.key as string);
    await rest(50);
    expect(sent).toHaveLength(4);
    alice.view.unmount();
  } finally {
    restore();
  }
});

for (const what of ["a new line", "an edit"] as const) {
  test(`${what} whose send fails after the page was left is not tried again until the page opens`, async () => {
    const late = Promise.withResolvers<unknown>();
    const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
    try {
      const alice = open("alice");
      const key = what === "an edit" ? await storedLine(alice, "The line.") : undefined;
      const before = sent.length;
      state.answer = () => late.promise;
      if (key === undefined) writeOne(alice.view, "The words.");
      else rewrite(alice.view, key, "The words.");
      await waitFor(() => expect(sent).toHaveLength(before + 1));
      alice.view.unmount();
      await onFakeClock(async () => {
        late.reject(new SendStoppedError());
        state.answer = () => Promise.resolve({ id: "c1" });
        await tick(2_500);
      });
      expect(sent).toHaveLength(before + 1);

      const again = open("alice");
      expect(wordsOf(again.view)).toEqual(["The words."]);
      await waitFor(() => expect(sent).toHaveLength(before + 2));
      expect(sent[before + 1]).toEqual(sent[before] as Sent);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

const made =
  (kind: LineKind): Answer =>
  () =>
    Promise.resolve(
      kind === "requirement"
        ? { nodes: [{ address: `dispatch://requirement/${IDS.r1}`, revision: "1" }] }
        : { id: "c1" }
    );

const running: Answer = async () => {
  await Bun.sleep(1);
  throw new ApiError(409, { code: "KEY_IN_FLIGHT", error: "The first try still runs." }, 1_000);
};

for (const kind of ["post", "question", "requirement"] as const) {
  test(`a new ${kind} whose send meets an earlier try still running is tried again under its key and is stored`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(running);
      try {
        const alice = open("alice");
        writeOne(alice.view, `The ${kind}.`, kind);
        await waitFor(() => expect(sent).toHaveLength(1));
        state.answer = made(kind);
        await waitFor(() => expect(sent).toHaveLength(2), { timeout: 5_000 });
        expect(sent[1]).toEqual(sent[0] as Sent);
        await waitFor(() => expect(alice.view.result.current.lines[0]?.stored).toBeDefined());
        expect(alice.view.result.current.lines[0]?.failed).toBeUndefined();
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

for (const kind of ["post", "question"] as const) {
  test(`an edit of a ${kind} whose send meets an earlier try still running is tried again under its key and is saved`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(made(kind));
      try {
        const alice = open("alice");
        const key = await storedLine(alice, `The ${kind}.`, kind);
        state.answer = running;
        rewrite(alice.view, key, `The ${kind}, in other words.`);
        await waitFor(() => expect(sent).toHaveLength(2));
        state.answer = made(kind);
        await waitFor(() => expect(sent).toHaveLength(3), { timeout: 5_000 });
        expect(sent[2]).toEqual(sent[1] as Sent);
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.savedText).toBe(`The ${kind}, in other words.`)
        );
        expect(alice.view.result.current.lines[0]?.failed).toBeUndefined();
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

const committed: Answer = async () => {
  await Bun.sleep(1);
  throw new ApiError(409, { code: "KEY_COMMITTED", error: "Made before its answer was lost." });
};

const notKept: Answer = async () => {
  await Bun.sleep(1);
  throw new AnswerNotKeptError("ANSWER_NOT_KEPT", 201, "Made; its answer was not kept.");
};

const STORED = { post: "comment", question: "ask", requirement: "requirement" } as const;

function madeRow(
  kind: keyof typeof STORED,
  words: string,
  id: string = IDS.r2,
  parent: ConversationNode | null = null,
  wordsRevision = "1"
): ConversationNode {
  return treeNode(
    {
      author: [READER],
      id,
      kind: STORED[kind],
      made_at: "2026-12-30T10:00:00Z",
      text: words,
      ...(kind === "requirement" ? {} : { words_revision: wordsRevision }),
    },
    parent
  );
}

const newerRow = (kind: "post" | "question", id: string) =>
  madeRow(kind, "Newer words from elsewhere.", id, null, "2");

for (const [kind, landing, answer] of [
  ["post", "KEY_COMMITTED", committed],
  ["question", "KEY_COMMITTED", committed],
  ["requirement", "KEY_COMMITTED", committed],
  ["post", "ANSWER_NOT_KEPT", notKept],
] as const) {
  test(`a new ${kind} whose second try is answered ${landing} counts as saved: the tree is read again, the line gives way to the row that the read holds, and nothing sends it again or can undo it`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(lost);
      try {
        const made: string[] = [];
        const alice = open("alice", { onCreated: (_, { id }) => made.push(id) });
        writeOne(alice.view, `The ${kind}.`, kind);
        await waitFor(() => expect(sent).toHaveLength(1));
        const reads = alice.reads.count;
        alice.tree.nodes = [madeRow(kind, `The ${kind}.`)];
        state.answer = answer;
        await waitFor(() => expect(sent).toHaveLength(2), { timeout: 5_000 });
        await waitFor(() => expect(wordsOf(alice.view)).toEqual([]));
        expect(alice.reads.count).toBeGreaterThan(reads);
        expect(made).toEqual([]);
        alice.view.unmount();

        const again = open("alice");
        await rest(50);
        expect(sent).toHaveLength(2);
        again.view.unmount();
      } finally {
        restore();
      }
    }));
}

test("a new post answered KEY_COMMITTED whose row the next read of the tree does not hold leaves the lines, and nothing sends it again", () =>
  onShortRetry(async () => {
    const { restore, sent, state } = server(lost);
    try {
      const alice = open("alice");
      writeOne(alice.view, "The post.");
      await waitFor(() => expect(sent).toHaveLength(1));
      state.answer = committed;
      await waitFor(() => expect(sent).toHaveLength(2), { timeout: 5_000 });
      await waitFor(() => expect(wordsOf(alice.view)).toEqual([]));
      alice.view.unmount();

      const again = open("alice");
      await rest(50);
      expect(wordsOf(again.view)).toEqual([]);
      expect(sent).toHaveLength(2);
      again.view.unmount();
    } finally {
      restore();
    }
  }));

for (const [kind, held] of [
  ["post", ["own"]],
  ["question", ["own"]],
  ["question", ["own", "twin"]],
  ["question", ["twin"]],
  ["question", []],
] as const) {
  test(`a reply under a new ${kind} whose answer was lost goes under no row, whether the next read holds ${held.join(" and ") || "none"} with its words: it stays under the line, which says why, and nothing can undo a row`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(lost);
      try {
        const made: string[] = [];
        const alice = open("alice", { onCreated: (_, { id }) => made.push(id) });
        const key = writeOne(alice.view, "Yes?", kind);
        await waitFor(() => expect(sent).toHaveLength(1));
        const reply = writeUnder(alice.view, key, "The reply.");
        await rest(20);
        expect(sent).toHaveLength(1);
        alice.tree.nodes = held.map((id) => madeRow(kind, "Yes?", id));
        state.answer = committed;
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.savedElsewhere)
        );
        act(() => alice.view.result.current.reopen(key));
        act(() => alice.view.result.current.leave(key));
        await rest(50);
        expect(sent).toHaveLength(2);
        expect(sent[1]).toEqual(sent[0] as Sent);
        expect(alice.view.result.current.lines).toMatchObject([
          { key, text: "Yes?" },
          { key: reply, parent: key, text: "The reply." },
        ]);
        expect(made).toEqual([]);
        alice.view.unmount();

        const again = open("alice");
        await rest(50);
        expect(sent).toHaveLength(2);
        expect(wordsOf(again.view)).toEqual(["Yes?", "The reply."]);
        act(() => again.view.result.current.leave(reply));
        state.answer = () => Promise.resolve({ id: "second" });
        rewrite(again.view, key, "Yes, or no?");
        await waitFor(() => expect(sent).toHaveLength(4));
        expect(sent[2]).toMatchObject({ method: "POST", words: "Yes, or no?" });
        expect(sent[3]).toMatchObject({
          under: `dispatch://${KEY}/${STORED[kind]}/second`,
          words: "The reply.",
        });
        again.view.unmount();
      } finally {
        restore();
      }
    }));
}

for (const order of ["first", "second"] as const) {
  test(`two new questions with the same words that both lost their answers keep the reply under each, also when the ${order} one hears first that it is stored`, async () => {
    const { restore, sent, state } = server(lost);
    try {
      const alice = open("alice");
      const first = writeOne(alice.view, "Yes?", "question");
      await waitFor(() => expect(sent).toHaveLength(1));
      const second = writeOne(alice.view, "Yes?", "question");
      await waitFor(() => expect(sent).toHaveLength(2));
      const replies = [
        writeUnder(alice.view, first, "The first reply."),
        writeUnder(alice.view, second, "The second reply."),
      ];
      alice.tree.nodes = [madeRow("question", "Yes?", "q1"), madeRow("question", "Yes?", "q2")];
      state.answer = committed;
      const noteOf = (key: string) =>
        alice.view.result.current.lines.find((line) => line.key === key)?.failed;
      for (const key of order === "first" ? [first, second] : [second, first]) {
        act(() => alice.view.result.current.leave(key));
        await waitFor(() => expect(noteOf(key)).toBe(TREE_WORDS.notes.savedElsewhere));
      }
      await rest(50);
      expect(sent).toHaveLength(4);
      const parentOf = (key: string) =>
        alice.view.result.current.lines.find((line) => line.key === key)?.parent;
      expect(replies.map(parentOf)).toEqual([first, second]);
      alice.view.unmount();
    } finally {
      restore();
    }
  });
}

test("a row written after a new question whose answer was lost goes out, while a reply under the question stays", () =>
  onShortRetry(async () => {
    const { restore, sent, state } = server(lost);
    try {
      const first = madeRow("post", "The first post.", "c1");
      const alice = open("alice", { nodes: [first] });
      let question = "";
      act(() => {
        question = alice.view.result.current.open(
          { after: "comment/c1", parent: null },
          "question"
        );
      });
      act(() => alice.view.result.current.type(question, "Yes?"));
      act(() => alice.view.result.current.leave(question));
      await waitFor(() => expect(sent).toHaveLength(1));
      writeUnder(alice.view, question, "The reply.");
      let next = "";
      act(() => {
        next = alice.view.result.current.open({ after: question, parent: null });
      });
      act(() => alice.view.result.current.type(next, "The next post."));
      act(() => alice.view.result.current.leave(next));
      await rest(20);
      expect(sent).toHaveLength(1);
      state.answer = () => {
        state.answer = () => Promise.resolve({ id: "c9" });
        return committed();
      };
      await waitFor(() => expect(sent).toHaveLength(3), { timeout: 5_000 });
      expect(sent[2]).toMatchObject({ under: `dispatch://${KEY}`, words: "The next post." });
      await rest(50);
      expect(sent).toHaveLength(3);
      expect(wordsOf(alice.view)).toContain("The reply.");
      alice.view.unmount();
    } finally {
      restore();
    }
  }));

for (const [kind, landing, answer] of [
  ["post", "KEY_COMMITTED", committed],
  ["question", "KEY_COMMITTED", committed],
  ["post", "ANSWER_NOT_KEPT", notKept],
] as const) {
  test(`an edit of a ${kind} whose second try is answered ${landing} counts as saved: its words are the saved ones, the tree is read again, and nothing says it failed or sends it again`, () =>
    onShortRetry(async () => {
      const { restore, sent, state } = server(made(kind));
      try {
        const alice = open("alice");
        const key = await storedLine(alice, `The ${kind}.`, kind);
        state.answer = lost;
        rewrite(alice.view, key, `The ${kind}, in other words.`);
        await waitFor(() => expect(sent).toHaveLength(2));
        const reads = alice.reads.count;
        state.answer = answer;
        await waitFor(() => expect(sent).toHaveLength(3), { timeout: 5_000 });
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.savedText).toBe(`The ${kind}, in other words.`)
        );
        const line = alice.view.result.current.lines[0];
        expect(line?.failed).toBeUndefined();
        expect(line?.edit).toBeUndefined();
        expect(alice.reads.count).toBeGreaterThan(reads);
        await rest(50);
        expect(sent).toHaveLength(3);
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

for (const leftAgain of [false, true]) {
  test(`a line written under a new post goes under it as soon as the post is stored, before the tree is read again${leftAgain ? ", also when the post was left again while its send was out" : ""}`, async () => {
    const late = Promise.withResolvers<unknown>();
    const { restore, sent, state } = server(() => late.promise);
    try {
      const alice = open("alice");
      const parent = writeOne(alice.view, "The post.");
      await waitFor(() => expect(sent).toHaveLength(1));
      if (leftAgain) {
        act(() => alice.view.result.current.reopen(parent));
        act(() => alice.view.result.current.leave(parent));
      }
      let child = "";
      act(() => {
        child = alice.view.result.current.open({ after: null, parent });
      });
      act(() => alice.view.result.current.type(child, "The reply."));
      act(() => alice.view.result.current.leave(child));
      expect(sent).toHaveLength(1);
      state.answer = made("post");
      late.resolve({ id: "c1" });
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(sent[1]).toMatchObject({
        method: "POST",
        under: `dispatch://${KEY}/comment/c1`,
        words: "The reply.",
      });
      await rest(50);
      expect(sent).toHaveLength(2);
      expect(alice.view.result.current.lines.find((line) => line.key === child)?.failed).toBe(
        undefined
      );
      alice.view.unmount();
    } finally {
      restore();
    }
  });
}

function keptOf(login: string): readonly string[] {
  return Object.keys(window.localStorage).filter((name) =>
    name.startsWith(`dispatch.tree-lines.v2:${login}:`)
  );
}

const editInFlight = (
  { tree, view }: Pick<ReturnType<typeof open>, "tree" | "view">,
  state: { answer: Answer },
  sent: readonly Sent[]
) =>
  onShortWait(NEW_POST_PAUSE_MS, SHORT_WAIT_MS, () =>
    onShortWait(POST_PAUSE_MS, SHORT_WAIT_MS, async () => {
      const live = () => view.result.current;
      let key = "";
      act(() => {
        key = live().open({ after: null, parent: null });
      });
      act(() => live().type(key, "Saved"));
      tree.nodes = [madeRow("post", "Saved", "c1")];
      await waitFor(() =>
        expect(live().lines[0]?.stored).toMatchObject({ id: "c1", kind: "comment" })
      );
      await rest(READ_MS * 3);
      expect(live().live).toBe(key);
      const first = Promise.withResolvers<unknown>();
      state.answer = () => first.promise;
      act(() => live().type(key, "First edit"));
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(sent[1]?.words).toBe("First edit");
      rewrite(view, key, "Latest edit");
      expect(sent).toHaveLength(2);
      return { first, key };
    })
  );

test("a new post whose date picker is open sends nothing at its pause and goes out at a pause once the picker closes, and a page left with the picker open holds no line", () =>
  onShortWait(NEW_POST_PAUSE_MS, SHORT_WAIT_MS, async () => {
    const { restore, sent } = server(() => Promise.resolve({ id: "c1" }));
    try {
      const alice = open("alice");
      const pickDateIn = (words: string): string => {
        let key = "";
        act(() => {
          key = alice.view.result.current.open({ after: null, parent: null });
        });
        act(() => alice.view.result.current.type(key, words));
        act(() => alice.view.result.current.holdDatePicker(key, true));
        return key;
      };
      const first = pickDateIn("Due @date");
      await rest(SHORT_WAIT_MS * 1.5);
      expect(sent).toEqual([]);
      act(() => alice.view.result.current.holdDatePicker(first, false));
      await waitFor(() => expect(sent).toHaveLength(1));
      expect(sent[0]?.words).toBe("Due @date");
      act(() => alice.view.result.current.leave(first));

      const second = pickDateIn("Then @date");
      alice.view.unmount();
      const again = open("alice");
      act(() => again.view.result.current.leave(second));
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(sent[1]?.words).toBe("Then @date");
      again.view.unmount();
    } finally {
      restore();
    }
  }));

test("an edit asked to save again while its send is out, whose send then fails after the page was left, sends nothing until the page opens again", async () => {
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const alice = open("alice");
    const { first, key } = await editInFlight(alice, state, sent);
    alice.view.unmount();
    state.answer = () => Promise.resolve({ id: "c1" });
    first.reject(new SendStoppedError());
    await rest(50);
    expect(sent).toHaveLength(2);

    const again = open("alice", { nodes: [madeRow("post", "Saved", "c1")] });
    await waitFor(() => expect(sent).toHaveLength(4));
    expect(sent[2]).toEqual(sent[1] as Sent);
    expect(sent[3]?.words).toBe("Latest edit");
    await rest(50);
    expect(sent).toHaveLength(4);
    const line = again.view.result.current.lines.find((each) => each.key === key);
    expect([line?.savedText, line?.edit, line?.failed]).toEqual([
      "Latest edit",
      undefined,
      undefined,
    ]);
    again.view.unmount();
  } finally {
    restore();
  }
});

test("an edit whose page is left and opened again while its send is out is not sent again, and its later words go out once, under the key the browser keeps", async () => {
  const newer = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const oldEditor = open("alice");
    const { first, key } = await editInFlight(oldEditor, state, sent);
    oldEditor.view.unmount();

    state.answer = () => newer.promise;
    const newEditor = open("alice", { nodes: [madeRow("post", "Saved", "c1")] });
    await rest(50);
    expect(sent).toHaveLength(2);
    expect(newEditor.view.result.current.sending.has(key)).toBe(true);
    await act(async () => first.resolve({ id: "c1" }));
    await waitFor(() => expect(sent).toHaveLength(3));
    expect(sent[2]?.words).toBe("Latest edit");
    const kept = JSON.parse(
      window.localStorage.getItem(`dispatch.tree-lines.v2:alice:${KEY}`) ?? "[]"
    ) as { edit?: { key: string } }[];
    expect(kept[0]?.edit?.key).toBe(sent[2]?.key as string);
    await act(async () => newer.resolve({ id: "c1" }));
    await rest(50);
    expect(sent.filter(({ words }) => words === "Latest edit")).toHaveLength(1);
    expect(newEditor.view.result.current.lines[0]?.savedText).toBe("Latest edit");
    newEditor.view.unmount();
  } finally {
    restore();
  }
});

for (const when of ["while that tab's edit is out", "after that tab's edit is saved"] as const) {
  test(`an answer to an edit that a second tab of the same person has since replaced, ${when}, changes nothing there and sends nothing`, () =>
    onShortWatch(async () => {
      const replay = Promise.withResolvers<unknown>();
      const newer = Promise.withResolvers<unknown>();
      const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
      try {
        const oldTab = open("alice");
        const { first } = await editInFlight(oldTab, state, sent);
        forgetTreeLineStores();
        state.answer = () => replay.promise;
        const newTab = open("alice", { nodes: [madeRow("post", "Saved", "c1")] });
        await waitFor(() => expect(sent).toHaveLength(3));
        expect(sent[2]).toEqual(sent[1] as Sent);
        state.answer = () => newer.promise;
        await act(async () => replay.resolve({ id: "c1" }));
        await waitFor(() => expect(sent).toHaveLength(4));
        expect(sent[3]?.words).toBe("Latest edit");
        const newerKey = sent[3]?.key;

        if (when.startsWith("after")) {
          act(() =>
            newTab.view.result.current.reopen(newTab.view.result.current.lines[0]?.key ?? "")
          );
          await act(async () => newer.resolve({ id: "c1" }));
          await waitFor(() =>
            expect(newTab.view.result.current.lines[0]?.savedText).toBe("Latest edit")
          );
        }
        await act(async () => first.resolve({ id: "c1" }));
        await rest(50);
        const kept = JSON.parse(
          window.localStorage.getItem(`dispatch.tree-lines.v2:alice:${KEY}`) ?? "[]"
        ) as { edit?: { key: string } }[];
        expect(sent).toHaveLength(4);
        expect(kept[0]?.edit?.key).toBe(when.startsWith("after") ? undefined : newerKey);
        oldTab.view.unmount();
        newTab.view.unmount();
      } finally {
        restore();
      }
    }));
}

test("the answer of an edit the person emptied changes nothing once a second tab has saved newer words", async () => {
  const held = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const oldTab = open("alice");
    const key = await storedLine(oldTab, "The line.");
    state.answer = () => held.promise;
    rewrite(oldTab.view, key, "The line, emptied next.");
    await waitFor(() => expect(sent).toHaveLength(2));
    act(() => oldTab.view.result.current.reopen(key));
    rewrite(oldTab.view, key, "");
    forgetTreeLineStores();
    state.answer = () => Promise.resolve({ id: "c1" });
    const newTab = open("alice", { nodes: [madeRow("post", "Saved", "c1")] });
    const row = {
      after: null,
      key: rowLineKey("comment/c1"),
      kind: "post",
      parent: null,
      savedText: "The line.",
      stored: { id: "c1", kind: "comment", revision: "1" },
      text: "The line.",
    } as const;
    act(() => newTab.view.result.current.write(row, "The line, from the second tab."));
    act(() => newTab.view.result.current.leave(row.key));
    await waitFor(() =>
      expect(newTab.view.result.current.lines[0]?.savedText).toBe("The line, from the second tab.")
    );
    expect(sent).toHaveLength(3);

    await act(async () => held.resolve({ id: "c1" }));
    await rest(50);
    expect(sent).toHaveLength(3);
    oldTab.view.unmount();
    newTab.view.unmount();
  } finally {
    restore();
  }
});

test("words begun in one tab and finished there are sent once, also when a second tab that shows them is left after it", async () => {
  const { restore, sent } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const first = open("alice");
    let key = "";
    act(() => {
      key = first.view.result.current.open({ after: null, parent: null });
    });
    act(() => first.view.result.current.type(key, "Ship it only"));
    forgetTreeLineStores();
    const second = open("alice");
    expect(second.view.result.current.live).toBe(key);
    expect(wordsOf(second.view)).toEqual(["Ship it only"]);
    rewrite(first.view, key, "Ship it only if the gate holds.");
    await waitFor(() => expect(first.view.result.current.lines[0]?.stored?.id).toBe("c1"));

    act(() => second.view.result.current.leave(key));
    await rest(50);
    expect(sent.map((each) => each.words)).toEqual(["Ship it only if the gate holds."]);
    expect(wordsOf(second.view)).toEqual(["Ship it only if the gate holds."]);
    first.view.unmount();
    second.view.unmount();
  } finally {
    restore();
  }
});

for (const what of ["a new post", "an edit of a post"] as const) {
  test(`${what} whose send is out when the page is left and opened again is not sent again, and its one answer shows it saved on the page opened again`, async () => {
    const late = Promise.withResolvers<unknown>();
    const { restore, sent, state } = server(made("post"));
    try {
      const first = open("alice");
      let key = "";
      const words = what === "a new post" ? "The post." : "The post, in other words.";
      if (what === "a new post") {
        state.answer = () => late.promise;
        key = writeOne(first.view, words);
      } else {
        key = await storedLine(first, "The post.");
        state.answer = () => late.promise;
        rewrite(first.view, key, words);
      }
      const count = what === "a new post" ? 1 : 2;
      await waitFor(() => expect(sent).toHaveLength(count));
      first.view.unmount();

      const again = open("alice");
      await rest(50);
      expect(sent).toHaveLength(count);
      expect(again.view.result.current.sending.has(key)).toBe(true);
      await act(async () => late.resolve({ id: "c1" }));
      await waitFor(() => expect(again.view.result.current.sending.has(key)).toBe(false));
      const line = again.view.result.current.lines.find((each) => each.key === key);
      const stored = { id: "c1", kind: "comment" } as const;
      expect([line?.stored, line?.savedText, line?.failed, line?.edit]).toEqual([
        what === "a new post" ? stored : { ...stored, revision: "2" },
        words,
        undefined,
        undefined,
      ]);
      await rest(50);
      expect(sent).toHaveLength(count);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("an explicit sign-out while a send is out leaves nothing of that person in the browser, and the answer that comes after it sends and keeps nothing", async () => {
  const late = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(made("post"));
  try {
    const alice = open("alice");
    const key = await storedLine(alice, "The post.");
    state.answer = () => late.promise;
    rewrite(alice.view, key, "The post, in other words.");
    await waitFor(() => expect(sent).toHaveLength(2));
    rewrite(alice.view, key, "The post, in newer words.");
    act(() => draftStoresSignedOut(alice.client, "alice"));
    expect(keptOf("alice")).toEqual([]);
    await act(async () => late.resolve({ id: "c1" }));
    await rest(50);
    expect([keptOf("alice"), sent.length, wordsOf(alice.view)]).toEqual([[], 2, []]);
    alice.view.unmount();
  } finally {
    restore();
  }
});

test("an explicit sign-out in one tab ends the person's lines in another tab of the same browser: its answer and its timer keep nothing and send nothing", async () => {
  const late = Promise.withResolvers<unknown>();
  const { restore, sent, state } = server(() => late.promise);
  try {
    const other = open("alice");
    writeOne(other.view, "The first post.");
    await waitFor(() => expect(sent).toHaveLength(1));
    state.answer = lost;
    writeOne(other.view, "The second post.");
    await waitFor(() => expect(sent).toHaveLength(2));
    await rest(20);
    forgetTreeLineStores();
    state.answer = () => new Promise<unknown>(() => undefined);
    const here = open("alice");
    await waitFor(() => expect(sent).toHaveLength(4));
    act(() => draftStoresSignedOut(here.client, "alice"));
    here.view.unmount();
    await act(async () => late.resolve({ id: "c1" }));
    await rest(2_500);
    expect([keptOf("alice"), sent.length, wordsOf(other.view)]).toEqual([[], 4, []]);
    other.view.unmount();
  } finally {
    restore();
  }
});

test("a line whose send got no answer goes out once when the tree opens in strict mode, where React mounts it twice", async () => {
  const { restore, sent } = server(lost);
  try {
    const alice = open("alice");
    writeOne(alice.view, "The post.");
    await waitFor(() => expect(sent).toHaveLength(1));
    await rest(20);
    alice.view.unmount();
    const again = open("alice", { strict: true });
    await waitFor(() => expect(sent).toHaveLength(2));
    await rest(50);
    expect(sent).toHaveLength(2);
    expect(sent[1]?.key).toBe(sent[0]?.key as string);
    again.view.unmount();
  } finally {
    restore();
  }
});

async function unansweredEdit(
  kind: "post" | "question",
  state: { answer: Answer },
  sent: readonly Sent[]
): Promise<void> {
  const alice = open("alice");
  const key = await storedLine(alice, `The ${kind}.`, kind);
  state.answer = lost;
  rewrite(alice.view, key, "Alice's other words.");
  await waitFor(() => expect(sent).toHaveLength(2));
  await rest(20);
  alice.view.unmount();
  state.answer = made(kind);
}

for (const kind of ["post", "question"] as const) {
  test(`an edit of a ${kind} that got no answer waits for the tree when the tree opens, and goes out again under its first key while the row holds the words it was made on`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      await unansweredEdit(kind, state, sent);
      const again = open("alice", { nodes: [madeRow(kind, `The ${kind}.`, "c1")] });
      expect(sent).toHaveLength(2);
      await waitFor(() => expect(sent).toHaveLength(3));
      expect(sent[2]).toEqual(sent[1] as Sent);
      again.view.unmount();
    } finally {
      restore();
    }
  });

  test(`an edit of a ${kind} that got no answer, found over newer words when the tree opens, goes out again once under its first key and is refused: its words stay in its line, which says the row changed meanwhile, also when the tree is left and opened again`, async () => {
    const { refusedAt, restore, sent, state } = server(made(kind));
    try {
      await unansweredEdit(kind, state, sent);
      const newer = { nodes: [newerRow(kind, "c1")] };
      for (let opening = 0; opening < 2; opening += 1) {
        const again = open("alice", newer);
        await waitFor(() =>
          expect(again.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.textChanged)
        );
        expect(wordsOf(again.view)).toEqual(["Alice's other words."]);
        await rest(50);
        expect(sent).toHaveLength(3);
        expect(refusedAt).toEqual([{ ...(sent[1] as Sent), wordsAt: "1" }]);
        again.view.unmount();
      }

      const last = open("alice", newer);
      const key = last.view.result.current.lines[0]?.key ?? "";
      act(() => last.view.result.current.reopen(key));
      act(() => last.view.result.current.leave(key));
      await rest(50);
      expect(sent).toHaveLength(3);
      rewrite(last.view, key, "Alice's last words.");
      await waitFor(() => expect(sent).toHaveLength(4));
      expect([sent[3]?.words, sent[3]?.wordsAt]).toEqual(["Alice's last words.", "2"]);
      last.view.unmount();
    } finally {
      restore();
    }
  });

  test(`a line of a ${kind} that holds words not saved over newer ones, emptied and left, shows what the row holds and sends nothing`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      await unansweredEdit(kind, state, sent);
      const again = open("alice", { nodes: [newerRow(kind, "c1")] });
      await waitFor(() =>
        expect(again.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.textChanged)
      );
      rewrite(again.view, again.view.result.current.lines[0]?.key ?? "", "");
      const line = again.view.result.current.lines[0];
      expect([line?.failed, line?.edit, line?.text]).toEqual([
        undefined,
        undefined,
        line?.savedText,
      ]);
      await rest(50);
      expect(sent).toHaveLength(3);
      again.view.unmount();
    } finally {
      restore();
    }
  });

  test(`later words of a ${kind} written over an edit that has no answer when the page closes go out once when the tree opens and the row holds that edit`, () =>
    onShortWatch(async () => {
      const { restore, sent, state } = server(made(kind));
      try {
        const alice = open("alice");
        const key = await storedLine(alice, `The ${kind}.`, kind);
        state.answer = () => new Promise<unknown>(() => undefined);
        rewrite(alice.view, key, "The first edit.");
        await waitFor(() => expect(sent).toHaveLength(2));
        rewrite(alice.view, key, "The later words.");
        alice.view.unmount();
        forgetTreeLineStores();
        state.answer = made(kind);

        const again = open("alice", { nodes: [madeRow(kind, "The first edit.", "c1")] });
        await waitFor(() => expect(sent).toHaveLength(3));
        expect(sent[2]?.words).toBe("The later words.");
        await waitFor(() =>
          expect(again.view.result.current.lines[0]?.savedText).toBe("The later words.")
        );
        await rest(50);
        expect(sent).toHaveLength(3);
        again.view.unmount();
      } finally {
        restore();
      }
    }));

  test(`an edit of a ${kind} that got no answer and whose own words the row holds has landed: when the tree opens it is dropped with nothing said and nothing sent`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      await unansweredEdit(kind, state, sent);
      const again = open("alice", { nodes: [madeRow(kind, "Alice's other words.", "c1")] });
      await waitFor(() => expect(again.view.result.current.lines[0]?.edit).toBeUndefined());
      const line = again.view.result.current.lines[0];
      expect(line?.failed).toBeUndefined();
      expect(line?.savedText).toBe("Alice's other words.");
      await rest(50);
      expect(sent).toHaveLength(2);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

for (const kind of ["post", "question"] as const) {
  test(`an edit of a saved ${kind} that got no answer goes out again under its first key when the tree opens over newer words: the server refuses it once, the newer words stay there, the person's words stay in the line with the note, and changed words go out at the newer words_revision`, async () => {
    const { refusedAt, restore, sent, state, wordsOf: heldWords } = server(lost);
    const row = madeRow(kind, `The ${kind}.`, "c1");
    const address = `dispatch://${STORED[kind]}/c1`;
    const shown = assembleTree([row]).rows.get(`${STORED[kind]}/c1`);
    const line = shown === undefined ? undefined : rowLine(shown);
    if (line === undefined) throw new Error(`the saved ${kind} makes no line`);
    try {
      const alice = open("alice", { nodes: [row] });
      act(() => alice.view.result.current.reopen(line.key));
      act(() => alice.view.result.current.write(line, "Alice's other words."));
      act(() => alice.view.result.current.leave(line.key));
      await waitFor(() => expect(sent).toHaveLength(1));
      expect(sent[0]).toMatchObject({ method: "PATCH", wordsAt: "1" });
      await rest(20);
      alice.view.unmount();

      state.answer = made(kind);
      const again = open("alice", { nodes: [newerRow(kind, "c1")] });
      const lineNow = () => again.view.result.current.lines.find(({ key }) => key === line.key);
      await waitFor(() => expect(lineNow()?.failed).toBe(TREE_WORDS.notes.textChanged));
      expect(sent).toHaveLength(2);
      expect(sent[1]).toEqual(sent[0] as Sent);
      expect(refusedAt).toEqual([sent[1] as Sent]);
      expect(lineNow()?.text).toBe("Alice's other words.");
      expect(heldWords(address)).toBe("Newer words from elsewhere.");
      await rest(50);
      expect(sent).toHaveLength(2);

      rewrite(again.view, line.key, "Alice's last words.");
      await waitFor(() => expect(sent).toHaveLength(3));
      expect(sent[2]).toMatchObject({ words: "Alice's last words.", wordsAt: "2" });
      await waitFor(() => expect(lineNow()?.savedText).toBe("Alice's last words."));
      expect(heldWords(address)).toBe("Alice's last words.");
      expect(refusedAt).toHaveLength(1);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("two saved rows whose later words were never sent both keep them safe when the tree opens: the last stands in the open field, and the other goes out once the tree is read, unless its row was changed meanwhile", async () => {
  for (const changed of [false, true]) {
    const { restore, sent } = server(made("post"));
    try {
      const row = (id: string, savedText: string) => madeRow("post", savedText, id);
      keepLines("alice", KEY, [
        { ...unsentLine("c1", "The first post."), text: "The first later words." },
        { ...unsentLine("c2", "The second post."), text: "The second later words." },
      ]);
      const alice = open("alice", {
        nodes: [
          changed ? newerRow("post", "c1") : row("c1", "The first post."),
          row("c2", "The second post."),
        ],
      });
      expect(alice.view.result.current.live).toBe("line:c2");
      const first = () => alice.view.result.current.lines.find((line) => line.key === "line:c1");
      if (changed) {
        await waitFor(() => expect(first()?.failed).toBe(TREE_WORDS.notes.textChanged));
        expect(first()?.text).toBe("The first later words.");
      } else {
        await waitFor(() => expect(first()?.savedText).toBe("The first later words."));
      }
      await rest(50);
      expect(sent.map((each) => each.words)).toEqual(changed ? [] : ["The first later words."]);
      alice.view.unmount();
    } finally {
      restore();
      window.localStorage.clear();
      resetTreeLineStores();
    }
  }
});

const unsentLine = (id: string, savedText: string): Line => ({
  after: null,
  key: `line:${id}`,
  kind: "post",
  parent: null,
  savedText,
  stored: { id, kind: "comment" },
  text: savedText,
});

async function writtenAgain(
  view: View,
  kind: LineKind,
  state: { answer: Answer },
  sent: readonly Sent[]
) {
  const first = Promise.withResolvers<unknown>();
  state.answer = () => first.promise;
  const key = writeOne(view, "The first words.", kind);
  await waitFor(() => expect(sent).toHaveLength(1));
  rewrite(view, key, "The later words.");
  expect(sent).toHaveLength(1);
  return { first, key };
}

for (const kind of ["post", "question", "requirement"] as const) {
  test(`words written over a new ${kind} while its first send is out go out as an edit, also when that send fails once and then lands`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      const alice = open("alice");
      const { first, key } = await writtenAgain(alice.view, kind, state, sent);
      state.answer = made(kind);
      alice.tree.nodes = [
        madeRow(kind, "The first words.", kind === "requirement" ? IDS.r1 : "c1"),
      ];
      await act(async () => first.reject(new SendStoppedError()));
      await waitFor(() => expect(sent).toHaveLength(3));
      expect(sent[1]).toEqual(sent[0] as Sent);
      expect(sent[2]?.words).toBe("The later words.");
      await rest(50);
      expect(sent).toHaveLength(3);
      const line = alice.view.result.current.lines.find((each) => each.key === key);
      expect(line?.savedText).toBe("The later words.");
      alice.view.unmount();
    } finally {
      restore();
    }
  });

  test(`words typed over a new ${kind} and not left when the page closes stand in the open field when the tree opens again, and leaving it sends them as an edit`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      const alice = open("alice");
      const first = Promise.withResolvers<unknown>();
      state.answer = () => first.promise;
      const key = writeOne(alice.view, "The first words.", kind);
      await waitFor(() => expect(sent).toHaveLength(1));
      act(() => alice.view.result.current.type(key, "The later words."));
      alice.view.unmount();
      state.answer = made(kind);
      first.resolve(await made(kind)());
      await rest(50);
      expect(sent).toHaveLength(1);

      const again = open("alice", {
        nodes: [madeRow(kind, "The first words.", kind === "requirement" ? IDS.r1 : "c1")],
      });
      expect(wordsOf(again.view)).toEqual(["The later words."]);
      expect(again.view.result.current.live).toBe(key);
      act(() => again.view.result.current.leave(key));
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(sent[1]?.words).toBe("The later words.");
      await rest(50);
      expect(sent).toHaveLength(2);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

function nodeServer(answers: Answer[]) {
  const ops: Record<string, unknown>[][] = [];
  const send = spyOn(api, "send").mockImplementation((async (request: {
    readonly body: { readonly ops?: Record<string, unknown>[] };
  }) => {
    ops.push(request.body.ops ?? [request.body]);
    const answer = answers.shift();
    if (answer !== undefined) await answer();
    return { nodes: [{ address: `dispatch://check/${IDS.c1}`, revision: String(ops.length) }] };
  }) as never);
  return { ops, restore: () => send.mockRestore() };
}

const checkRow = (text: string, negative: string, id = IDS.c1, hour = 10) =>
  treeNode(
    {
      attributes: { negative_control: negative },
      author: [READER],
      id,
      kind: "check",
      made_at: `2026-12-30T${hour}:00:00Z`,
      revision: "88",
      text,
    },
    madeRow("requirement", "The requirement.", IDS.r1)
  );

function writeCheck(view: View): string {
  let key = "";
  act(() => {
    key = view.result.current.open({ after: null, parent: `requirement/${IDS.r1}` }, "check");
  });
  act(() => view.result.current.type(key, "The check."));
  act(() => view.result.current.setNegative(key, "It fails so."));
  act(() => view.result.current.leave(key));
  return key;
}

test("a check whose Fails-when words change while its first send has no answer sends them once the check is stored, at the revision its write gave it", async () => {
  const { ops, restore } = nodeServer([lost]);
  try {
    const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
    const key = writeCheck(alice.view);
    await waitFor(() =>
      expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.unsaved)
    );
    act(() => alice.view.result.current.setNegative(key, "It fails otherwise."));
    act(() => alice.view.result.current.leave(key));
    await waitFor(() => expect(ops).toHaveLength(3));
    expect(ops[1]).toEqual(ops[0] as Record<string, unknown>[]);
    expect(ops[2]).toEqual([
      {
        fields: { negative_control: "It fails otherwise." },
        node: `dispatch://check/${IDS.c1}`,
        op: "set",
        revision: "2",
      },
    ]);
    await waitFor(() =>
      expect(alice.view.result.current.lines[0]?.savedNegative).toBe("It fails otherwise.")
    );
    expect(alice.view.result.current.lines[0]?.stored).toEqual({
      id: IDS.c1,
      kind: "check",
      revision: "3",
    });
    alice.view.unmount();
  } finally {
    restore();
  }
});

test("words written over a requirement's edit that has no answer wait for it: the edit goes out again under its key, and then they go out at the revision it gave", async () => {
  const { ops, restore } = nodeServer([async () => undefined, lost]);
  try {
    const alice = open("alice");
    const key = writeOne(alice.view, "The words.", "requirement");
    await waitFor(() => expect(ops).toHaveLength(1));
    rewrite(alice.view, key, "Other words.");
    await waitFor(() =>
      expect(alice.view.result.current.lines[0]?.failed).toBe(
        TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
      )
    );
    rewrite(alice.view, key, "The words.");
    await waitFor(() => expect(ops).toHaveLength(4));
    expect(ops[1]).toEqual([
      { node: `dispatch://check/${IDS.c1}`, op: "text", revision: "1", text: "Other words." },
    ]);
    expect(ops[2]).toEqual(ops[1] as Record<string, unknown>[]);
    expect(ops[3]).toEqual([
      { node: `dispatch://check/${IDS.c1}`, op: "text", revision: "3", text: "The words." },
    ]);
    alice.view.unmount();
  } finally {
    restore();
  }
});

for (const [landing, answer] of [
  ["KEY_COMMITTED", committed],
  ["ANSWER_NOT_KEPT", notKept],
] as const) {
  test(`words written over a check's edit whose send is answered ${landing} wait for the next read of the tree and go out at the revision it shows`, async () => {
    const { ops, restore } = nodeServer([async () => undefined, lost, answer]);
    try {
      const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
      const key = writeCheck(alice.view);
      await waitFor(() => expect(alice.view.result.current.lines[0]?.stored?.id).toBe(IDS.c1));
      rewrite(alice.view, key, "Other words.");
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.failed).toBe(
          TREE_WORDS.notes.textUnsaved(TREE_WORDS.notes.noAnswer)
        )
      );
      alice.tree.nodes = [...alice.tree.nodes, checkRow("Other words.", "It fails so.")];
      rewrite(alice.view, key, "The last words.");
      await waitFor(() => expect(ops).toHaveLength(4));
      expect(ops[2]).toEqual(ops[1] as Record<string, unknown>[]);
      expect(ops[3]).toEqual([
        { node: `dispatch://check/${IDS.c1}`, op: "text", revision: "88", text: "The last words." },
      ]);
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.savedText).toBe("The last words.")
      );
      expect(alice.view.result.current.lines[0]?.failed).toBeUndefined();
      alice.view.unmount();
    } finally {
      restore();
    }
  });
}

for (const [landing, answer] of [
  ["KEY_COMMITTED", committed],
  ["ANSWER_NOT_KEPT", notKept],
] as const) {
  for (const leaves of ["before", "after"] as const) {
    test(`Fails-when words of a check left ${leaves} the read that follows an edit answered ${landing} are not sent over somebody else's: they stay in the line, which says the row changed meanwhile, and other words go out at the revision read`, async () => {
      const { ops, restore } = nodeServer([async () => undefined, answer]);
      try {
        const alice = open("alice", {
          nodes: [madeRow("requirement", "The requirement.", IDS.r1)],
        });
        const key = writeCheck(alice.view);
        await waitFor(() => expect(alice.view.result.current.lines[0]?.stored?.id).toBe(IDS.c1));
        alice.tree.nodes = [
          ...alice.tree.nodes,
          checkRow("Other words.", "Somebody else's way to fail."),
        ];
        const reads = alice.reads.count;
        rewrite(alice.view, key, "Other words.");
        act(() => alice.view.result.current.reopen(key));
        act(() => alice.view.result.current.setNegative(key, "Alice's way to fail."));
        const leave = () => act(() => alice.view.result.current.leave(key));
        if (leaves === "before") leave();
        await waitFor(() => expect(alice.reads.count).toBeGreaterThan(reads));
        await rest(50);
        if (leaves === "after") leave();
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.textChanged)
        );
        await rest(50);
        expect(ops).toHaveLength(2);
        expect(alice.view.result.current.lines[0]?.negative).toBe("Alice's way to fail.");

        act(() => alice.view.result.current.setNegative(key, "Alice's last way to fail."));
        leave();
        await waitFor(() => expect(ops).toHaveLength(3));
        expect(ops[2]).toEqual([
          {
            fields: { negative_control: "Alice's last way to fail." },
            node: `dispatch://check/${IDS.c1}`,
            op: "set",
            revision: "88",
          },
        ]);
        alice.view.unmount();
      } finally {
        restore();
      }
    });
  }

  test(`Fails-when words written over a new check whose second try is answered ${landing} are not sent over somebody else's`, () =>
    onShortRetry(async () => {
      const { ops, restore } = nodeServer([lost, answer]);
      try {
        const alice = open("alice", {
          nodes: [madeRow("requirement", "The requirement.", IDS.r1)],
        });
        const key = writeCheck(alice.view);
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.unsaved)
        );
        alice.tree.nodes = [
          ...alice.tree.nodes,
          checkRow("The check.", "Somebody else's way to fail."),
        ];
        act(() => alice.view.result.current.setNegative(key, "Alice's way to fail."));
        act(() => alice.view.result.current.leave(key));
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.savedElsewhere)
        );
        await rest(50);
        expect(ops).toHaveLength(2);
        expect(alice.view.result.current.lines[0]?.negative).toBe("Alice's way to fail.");
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

for (const late of [false, true]) {
  test(`words typed on in a new post before its save is answered go out once, at the pause of a stored post counted from the last letter, not from the answer${late ? ": at once after an answer that comes after that pause" : ""}`, () =>
    onFakeClock(async () => {
      const answer = Promise.withResolvers<unknown>();
      const { restore, sent, state } = server(() => answer.promise);
      try {
        const alice = open("alice");
        const key = writeOne(alice.view, "The post.");
        act(() => alice.view.result.current.reopen(key));
        act(() => alice.view.result.current.type(key, "The post, and more."));
        const pauseEnds = Date.now() + POST_PAUSE_MS;
        state.answer = () => Promise.resolve({ id: "c9" });
        await tick(late ? POST_PAUSE_MS + 1_000 : 2_000);
        expect(sent).toHaveLength(1);
        alice.tree.nodes = [madeRow("post", "The post.", "c9")];
        await act(async () => answer.resolve({ id: "c9" }));
        await tick(READ_MS);
        await tick(0);
        if (!late) {
          await tick(pauseEnds - 100 - Date.now());
          expect(sent, "a PATCH before the pause from the last letter").toHaveLength(1);
          await tick(pauseEnds - Date.now());
        }
        expect(sent.map(({ method, words }) => [method, words])).toEqual([
          ["POST", "The post."],
          ["PATCH", "The post, and more."],
        ]);
        await tick(POST_PAUSE_MS * 2);
        expect(sent).toHaveLength(2);
        expect(alice.view.result.current.live).toBe(key);
        alice.view.unmount();
      } finally {
        restore();
      }
    }));
}

test("later words of a new post whose answer was lost go out once the person leaves the line, not at a pause in the typing", () =>
  onShortWait(NEW_POST_PAUSE_MS, SHORT_WAIT_MS, () =>
    onShortWait(RETRY_MS[0], SHORT_WAIT_MS / 5, async () => {
      const { restore, sent, state } = server(lost);
      try {
        const alice = open("alice");
        const key = writeOne(alice.view, "The post.");
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.unsaved)
        );
        state.answer = committed;
        act(() => alice.view.result.current.reopen(key));
        act(() => alice.view.result.current.type(key, "The post, and more."));
        await waitFor(() =>
          expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.savedElsewhere)
        );
        const tried = sent.length;
        state.answer = () => Promise.resolve({ id: "c9" });
        await rest(SHORT_WAIT_MS * 1.5);
        act(() => alice.view.result.current.type(key, "The post, and still more."));
        await rest(SHORT_WAIT_MS * 1.5);
        expect(sent).toHaveLength(tried);
        expect(alice.view.result.current.live).toBe(key);
        act(() => alice.view.result.current.leave(key));
        await waitFor(() => expect(sent).toHaveLength(tried + 1));
        expect(sent[tried]).toMatchObject({ method: "POST", words: "The post, and still more." });
        alice.view.unmount();
      } finally {
        restore();
      }
    })
  ));

test("later words of a new post whose answer was lost stay in its line with the reason, and go out as a new one once the person changes and leaves them", () =>
  onShortRetry(async () => {
    const { restore, sent, state } = server(lost);
    try {
      const alice = open("alice");
      const key = writeOne(alice.view, "The post.");
      await waitFor(() => expect(sent).toHaveLength(1));
      state.answer = committed;
      rewrite(alice.view, key, "The post, and more.");
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.savedElsewhere)
      );
      await rest(50);
      expect(sent).toHaveLength(2);
      expect(wordsOf(alice.view)).toEqual(["The post, and more."]);
      alice.view.unmount();

      const again = open("alice");
      await rest(50);
      expect(sent).toHaveLength(2);
      expect(wordsOf(again.view)).toEqual(["The post, and more."]);
      rewrite(again.view, key, "The post, and still more.");
      await waitFor(() => expect(sent).toHaveLength(3));
      expect(sent[2]).toMatchObject({ method: "POST", words: "The post, and still more." });
      again.view.unmount();
    } finally {
      restore();
    }
  }));

test("later Fails-when words of a new check whose answer was lost stay in its line with the reason", () =>
  onShortRetry(async () => {
    const { ops, restore } = nodeServer([lost, committed]);
    try {
      const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
      const key = writeCheck(alice.view);
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.unsaved)
      );
      act(() => alice.view.result.current.setNegative(key, "It fails otherwise."));
      act(() => alice.view.result.current.leave(key));
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.savedElsewhere)
      );
      await rest(50);
      expect(ops).toHaveLength(2);
      expect(alice.view.result.current.lines[0]).toMatchObject({
        negative: "It fails otherwise.",
        text: "The check.",
      });
      alice.view.unmount();
    } finally {
      restore();
    }
  }));

test("later words of a check that somebody changed since are refused, stay in its line with the reason, and leaving them unchanged sends nothing; other words go out at the newer revision", async () => {
  const { ops, restore } = nodeServer([
    lost,
    async () => undefined,
    async () => {
      throw new ApiError(409, {
        code: "NODE_CHANGED",
        error: "The node changed.",
        ...({ current_revision: "77", node: `dispatch://check/${IDS.c1}` } as object),
      });
    },
  ]);
  try {
    const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
    const key = writeCheck(alice.view);
    await waitFor(() =>
      expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.unsaved)
    );
    rewrite(alice.view, key, "The later words.");
    await waitFor(() =>
      expect(alice.view.result.current.lines[0]?.failed).toBe(TREE_WORDS.notes.textChanged)
    );
    expect(ops).toHaveLength(3);
    expect(wordsOf(alice.view)).toEqual(["The later words."]);
    act(() => alice.view.result.current.reopen(key));
    act(() => alice.view.result.current.leave(key));
    await rest(50);
    expect(ops).toHaveLength(3);
    rewrite(alice.view, key, "The last words.");
    await waitFor(() => expect(ops).toHaveLength(4));
    expect(ops[3]).toEqual([
      { node: `dispatch://check/${IDS.c1}`, op: "text", revision: "77", text: "The last words." },
    ]);
    alice.view.unmount();
  } finally {
    restore();
  }
});

for (const landing of ["KEY_COMMITTED", "its answer"] as const) {
  test(`Fails-when words written while a new check is out, with its words emptied, are kept when the send ends with ${landing}`, async () => {
    const out = Promise.withResolvers<void>();
    const { ops, restore } = nodeServer([
      async () => {
        await out.promise;
        if (landing === "KEY_COMMITTED") await committed();
      },
    ]);
    try {
      const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
      const key = writeCheck(alice.view);
      act(() => alice.view.result.current.reopen(key));
      act(() => alice.view.result.current.type(key, ""));
      act(() => alice.view.result.current.setNegative(key, "It fails otherwise."));
      act(() => alice.view.result.current.leave(key));
      const reads = alice.reads.count;
      out.resolve();
      await waitFor(() => expect(alice.reads.count).toBeGreaterThan(reads));
      await rest(50);
      if (landing === "KEY_COMMITTED") {
        for (let leaving = 0; leaving < 2; leaving += 1) {
          expect(alice.view.result.current.lines[0]).toMatchObject({
            failed: TREE_WORDS.notes.savedElsewhere,
            negative: "It fails otherwise.",
          });
          act(() => alice.view.result.current.reopen(key));
          act(() => alice.view.result.current.leave(key));
        }
        expect(ops).toHaveLength(1);
      } else {
        expect(alice.view.result.current.lines[0]).toMatchObject({
          negative: "It fails otherwise.",
          text: "The check.",
        });
        expect(ops.slice(1)).toEqual([
          [
            {
              fields: { negative_control: "It fails otherwise." },
              node: `dispatch://check/${IDS.c1}`,
              op: "set",
              revision: "1",
            },
          ],
        ]);
      }
      alice.view.unmount();
    } finally {
      restore();
    }
  });
}

const changedSince = async () => {
  throw new ApiError(409, {
    code: "NODE_CHANGED",
    error: "The node changed.",
    ...({ current_revision: "88", node: `dispatch://check/${IDS.c1}` } as object),
  });
};

const WRITTEN_WHILE_OUT = [
  ["its words emptied", { text: "" }, { negative: "Alice's way to fail.", text: "The check." }],
  [
    "newer words",
    { text: "Alice's newer words." },
    { negative: "Alice's way to fail.", text: "Alice's newer words." },
  ],
  [
    "newer Fails-when words",
    { negative: "Alice's newer way to fail." },
    { negative: "Alice's newer way to fail.", text: "Alice's words." },
  ],
] as const;

for (const [what, written, kept] of WRITTEN_WHILE_OUT) {
  for (const left of ["before", "after"] as const) {
    test(`a check left with ${what} ${left} its edit is refused because somebody else changed it sends nothing more, and the next words go out at the newer revision`, async () => {
      const out = Promise.withResolvers<void>();
      const { ops, restore } = nodeServer([
        async () => undefined,
        async () => {
          await out.promise;
          await changedSince();
        },
      ]);
      try {
        const alice = open("alice", {
          nodes: [madeRow("requirement", "The requirement.", IDS.r1)],
        });
        const key = writeCheck(alice.view);
        const live = () => alice.view.result.current;
        await waitFor(() => expect(live().lines[0]?.stored?.id).toBe(IDS.c1));
        act(() => live().reopen(key));
        act(() => live().setNegative(key, "Alice's way to fail."));
        rewrite(alice.view, key, "Alice's words.");
        await waitFor(() => expect(ops).toHaveLength(2));

        act(() => live().reopen(key));
        if ("text" in written) act(() => live().type(key, written.text));
        if ("negative" in written) act(() => live().setNegative(key, written.negative));
        if (left === "before") act(() => live().leave(key));
        await act(async () => out.resolve());
        await rest(50);
        if (left === "after") act(() => live().leave(key));
        await rest(50);
        expect(ops, "a write went over somebody else's words").toHaveLength(2);
        expect(live().lines[0]?.failed).toBe(TREE_WORDS.notes.textChanged);
        expect(live().lines[0]).toMatchObject(kept);

        rewrite(alice.view, key, "Alice's last words.");
        await waitFor(() => expect(ops).toHaveLength(3));
        expect(ops[2]?.[0]).toEqual({
          node: `dispatch://check/${IDS.c1}`,
          op: "text",
          revision: "88",
          text: "Alice's last words.",
        });
        alice.view.unmount();
      } finally {
        restore();
      }
    });
  }
}

test("a check left with its words emptied while an edit of it is out does not send the Fails-when words again that the server then refuses", async () => {
  const out = Promise.withResolvers<void>();
  const { ops, restore } = nodeServer([
    async () => undefined,
    async () => {
      await out.promise;
      await refused(403, "FORBIDDEN")();
    },
  ]);
  try {
    const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
    const key = writeCheck(alice.view);
    const live = () => alice.view.result.current;
    await waitFor(() => expect(live().lines[0]?.stored?.id).toBe(IDS.c1));
    act(() => live().reopen(key));
    act(() => live().setNegative(key, "Alice's way to fail."));
    rewrite(alice.view, key, "Alice's words.");
    await waitFor(() => expect(ops).toHaveLength(2));
    act(() => live().reopen(key));
    rewrite(alice.view, key, "");
    await act(async () => out.resolve());
    await rest(50);
    expect(ops, "the refused Fails-when words went out again").toHaveLength(2);
    expect(live().lines[0]?.failed).toBeDefined();
    act(() => live().reopen(key));
    rewrite(alice.view, key, "Alice's other words.");
    await waitFor(() => expect(ops).toHaveLength(3));
    alice.view.unmount();
  } finally {
    restore();
  }
});

test("leaving a stored check with its words emptied puts them back and saves the Fails-when words written with it", async () => {
  const { ops, restore } = nodeServer([]);
  try {
    const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
    const key = writeCheck(alice.view);
    await waitFor(() => expect(alice.view.result.current.lines[0]?.stored?.id).toBe(IDS.c1));
    act(() => alice.view.result.current.reopen(key));
    act(() => alice.view.result.current.setNegative(key, "It fails otherwise."));
    rewrite(alice.view, key, "");
    await waitFor(() => expect(ops).toHaveLength(2));
    expect(ops[1]).toMatchObject([{ fields: { negative_control: "It fails otherwise." } }]);
    expect(ops[1]).toHaveLength(1);
    expect(alice.view.result.current.lines[0]).toMatchObject({
      negative: "It fails otherwise.",
      text: "The check.",
    });
    alice.view.unmount();
  } finally {
    restore();
  }
});

test("a new check that holds Fails-when words alone stays when it is left, and goes once both are empty", async () => {
  const { ops, restore } = nodeServer([]);
  try {
    const alice = open("alice", { nodes: [madeRow("requirement", "The requirement.", IDS.r1)] });
    let key = "";
    act(() => {
      key = alice.view.result.current.open(
        { after: null, parent: `requirement/${IDS.r1}` },
        "check"
      );
    });
    act(() => alice.view.result.current.setNegative(key, "It fails so."));
    act(() => alice.view.result.current.leave(key));
    expect(alice.view.result.current.lines[0]).toMatchObject({
      negative: "It fails so.",
      text: "",
    });
    act(() => alice.view.result.current.reopen(key));
    act(() => alice.view.result.current.setNegative(key, ""));
    act(() => alice.view.result.current.leave(key));
    expect(alice.view.result.current.lines).toEqual([]);
    expect(ops).toHaveLength(0);
    alice.view.unmount();
  } finally {
    restore();
  }
});

for (const kept of [undefined, "Words from before."]) {
  test(`with the signed-in person known only after the tree is read, the row to write in opens then ${kept === undefined ? "and keeps what is typed" : "with the words kept in the browser"}`, async () => {
    if (kept !== undefined) {
      const line = { after: null, key: "line:kept", kind: "post", parent: null, text: kept };
      window.localStorage.setItem(keptLinesEntry("alice", KEY), JSON.stringify([line]));
    }
    answerRequests(
      ...READ_MARK_ANSWERS,
      http.get("/api/v1/issues/:key/asks", () => Response.json([]))
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const known = Promise.withResolvers<void>();
    const who = spyOn(api, "whoAmI").mockImplementation(async () => {
      await known.promise;
      return { event_head: "0", kind: "user", login: "alice" } as never;
    });
    const get = spyOn(api, "get").mockImplementation((async () => conversationPage([])) as never);
    const user = userEvent.setup();
    const view = render(
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ConversationTreeTab isClosed={false} issueKey={KEY} />
        </KeymapProvider>
      </QueryClientProvider>
    );
    const fieldNow = () =>
      view.container.querySelector<HTMLTextAreaElement>("[data-tree-line] textarea");
    try {
      await act(() => Bun.sleep(50));
      const early = fieldNow();
      if (early !== null) await user.type(early, "Typed early.");
      known.resolve();
      await waitFor(() => expect(who).toHaveBeenCalled());
      await act(() => Bun.sleep(50));
      const field = fieldNow();
      expect(field?.value, "the open field lost its words").toBe(
        early === null ? (kept ?? "") : "Typed early."
      );
      if (field === null) throw new Error("no row to write in opened");
      expect(document.activeElement).toBe(field);
      await user.type(field, " And more.");
      await act(() => Bun.sleep(50));
      expect(fieldNow()?.value.trim()).toBe(`${kept ?? ""} And more.`.trim());
    } finally {
      view.unmount();
      get.mockRestore();
      who.mockRestore();
    }
  });
}

function tabOf(nodes: ConversationNode[]) {
  const store = treeLineStore("alice", KEY);
  forgetTreeLineStores();
  const tree = { nodes };
  served.add(tree);
  const page: { current: LinesPage } = {
    current: {
      client: new QueryClient(),
      datePicker: { current: null },
      live: null,
      readAgain: () => undefined,
      readAt: 1,
      treeNow: { current: assembleTree(nodes) },
    },
  };
  const live = (key: string | null) => {
    page.current = { ...page.current, live: key };
  };
  const read = (next: ConversationNode[]) => {
    const readAt = page.current.readAt + 1;
    tree.nodes = next;
    page.current = { ...page.current, readAt, treeNow: { current: assembleTree(next) } };
    store.treeRead(readAt);
  };
  return { attach: () => store.attach(page), live, read, store };
}

for (const kind of ["post", "requirement"] as const) {
  const top = treeNode({
    author: [READER],
    id: "top",
    kind: "comment",
    made_at: "2026-12-30T10:00:00Z",
    text: "A post.",
    words_revision: "1",
  });
  const line: Line = {
    after: null,
    key: "line:begun",
    kind,
    parent: "comment/top",
    text: "",
  };
  const answerAt = (revision: string) =>
    kind === "requirement"
      ? { nodes: [{ address: `dispatch://requirement/${IDS.r2}`, revision, state: "proposed" }] }
      : { id: "c1" };
  const answer = answerAt("1");
  const rowMade = (text: string, revision: string) =>
    treeNode({
      id: kind === "post" ? "c1" : IDS.r2,
      kind: kind === "post" ? "comment" : kind,
      made_at: "2026-12-30T10:01:00Z",
      parent: { first_line: "A post.", id: "top", kind: "comment", supertag: "" },
      text,
      ...(kind === "post" ? { words_revision: revision } : { revision }),
    });
  const heard = () =>
    window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry("alice", KEY) }));
  const words = ({ store }: ReturnType<typeof tabOf>) =>
    store.snapshot().lines.map((each) => each.text);
  const neverStored = ({ store }: ReturnType<typeof tabOf>) =>
    store.snapshot().lines.filter(({ stored }) => stored === undefined);
  const begin = ({ live, store }: ReturnType<typeof tabOf>) => {
    store.open(line);
    live(line.key);
    store.type(line.key, "Begun.");
    live(null);
    store.leave(line.key);
    live(line.key);
  };

  for (const asleep of [false, true]) {
    for (const send of ["got no answer", "is on its way and gets no answer"] as const) {
      for (const isOpen of [false, true]) {
        test(`a new ${kind} whose save ${send}, ${isOpen ? "open again in its tab, stays there until it is left" : "closed in its tab, is gone there"} and is not sent again once the person deletes it in a second tab, ${asleep ? "also when the first tab sleeps meanwhile" : "with both tabs awake"}`, () =>
          onFakeClock(async () => {
            const held = Promise.withResolvers<unknown>();
            const { restore, sent, state } = server(() => held.promise);
            const [first, second] = [tabOf([top]), tabOf([top])];
            const closes = [first.attach(), second.attach()];
            const entry = keptLinesEntry("alice", KEY);
            const lastHeard = asleep ? "Begun." : "";
            const stands = isOpen ? [lastHeard] : [];
            try {
              begin(first);
              if (!isOpen) first.live(null);
              heard();
              if (send === "got no answer") {
                held.reject(new SendStoppedError());
                await tick(5);
                expect(first.store.snapshot().lines[0]?.failed).toBeDefined();
                heard();
              }
              state.answer = () => Promise.resolve(answer);
              expect([sent.length, words(second)]).toEqual([1, ["Begun."]]);
              second.live(line.key);
              second.store.type(line.key, "");
              if (!asleep) heard();
              second.store.remove(line.key);
              second.live(null);
              heard();
              held.reject(new SendStoppedError());
              await tick(3_000);
              heard();
              expect({
                first: words(first),
                kept: localStorage.getItem(entry),
                second: words(second),
                sent: sent.length,
              }).toEqual({ first: stands, kept: null, second: [], sent: 1 });
              first.live(null);
              first.store.leave(line.key);
              await tick(40_000);
              expect({
                first: words(first),
                kept: localStorage.getItem(entry),
                sent: sent.length,
              }).toEqual({ first: [], kept: null, sent: 1 });

              first.store.open({ ...line, key: "line:other", parent: "comment/top" });
              first.store.type("line:other", "Another row.");
              heard();
              expect([words(first), words(second)]).toEqual([["Another row."], ["Another row."]]);
              expect(words(tabOf([top]))).toEqual(["Another row."]);
            } finally {
              for (const close of closes) close();
              restore();
            }
          }));
      }
    }
  }

  for (const asleep of [false, true]) {
    for (const send of ["got no answer", "is on its way and gets no answer"] as const) {
      for (const later of ["Newer words.", "Stored words."]) {
        test(`an edit of a saved ${kind} whose save ${send} is not sent again over what a second tab saved since, ${later === "Stored words." ? "the words from before" : "newer words"}, ${asleep ? "also when the first tab sleeps meanwhile" : "with both tabs awake"}`, () =>
          onFakeClock(async () => {
            const row = treeNode({
              author: [READER],
              id: IDS.r3,
              kind: kind === "post" ? "comment" : kind,
              made_at: "2026-12-30T10:01:00Z",
              parent: { first_line: "A post.", id: "top", kind: "comment", supertag: "" },
              text: "Stored words.",
              ...(kind === "requirement" ? { revision: "1" } : { words_revision: "1" }),
            });
            const edited = rowLine(
              assembleTree([top, row]).rows.get(
                kind === "post" ? `comment/${IDS.r3}` : `requirement/${IDS.r3}`
              ) as never
            ) as Line;
            const held = Promise.withResolvers<unknown>();
            const { restore, sent, state } = server(() => held.promise);
            const [first, second] = [tabOf([top, row]), tabOf([top, row])];
            const closes = [first.attach(), second.attach()];
            try {
              first.store.open(edited);
              first.live(edited.key);
              first.store.type(edited.key, "First words.");
              first.live(null);
              first.store.leave(edited.key);
              heard();
              expect(sent.map((each) => each.words)).toEqual(["First words."]);
              if (send === "got no answer") {
                held.reject(new SendStoppedError());
                await tick(5);
                heard();
              }
              let revision = 1;
              state.answer = () => {
                revision += 1;
                return Promise.resolve(
                  kind === "post"
                    ? { id: IDS.r3 }
                    : {
                        nodes: [
                          {
                            address: `dispatch://requirement/${IDS.r3}`,
                            revision: String(revision),
                            state: "proposed",
                          },
                        ],
                      }
                );
              };
              second.live(edited.key);
              second.store.type(edited.key, later);
              if (!asleep) heard();
              second.live(null);
              second.store.leave(edited.key);
              if (!asleep) heard();
              await tick(50, 10);
              const bySecond = sent.length;
              expect(sent.at(-1)?.words).toBe(later);
              heard();
              held.reject(new SendStoppedError());
              await tick(3_000);
              expect({
                again: sent.slice(bySecond).map((each) => each.words),
                kept: localStorage.getItem(keptLinesEntry("alice", KEY)),
                shown: words(first),
              }).toEqual({ again: [], kept: null, shown: [] });
            } finally {
              for (const close of closes) close();
              restore();
            }
          }));
      }
    }
  }

  for (const emptied of [false, true]) {
    test(`a letter typed in the open row of a new ${kind} whose retry waits stays and is saved when the first tab has not heard yet that a second one deleted the row${emptied ? ", with another row kept beside it" : ""}`, () =>
      onFakeClock(async () => {
        const { restore, sent, state } = server(lost);
        const [first, second] = [tabOf([top]), tabOf([top])];
        const closes = [first.attach(), second.attach()];
        try {
          begin(first);
          await tick(5);
          heard();
          expect(first.store.snapshot().lines[0]?.failed).toBeDefined();
          if (emptied) {
            second.store.open({ ...line, key: "line:other" });
            second.store.type("line:other", "Another row.");
            heard();
          }
          second.store.type(line.key, "");
          second.store.remove(line.key);
          first.store.type(line.key, "Begun. M");
          heard();
          expect(words(first), "the letter is gone").toContain("Begun. M");
          expect(words(second)).toContain("Begun. M");
          expect(sent).toHaveLength(1);

          state.answer = () => Promise.resolve(answer);
          first.live(null);
          first.store.leave(line.key);
          await tick(50, 10);
          first.read([top, rowMade("Begun.", "1")]);
          await tick(50, 10);
          expect(sent.map((each) => each.words)).toEqual(["Begun.", "Begun.", "Begun. M"]);
          expect(new Set(sent.map(({ key }) => key)).size).toBe(2);
        } finally {
          for (const close of closes) close();
          restore();
        }
      }));
  }

  for (const typesOn of [true, false]) {
    test(`a new ${kind} that was never sent and is deleted in a second tab ${typesOn ? "stays with the letter typed before its own tab hears of that, and is saved once" : "stays in its own tab until it is left there, which sends nothing"}`, () =>
      onFakeClock(async () => {
        const { restore, sent } = server(() => Promise.resolve(answer));
        const [first, second] = [tabOf([top]), tabOf([top])];
        const closes = [first.attach(), second.attach()];
        try {
          first.store.open(line);
          first.live(line.key);
          first.store.type(line.key, "Begun.");
          heard();
          expect(words(second)).toEqual(["Begun."]);
          second.store.type(line.key, "");
          second.store.remove(line.key);
          if (typesOn) first.store.type(line.key, "Begun. M");
          heard();
          expect([words(first), words(second)]).toEqual(
            typesOn ? [["Begun. M"], ["Begun. M"]] : [["Begun."], []]
          );
          first.live(null);
          first.store.leave(line.key);
          await tick(50, 10);
          expect(sent.map((each) => each.words)).toEqual(typesOn ? ["Begun. M"] : []);
          if (!typesOn) expect(words(first)).toEqual([]);
        } finally {
          for (const close of closes) close();
          restore();
        }
      }));
  }

  test(`a new ${kind} that a second tab deletes while its send is out does not come back when its own tab writes in another row, and stays when its own tab writes in it`, () =>
    onFakeClock(async () => {
      for (const writes of ["line:other", line.key]) {
        const held = Promise.withResolvers<unknown>();
        const { restore, sent, state } = server(() => held.promise);
        const [first, second] = [tabOf([top]), tabOf([top])];
        const closes = [first.attach(), second.attach()];
        try {
          begin(first);
          heard();
          second.store.type(line.key, "");
          second.store.remove(line.key);
          heard();
          if (writes === "line:other") {
            first.live(null);
            first.store.open({ ...line, key: writes });
          }
          first.store.type(writes, "Written since.");
          heard();
          expect(words(second)).toEqual(["Written since."]);
          state.answer = () => new Promise<unknown>(() => undefined);
          held.reject(new SendStoppedError());
          await tick(3_000);
          heard();
          expect([words(first), words(second)]).toEqual([["Written since."], ["Written since."]]);
          expect(sent).toHaveLength(writes === line.key ? 2 : 1);
        } finally {
          for (const close of closes) close();
          restore();
          localStorage.clear();
          resetTreeLineStores();
        }
      }
    }));

  test(`words written over a new ${kind} while its send is out are not sent when a second tab deletes the row before the send lands`, () =>
    onFakeClock(async () => {
      const held = Promise.withResolvers<unknown>();
      const { restore, sent, state } = server(() => held.promise);
      const [first, second] = [tabOf([top]), tabOf([top])];
      const closes = [first.attach(), second.attach()];
      try {
        begin(first);
        first.store.type(line.key, "Begun. More.");
        first.live(null);
        heard();
        second.store.type(line.key, "");
        second.store.remove(line.key);
        heard();
        state.answer = () => Promise.resolve(answer);
        held.resolve(answer);
        await tick(3_000);
        expect(sent.map((each) => each.words)).toEqual(["Begun."]);
        expect([words(first), words(second)]).toEqual([[], []]);
      } finally {
        for (const close of closes) close();
        restore();
      }
    }));

  test(`a new ${kind} that is saved while it is open leaves a second tab until a letter is typed, and the second tab takes neither the row nor the letter away, which is saved once the row is left`, async () => {
    const held = Promise.withResolvers<unknown>();
    const { restore, sent, state } = server(() => held.promise);
    const [first, second] = [tabOf([top]), tabOf([top])];
    const closes = [first.attach(), second.attach()];
    try {
      begin(first);
      heard();
      expect(sent).toHaveLength(1);
      expect(words(second)).toEqual(["Begun."]);
      held.resolve(answer);
      await Bun.sleep(5);
      heard();
      expect(first.store.snapshot().lines[0]?.stored).toBeDefined();
      expect(words(second), "the saved row still stands in the second tab").toEqual([]);
      first.read([top, rowMade("Begun.", "1")]);

      first.store.type(line.key, "Begun. M");
      second.store.drop([line.key]);
      heard();
      expect(words(first), "the second tab took the letter away").toEqual(["Begun. M"]);
      expect(words(second)).toEqual(["Begun. M"]);

      state.answer = () => Promise.resolve(answer);
      first.live(null);
      first.store.leave(line.key);
      await Bun.sleep(5);
      expect(sent.map((each) => each.words)).toEqual(["Begun.", "Begun. M"]);
    } finally {
      for (const close of closes) close();
      restore();
    }
  });

  for (const heardEarly of [false, true]) {
    test(`words typed in an open saved ${kind} go out once when a second tab saves them, also when the first tab hears ${heardEarly ? "of the save before its answer" : "only that the row was put away"}, and it keeps the field for the next words`, async () => {
      const { restore, sent, state } = server(() => Promise.resolve(answer));
      const first = tabOf([top]);
      const closes = [first.attach()];
      try {
        begin(first);
        await Bun.sleep(5);
        expect(first.store.snapshot().lines[0]?.stored).toBeDefined();
        first.read([top, rowMade("Begun.", "1")]);
        const second = tabOf([top, rowMade("Begun.", "1")]);
        closes.push(second.attach());
        first.store.type(line.key, "Begun. More.");
        heard();
        const saved = Promise.withResolvers<unknown>();
        state.answer = () => saved.promise;
        second.store.leave(line.key);
        if (heardEarly) heard();
        saved.resolve(answerAt("2"));
        await Bun.sleep(5);
        second.store.drop([line.key]);
        expect(localStorage.getItem(keptLinesEntry("alice", KEY))).toBeNull();
        heard();
        expect(words(first), "the open field is gone").toEqual(["Begun. More."]);
        first.live(null);
        first.store.leave(line.key);
        await Bun.sleep(5);
        expect(sent.map((each) => each.words)).toEqual(["Begun.", "Begun. More."]);

        first.live(line.key);
        first.store.type(line.key, "Begun. More. The end.");
        first.live(null);
        state.answer = () => Promise.resolve(answerAt("3"));
        first.store.leave(line.key);
        first.read([top, rowMade("Begun. More.", "2")]);
        await Bun.sleep(5);
        expect(sent.map((each) => each.words)).toEqual([
          "Begun.",
          "Begun. More.",
          "Begun. More. The end.",
        ]);
        expect(first.store.snapshot().lines.map(({ failed }) => failed)).toEqual([undefined]);
      } finally {
        for (const close of closes) close();
        restore();
      }
    });
  }

  test(`a new ${kind} that is open again while its save has no answer stays in its tab when a second tab, loaded meanwhile, gets the answer first`, async () => {
    const [own, others] = [Promise.withResolvers<unknown>(), Promise.withResolvers<unknown>()];
    const { restore, sent, state } = server(() => own.promise);
    const first = tabOf([top]);
    const closes = [first.attach()];
    try {
      begin(first);
      state.answer = () => others.promise;
      const second = tabOf([top]);
      closes.push(second.attach());
      expect(sent.map(({ key }) => key)).toEqual([sent[0]?.key, sent[0]?.key] as string[]);

      others.resolve(answer);
      await Bun.sleep(5);
      heard();
      expect(words(first), "the open row is gone").toEqual(["Begun."]);
      own.resolve(answer);
      await Bun.sleep(5);
      expect(first.store.snapshot().lines[0]?.stored).toBeDefined();
      first.store.type(line.key, "Begun. M");
      heard();
      expect(words(first)).toEqual(["Begun. M"]);
    } finally {
      for (const close of closes) close();
      restore();
    }
  });

  for (const loaded of ["for the first time", "again"] as const) {
    test(`a new ${kind} that is open again while it waits for its next try keeps its field when a second tab, loaded ${loaded}, stores the row, and the words typed next are saved once the row is left`, () =>
      onFakeClock(async () => {
        const { restore, sent, state } = server(lost);
        const first = tabOf([top]);
        const closes = [first.attach()];
        try {
          begin(first);
          await tick(5);
          expect(first.store.snapshot().lines[0]?.failed).toBeDefined();
          if (loaded === "again") closes.push(tabOf([top]).attach());
          state.answer = () => Promise.resolve(answer);
          closes.push(tabOf([top]).attach());
          await tick(20, 10);
          heard();
          expect(words(first), "the open row is gone").toEqual(["Begun."]);
          const before = sent.length;
          await tick(40_000);
          expect(sent, "the first tab tried again").toHaveLength(before);

          first.store.type(line.key, "Begun. More");
          heard();
          first.live(null);
          first.store.leave(line.key);
          first.read([top, rowMade("Begun.", "1")]);
          await tick(50, 10);
          expect(sent.slice(before).map((each) => each.words)).toEqual(["Begun. More"]);
          expect(new Set(sent.slice(0, before).map(({ key }) => key)).size).toBe(1);
        } finally {
          for (const close of closes) close();
          restore();
        }
      }));
  }

  for (const own of ["comes after", "is lost after"] as const) {
    test(`a new ${kind} that is open again while its save is on its way keeps its field when a second tab stores it first and the answer to its own save ${own} that, and the words typed next are saved once`, () =>
      onFakeClock(async () => {
        const held = Promise.withResolvers<unknown>();
        const { restore, sent, state } = server(() => held.promise);
        const first = tabOf([top]);
        const closes = [first.attach()];
        try {
          begin(first);
          state.answer = () => Promise.resolve(answer);
          closes.push(tabOf([top]).attach());
          await tick(20, 10);
          heard();
          if (own === "comes after") held.resolve(answer);
          else held.reject(new SendStoppedError());
          await tick(20, 10);
          expect(words(first), "the open row is gone").toEqual(["Begun."]);
          const before = sent.length;
          await tick(40_000);
          expect(sent, "the first tab tried again").toHaveLength(before);

          first.store.type(line.key, "Begun. More");
          first.live(null);
          first.store.leave(line.key);
          first.read([top, rowMade("Begun.", "1")]);
          await tick(50, 10);
          expect(sent.slice(before).map((each) => each.words)).toEqual(["Begun. More"]);
          expect(new Set(sent.map(({ key }) => key)).size).toBe(2);
        } finally {
          for (const close of closes) close();
          restore();
        }
      }));
  }

  for (const hears of ["after the page is left", "before the page is left"] as const) {
    test(`a new ${kind} that was open when its page was left, and that a second tab stored, is not drawn again when the page opens: the tab heard of it ${hears}`, () =>
      onFakeClock(async () => {
        const { restore, state } = server(lost);
        const first = tabOf([top]);
        const leavePage = first.attach();
        const closes: (() => void)[] = [];
        try {
          begin(first);
          await tick(5);
          if (hears === "after the page is left") leavePage();
          state.answer = () => Promise.resolve(answer);
          closes.push(tabOf([top]).attach());
          await tick(20, 10);
          heard();
          if (hears === "before the page is left") {
            expect(words(first)).toEqual(["Begun."]);
            leavePage();
          }
          expect(neverStored(first)).toEqual([]);
          first.live(null);
          closes.push(first.attach());
          await tick(40_000);
          expect(neverStored(first)).toEqual([]);
        } finally {
          for (const close of closes) close();
          restore();
        }
      }));
  }

  test(`a new ${kind} whose save is on its way when its page is left, and that a second tab stores first, is not drawn again when that save gets no answer`, () =>
    onFakeClock(async () => {
      const held = Promise.withResolvers<unknown>();
      const { restore, state } = server(() => held.promise);
      const first = tabOf([top]);
      const leavePage = first.attach();
      const closes: (() => void)[] = [];
      try {
        begin(first);
        state.answer = () => Promise.resolve(answer);
        closes.push(tabOf([top]).attach());
        await tick(20, 10);
        heard();
        leavePage();
        held.reject(new SendStoppedError());
        await tick(20, 10);
        first.live(null);
        closes.push(first.attach());
        await tick(40_000);
        expect(neverStored(first)).toEqual([]);
      } finally {
        for (const close of closes) close();
        restore();
      }
    }));

  test(`a try that waits ends with the row it was for: an edit of the same saved ${kind} begun after a second tab put the row away goes out only when it is left`, () =>
    onFakeClock(async () => {
      const row = treeNode({
        author: [READER],
        id: IDS.r3,
        kind: kind === "post" ? "comment" : kind,
        made_at: "2026-12-30T10:01:00Z",
        ...(kind === "requirement" ? { revision: "1" } : { words_revision: "1" }),
        text: "Stored words.",
      });
      const { restore, sent, state } = server(lost);
      const [first, second] = [tabOf([top, row]), tabOf([top, row])];
      const closes = [first.attach(), second.attach()];
      const saved = first.store;
      const shown = assembleTree([top, row]).rows.get(`${row.kind}/${IDS.r3}`);
      const opened = shown === undefined ? undefined : rowLine(shown);
      if (opened === undefined) throw new Error("the row takes no edit");
      try {
        saved.open(opened);
        first.live(opened.key);
        saved.type(opened.key, "First edit.");
        first.live(null);
        saved.leave(opened.key);
        await tick(5);
        expect(sent).toHaveLength(1);
        heard();
        second.store.open({ ...line, key: "line:other" });
        second.store.type("line:other", "Another row.");
        second.store.type(opened.key, "Stored words.");
        second.store.remove(opened.key);
        heard();
        expect(words(first)).toEqual(["Another row."]);

        state.answer = () => Promise.resolve(answer);
        saved.open(opened);
        first.live(opened.key);
        saved.type(opened.key, "Half a");
        await tick(RETRY_MS[0] + 500);
        expect(sent, "the old timer sent half of the next edit").toHaveLength(1);
      } finally {
        for (const close of closes) close();
        restore();
      }
    }));
}
