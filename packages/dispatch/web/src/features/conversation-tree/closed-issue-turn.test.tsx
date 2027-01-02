import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { browserLocks, onBrowserLocks } from "../../__tests__/browser-locks";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { assembleTree } from "./assemble";
import { keptLinesEntry } from "./kept-lines";
import { conversationPage, KEY } from "./tree-fixtures";
import * as stores from "./tree-line-store";
import { keepLines, type Line, readLines, unsaved } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";
import { useClosedIssueLines } from "./useClosedIssueLines";
import { NEW_POST_PAUSE_MS, useTreeLines } from "./useTreeLines";

const READER = "alice";
const LOCK = `dispatch.tree-lines:${KEY}`;
const IT = "line:it";
const WORDS = "The log keeps its order";
const MORE = `${WORDS} and its place`;
const STILL = `${MORE} still`;
const BAIT = "A line that always waits";
const READ = { first: conversationPage([]), loading: false };
const AFTER_ANSWER_MS = 1_000;
const NO_ANSWER_MS = 40_000;

type Answer = "stored" | "closed" | "refused" | "lost";

interface Out {
  readonly key: string;
  readonly words: string;
  readonly answer: (answer: Answer) => void;
}

interface SentBody {
  readonly body?: string;
  readonly question?: string;
}

const line = (more: Partial<Line> = {}): Line => ({
  after: null,
  key: IT,
  kind: "post",
  parent: null,
  text: WORDS,
  ...more,
});

const bait = line({ key: "line:bait", text: BAIT });

const refusedFor = (why: string): Partial<Line> => ({ failed: why, refused: [{ text: WORDS }] });

const question = (more: Partial<Line> = {}) => line({ kind: "question", ...more });

const refusedByClosing = question(refusedFor(TREE_WORDS.notes.issueClosed));

afterEach(() => {
  stores.resetTreeLineStores();
  window.localStorage.clear();
});

const openTabs = new Set<() => void>();

