import { beforeAll, expect, spyOn, test } from "bun:test";
import { type MutationKey, QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { commentThreadPage } from "./__tests__/comment-fixture";
import {
  commentA,
  commentB,
  endAsAReload,
  planner,
  replyField,
} from "./__tests__/draft-matrix-fixture";
import { settle } from "./__tests__/fake-clock";
import { answerRequests } from "./__tests__/network";
import { answerAgentStates } from "./__tests__/send-answers";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api } from "./api/client";
import { otherTab, renderApp } from "./app-sign-out-fixture";
import { composerNameOf } from "./features/conversation/composer-names";
import { answeredAsk, thread } from "./features/inbox/ask-card-fixture";
import { reloadReplyDrafts, replyDraft } from "./features/inbox/reply-drafts";
import { issue } from "./features/margin/margin-fixture";
import { buildIssuePath } from "./features/refs/page-routes";
import "./features/agents/AgentsPage";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

type SignedInUser = { event_head: string; kind: "user"; login: string };

const named = (login: string): SignedInUser => ({ event_head: "0", kind: "user", login });

function answerAgentReads(): () => void {
  const reads = [
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockImplementation(async () => ({ unread_replies: 0 }));
  return () => {
    for (const read of reads) read.mockRestore();
  };
}

async function typeIntoPlanner(user: UserEvent, words: string) {
  const region = await screen.findByRole("region", { name: "Agents" });
  const row = (await within(region).findByRole("heading", { name: "Planner" })).closest("article");
  if (row === null) throw new Error("the Planner's row is missing");
  await user.click(within(row).getByRole("button", { name: "Planner" }));
  const field = await within(row).findByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
  await user.click(field);
  await user.paste(words);
  expect(field.value).toBe(words);
  return { field, row };
}

const SIGNED_IN_LINE = /^Signed in as$/;

function shellsDrawn() {
  const logins: string[] = [];
  const read = () => {
    for (const line of screen.queryAllByText(SIGNED_IN_LINE)) {
      const login = (line.textContent ?? "").replace(/^Signed in as /, "");
      if (logins.at(-1) !== login) logins.push(login);
    }
  };
  const observer = new MutationObserver(read);
  observer.observe(document.body, { characterData: true, childList: true, subtree: true });
  return {
    names: () => {
      read();
      return logins.join(" ");
    },
    stop: () => observer.disconnect(),
  };
}

function freshFor30s(queryClient: QueryClient): void {
  queryClient.setQueryDefaults(["whoami"], { staleTime: 30_000 });
}

test("the same person's sign-in from another tab keeps the shell and the words typed in it", async () => {
  const user = userEvent.setup();
  const restoreReads = answerAgentReads();
  const shells = shellsDrawn();
  let asked = 0;
  const app = renderApp({
    at: "/agents",
    whoAmI: async () => {
      asked += 1;
      return named("alice");
    },
  });
  freshFor30s(app.queryClient);
  const tab = new BroadcastChannel("dispatch-sign-in");
  const typed = "Alice's words for the planner";
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const { field, row } = await typeIntoPlanner(user, typed);
    const signedInLine = screen.getByText(wholeText("Signed in as alice"));
    expect(asked).toBe(1);

    act(() => tab.postMessage("alice"));
    await waitFor(() => expect(asked).toBe(2));
    await waitFor(() => expect(app.queryClient.isFetching({ queryKey: ["whoami"] })).toBe(0));
    expect(within(row).getByRole("textbox", { name: "Comment" })).toBe(field);
    expect(field.value).toBe(typed);
    expect(screen.getByText(wholeText("Signed in as alice"))).toBe(signedInLine);
    expect(shells.names()).toBe("alice");
  } finally {
    shells.stop();
    tab.close();
    app.teardown();
    restoreReads();
  }
});

function answerIssueReads(): () => void {
  const state = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };
  const reads = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({ "CORE-1": state }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listAskThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMessageThreads").mockResolvedValue({ before: null, remaining: 0, threads: [] }),
    spyOn(api, "listMyReplies").mockResolvedValue({
      as_of: commentA.created_at,
      limit: 100,
      offset: 0,
      rows: [],
      total: 0,
    }),
    spyOn(api, "listComments").mockResolvedValue([commentA, commentB]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([commentA, commentB])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
  ];
  answerRequests(
    http.get("/api/v1/projects/:project/architecture-sources", () => Response.json([]))
  );
  return () => {
    for (const read of reads) read.mockRestore();
  };
}

function holdingTheReadsOf(before: QueryClient): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const { queryKey, state } of before.getQueryCache().getAll()) {
    if (state.data !== undefined) client.setQueryData(queryKey, state.data);
  }
  return client;
}

const rootThreads = buildIssuePath({ key: issue.key, kind: "threads" });

async function openComment(user: UserEvent): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: "New comment" }));
  const box = await screen.findByRole("region", { name: "New comment" });
  return within(box).getByRole("form", { name: "Comment composer" });
}

