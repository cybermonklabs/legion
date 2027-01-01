import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: the bare pointer press below has no user-event form - `click` would also send the click this row proves the page has not had.
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { signOutItem } from "./__tests__/account-menu";
import { endAsAReload, planner } from "./__tests__/draft-matrix-fixture";
import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { afterFrameAndTasks } from "./__tests__/frames";
import { graphNode, referencedByPageAt } from "./__tests__/graph-fixture";
import { pressHeld } from "./__tests__/held-press";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { lateEndings } from "./__tests__/late-endings";
import { answerAgentStates } from "./__tests__/send-answers";
import { userOnFakeClock } from "./__tests__/user";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import type { GraphReferences } from "./api/types";
import { aliceWrite, type OtherTab, otherTab, renderApp } from "./app-sign-out-fixture";
import { DRAFT_STORES } from "./drafts.generated";
import { type LiveViews, liveViewsOf } from "./features/agent-view/live-views";
import { unsentDraftsOf } from "./features/conversation/unsent-drafts";
import { answerDraft, setAnswerDraft } from "./features/inbox/answer-drafts";
import { setReplyDraft, useReplyDraft } from "./features/inbox/reply-drafts";
import { emulateChromiumFocusFixup } from "./features/issue-page/chromium-focus-fixup";
import { LIST_MORE_WORDS } from "./features/issue-page/details-leaves";
import { SHOW_MORE } from "./features/issue-page/show-more-fixture";
import { IssueReferencedBy } from "./features/refs/IssueReferencedBy";
import { ReferencedBy } from "./features/refs/ReferencedBy";
import { comments, ISSUE, REFERENCE } from "./features/refs/referenced-by-list-fixture";
import {
  type ReferencedByCount,
  type ReferencedByPage,
  referencedByWindow,
} from "./features/refs/referenced-by-pages";
import { OTHER_TABS_ANSWER_MS, type UnsentChange } from "./features/shell/sign-in-channel";
import { quoteInto, quoteWaiting, useQuoteIntake } from "./features/threads/quote-reply";
import { stoppedWriteNote } from "./features/writes/keyed-write";
import { entryNames, readEntry } from "./features/writes/tab-storage";
import { writesOf } from "./features/writes/write-store";
import { preloadRoute, routeAt } from "./route-loaders";
import "./features/agent-view/AgentConversationPage";
import "./features/margin/Margin";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await preloadRoute(routeAt("/"));
});

afterEach(() => {
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

const about = (field: string, login: string) => expect.objectContaining({ [field]: login });

const change = (label: string, key = `key of ${label}`): UnsentChange => ({ key, label });

test("Sign out keeps the focus while the sign-out runs", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ ok: true }>();
  const app = renderApp({
    logout: () => answer.promise,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const button = await signOutItem(user);
    await pressHeld(user, button, { name: "Sign out", sent: () => app.logout.mock.calls.length });
    expect(button).toHaveTextContent("Signing out…");
  } finally {
    await act(async () => answer.resolve({ ok: true }));
    app.teardown();
  }
});

test("Retry hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ ok: true }>();
  const app = renderApp({
    logout: () => answer.promise,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  app.logout.mockRejectedValueOnce(new ApiError(403, { error: "Not now." }));
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const signOut = await signOutItem(user);
    await user.click(signOut);
    const retry = within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }));
  } finally {
    await act(async () => answer.resolve({ ok: true }));
    stopFixup();
    app.teardown();
  }
});

const LIVE_SESSION = planner.session_id;
const LIVE_DRAFT_PREFIX = "dispatch.draft:live:";
const LIVE_DRAFT_KEY = `${LIVE_DRAFT_PREFIX}${LIVE_SESSION}`;
const ALICE_LIVE_DRAFT = "Alice's unsent live message";

function expectNoLiveDraft(views: LiveViews): void {
  expect(views.draft(LIVE_SESSION)).toBe("");
  expect(views.pendingAttachments(LIVE_SESSION)).toBe(0);
  expect(views.hasInterruptedAttachment(LIVE_SESSION)).toBe(false);
}

function answersHeardBy(listener: OtherTab | undefined): number {
  return (listener?.told ?? []).filter(
    (message) => typeof message === "object" && message !== null && "answer" in message
  ).length;
}

async function answersIn(listener: OtherTab | undefined, count: number): Promise<void> {
  await onRealTurns(
    () => answersHeardBy(listener) >= count,
    `the silent tab to have heard ${count} answers to the sign-out question`
  );
  await act(realTurn);
}