function openTab(isClosed: boolean) {
  stores.forgetTreeLineStores();
  const store = stores.treeLineStore(READER, KEY);
  stores.forgetTreeLineStores();
  const client = new QueryClient();
  const treeNow = { current: assembleTree([]) };
  const view = renderHook(
    ({ isClosed }: { readonly isClosed: boolean }) => {
      const given = spyOn(stores, "treeLineStore").mockReturnValue(store);
      const kept = useTreeLines({
        issueKey: KEY,
        login: READER,
        readAgain: () => undefined,
        readAt: 1,
        treeNow,
      });
      given.mockRestore();
      return useClosedIssueLines(KEY, kept, isClosed, READ);
    },
    {
      initialProps: { isClosed },
      wrapper: ({ children }: { readonly children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const now = () => view.result.current;
  const close = () => {
    if (openTabs.delete(close)) view.unmount();
  };
  openTabs.add(close);
  return {
    close,
    leave: () => act(() => now().leave(IT)),
    now,
    open: () => act(() => now().reopen(IT)),
    setClosed: (next: boolean) => view.rerender({ isClosed: next }),
    type: (text: string) => {
      act(() => now().reopen(IT));
      act(() => now().type(IT, text));
    },
  };
}

type Tab = ReturnType<typeof openTab>;

interface Scene {
  readonly grant: () => Promise<void>;
  readonly answerAll: (answer?: Answer) => Promise<void>;
  readonly isFree: () => Promise<boolean>;
  readonly out: readonly Out[];
  readonly requested: readonly string[];
  readonly sentOf: (words: string) => readonly Out[];
}

const hearStorage = () =>
  act(() => {
    window.dispatchEvent(new StorageEvent("storage", { key: keptLinesEntry(READER, KEY) }));
  });

async function onIssue(
  kept: readonly Line[],
  body: (scene: Scene) => Promise<void>,
  given?: LockManager | null
): Promise<void> {
  keepLines(READER, KEY, kept);
  const { locks, requested } = browserLocks(() => (run) => {
    let made: unknown;
    act(() => {
      made = run();
    });
    return made;
  });
  const out: Out[] = [];
  const answers: ((answer: Answer) => void)[] = [];
  const send = spyOn(api, "send").mockImplementation(((
    { body: sent }: WriteRequest,
    { key }: { readonly key: string }
  ) => {
    const { promise, reject, resolve } = Promise.withResolvers<unknown>();
    const { body: post, question: asked } = sent as SentBody;
    const answer = (how: Answer) => {
      if (how === "stored") resolve({ id: `new-${key}` });
      else if (how === "lost") reject(new SendStoppedError());
      else if (how === "refused") reject(new ApiError(400, { code: "BAD", error: "Too long." }));
      else reject(new ApiError(409, { code: "ISSUE_CLOSED", error: `${KEY} is closed` }));
    };
    answers.push(answer);
    out.push({ answer, key, words: post ?? asked ?? "" });
    return promise;
  }) as never);
  try {
    await onBrowserLocks(
      () =>
        onFakeClock(async () => {
          const otherTab = Promise.withResolvers<void>();
          void locks.request(LOCK, () => otherTab.promise);
          await body({
            answerAll: async (how = "stored") => {
              await act(async () => {
                for (const answer of answers.splice(0)) answer(how);
              });
              await tick(0);
            },
            grant: async () => {
              await act(async () => otherTab.resolve());
              await tick(0);
            },
            isFree: async () => {
              let isGranted = false;
              const stop = new AbortController();
              void locks
                .request(LOCK, { signal: stop.signal }, () => {
                  isGranted = true;
                })
                .catch(() => undefined);
              await tick(0);
              stop.abort();
              return isGranted;
            },
            out,
            requested,
            sentOf: (words) => out.filter((each) => each.words.startsWith(words)),
          });
        }),
      given === undefined ? locks : given
    );
  } finally {
    for (const close of openTabs) close();
    send.mockRestore();
  }
}

type State =
  | "typed in now"
  | "paused"
  | "being sent"
  | "stored by this tab"
  | "stored by the other tab"
  | "refused because the issue is closed"
  | "refused for another reason"
  | "emptied";

type Happening =
  | "typing goes on"
  | "the issue opens"
  | "the issue opens and closes again"
  | "the page is loaded again"
  | "the other tab has its turn first";

const STATES: Readonly<
  Record<State, { readonly kept: Line; readonly reach?: (tab: Tab, scene: Scene) => unknown }>
> = {
  "being sent": { kept: line(), reach: (tab) => tab.leave() },
  emptied: { kept: line(), reach: (tab) => tab.type("") },
  paused: { kept: line() },
  "refused because the issue is closed": { kept: refusedByClosing },
  "refused for another reason": { kept: line(refusedFor("Too long.")) },
  "stored by the other tab": {
    kept: line(),
    reach: async (_tab, { answerAll }) => {
      stores.treeLineStore(READER, KEY).leave(IT);
      await answerAll();
    },
  },
  "stored by this tab": {
    kept: line(),
    reach: async (tab, { answerAll }) => {
      tab.leave();
      await answerAll();
    },
  },
  "typed in now": { kept: line({ text: "" }), reach: (tab) => tab.type(MORE) },
};

const SENT_AT_THE_TURN: Readonly<Record<State, Readonly<Partial<Record<Happening, 0 | 1>>>>> = {
  "being sent": {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 0,
    "typing goes on": 0,
  },
  emptied: {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 0,
    "typing goes on": 0,
  },
  paused: {
    "the issue opens": 1,
    "the issue opens and closes again": 1,
    "the other tab has its turn first": 1,
    "the page is loaded again": 1,
    "typing goes on": 0,
  },
  "refused because the issue is closed": {
    "the issue opens": 1,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 0,
  },
  "refused for another reason": {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 0,
    "typing goes on": 0,
  },
  "stored by the other tab": {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the page is loaded again": 0,
    "typing goes on": 0,
  },
  "stored by this tab": {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 0,
    "typing goes on": 0,
  },
  "typed in now": {
    "the issue opens": 0,
    "the issue opens and closes again": 0,
    "the other tab has its turn first": 0,
    "the page is loaded again": 1,
    "typing goes on": 0,
  },
};

const happen = (what: Happening, tab: Tab): Tab => {
  if (what === "typing goes on") tab.type(STILL);
  else if (what === "the issue opens") tab.setClosed(false);
  else if (what === "the issue opens and closes again") {
    tab.setClosed(false);
    tab.setClosed(true);
  } else if (what === "the page is loaded again") {
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    tab.close();
    return openTab(true);
  }
  return tab;
};

for (const [state, happenings] of Object.entries(SENT_AT_THE_TURN)) {
  for (const [what, count] of Object.entries(happenings)) {
    test(`a line ${state}, and while the lock waits ${what}: ${count === 1 ? "it is sent once" : "the turn does not send it"}`, async () => {
      const { kept, reach } = STATES[state as State];
      await onIssue([bait, kept], async (scene) => {
        const other = what === "the other tab has its turn first" ? openTab(true) : undefined;
        const first = openTab(true);
        await reach?.(first, scene);
        await tick(0);
        const tab = happen(what as Happening, first);
        await tick(0);
        const before = scene.sentOf(WORDS).length;
        const { live } = tab.now();
        expect(scene.sentOf(BAIT), "nothing goes before the turn").toHaveLength(0);

        await scene.grant();
        for (let turn = 0; turn < 3; turn += 1) {
          if (state === "being sent") {
            await act(async () => scene.sentOf(BAIT).at(-1)?.answer("stored"));
          } else await scene.answerAll();
          await tick(AFTER_ANSWER_MS);
        }
        expect(scene.sentOf(BAIT), "the turn came").toHaveLength(1);
        expect(scene.sentOf(WORDS).slice(before)).toHaveLength(count);
        if (what === "typing goes on") {
          const { lines } = tab.now();
          expect(lines.find(({ key }) => key === IT)?.text).toBe(STILL);
        }
        if (state === "typed in now" && count === 0) {
          expect(live).toBe(IT);
          expect(tab.now().live, "the line stays open").toBe(IT);
        }
        other?.close();
      });
    });
  }
}

const WHILE_OUT: Readonly<Record<string, readonly boolean[]>> = {
  "closes again": [true],
  "closes and opens again": [true, false],
  "closes, opens and closes again": [true, false, true],
  "stays open": [],
};

const ONCE = { keys: 1, sends: 1 };
const REPEATED_BY_THE_STORE = { keys: 1, sends: 2 };
const AGAIN = { keys: 2, sends: 2 };

const SENT_IN_ALL: Readonly<Record<string, Readonly<Record<Answer, typeof ONCE>>>> = {
  "closes again": { closed: ONCE, lost: REPEATED_BY_THE_STORE, refused: ONCE, stored: ONCE },
  "closes and opens again": {
    closed: AGAIN,
    lost: REPEATED_BY_THE_STORE,
    refused: ONCE,
    stored: ONCE,
  },
  "closes, opens and closes again": {
    closed: ONCE,
    lost: REPEATED_BY_THE_STORE,
    refused: ONCE,
    stored: ONCE,
  },
  "stays open": { closed: ONCE, lost: REPEATED_BY_THE_STORE, refused: ONCE, stored: ONCE },
};

for (const [what, answers] of Object.entries(SENT_IN_ALL)) {
  for (const [how, { keys, sends }] of Object.entries(answers)) {
    test(`a question is out after its issue opened, the issue ${what}, and the answer is "${how}": ${sends} sent under ${keys} key(s)`, async () => {
      await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
        const tab = openTab(true);
        tab.setClosed(false);
        await grant();
        expect(out).toHaveLength(1);
        for (const isClosed of WHILE_OUT[what] ?? []) {
          tab.setClosed(isClosed);
          await tick(0);
        }
        expect(out, "one request is out at a time").toHaveLength(1);
        await answerAll(how as Answer);
        await tick(NO_ANSWER_MS);
        await answerAll();
        await tick(NO_ANSWER_MS);
        expect({ keys: new Set(out.map(({ key }) => key)).size, sends: out.length }).toEqual({
          keys,
          sends,
        });
        const isLeft = tab.now().lines.some((each) => each.key === IT && unsaved(each));
        expect(isLeft, "the words are stored, or stand as not saved").toBe(
          how === "refused" || (how === "closed" && sends === 1)
        );
      });
    });
  }
}

test("a question that was refused, whose issue opens, and that a person types in while the lock waits is not sent under them, and is sent once when they leave it", async () => {
  await onIssue([bait, refusedByClosing], async ({ answerAll, grant, sentOf }) => {
    const tab = openTab(true);
    tab.setClosed(false);
    tab.type(MORE);
    await grant();
    await answerAll();
    expect(sentOf(BAIT)).toHaveLength(1);
    expect(sentOf(WORDS)).toHaveLength(0);
    expect(tab.now().live).toBe(IT);
    tab.leave();
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(sentOf(WORDS).map(({ words }) => words)).toEqual([MORE]);
  });
});

for (const kind of ["post", "question"] as const) {
  test(`a ${kind} that a person types in again while the lock waits is not sent under them, and is sent once at the next pause`, async () => {
    await onIssue([line({ kind })], async ({ answerAll, grant, sentOf }) => {
      const tab = openTab(true);
      tab.type(MORE);
      await grant();
      await tick(NEW_POST_PAUSE_MS - 1_000);
      expect(sentOf(WORDS)).toHaveLength(0);
      expect(tab.now().live).toBe(IT);
      await tick(2_000);
      expect(sentOf(WORDS).map(({ words }) => words)).toEqual([MORE]);
      await tick(NO_ANSWER_MS);
      expect(tab.now().live, "a post that is saved at its pause stays open").toBe(
        kind === "post" ? IT : null
      );
      await answerAll(kind === "post" ? "stored" : "closed");
      await tick(NEW_POST_PAUSE_MS * 2);
      expect(sentOf(WORDS)).toHaveLength(1);
    });
  });
}

test("a line that a person opens while the lock waits stays open, and is sent once when they leave it", async () => {
  await onIssue([line(), bait], async ({ answerAll, grant, sentOf }) => {
    const tab = openTab(true);
    expect(tab.now().live).toBe(bait.key);
    tab.open();
    await grant();
    await answerAll();
    expect(sentOf(BAIT)).toHaveLength(1);
    expect(sentOf(WORDS)).toHaveLength(0);
    expect(tab.now().live).toBe(IT);
    tab.leave();
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(sentOf(WORDS)).toHaveLength(1);
  });
});

for (const isDropped of [false, true]) {
  test(`the second of two tabs sends nothing while the first has no answer, and closes the line once the first has stored it${isDropped ? " and no longer keeps it" : ""}`, async () => {
    await onIssue([line()], async ({ answerAll, grant, out }) => {
      openTab(true);
      const second = openTab(true);
      expect(second.now().live).toBe(IT);
      await grant();
      expect(out).toHaveLength(1);
      await tick(20_000);
      expect(out, "the first tab's request is still out").toHaveLength(1);
      await answerAll();
      if (isDropped) window.localStorage.removeItem(keptLinesEntry(READER, KEY));
      await tick(NO_ANSWER_MS);
      expect(out).toHaveLength(1);
      expect(second.now().live, "its field is closed").toBeNull();
    });
  });
}

test("a line that a person types in stays open in their tab when the other tab stores the same words", async () => {
  await onIssue([line()], async ({ answerAll, grant, out }) => {
    openTab(true);
    const second = openTab(true);
    await grant();
    second.type(MORE);
    second.type(WORDS);
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(second.now().lines.map(({ stored }) => stored?.kind)).toEqual(["comment"]);
    expect(second.now().live).toBe(IT);
    expect(out).toHaveLength(1);
  });
});

test("a question that two tabs hold is sent by one of them when the issue is reopened", async () => {
  await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
    const tabs = [openTab(true), openTab(true)];
    for (const tab of tabs) tab.setClosed(false);
    await grant();
    await tick(20_000);
    await answerAll();
    await tick(NO_ANSWER_MS);
    expect(out).toHaveLength(1);
  });
});