test("after a reload, a composer whose reads the query client holds as the shell is drawn opens on the draft the tab kept", async () => {
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  const at = rootThreads;
  const whoAmI = async () => named("alice");
  let app = renderApp({ at, whoAmI });
  const typed = "Alice's comment, typed before the reload";
  try {
    const composer = await openComment(user);
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(typed);
    const before = app.queryClient;
    endAsAReload(() => app.teardown());
    app = renderApp({ at, queryClient: holdingTheReadsOf(before), whoAmI });
    const back = await openComment(user);
    expect(within(back).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe(
      typed
    );
  } finally {
    app.teardown();
    restoreReads();
  }
});

const ROOT_KEY: MutationKey = ["threads-root-post", issue.key, "comment"];
const REPLY_KEY: MutationKey = ["threads-reply", commentA.id, commentA.id];

const UNREADABLE = [
  {
    away: '[{"owner":{"issueKey":"CORE-1","kind":"issue"},"replyTo":null,"text":"Older words"}]',
    kept: "in an older release's shape",
    unsent: '{"body":42,"mentions":[],"replacement":""}',
  },
  { away: '[{"draft":{"body":"Cut', kept: "as text that does not parse", unsent: '{"body":"Cut' },
] as const;

function keptBeforeTheLoad(store: "away" | "reply" | "unsent", name: string, text: string): void {
  sessionStorage.setItem(
    `dispatch.draft:${store}:${name}`,
    JSON.stringify({ login: "alice", text, version: 1 })
  );
}

test("New comment restores a root comment drafted in Conversation before upgrading", async () => {
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  const body = "A comment drafted before the Threads cutover";
  keptBeforeTheLoad(
    "away",
    composerNameOf(["conversation-composer", issue.key]),
    JSON.stringify([
      {
        draft: { body, replacement: "" },
        kind: "comment",
        owner: { issueKey: issue.key, kind: "issue" },
        replyTo: null,
      },
    ])
  );
  const app = renderApp({ at: rootThreads, whoAmI: async () => named("alice") });
  try {
    const form = await openComment(user);
    const field = within(form).getByRole("textbox", { name: "Comment" });
    expect(field).toHaveValue(body);
  } finally {
    app.teardown();
    restoreReads();
  }
});

test("Threads restores a settled ask reply drafted before upgrading", async () => {
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  const ask = answeredAsk({ id: "4618ef14-0ad2-43c9-a848-5bd53f9f8361", issue_key: issue.key });
  const readAsk = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const body = "A reply drafted before the Threads cutover";
  reloadReplyDrafts();
  keptBeforeTheLoad("reply", ask.id, body);
  const app = renderApp({
    at: buildIssuePath({ id: ask.id, key: issue.key, kind: "ask" }),
    whoAmI: async () => named("alice"),
  });
  try {
    const view = await screen.findByRole("region", { exact: true, name: "Threads" });
    expect(replyDraft(ask.id)).toBe(body);
    const trigger = await within(view).findByRole("button", { exact: true, name: "Reply" });
    const askReplyField = async () => {
      const box = await waitFor(() => {
        const reply = view.querySelector<HTMLElement>(`[data-thread-box="${ask.id}"]`);
        if (reply === null) throw new Error("The settled ask's reply box did not open");
        return reply;
      });
      return within(box).getByRole("textbox", { exact: true, name: "Reply" });
    };
    await user.click(trigger);
    const field = await askReplyField();
    expect(field).toHaveValue(body);
    await user.clear(field);
    expect(replyDraft(ask.id)).toBe("");
    await user.click(trigger);
    expect(field.isConnected).toBe(false);
    await user.click(trigger);
    expect(await askReplyField()).toHaveValue("");
  } finally {
    app.teardown();
    readAsk.mockRestore();
    restoreReads();
  }
});

async function drawnField(
  field: () => HTMLTextAreaElement
): Promise<{ failed: string[] } | { text: string }> {
  const shown = () => {
    const failed = screen
      .queryAllByText(/^Something went wrong in /)
      .map((heading) => heading.closest("section")?.textContent ?? "");
    return failed.length > 0 ? { failed } : { text: field().value };
  };
  await waitFor(shown);
  await act(settle);
  return shown();
}

const keptLines = () =>
  screen
    .queryAllByRole("status")
    .map((line) => line.textContent ?? "")
    .filter((line) => /\bkept\b/.test(line));

for (const { away, kept } of UNREADABLE) {
  test(`after a reload, a draft the tab kept by address ${kept} is none: New comment opens empty`, async () => {
    const user = userEvent.setup();
    const restoreReads = answerIssueReads();
    keptBeforeTheLoad("away", composerNameOf(ROOT_KEY), away);
    const app = renderApp({
      at: rootThreads,
      whoAmI: async () => named("alice"),
    });
    try {
      const composer = await openComment(user);
      const drawn = await drawnField(() =>
        within(composer).getByRole("textbox", { name: "Comment" })
      );
      expect({ drawn, said: keptLines() }).toEqual({ drawn: { text: "" }, said: [] });
    } finally {
      app.teardown();
      restoreReads();
    }
  });
}

for (const { kept, unsent } of UNREADABLE) {
  test(`after a reload, a thread's reply the tab kept ${kept} is none: the card's reply opens empty`, async () => {
    const user = userEvent.setup();
    const restoreReads = answerIssueReads();
    keptBeforeTheLoad("unsent", composerNameOf(REPLY_KEY), unsent);
    const app = renderApp({
      at: buildIssuePath({ key: issue.key, kind: "threads", record: commentA.id }),
      whoAmI: async () => named("alice"),
    });
    try {
      const entry = await waitFor(() => {
        const open = document.querySelector<HTMLElement>(`[data-thread-entry="${commentA.id}"]`);
        if (open === null) throw new Error("Threads drew no entry to reply to");
        return open;
      });
      const closed = keptLines();
      await user.click(within(entry).getByRole("button", { name: "Reply" }));
      const drawn = await drawnField(() => {
        const box = document.querySelector<HTMLElement>(`[data-thread-box="${commentA.id}"]`);
        if (box === null) throw new Error("Threads drew no reply box");
        return replyField(box);
      });
      expect({ closed, drawn }).toEqual({ closed: [], drawn: { text: "" } });
    } finally {
      app.teardown();
      restoreReads();
    }
  });
}

test("a lapse, then the same person's sign-in, opens the composer on the words typed before the lapse", async () => {
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  const at = rootThreads;
  let lapsed = false;
  const app = renderApp({
    at,
    whoAmI: async () => {
      if (lapsed) throw new ApiError(401, { error: "unauthorized" });
      return named("alice");
    },
  });
  const typed = "Alice's comment, typed before the lapse";
  try {
    const composer = await openComment(user);
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(typed);

    lapsed = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
    expect(screen.queryByRole("region", { name: "Kept changes" })).toBeNull();
    expect(screen.queryByText(typed)).toBeNull();

    lapsed = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const back = await openComment(user);
    expect(within(back).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe(
      typed
    );
  } finally {
    app.teardown();
    restoreReads();
  }
});

function draftsKept(): string[] {
  const storage = window.sessionStorage;
  return Array.from({ length: storage.length }, (_, index) => storage.key(index))
    .filter((name): name is string => name?.startsWith("dispatch.draft:") === true)
    .map((name) => {
      const kept: unknown = JSON.parse(storage.getItem(name) ?? "null");
      const login = typeof kept === "object" && kept !== null ? Reflect.get(kept, "login") : "";
      return `${name} (${String(login)})`;
    });
}

type SignedOutIn = "this tab" | "another tab";

async function afterASignOut(where: SignedOutIn): Promise<Record<string, unknown>> {
  const typed = "Alice's comment, typed before she signed out";
  const at = rootThreads;
  const seen: Record<string, unknown> = {};
  for (const next of ["alice", "bob"]) {
    const user = userEvent.setup();
    const restoreReads = answerIssueReads();
    let login: string | undefined = "alice";
    const app = renderApp({
      at,
      logout: async () => {
        login = undefined;
        return { ok: true as const };
      },
      whoAmI: async () => {
        if (login === undefined) throw new ApiError(401, { error: "unauthorized" });
        return named(login);
      },
    });
    const signer = where === "another tab" ? otherTab("tab-2") : undefined;
    try {
      const composer = await openComment(user);
      const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await user.click(field);
      await user.paste(typed);

      if (signer === undefined) {
        await user.click(screen.getByRole("button", { name: "Sign out" }));
      } else {
        login = undefined;
        act(() => signer.say({ signedOut: "alice" }));
      }
      await screen.findByRole("link", { name: "Sign in with Google" });
      const signedOut = draftsKept();

      login = next;
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByText(wholeText(`Signed in as ${next}`));
      const back = await openComment(user);
      const opened = within(back).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      seen[next] = {
        composer: opened.value,
        kept: draftsKept(),
        shown: screen.queryAllByDisplayValue(typed).length,
        signedOut,
      };
    } finally {
      signer?.close();
      app.teardown();
      restoreReads();
    }
  }
  return seen;
}

const NOTHING_OF_ALICES = { composer: "", kept: [], shown: 0, signedOut: [] };

test("a sign-out, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts", async () => {
  expect(await afterASignOut("this tab")).toEqual({
    alice: NOTHING_OF_ALICES,
    bob: NOTHING_OF_ALICES,
  });
});

test("a sign-out in another tab, then the same person's or another person's sign-in, opens the composer empty and leaves the tab none of the person's drafts", async () => {
  expect(await afterASignOut("another tab")).toEqual({
    alice: NOTHING_OF_ALICES,
    bob: NOTHING_OF_ALICES,
  });
});