test("a sign-out discards only once Dispatch answers it, and one that fails keeps every write", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const first = Promise.withResolvers<{ ok: true }>();
  let signedIn = true;
  let logouts = 0;
  const app = renderApp({
    logout: () => {
      logouts += 1;
      if (logouts === 1) return first.promise;
      signedIn = false;
      return Promise.resolve({ ok: true });
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const live = liveViewsOf(app.queryClient);
    act(() => {
      live.keepOpen(LIVE_SESSION);
      live.setDraft(LIVE_SESSION, ALICE_LIVE_DRAFT);
      live.startAttachments(LIVE_SESSION, 1);
    });
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    void aliceWrite(app.queryClient, attempts, "CORE-2 set to done", true);
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(2));

    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    expect(app.asked).toHaveLength(1);
    await waitFor(() => expect(tab.told).toContainEqual(about("signingOut", "alice")));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(writesOf(app.queryClient).rows()).toHaveLength(3);
    expect(keptWrites()).toHaveLength(2);
    expect(live.draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
    expect(live.pendingAttachments(LIVE_SESSION)).toBe(1);

    act(() => first.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" })));
    const alert = await screen.findByText(/^The sign-out did not go through\./);
    expect(alert).toHaveAttribute("role", "alert");
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(
      writesOf(app.queryClient)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to done", "CORE-2 set to done"]);
    expect(keptWrites()).toHaveLength(2);
    expect(live.draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
    expect(live.pendingAttachments(LIVE_SESSION)).toBe(1);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
      unfinishedAttachment: true,
    });
    await waitFor(() => expect(tab.told).toContainEqual(about("stillSignedIn", "alice")));
    expect(tab.told).not.toContainEqual(about("signedOut", "alice"));
    await waitFor(() => expect(attempts.length).toBeGreaterThan(made));

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expectNoLiveDraft(live);
    expect(entryNames(window.sessionStorage, LIVE_DRAFT_PREFIX)).toEqual([]);
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("a sign-out with no answer before a reload does not end the next session of the same person", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const logout: typeof api.logout = (bounds) => {
    bounds?.sent?.({ method: "POST", path: "/auth/logout" });
    return Promise.reject(new NetworkError("/auth/logout", new TypeError("Failed to fetch")));
  };
  const whoAmI = async () => ({ event_head: "0", kind: "user" as const, login: "alice" });
  const resent = spyOn(api, "send").mockImplementation(() => new Promise<never>(() => {}));
  let app = renderApp({ logout, whoAmI });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));

    endAsAReload(() => {
      app.teardown();
      writesOf(app.queryClient).clear();
    });
    app = renderApp({ logout, whoAmI });
    await screen.findByText(wholeText("Signed in as alice"));
    await tick(10_000);
    expect(resent).not.toHaveBeenCalled();
    expect(app.logout).not.toHaveBeenCalled();
    expect(writesOf(app.queryClient).rows()).toEqual([]);
  } finally {
    resent.mockRestore();
    realClock();
    app.teardown();
  }
});

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "a sign-out %s does not say the person is still signed in",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const app = renderApp({
      logout: () =>
        Promise.reject(new NetworkError("/auth/logout", new TypeError("Failed to fetch"))),
      whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
    });
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      await user.click(await signOutItem(user));
      await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
      await end(app.queryClient, app.logout);

      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(
        `${stoppedWriteNote("the sign-out", "made", {
          anew: "Every change is still here. Retry ends your session, or finds it ended, and signs you out here.",
          stopped,
        })} Retry`
      );
    } finally {
      realClock();
      app.teardown();
    }
  }
);