test("a question is not sent when its issue is closed again before this tab's turn", async () => {
  await onIssue([refusedByClosing], async ({ grant, out }) => {
    const tab = openTab(true);
    tab.setClosed(false);
    await tick(0);
    tab.setClosed(true);
    await grant();
    await tick(AFTER_ANSWER_MS);
    expect(out).toHaveLength(0);
  });
});

test("a server that still refuses a question after its issue is reopened is asked once", async () => {
  await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
    openTab(true).setClosed(false);
    await grant();
    for (let turn = 0; turn < 5; turn += 1) {
      await answerAll("closed");
      await tick(AFTER_ANSWER_MS);
    }
    expect(out).toHaveLength(1);
  });
});

test("the second of two tabs leaves a line alone that the server refused in the first", async () => {
  await onIssue([question()], async ({ answerAll, grant, out }) => {
    openTab(true);
    const second = openTab(true);
    await grant();
    await answerAll("closed");
    await tick(NO_ANSWER_MS);
    expect(out).toHaveLength(1);
    hearStorage();
    expect(second.now().lines.map(({ failed }) => failed)).toEqual([
      TREE_WORDS.notes.waitsForReopening,
    ]);
  });
});

test("a line that a person leaves in one tab is not sent by the other tab while it has no answer", async () => {
  await onIssue([line()], async ({ answerAll, grant, out }) => {
    const first = openTab(true);
    first.type(MORE);
    openTab(true);
    await grant();
    first.leave();
    hearStorage();
    await tick(20_000);
    expect(out).toHaveLength(1);
    await answerAll();
    hearStorage();
    await tick(NO_ANSWER_MS);
    expect(out).toHaveLength(1);
  });
});

