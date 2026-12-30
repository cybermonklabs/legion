import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderHookResult, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { AnswerNotKeptError, ApiError, api } from "../../api/client";
import { draftStoresSignedOut } from "../conversation/unsent-drafts";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { KEY, READER, treeNode } from "./tree-fixtures";
import type { LineKind } from "./tree-lines";
import { type TreeLines, useTreeLines } from "./useTreeLines";

afterEach(() => {
  window.localStorage.clear();
});

interface Sent {
  readonly words: string;
  readonly key: string;
  readonly login: string | undefined;
  readonly method: string;
  readonly path: string;
  readonly under: string | undefined;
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
}

function server(answer: Answer) {
  const sent: Sent[] = [];
  const state = { answer };
  const send = spyOn(api, "send").mockImplementation(((
    request: { readonly body: SentBody; readonly method: string; readonly path: string },
    bounds: { readonly key: string; readonly login?: string }
  ) => {
    sent.push({
      key: bounds.key,
      login: bounds.login,
      method: request.method,
      path: request.path,
      under: request.body.under,
      words: request.body.body ?? request.body.question ?? request.body.ops?.[0]?.text ?? "",
    });
    return state.answer();
  }) as never);
  return { restore: () => send.mockRestore(), sent, state };
}

interface Shown {
  readonly at: number;
}

type View = RenderHookResult<TreeLines, Shown>;