test("a sign-out refused for one person is gone, its Retry with it, once another signs in from another tab", async () => {
  const user = userEvent.setup();
  let login = "alice";
  const app = renderApp({
    logout: () => Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" })),
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const refusal = "The sign-out did not go through. You are still signed in, with every change.";
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(await signOutItem(user));
    expect(await screen.findByText(refusal)).toBeTruthy();

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    expect(screen.queryByText(refusal)).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(app.logout).toHaveBeenCalledTimes(1);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("another person signed in from another tab finds none of the drafts the person before kept", async () => {
  let login = "alice";
  const app = renderApp({ whoAmI: async () => ({ event_head: "0", kind: "user", login }) });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const unsent = unsentDraftsOf(app.queryClient);
  const draft = { body: "Alice's unsent reply", replacement: "" };
  const reply = renderHook(() => useReplyDraft("ask-1", true));
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    act(() => {
      unsent.write("composer", draft);
      unsent.keepAway("composer", {
        draft,
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      setAnswerDraft("ask-1", "Alice's unsent answer");
      setReplyDraft("ask-1", { text: "Alice's unsent ask reply", writtenSettled: true });
    });
    expect(unsent.read("composer")).toEqual(draft);
    expect(unsent.readAway("composer", null)?.draft).toEqual(draft);
    expect(answerDraft("ask-1")).toBe("Alice's unsent answer");
    expect(reply.result.current[0].text).toBe("Alice's unsent ask reply");

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(unsent.read("composer")).toBeUndefined());
    expect(unsent.readAway("composer", null)).toBeUndefined();
    expect(answerDraft("ask-1")).toBe("");
    expect(reply.result.current[0].text).toBe("");
  } finally {
    reply.unmount();
    tab.close();
    app.teardown();
  }
});

const DOCUMENT_REFERENCE = "dispatch://CORE-3/artifact/notes-md";

function ReferenceLists(): ReactNode {
  const [pages] = useState(() => ({ window: referencedByWindow(), words: LIST_MORE_WORDS }));
  const retried = useRef(false);
  return (
    <>
      <div data-testid="header-references">
        <IssueReferencedBy reference={REFERENCE} />
      </div>
      <div data-testid="details-references">
        <IssueReferencedBy pages={pages} reference={REFERENCE} retried={retried} />
      </div>
      <div data-testid="document-references">
        <ReferencedBy reference={DOCUMENT_REFERENCE} />
      </div>
    </>
  );
}

test("another person signed in from another tab with no 401 draws none of the references the person before read", async () => {
  const user = userEvent.setup();
  let login = "alice";
  const aliceRows = comments(1, 45);
  const bobRows = comments(101, 103);
  const document = graphNode({
    id: "CORE-3/notes-md",
    issue_key: "CORE-3",
    kind: "artifact",
    project: "CORE",
    ref: DOCUMENT_REFERENCE,
  });
  const bobPage = Promise.withResolvers<ReferencedByPage>();
  const bobCount = Promise.withResolvers<ReferencedByCount>();
  const bobWhole = Promise.withResolvers<GraphReferences>();
  const pageReads: string[] = [];
  const reads = [
    spyOn(api, "getReferencedByPage").mockImplementation((query) => {
      pageReads.push(`${login} ${query.surface} ${query.offset ?? 0}`);
      return login === "alice"
        ? Promise.resolve(referencedByPageAt(ISSUE, aliceRows, query.offset))
        : bobPage.promise;
    }),
    spyOn(api, "getReferencedByCount").mockImplementation(() =>
      login === "alice" ? Promise.resolve({ count: 45 }) : bobCount.promise
    ),
    spyOn(api, "getReferences").mockImplementation(() =>
      login === "alice"
        ? Promise.resolve({ edges: aliceRows.slice(0, 1), node: document })
        : bobWhole.promise
    ),
    spyOn(api, "getComment").mockImplementation(() => new Promise<never>(() => {})),
  ];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const app = renderApp({
    queryClient,
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const lists = (open: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {open ? <ReferenceLists /> : null}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(lists(false));
  const panel = (surface: string) => screen.getByTestId(`${surface}-references`);
  const rows = (surface: string) => panel(surface).querySelectorAll("[data-reference-rows]");
  const referenceReads = ["referenced-by", "referenced-by-count", "references"];
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    view.rerender(lists(true));
    for (const surface of ["header", "details"]) {
      await waitFor(() => expect(rows(surface)).toHaveLength(20));
      await user.click(
        within(panel(surface)).getByRole("button", {
          name: surface === "details" ? SHOW_MORE : "Show more",
        })
      );
      await waitFor(() => expect(rows(surface)).toHaveLength(40));
      expect(panel(surface)).toHaveTextContent("Comment 21 cites the issue.");
    }
    await waitFor(() => expect(panel("document")).toHaveTextContent("Comment 1 cites the issue."));
    await waitFor(() =>
      expect(
        queryClient.isFetching({
          predicate: (query) => referenceReads.includes(String(query.queryKey[0])),
        })
      ).toBe(0)
    );
    view.rerender(lists(false));

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    expect(queryClient.getQueryData(["whoami"])).toMatchObject({ login: "bob" });
    view.rerender(lists(true));
    for (const surface of ["header", "details", "document"]) {
      expect(within(panel(surface)).getByText("Loading references…")).toBeInTheDocument();
      expect(panel(surface)).not.toHaveTextContent("cites the issue.");
    }
    expect(panel("details")).not.toHaveTextContent("Referenced by (45)");

    await act(async () => {
      bobPage.resolve(referencedByPageAt(ISSUE, bobRows));
      bobCount.resolve({ count: 3 });
      bobWhole.resolve({ edges: bobRows.slice(0, 1), node: document });
    });
    for (const surface of ["header", "details"]) {
      await waitFor(() => expect(rows(surface)).toHaveLength(3));
      expect(panel(surface)).toHaveTextContent("Comment 101 cites the issue.");
      expect(panel(surface)).not.toHaveTextContent("Comment 21 cites the issue.");
    }
    await waitFor(() =>
      expect(panel("document")).toHaveTextContent("Comment 101 cites the issue.")
    );
    expect(panel("document")).not.toHaveTextContent("Comment 1 cites the issue.");
    expect([...pageReads].sort()).toEqual([
      "alice details 0",
      "alice details 20",
      "alice header 0",
      "alice header 20",
      "bob details 0",
      "bob header 0",
    ]);
  } finally {
    view.unmount();
    tab.close();
    app.teardown();
    queryClient.clear();
    for (const read of reads) read.mockRestore();
  }
});

for (const transition of ["login replacement", "confirmed sign-out"] as const) {
  test(`a waiting quote cannot reach the next composer after ${transition}`, async () => {
    let login = "alice";
    const app = renderApp({ whoAmI: async () => ({ event_head: "0", kind: "user", login }) });
    const key = ["conversation-composer", "CORE-1"];
    const name = hashKey(key);
    const received: string[] = [];
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      quoteInto(key, ["Alice's private selection"]);
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      act(() => writesOf(app.queryClient).dropLogin("bob"));
      expect(quoteWaiting(name)).toBe(true);

      if (transition === "login replacement") {
        login = "bob";
        await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
        await screen.findByText(wholeText("Signed in as bob"));
      } else {
        act(() => writesOf(app.queryClient).dropLogin("alice"));
      }

      const next = renderHook(() => useQuoteIntake(name, (blocks) => received.push(...blocks)));
      try {
        act(() => quoteInto(key, ["New selection"]));
        expect(received).toEqual(["New selection"]);
      } finally {
        next.unmount();
      }
    } finally {
      app.teardown();
    }
  });
}

function keptDrafts(): string[] {
  return entryNames(window.sessionStorage, "dispatch.draft:").sort();
}

test("reloading as a different reader keeps the earlier drafts private and returns them to their owner", async () => {
  let login = "alice";
  const whoAmI = async () => ({ event_head: "0", kind: "user" as const, login });
  let app = renderApp({ whoAmI });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const draft = { body: "Alice's unsent reply", replacement: "" };
  const storedDrafts = () =>
    keptDrafts().map((key) => ({ key, value: window.sessionStorage.getItem(key) }));
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const unsent = unsentDraftsOf(app.queryClient);
    const live = liveViewsOf(app.queryClient);
    act(() => {
      unsent.write("composer", draft);
      unsent.keepAway("composer", {
        draft,
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      setAnswerDraft("ask-1", "Alice's unsent answer");
      setReplyDraft("ask-1", { text: "Alice's unsent ask reply", writtenSettled: true });
      live.keepOpen(LIVE_SESSION);
      live.setDraft(LIVE_SESSION, ALICE_LIVE_DRAFT);
      live.startAttachments(LIVE_SESSION, 1);
    });
    const keptForAlice = storedDrafts();
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
      unfinishedAttachment: true,
    });

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(unsent.read("composer")).toBeUndefined());
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    expect(answerDraft("ask-1")).toBe("");
    expect(unsent.readAway("composer", null)).toBeUndefined();
    expect(renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text).toBe("");
    expect(storedDrafts()).toEqual(keptForAlice);

    endAsAReload(() => app.teardown());
    app = renderApp({ whoAmI });
    await screen.findByText(wholeText("Signed in as bob"));
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    const reloaded = unsentDraftsOf(app.queryClient);
    expect({
      alice: keptForAlice.map(({ key }) => key),
      reloaded: {
        answer: answerDraft("ask-1"),
        away: reloaded.readAway("composer", null),
        composer: reloaded.read("composer"),
        kept: storedDrafts(),
        reply: renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text,
      },
    }).toEqual({
      alice: [
        "dispatch.draft:answer:ask-1",
        "dispatch.draft:away:composer",
        LIVE_DRAFT_KEY,
        "dispatch.draft:reply:ask-1",
        "dispatch.draft:unsent:composer",
      ],
      reloaded: { answer: "", away: undefined, composer: undefined, kept: keptForAlice, reply: "" },
    });

    login = "alice";
    act(() => tab.postMessage("alice"));
    await screen.findByText(wholeText("Signed in as alice"));
    expect(reloaded.read("composer")).toEqual(draft);
    expect(reloaded.readAway("composer", null)?.draft).toEqual(draft);
    expect(answerDraft("ask-1")).toBe("Alice's unsent answer");
    expect(renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text).toBe(
      "Alice's unsent ask reply"
    );
    expect(liveViewsOf(app.queryClient).draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("after another person's sign-in, a reload of the same tab brings back none of the drafts the person before kept", async () => {
  let login = "alice";
  const whoAmI = async () => ({ event_head: "0", kind: "user" as const, login });
  let app = renderApp({ whoAmI });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const draft = { body: "Alice's unsent reply", replacement: "" };
  // Each kept draft entry of each contributed store, with the login it is kept for.
  const keptByStore = () =>
    Object.fromEntries(
      DRAFT_STORES.map((store) => [
        store.id,
        store.names
          .flatMap((name) => entryNames(window.sessionStorage, `dispatch.draft:${name}:`))
          .map((entry) => {
            const kept = readEntry(window.sessionStorage, entry);
            const owner =
              typeof kept === "object" && kept !== null ? Reflect.get(kept, "login") : "";
            return `${entry} (${String(owner)})`;
          })
          .sort(),
      ])
    );
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const unsent = unsentDraftsOf(app.queryClient);
    const live = liveViewsOf(app.queryClient);
    act(() => {
      unsent.write("composer", draft);
      unsent.keepAway("composer", {
        draft,
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      setAnswerDraft("ask-1", "Alice's unsent answer");
      setReplyDraft("ask-1", { text: "Alice's unsent ask reply", writtenSettled: true });
      live.keepOpen(LIVE_SESSION);
      live.setDraft(LIVE_SESSION, ALICE_LIVE_DRAFT);
    });
    const keptForAlice = keptByStore();
    expect(
      DRAFT_STORES.filter(({ id }) => (keptForAlice[id] ?? []).length === 0).map(({ id }) => id),
      "a store that keeps none of alice's drafts proves nothing here"
    ).toEqual([]);

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    endAsAReload(() => app.teardown());
    app = renderApp({ whoAmI });
    await screen.findByText(wholeText("Signed in as bob"));

    const reloaded = unsentDraftsOf(app.queryClient);
    expect({
      answer: answerDraft("ask-1"),
      away: reloaded.readAway("composer", null),
      composer: reloaded.read("composer"),
      kept: keptByStore(),
      reply: renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text,
    }).toEqual({ answer: "", away: undefined, composer: undefined, kept: keptForAlice, reply: "" });
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    console.log(`draft stores with alice's kept drafts: ${Object.keys(keptForAlice).join(", ")}`);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("the same person who signs back in after sign-out can keep a new live draft", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const agentReads = [
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  const app = renderApp({
    at: `/agents/${LIVE_SESSION}/live`,
    logout: async () => {
      signedIn = false;
      return { ok: true };
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(within(await screen.findByTestId("agent-composer")).getByRole("textbox"));
    await user.paste(ALICE_LIVE_DRAFT);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
    });

    await user.click(await signOutItem(user));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(app.logout).toHaveBeenCalledTimes(1);

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const field = within(await screen.findByTestId("agent-composer")).getByRole("textbox");
    const live = liveViewsOf(app.queryClient);
    expect(field).toHaveValue("");
    expectNoLiveDraft(live);
    expect(entryNames(window.sessionStorage, LIVE_DRAFT_PREFIX)).toEqual([]);

    const newDraft = "Alice's new live message";
    await user.click(field);
    await user.paste(newDraft);
    expect(live.draft(LIVE_SESSION)).toBe(newDraft);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: newDraft,
    });
  } finally {
    app.teardown();
    for (const read of agentReads) read.mockRestore();
  }
});

test("a composer's typed text is not shown to another person signed in from another tab", async () => {
  const user = userEvent.setup();
  let login = "alice";
  const agentReads = [
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockImplementation(async () => ({ unread_replies: 0 }));
  const app = renderApp({
    at: "/agents",
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const typed = "Alice's words for the planner";
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const region = await screen.findByRole("region", { name: "Agents" });
    const row = (await within(region).findByRole("heading", { name: "Planner" })).closest(
      "article"
    );
    if (row === null) throw new Error("the Planner's row is missing");
    await user.click(within(row).getByRole("button", { name: "Planner" }));
    const field = await within(row).findByRole<HTMLTextAreaElement>("textbox", {
      name: "Comment",
    });
    await user.click(field);
    await user.paste(typed);
    expect(field.value).toBe(typed);

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(screen.queryAllByDisplayValue(typed).length).toBe(0));
  } finally {
    tab.close();
    app.teardown();
    for (const read of agentReads) read.mockRestore();
  }
});

test("a sign-out answered 401 discards what it said it would, and nothing goes out at the next sign-in", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let signedIn = true;
  const app = renderApp({
    logout: async () => {
      signedIn = false;
      throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.asked).toHaveLength(1));
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(tab.told).not.toContainEqual(about("stillSignedIn", "alice"));
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("a session that ends under its sign-out discards, and keeps nothing for the next sign-in", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const held = Promise.withResolvers<{ ok: true }>();
  let signedIn = true;
  const app = renderApp({
    logout: () => held.promise,
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(tab.told).not.toContainEqual(about("stillSignedIn", "alice"));
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
  } finally {
    realClock();
    held.resolve({ ok: true });
    tab.close();
    app.teardown();
  }
});

test("a sign-out answered 401 lands while the sign-in check cannot be read", async () => {
  const user = userEvent.setup();
  let checkable = true;
  const app = renderApp({
    logout: async () => {
      checkable = false;
      throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
    },
    whoAmI: async () => {
      if (!checkable) throw new NetworkError("/auth/whoami", new TypeError("Failed to fetch"));
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(await signOutItem(user));
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(app.logout).toHaveBeenCalledTimes(1);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("a 401 that is not Dispatch's own is a sign-out that did not go through", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    logout: async () => {
      throw new ApiError(401, { error: "Unauthorized" });
    },
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(await signOutItem(user));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The sign-out did not go through.");
    expect(app.logout).toHaveBeenCalledTimes(2);
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(
      writesOf(app.queryClient)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to done"]);
    expect(keptWrites()).toHaveLength(1);
    await waitFor(() => expect(tab.told).toContainEqual(about("stillSignedIn", "alice")));
    expect(tab.told).not.toContainEqual(about("signedOut", "alice"));
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("the sign-out question names every tab's unsent changes, and says when a tab did not answer", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = false;
  const app = renderApp({
    confirm: () => answer,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const second = otherTab("tab-2", [change("CORE-4 set to backlog"), change("Labels of CORE-4")]);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() =>
      expect(second.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(await signOutItem(user));
    await onRealTurns(() => app.asked.length > 0, "the question, asked on the other tab's answer");
    expect(app.asked).toHaveLength(1);
    expect(app.asked[0]).toBe(
      "Sign out and discard 3 unsent changes?\n\n• CORE-1 set to done\n• CORE-4 set to backlog\n• Labels of CORE-4"
    );
    expect(second.told).toContainEqual(expect.objectContaining({ unsentOf: "alice" }));
    expect(app.logout).not.toHaveBeenCalled();

    const silent = otherTab("tab-3", "silent");
    try {
      await waitFor(() =>
        expect(silent.told).toContainEqual(expect.objectContaining({ here: true }))
      );
      await user.click(await signOutItem(user));
      await tick(OTHER_TABS_ANSWER_MS - 50);
      await onRealTurns(
        () =>
          second.told.filter((told) => Reflect.get(Object(told), "unsentOf") === "alice").length ===
          2,
        "the other tab to be asked the second question"
      );
      const beforeHello = second.told.length;
      second.say({ hello: true });
      await onRealTurns(
        () =>
          second.told.slice(beforeHello).some((told) => Reflect.get(Object(told), "here") === true),
        "this tab to answer the hello the other tab sent behind its answer"
      );
      expect(app.asked).toHaveLength(1);
      await tick(50);
      await onRealTurns(
        () => app.asked.length > 1,
        "the question, asked once the window has passed"
      );
      expect(app.asked).toHaveLength(2);
      expect(app.asked[1]).toBe(
        "Sign out and discard 3 unsent changes, and any unsent changes in your other Dispatch tabs?\n\n• CORE-1 set to done\n• CORE-4 set to backlog\n• Labels of CORE-4"
      );
    } finally {
      silent.close();
    }
    expect(app.logout).not.toHaveBeenCalled();
    expect(writesOf(app.queryClient).rows()).toHaveLength(1);
  } finally {
    realClock();
    second.close();
    app.teardown();
  }
});

test("the sign-out question names a duplicated tab's copies once, and forgets a tab that missed it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    confirm: () => false,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const tabs: OtherTab[] = [];
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));
    const own = writesOf(app.queryClient).rows()[0]?.key ?? "";
    const copies = [change("CORE-1 set to done", own), change("CORE-4 set to backlog", "k-4")];
    tabs.push(otherTab("tab-2", copies), otherTab("tab-3", copies), otherTab("tab-4", "silent"));
    for (const other of tabs) {
      await waitFor(() =>
        expect(other.told).toContainEqual(expect.objectContaining({ here: true }))
      );
    }
    const named = "2 unsent changes";
    const listed = "\n\n• CORE-1 set to done\n• CORE-4 set to backlog";
    const elsewhere = ", and any unsent changes in your other Dispatch tabs";

    await user.click(await signOutItem(user));
    await answersIn(tabs[2], 2);
    await waitFor(() => expect(app.asked).toHaveLength(1));
    expect(app.asked[0]).toBe(`Sign out and discard ${named}${elsewhere}?${listed}`);

    await user.click(await signOutItem(user));
    await onRealTurns(
      () => app.asked.length > 1,
      "the second question, asked on the two answering tabs' answers"
    );
    expect(app.asked).toHaveLength(2);
    expect(app.asked[1]).toBe(`Sign out and discard ${named}?${listed}`);

    const beforeHello = tabs[2]?.told.length ?? 0;
    tabs[2]?.say({ hello: true });
    await waitFor(() =>
      expect(tabs[2]?.told.slice(beforeHello)).toContainEqual(
        expect.objectContaining({ here: true })
      )
    );
    const heard = answersHeardBy(tabs[2]);
    await user.click(await signOutItem(user));
    await answersIn(tabs[2], heard + 2);
    await waitFor(() => expect(app.asked).toHaveLength(3));
    expect(app.asked[2]).toBe(`Sign out and discard ${named}${elsewhere}?${listed}`);
    expect(app.logout).not.toHaveBeenCalled();
  } finally {
    realClock();
    for (const other of tabs) other.close();
    app.teardown();
  }
});

test("a lapsed tab's sign-in page lists the writes it keeps, a refused one with Discard", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const app = renderApp({
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to todo");
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to backlog", true);
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(2));

    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const kept = await screen.findByRole("region", { name: "Kept changes" });
    expect(kept).toHaveTextContent("Kept until you sign in again as alice:");
    expect(kept).toHaveTextContent("CORE-7 set to todo");
    expect(kept).toHaveTextContent("CORE-7 set to backlog");
    const buttons = within(kept).getAllByRole("button", { name: "Discard" });
    expect(buttons).toHaveLength(1);
    await user.click(buttons[0] as HTMLElement);
    await waitFor(() =>
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.label)
      ).toEqual(["CORE-7 set to todo"])
    );
    expect(kept.textContent).not.toContain("CORE-7 set to backlog");
    expect(keptWrites()).toHaveLength(1);
  } finally {
    app.teardown();
  }
});

test("the sign-in link of a lapsed tab raises no leave prompt", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const app = renderApp({
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const asksBeforeLeaving = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  const stay = (event: Event) => event.preventDefault();
  window.addEventListener("click", stay);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to todo");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));
    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const link = await screen.findByRole("link", { name: "Sign in with Google" });
    expect(asksBeforeLeaving()).toBe(true);

    await user.click(link);
    expect(asksBeforeLeaving()).toBe(false);
    // has not had.
    fireEvent.pointerDown(document.body);
    expect(asksBeforeLeaving()).toBe(true);
  } finally {
    window.removeEventListener("click", stay);
    app.teardown();
  }
});