test("a line that stands after another is sent in the same turn", async () => {
  const after = line({ after: bait.key });
  await onIssue([bait, after], async ({ answerAll, grant, isFree, out }) => {
    openTab(true);
    await grant();
    expect(out.map(({ words }) => words)).toEqual([BAIT]);
    await answerAll();
    await tick(20_000);
    expect(out.map(({ words }) => words)).toEqual([BAIT, WORDS]);
    expect(await isFree()).toBe(false);
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(await isFree()).toBe(true);
  });
});

test("the turn lasts until the answer is in the other tab's storage too, and ends when no answer comes", async () => {
  await onIssue([line()], async ({ grant, isFree, out }) => {
    openTab(true);
    await grant();
    await tick(31_000);
    expect(await isFree()).toBe(false);
    await tick(10_000);
    expect(await isFree(), "a server that does not answer").toBe(true);
    expect(out).toHaveLength(1);
  });
  await onIssue([line()], async ({ answerAll, grant, isFree }) => {
    openTab(true);
    await grant();
    await answerAll();
    await tick(100);
    expect(await isFree(), "just after the answer").toBe(false);
    await tick(AFTER_ANSWER_MS);
    expect(await isFree()).toBe(true);
  });
});

test("a turn in which nothing is due ends at once", async () => {
  await onIssue([line()], async ({ grant, isFree, out }) => {
    const tab = openTab(true);
    tab.type(MORE);
    await grant();
    expect(out).toHaveLength(0);
    expect(await isFree()).toBe(true);
  });
});

