import { beforeAll, expect, spyOn, test } from "bun:test";
import { type MutationKey, QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { signOutItem } from "./__tests__/account-menu";
import { commentThreadPage } from "./__tests__/comment-fixture";
import {
  commentA,
  commentB,
  endAsAReload,
  listTurn,
  planner,
  replyField,
} from "./__tests__/draft-matrix-fixture";
import { settle } from "./__tests__/fake-clock";
import { answerRequests } from "./__tests__/network";
import { answerAgentStates } from "./__tests__/send-answers";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api } from "./api/client";
import { otherTab, renderApp } from "./app-sign-out-fixture";
import type { DraftStoreContribution } from "./contributions/draft";
import { DRAFT_STORES } from "./drafts.generated";
import { composerNameOf } from "./features/conversation/composer-names";
import { threadReplySendKey } from "./features/conversation/usePhoneThread";
import { issue } from "./features/margin/margin-fixture";
import { buildIssuePath } from "./features/refs/page-routes";
import { entryNames, readEntry } from "./features/writes/tab-storage";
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

const SIGNED_IN_LINE = /^Signed in as \S+$/;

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

test("after a reload, a composer whose reads the query client holds as the shell is drawn opens on the draft the tab kept", async () => {
  const user = userEvent.setup();
  const restoreReads = answerIssueReads();
  const at = buildIssuePath({ key: issue.key, kind: "conversation" });
  const whoAmI = async () => named("alice");
  let app = renderApp({ at, whoAmI });
  const typed = "Alice's comment, typed before the reload";
  try {
    const composer = await screen.findByRole("form", { name: "Comment composer" });
    const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.click(field);
    await user.paste(typed);
    const before = app.queryClient;
    endAsAReload(() => app.teardown());
    app = renderApp({ at, queryClient: holdingTheReadsOf(before), whoAmI });
    const back = await screen.findByRole("form", { name: "Comment composer" });
    expect(within(back).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" }).value).toBe(
      typed
    );
  } finally {
    app.teardown();
    restoreReads();
  }
});

const DOCKED_KEY: MutationKey = ["conversation-composer", issue.key];

const UNREADABLE = [
  {
    away: '[{"owner":{"issueKey":"CORE-1","kind":"issue"},"replyTo":null,"text":"Older words"}]',
    kept: "in an older release's shape",
    unsent: '{"body":42,"mentions":[],"replacement":""}',
  },
  { away: '[{"draft":{"body":"Cut', kept: "as text that does not parse", unsent: '{"body":"Cut' },
] as const;