function open(login: string) {
  const client = new QueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login });
  const tree = { nodes: [] as ConversationNode[] };
  const treeNow = { current: assembleTree(tree.nodes) };
  const reads = { count: 0 };
  const shown = { at: 0, shut: false };
  const readAgain = () => {
    reads.count += 1;
    setTimeout(() => {
      if (shown.shut) return;
      treeNow.current = assembleTree(tree.nodes);
      shown.at += 1;
      act(() => view.rerender({ at: shown.at }));
    }, 5);
  };
  const view: View = renderHook(
    ({ at }: Shown) => useTreeLines({ issueKey: KEY, login, readAgain, readAt: at, treeNow }),
    {
      initialProps: { at: shown.at },
      wrapper: ({ children }: { readonly children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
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

const wordsOf = (view: View) => view.result.current.lines.map((line) => line.text);

const rest = (ms: number) => act(() => Bun.sleep(ms));

test("a line whose send got no answer is shown to its own person alone: bob sees nothing and sends nothing, and alice finds it and sends it again as herself under its first key", async () => {
  const { restore, sent, state } = server(lost);
  try {
    const alice = open("alice");
    writeOne(alice.view, "Alice's line.");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.login).toBe("alice");
    alice.view.unmount();

    const bob = open("bob");
    await rest(20);
    expect(wordsOf(bob.view)).toEqual([]);
    expect(sent).toHaveLength(1);
    bob.view.unmount();

    state.answer = () => Promise.resolve({ id: "c1" });
    const again = open("alice");
    expect(wordsOf(again.view)).toEqual(["Alice's line."]);
    await waitFor(() => expect(sent).toHaveLength(2));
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
      const key = writeOne(alice.view, "The line.");
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.stored).toEqual({ id: "c1", kind: "comment" })
      );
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
  view: View,
  words: string,
  kind: "post" | "question" = "post"
): Promise<string> {
  const key = writeOne(view, words, kind);
  await waitFor(() =>
    expect(view.result.current.lines[0]?.stored).toEqual({
      id: "c1",
      kind: kind === "post" ? "comment" : "ask",
    })
  );
  return key;
}

function rewrite(view: View, key: string, words: string): void {
  act(() => view.result.current.type(key, words));
  act(() => view.result.current.leave(key));
}

test("an edit that got no answer is tried again later under its first key", async () => {
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const alice = open("alice");
    const key = await storedLine(alice.view, "The line.");
    state.answer = lost;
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
});

for (const [what, answer] of [
  ["got no answer", lost],
  ["met another person's sign-in", refused(409, "LOGIN_CHANGED")],
] as const) {
  test(`an edit that ${what} goes out again under its first key when its person opens the page again`, async () => {
    const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
    try {
      const alice = open("alice");
      const key = await storedLine(alice.view, "Alice's line.");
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
    const key = await storedLine(alice.view, "The line.");
    state.answer = refused(403, "FORBIDDEN");
    rewrite(alice.view, key, "Refused words.");
    await waitFor(() => expect(alice.view.result.current.lines[0]?.failed).toBeDefined());
    alice.view.unmount();

    state.answer = () => Promise.resolve({ id: "c1" });
    const again = open("alice");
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

test("words written after an edit that got no answer take its place, also when they are the saved ones", async () => {
  const { restore, sent, state } = server(() => Promise.resolve({ id: "c1" }));
  try {
    const alice = open("alice");
    const key = await storedLine(alice.view, "The line.");
    state.answer = lost;
    rewrite(alice.view, key, "Other words.");
    await waitFor(() => expect(sent).toHaveLength(2));
    await rest(20);
    state.answer = () => Promise.resolve({ id: "c1" });
    rewrite(alice.view, key, "The line.");
    await waitFor(() => expect(sent).toHaveLength(3));
    expect(sent[2]?.words).toBe("The line.");
    expect(sent[2]?.key).not.toBe(sent[1]?.key as string);
    await rest(50);
    expect(sent).toHaveLength(3);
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
      const key = what === "an edit" ? await storedLine(alice.view, "The line.") : undefined;
      const before = sent.length;
      state.answer = () => late.promise;
      if (key === undefined) writeOne(alice.view, "The words.");
      else rewrite(alice.view, key, "The words.");
      await waitFor(() => expect(sent).toHaveLength(before + 1));
      alice.view.unmount();
      late.reject(new SendStoppedError());
      state.answer = () => Promise.resolve({ id: "c1" });
      await Bun.sleep(2_500);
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
      kind === "requirement" ? { nodes: [{ address: "dispatch://requirement/r1" }] } : { id: "c1" }
    );

const running: Answer = async () => {
  await Bun.sleep(1);
  throw new ApiError(409, { code: "KEY_IN_FLIGHT", error: "The first try still runs." }, 1_000);
};

for (const kind of ["post", "question", "requirement"] as const) {
  test(`a new ${kind} whose send meets an earlier try still running is tried again under its key and is stored`, async () => {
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
  });
}

for (const kind of ["post", "question"] as const) {
  test(`an edit of a ${kind} whose send meets an earlier try still running is tried again under its key and is saved`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      const alice = open("alice");
      const key = await storedLine(alice.view, `The ${kind}.`, kind);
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
  });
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

function madeRow(kind: keyof typeof STORED, words: string, id = "n1"): ConversationNode {
  return treeNode({
    author: [READER],
    id,
    kind: STORED[kind],
    made_at: "2026-12-30T10:00:00Z",
    text: words,
  });
}

for (const [kind, landing, answer] of [
  ["post", "KEY_COMMITTED", committed],
  ["question", "KEY_COMMITTED", committed],
  ["requirement", "KEY_COMMITTED", committed],
  ["post", "ANSWER_NOT_KEPT", notKept],
] as const) {
  test(`a new ${kind} whose second try is answered ${landing} counts as saved: the tree is read again, the line stands for the row it made, nothing says it failed, and nothing sends it again`, async () => {
    const { restore, sent, state } = server(lost);
    try {
      const alice = open("alice");
      writeOne(alice.view, `The ${kind}.`, kind);
      await waitFor(() => expect(sent).toHaveLength(1));
      const reads = alice.reads.count;
      alice.tree.nodes = [madeRow(kind, `The ${kind}.`)];
      state.answer = answer;
      await waitFor(() => expect(sent).toHaveLength(2), { timeout: 5_000 });
      await waitFor(() =>
        expect(alice.view.result.current.lines[0]?.stored).toEqual({ id: "n1", kind: STORED[kind] })
      );
      const line = alice.view.result.current.lines[0];
      expect(line?.savedText).toBe(`The ${kind}.`);
      expect(line?.failed).toBeUndefined();
      expect(alice.reads.count).toBeGreaterThan(reads);
      alice.view.unmount();

      const again = open("alice");
      await rest(50);
      expect(sent).toHaveLength(2);
      again.view.unmount();
    } finally {
      restore();
    }
  });
}

test("a new post answered KEY_COMMITTED whose row the next read of the tree does not hold leaves the lines, and nothing sends it again", async () => {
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
});

test("words typed into a new post while its KEY_COMMITTED landing waits for the tree go out as an edit of the row it made", async () => {
  const { restore, sent, state } = server(lost);
  try {
    const alice = open("alice");
    const key = writeOne(alice.view, "The post.");
    await waitFor(() => expect(sent).toHaveLength(1));
    alice.tree.nodes = [madeRow("post", "The post.")];
    state.answer = committed;
    rewrite(alice.view, key, "The post, and more.");
    await waitFor(() =>
      expect(sent.at(-1)).toMatchObject({ method: "PATCH", words: "The post, and more." })
    );
    expect(sent.map(({ method }) => method)).toEqual(["POST", "POST", "PATCH"]);
    expect(sent[1]?.key).toBe(sent[0]?.key as string);
    alice.view.unmount();
  } finally {
    restore();
  }
});

test("a line written under a new post waits for it, and goes under the row it made once its KEY_COMMITTED landing finds that row", async () => {
  const { restore, sent, state } = server(lost);
  try {
    const alice = open("alice");
    const parent = writeOne(alice.view, "The post.");
    await waitFor(() => expect(sent).toHaveLength(1));
    let child = "";
    act(() => {
      child = alice.view.result.current.open({ after: null, parent });
    });
    act(() => alice.view.result.current.type(child, "The reply."));
    act(() => alice.view.result.current.leave(child));
    await rest(20);
    expect(sent).toHaveLength(1);
    alice.tree.nodes = [madeRow("post", "The post.")];
    state.answer = committed;
    await waitFor(() => expect(sent).toHaveLength(3), { timeout: 5_000 });
    expect(sent[1]).toEqual(sent[0] as Sent);
    expect(sent[2]).toMatchObject({
      method: "POST",
      under: `dispatch://${KEY}/comment/n1`,
      words: "The reply.",
    });
    alice.view.unmount();
  } finally {
    restore();
  }
});

for (const [kind, landing, answer] of [
  ["post", "KEY_COMMITTED", committed],
  ["question", "KEY_COMMITTED", committed],
  ["post", "ANSWER_NOT_KEPT", notKept],
] as const) {
  test(`an edit of a ${kind} whose second try is answered ${landing} counts as saved: its words are the saved ones, the tree is read again, and nothing says it failed or sends it again`, async () => {
    const { restore, sent, state } = server(made(kind));
    try {
      const alice = open("alice");
      const key = await storedLine(alice.view, `The ${kind}.`, kind);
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
  });
}