test("a page that is left keeps its turn until its line is stored, and gives up a turn it still waits for", async () => {
  await onIssue([line()], async ({ answerAll, grant, isFree, out }) => {
    const first = openTab(true);
    await grant();
    first.close();
    await tick(10_000);
    expect(await isFree()).toBe(false);
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(await isFree()).toBe(true);
    expect(out).toHaveLength(1);
  });
  await onIssue([line()], async ({ grant, out }) => {
    openTab(true).close();
    await grant();
    await tick(AFTER_ANSWER_MS);
    expect(out).toHaveLength(0);
    expect(readLines(READER, KEY).map(({ text }) => text)).toEqual([WORDS]);
  });
});

test("a line that another tab sent before it went away is sent again under the same key", async () => {
  const create = {
    key: "first-key",
    request: { body: { body: WORDS }, method: "POST", path: "/api/v2/issues/x/comments" },
    text: WORDS,
  } as unknown as NonNullable<Line["create"]>;
  await onIssue([line({ text: "" })], async ({ answerAll, grant, out }) => {
    openTab(true);
    await grant();
    keepLines(READER, KEY, [line({ create })]);
    hearStorage();
    await answerAll();
    await tick(AFTER_ANSWER_MS);
    expect(out.map(({ key }) => key)).toEqual(["first-key"]);
  });
});