function keptBeforeTheLoad(store: "away" | "unsent", name: string, text: string): void {
  sessionStorage.setItem(
    `dispatch.draft:${store}:${name}`,
    JSON.stringify({ login: "alice", text, version: 1 })
  );
}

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
  test(`after a reload, a draft the tab kept by address ${kept} is none: the docked composer opens empty`, async () => {
    const restoreReads = answerIssueReads();
    keptBeforeTheLoad("away", composerNameOf(DOCKED_KEY), away);
    const app = renderApp({
      at: buildIssuePath({ key: issue.key, kind: "conversation" }),
      whoAmI: async () => named("alice"),
    });
    try {
      const drawn = await drawnField(() =>
        within(screen.getByRole("form", { name: "Comment composer" })).getByRole("textbox", {
          name: "Comment",
        })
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
    keptBeforeTheLoad(
      "unsent",
      composerNameOf(threadReplySendKey(DOCKED_KEY, commentA.id)),
      unsent
    );
    const app = renderApp({
      at: buildIssuePath({ key: issue.key, kind: "conversation" }),
      whoAmI: async () => named("alice"),
    });
    try {
      const expand = await waitFor(() =>
        within(listTurn(commentA.id)).getByRole("button", { name: "Expand thread" })
      );
      const closed = keptLines();
      await user.click(expand);
      const drawn = await drawnField(() => replyField(listTurn(commentA.id)));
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
  const at = buildIssuePath({ key: issue.key, kind: "conversation" });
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
    const composer = await screen.findByRole("form", { name: "Comment composer" });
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
    const back = await screen.findByRole("form", { name: "Comment composer" });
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
  const at = buildIssuePath({ key: issue.key, kind: "conversation" });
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
      const composer = await screen.findByRole("form", { name: "Comment composer" });
      const field = within(composer).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
      await user.click(field);
      await user.paste(typed);

      if (signer === undefined) {
        await user.click(await signOutItem(user));
      } else {
        login = undefined;
        act(() => signer.say({ signedOut: "alice" }));
      }
      await screen.findByRole("link", { name: "Sign in with Google" });
      const signedOut = draftsKept();

      login = next;
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByText(wholeText(`Signed in as ${next}`));
      const back = await screen.findByRole("form", { name: "Comment composer" });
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

const draftStores: readonly DraftStoreContribution[] = DRAFT_STORES;

interface PlantedDraft {
  readonly store: string;
  readonly entry: string;
  readonly unreadable: string;
}

// A store keeps each draft as the tab's entry `dispatch.draft:<name>:<key>`, under the person's
// login, and takes the entries of its names up at that person's sign-in, as after a reload. Beside
// each draft lies an entry that no store can read: before a sign-out only the store's own reading
// of its entries removes it, so its going shows that the store took the draft up.
function plantADraftInEachStore(login: string): readonly PlantedDraft[] {
  const planted = draftStores.flatMap((store) =>
    store.names.map((name) => ({
      entry: `dispatch.draft:${name}:typed`,
      store: store.id,
      text: `Words ${login} typed into the ${name} store`,
      unreadable: `dispatch.draft:${name}:unreadable`,
    }))
  );
  for (const { entry, text, unreadable } of planted) {
    window.sessionStorage.setItem(entry, JSON.stringify({ login, text, version: 1 }));
    window.sessionStorage.setItem(unreadable, JSON.stringify({ login }));
  }
  return planted;
}

// The tab's draft entries of each store, each with the login it holds.
function draftsOfEachStore(): Record<string, string[]> {
  const storage = window.sessionStorage;
  return Object.fromEntries(
    draftStores.map((store) => [
      store.id,
      store.names
        .flatMap((name) => entryNames(storage, `dispatch.draft:${name}:`))
        .map((entry) => {
          const kept = readEntry(storage, entry);
          const login = typeof kept === "object" && kept !== null ? Reflect.get(kept, "login") : "";
          return `${entry} (${String(login)})`;
        })
        .sort(),
    ])
  );
}

test("every contributed draft store is empty after sign-out and after a change of login", async () => {
  expect(draftStores.length, "the index lists no draft store").toBeGreaterThan(0);
  const planted = plantADraftInEachStore("alice");
  for (const store of draftStores) store.reload?.();
  const user = userEvent.setup();
  let login: string | undefined = "alice";
  const app = renderApp({
    logout: async () => {
      login = undefined;
      return { ok: true as const };
    },
    whoAmI: async () => {
      if (login === undefined) throw new ApiError(401, { error: "unauthorized" });
      return named(login);
    },
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const typed = draftsOfEachStore();
    const read = draftStores.filter((store) =>
      planted.every(
        ({ store: id, unreadable }) =>
          id !== store.id || window.sessionStorage.getItem(unreadable) === null
      )
    );
    console.log(`draft stores read: ${read.length} (${read.map(({ id }) => id).join(", ")})`);

    await user.click(await signOutItem(user));
    await screen.findByRole("link", { name: "Sign in with Google" });
    const signedOut = draftsOfEachStore();

    login = "bob";
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as bob"));
    const bob = draftsOfEachStore();

    const none = Object.fromEntries(draftStores.map(({ id }) => [id, []]));
    expect({ bob, read: read.length, signedOut, typed }).toEqual({
      bob: none,
      read: draftStores.length,
      signedOut: none,
      typed: Object.fromEntries(
        draftStores.map(({ id }) => [
          id,
          planted
            .filter(({ store }) => store === id)
            .map(({ entry }) => `${entry} (alice)`)
            .sort(),
        ])
      ),
    });
  } finally {
    app.teardown();
  }
});