test("a page asks for one turn at a time, however much is typed while it waits", async () => {
  await onIssue([bait, line({ text: "" })], async ({ requested }) => {
    const tab = openTab(true);
    await tick(0);
    const before = requested.length;
    for (let typed = 1; typed <= WORDS.length; typed += 1) tab.type(WORDS.slice(0, typed));
    await tick(0);
    expect(before, "the other tab's turn and this page's").toBe(2);
    expect(requested).toHaveLength(before);
  });
});

test("in a browser without locks a waiting line is sent once", async () => {
  await onIssue(
    [line()],
    async ({ answerAll, out }) => {
      openTab(true);
      await tick(0);
      await answerAll();
      await tick(AFTER_ANSWER_MS);
      expect(out).toHaveLength(1);
    },
    null
  );
});

test("a browser that refuses the lock is not asked again and again, and the line stays in the browser", async () => {
  const asked = { count: 0 };
  const request = async () => {
    asked.count += 1;
    if (asked.count < 50) throw new DOMException("No locks here.", "SecurityError");
    await new Promise(() => undefined);
  };
  await onIssue(
    [line()],
    async ({ out }) => {
      openTab(true);
      await tick(AFTER_ANSWER_MS);
      expect(asked.count).toBeLessThan(5);
      expect(out).toHaveLength(0);
      expect(readLines(READER, KEY).map(({ text }) => text)).toEqual([WORDS]);
    },
    { request } as unknown as LockManager
  );
});

test("CAND blur: a question whose field the second tab shows and loses while the first has no answer is sent once", async () => {
  await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
    const [first, second] = [openTab(true), openTab(true)];
    for (const tab of [first, second]) tab.setClosed(false);
    await grant();
    hearStorage();
    expect(out).toHaveLength(1);
    second.leave();
    await tick(1_000);
    console.log("CAND blur", out.map(({ key }) => key));
    expect(out).toHaveLength(1);
    await answerAll();
  });
});

test("CAND late storage: the second tab's turn comes before the answer is in its storage", async () => {
  await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
    const entry = keptLinesEntry(READER, KEY);
    const tabs = [openTab(true), openTab(true)];
    for (const tab of tabs) tab.setClosed(false);
    await grant();
    hearStorage();
    const late = window.localStorage.getItem(entry);
    await answerAll();
    const real = window.localStorage.getItem(entry);
    if (late !== null) window.localStorage.setItem(entry, late);
    await tick(1_000);
    console.log("CAND late", real, out.map(({ key }) => key));
    expect(out).toHaveLength(1);
  });
});

test("CAND by hand: the first tab leaves the field by hand just before the second's turn", async () => {
  await onIssue([refusedByClosing], async ({ answerAll, grant, out }) => {
    const [first, second] = [openTab(true), openTab(true)];
    second.setClosed(false);
    await tick(0);
    first.setClosed(false);
    first.leave();
    await grant();
    await tick(1_000);
    console.log("CAND hand", out.map(({ key }) => key));
    expect(out).toHaveLength(1);
    await answerAll();
  });
});
