import { beforeAll, expect, jest, test } from "bun:test";
import { type Sleep, sleep } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { onlineManager, queryOptions, useQuery } from "@tanstack/react-query";
import { act, within } from "@testing-library/react";
import { IDBFactory } from "fake-indexeddb";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { answerAskHandOns } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ADMISSION_DATABASE,
  ADMISSION_KEY,
  ADMISSION_STORE,
  type AdmissionRecord,
  BackgroundAdmission,
} from "../../api/background-admission";
import { askHandOnRequest, createApiClient, type ReadAdmission } from "../../api/client";
import { issueCoverageQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import {
  openInteractiveScope,
  READ_SCOPE_QUIET_MS,
  readerOf,
  readInBackground,
  watchReadGestures,
} from "../../api/read-purpose";
import { AskHandOn } from "../ask-body/AskHandOn";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { AskCard } from "./AskCard";
import { answeredAsk, renderCard, thread } from "./ask-card-fixture";
import { issueAsk } from "./inbox-fixture";
import { inboxQuery } from "./inbox-query";

beforeAll(warmMarkdownRenderer);

// The admission fixture is the real coordinator over the browser's shared record, as in api/client.test.ts.
// Its timed waits let the row advance to a token only when no promoted request has already gone out.
interface TimedWaits {
  readonly sleep: Sleep;
  readonly ends: Set<{ readonly at: number }>;
}

function timedWaits(): TimedWaits {
  const ends = new Set<{ readonly at: number }>();
  return {
    ends,
    sleep: (ms, signal) => {
      const end = { at: Date.now() + ms };
      ends.add(end);
      return sleep(ms, signal).finally(() => {
        ends.delete(end);
      });
    },
  };
}

/** How many HTTP reads `client` has out. A live view's hold waits on the page's socket, which
 *  sends no request and takes no admission, so it is no read these rows count. */
function readsOut(client: DispatchQueryClient): number {
  return client.isFetching({
    predicate: (query) => query.queryKey[0] !== "live" && query.meta?.live !== true,
  });
}

interface Tab {
  readonly admission: ReadAdmission;
  readonly waits: TimedWaits;
  waiting(): number;
}

function openTab(shared: IDBFactory): Tab {
  const waits = timedWaits();
  const coordinator = new BackgroundAdmission({
    indexedDB: shared,
    locks: undefined,
    now: () => Date.now(),
    visibility: { isFocused: () => true, subscribe: () => () => {} },
    wait: waits.sleep,
  });
  let waiting = 0;
  return {
    admission: {
      admit: (request) => {
        waiting += 1;
        return coordinator.admit(request).finally(() => {
          waiting -= 1;
        });
      },
    },
    waiting: () => waiting,
    waits,
  };
}

async function budgetOf(shared: IDBFactory, tokens: number): Promise<void> {
  const opening = shared.open(ADMISSION_DATABASE, 1);
  const opened = Promise.withResolvers<IDBDatabase>();
  opening.onupgradeneeded = () => {
    opening.result.createObjectStore(ADMISSION_STORE);
  };
  opening.onsuccess = () => opened.resolve(opening.result);
  opening.onerror = () => opened.reject(opening.error);
  const database = await opened.promise;
  try {
    const transaction = database.transaction(ADMISSION_STORE, "readwrite");
    const record: AdmissionRecord = { tokens, updatedAt: Date.now() };
    transaction.objectStore(ADMISSION_STORE).put(record, ADMISSION_KEY);
    const committed = Promise.withResolvers<void>();
    transaction.oncomplete = () => committed.resolve();
    transaction.onabort = () => committed.reject(transaction.error);
    await committed.promise;
  } finally {
    database.close();
  }
}

async function runUntil(
  tabs: readonly Tab[],
  waits: readonly TimedWaits[],
  done: () => boolean,
  what: string
): Promise<void> {
  for (;;) {
    await turn();
    await turnsUntil(`every claim waiting for a token or over, on the way to ${what}`, () =>
      tabs.every((tab) => tab.waiting() === 0 || tab.waits.ends.size > 0)
    );
    if (done()) return;
    const ends = waits.flatMap((part) => [...part.ends].map(({ at }) => at));
    if (ends.length === 0) throw new Error(`nothing is left to wait for, and still not ${what}`);
    const next = Math.min(...ends);
    if (next > Date.now()) jest.advanceTimersByTime(next - Date.now());
    else jest.advanceTimersToNextTimer();
  }
}

function recordedSleep(): { sleep: (ms: number) => Promise<void>; waits: number[] } {
  const waits: number[] = [];
  return {
    sleep: async (ms) => {
      waits.push(ms);
    },
    waits,
  };
}

function noRoute(method: string, path: string): Response {
  return Response.json(
    {
      code: "NOT_FOUND",
      error: `no route for ${method} ${path}`,
      hint: "GET /api/v1 lists every route",
    },
    { status: 404 }
  );
}

// The Conversation card reads its ask from the owner's threaded list, not from a fixed prop.
// The refreshed ask no longer waits on bob, so picking bob must send a hand-on rather than do nothing.
type PickTiming =
  | "idle"
  | "after-answer"
  | "before-answer"
  | "before-render"
  | "later-before-render";
type PickEdge = "pending-same" | "repeat-open" | "unrelated-inbox" | "live-read";
type PickOpener = "menu" | "badge" | "shortcut";

async function checkPick(
  timing: PickTiming,
  edge?: PickEdge,
  opener: PickOpener = "menu"
): Promise<void> {
  const idleOpening = timing === "idle" || timing === "later-before-render";
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const tab = openTab(shared);
    const wait = recordedSleep();
    const ownerKey = ["asks", "CORE-1", "thread"];
    const ownerPath = "/api/v1/issues/CORE-1/asks?state=all&thread=1";
    const before = answeredAsk({
      answer: null,
      asked_of: "bob",
      state: "open",
      waiting_on_person: "bob",
    });
    const current = { ...before, asked_of: null, waiting_on_person: "alice" };
    const after = { ...current, asked_of: "bob", waiting_on_person: "bob" };
    const row = (ask: typeof before) => ({ ...ask, thread: thread(ask, []) });
    const ownerAnswer = Promise.withResolvers<Response>();
    const writeAnswer = Promise.withResolvers<Response>();
    const nextWriteAnswer = Promise.withResolvers<Response>();
    const inboxAnswer = Promise.withResolvers<Response>();
    let writes = 0;
    let refreshed = false;
    let served: typeof before = timing === "idle" ? before : current;
    const sent: { method: string; path: string; read: string | null; body: unknown }[] = [];
    const unmatched: string[] = [];
    const transport = createApiClient(
      async (input, init) => {
        const path = String(input);
        const method = init?.method ?? "GET";
        sent.push({
          body: init?.body === undefined ? null : JSON.parse(String(init.body)),
          method,
          path,
          read: new Headers(init?.headers).get("Dispatch-Web-Read"),
        });
        if (path === ownerPath) {
          return refreshed ? Response.json([row(served)]) : ownerAnswer.promise;
        }
        if (path === "/api/v1/inbox") return inboxAnswer.promise;
        if (path === "/api/v1/issues/CORE-1/coverage") return Response.json({});
        if (path === "/api/v1/issues/CORE-1/subscribers") return Response.json([]);
        if (path === "/api/v1/agents") return Response.json([]);
        if (path.startsWith("/api/v1/agents/states?")) {
          return Response.json({ items: [], limit: 100, offset: 0, total: 0 });
        }
        if (path === "/api/v1/asks/ask-1") return Response.json(thread(served, []));
        if (method === "PUT" && path === "/api/v1/asks/ask-1/asked-of") {
          const picked: { asked_of: string } = JSON.parse(String(init?.body));
          served = { ...after, asked_of: picked.asked_of, waiting_on_person: picked.asked_of };
          writes += 1;
          return writes === 1 ? writeAnswer.promise : nextWriteAnswer.promise;
        }
        unmatched.push(`${method} ${path}`);
        return noRoute(method, path);
      },
      undefined,
      wait.sleep,
      "initial",
      tab.admission
    );
    const queryClient = new DispatchQueryClient({
      api: transport,
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Infinity },
      },
    });
    queryClient.setQueryData(ownerKey, [row(before)]);
    if (edge === "unrelated-inbox") {
      queryClient.setQueryData(inboxQuery().queryKey, [issueAsk({ id: "other-ask" })]);
    }
    queryClient.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    queryClient.setQueryData(usersQuery().queryKey, [{ login: "alice" }, { login: "bob" }]);
    const handAskTo = answerAskHandOns().mockImplementation((id, input, bounds) =>
      transport.send(askHandOnRequest(id, input.asked_of), bounds)
    );
    function OwnerCard() {
      const asks = useQuery({
        queryFn: (context) => readerOf(context).listIssueAskThreads("CORE-1", "all"),
        queryKey: ownerKey,
      });
      const ask = asks.data?.[0];
      return ask === undefined ? null : (
        <>
          <AskCard ask={ask} initialThread={thread(ask, [])} />
          {opener === "badge" ? <AskHandOn ask={ask} assignee={null} /> : null}
        </>
      );
    }
    const { view } = renderCard(
      opener === "shortcut" ? (
        <KeymapProvider>
          <OwnerCard />
        </KeymapProvider>
      ) : (
        <OwnerCard />
      ),
      queryClient
    );
    const user = userOnFakeClock();
    const page = within(document.body);
    let notifications: HeldNotifications | undefined;
    try {
      await act(() =>
        runUntil([tab], [tab.waits], () => readsOut(queryClient) === 0, "the card drawn")
      );
      expect(unmatched).toEqual([]);
      sent.length = 0;
      await budgetOf(shared, 0);
      // Coverage shares an owner prefix but is not the ask's read, so it must keep waiting.
      await act(async () => {
        readInBackground(queryClient, () => {
          if (edge === "unrelated-inbox") {
            void queryClient.prefetchQuery({ ...inboxQuery(), staleTime: 0 });
          } else {
            void queryClient.prefetchQuery(issueCoverageQuery("CORE-1"));
          }
          if (!idleOpening && edge !== "live-read") {
            void queryClient.invalidateQueries({ exact: true, queryKey: ownerKey });
          }
        });
        await runUntil(
          [tab],
          [tab.waits],
          () =>
            tab.waiting() === (idleOpening || edge === "live-read" ? 1 : 2) &&
            tab.waits.ends.size > 0,
          "the refreshes waiting for admission"
        );
      });
      expect(sent).toEqual([]);
      if (timing === "later-before-render") {
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("idle");
      }
      const more = within(view.container).getByRole("button", { name: "More actions" });
      if (opener === "badge") {
        await user.click(
          within(view.container).getByRole("button", { name: /^Hand this question to/ })
        );
      } else if (opener === "shortcut") {
        await act(async () => within(view.container).getByRole("radio", { name: /^Ship/ }).focus());
        await user.keyboard("a");
      } else {
        await user.click(more);
      }
      if (!idleOpening && edge !== "live-read") {
        await act(() =>
          runUntil([tab], [tab.waits], () => sent.length > 0, "the next request sent")
        );
        expect(sent).toEqual([{ body: null, method: "GET", path: ownerPath, read: "interactive" }]);
        expect(tab.waiting()).toBe(1);
        if (timing !== "before-answer") {
          if (timing === "before-render") notifications = holdNotifications();
          await act(async () => {
            refreshed = true;
            ownerAnswer.resolve(Response.json([row(current)]));
            await turn();
          });
          await onRealTurns(
            () => queryClient.getQueryState(ownerKey)?.fetchStatus === "idle",
            "the owner's answer kept"
          );
          await tick(0);
        }
      }
      if (timing === "later-before-render") {
        // The menu or picker opened idle. Hold the later refresh's notifications, not its cache answer.
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("idle");
        notifications = holdNotifications();
        await act(async () => {
          readInBackground(queryClient, () => {
            void queryClient.invalidateQueries({ exact: true, queryKey: ownerKey });
          });
          await runUntil(
            [tab],
            [tab.waits],
            () => sent.some(({ path }) => path === ownerPath),
            "the later owner refresh sent through background admission"
          );
        });
        expect(sent).toEqual([
          { body: null, method: "GET", path: "/api/v1/issues/CORE-1/coverage", read: "background" },
          { body: null, method: "GET", path: ownerPath, read: "background" },
        ]);
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("fetching");
        await act(async () => {
          refreshed = true;
          ownerAnswer.resolve(Response.json([row(current)]));
          await turn();
        });
        await onRealTurns(
          () => queryClient.getQueryState(ownerKey)?.fetchStatus === "idle",
          "the later owner's answer kept before its observer renders"
        );
        expect(queryClient.getQueryData<ReturnType<typeof row>[]>(ownerKey)).toEqual([
          row(current),
        ]);
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("idle");
        expect(notifications.held()).toBeGreaterThan(0);
      }
      if (edge === "unrelated-inbox") {
        expect(queryClient.getQueryData(inboxQuery().queryKey)?.map(({ id }) => id)).toEqual([
          "other-ask",
        ]);
        await act(() =>
          runUntil([tab], [tab.waits], () => sent.length === 2, "the budgeted Inbox request sent")
        );
        expect(sent).toEqual([
          { body: null, method: "GET", path: ownerPath, read: "interactive" },
          { body: null, method: "GET", path: "/api/v1/inbox", read: "background" },
        ]);
        expect(queryClient.getQueryState(inboxQuery().queryKey)?.fetchStatus).toBe("fetching");
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("fetching");
        expect(wait.waits).toEqual([]);
        expect(unmatched).toEqual([]);
        return;
      }
      if (edge === "repeat-open") {
        // ArrowDown on the still-open menu's trigger sends another true signal after the answer.
        await act(async () => more.focus());
        await user.keyboard("{ArrowDown}");
        expect(more).toHaveAttribute("aria-expanded", "true");
      }
      if (opener === "badge") {
        const list = page.getByRole("listbox", { name: "Hand this question to options" });
        const bob = within(list).getByRole("option", { name: "bob" });
        expect(bob).toHaveAttribute("aria-selected", "true");
        await user.click(bob);
      } else {
        if (opener === "menu") {
          await user.click(page.getByRole("menuitem", { name: /^Hand this question to/ }));
        }
        const picker = page.getByRole("dialog", { name: "Hand this question to" });
        expect(
          within(
            within(picker).getByRole("button", {
              name: timing === "after-answer" ? /^alice/ : /^bob/,
            })
          ).getByRole("img", {
            name: "Asked of now",
          })
        ).toBeInTheDocument();
        if (edge === "live-read") {
          // The picker opened idle; only now does the real owner refresh start in the background.
          expect(sent).toEqual([]);
          await act(async () => {
            readInBackground(queryClient, () => {
              void queryClient.invalidateQueries({ exact: true, queryKey: ownerKey });
            });
            await runUntil(
              [tab],
              [tab.waits],
              () => tab.waiting() === 2 && tab.waits.ends.size > 0,
              "the owner refresh started after the picker opened"
            );
          });
          expect(sent).toEqual([]);
        }
        await user.click(within(picker).getByRole("button", { name: /^bob/ }));
      }
      if (timing === "idle") {
        await act(() =>
          runUntil([tab], [tab.waits], () => sent.length > 0, "the unrelated background read sent")
        );
        expect(sent).toEqual([
          { body: null, method: "GET", path: "/api/v1/issues/CORE-1/coverage", read: "background" },
        ]);
        expect(wait.waits).toEqual([]);
        expect(unmatched).toEqual([]);
        return;
      }
      await onRealTurns(() => sent.some(({ method }) => method === "PUT"), "the hand-on PUT sent");
      expect(sent).toEqual([
        ...(timing === "later-before-render"
          ? [
              {
                body: null,
                method: "GET",
                path: "/api/v1/issues/CORE-1/coverage",
                read: "background",
              },
              { body: null, method: "GET", path: ownerPath, read: "background" },
            ]
          : [{ body: null, method: "GET", path: ownerPath, read: "interactive" }]),
        {
          body: { asked_of: "bob" },
          method: "PUT",
          path: "/api/v1/asks/ask-1/asked-of",
          read: "write",
        },
      ]);
      expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe(
        timing === "before-answer" ? "fetching" : "idle"
      );
      if (opener !== "menu" && timing !== "later-before-render") {
        await act(() =>
          runUntil(
            [tab],
            [tab.waits],
            () => sent.some(({ path }) => path === "/api/v1/issues/CORE-1/coverage"),
            "the unrelated background read sent while the owner's answer is held"
          )
        );
        expect(sent.at(-1)).toEqual({
          body: null,
          method: "GET",
          path: "/api/v1/issues/CORE-1/coverage",
          read: "background",
        });
        expect(queryClient.getQueryState(ownerKey)?.fetchStatus).toBe("fetching");
      }
      if (edge === "pending-same") {
        // The owner read and the first hand-on are still unanswered when the reader opens the menu
        // again. The card refuses a second hand-on while one is out (`useAskCardMenu`), so the
        // item says why and a press of it opens no picker.
        await user.click(more);
        const item = page.getByRole("menuitem", { name: /^Hand this question to/ });
        expect(item).toHaveAttribute("aria-disabled", "true");
        expect(item).toHaveAttribute("title", "The question is being handed on");
        await user.click(item);
        expect(page.queryByRole("dialog", { name: "Hand this question to" })).toBeNull();
        await user.keyboard("{Escape}");
      }
      await act(async () => {
        refreshed = true;
        ownerAnswer.resolve(Response.json([row(current)]));
        writeAnswer.resolve(Response.json(after));
        nextWriteAnswer.resolve(Response.json(served));
        await turn();
      });
      await tick(0);
      if (edge === "pending-same") {
        await onRealTurns(() => queryClient.isMutating() === 0, "every hand-on settled");
        expect(sent.filter(({ method }) => method === "PUT")).toEqual([
          {
            body: { asked_of: "bob" },
            method: "PUT",
            path: "/api/v1/asks/ask-1/asked-of",
            read: "write",
          },
        ]);
      }
      if (edge === "repeat-open") {
        await onRealTurns(
          () =>
            queryClient.isMutating() === 0 &&
            queryClient.getQueryState(ownerKey)?.fetchStatus === "idle",
          "the hand-on and owner refresh settled"
        );
        await act(async () => {
          notifications?.tell();
          notifications = undefined;
          await turn();
        });
        await tick(0);
        // A new, settled opening must not retain the previous opening's uncertainty.
        await user.click(more);
        await user.click(page.getByRole("menuitem", { name: /^Hand this question to/ }));
        const settled = page.getByRole("dialog", { name: "Hand this question to" });
        expect(
          within(within(settled).getByRole("button", { name: /^bob/ })).getByRole("img", {
            name: "Asked of now",
          })
        ).toBeInTheDocument();
        await user.click(within(settled).getByRole("button", { name: /^bob/ }));
        await act(() =>
          runUntil(
            [tab],
            [tab.waits],
            () => sent.some(({ path }) => path === "/api/v1/issues/CORE-1/coverage"),
            "the unrelated background read sent after the settled pick"
          )
        );
        expect(sent.filter(({ method }) => method === "PUT")).toHaveLength(1);
        expect(sent.at(-1)).toEqual({
          body: null,
          method: "GET",
          path: "/api/v1/issues/CORE-1/coverage",
          read: "background",
        });
      }
      expect(wait.waits).toEqual([]);
      expect(unmatched).toEqual([]);
    } finally {
      await act(async () => {
        ownerAnswer.resolve(Response.json([row(current)]));
        writeAnswer.resolve(Response.json(after));
        nextWriteAnswer.resolve(Response.json(served));
        inboxAnswer.resolve(Response.json([]));
        view.unmount();
        queryClient.clear();
        await turn();
      });
      notifications?.tell();
      handAskTo.mockRestore();
    }
  });
}

test("an ask-card opening promotes its owner read and preserves picks before the answer or render, while an idle same-person pick writes nothing", async () => {
  await checkPick("idle");
  await checkPick("after-answer");
  await checkPick("before-answer");
  await checkPick("before-render");
  await checkPick("before-answer", "pending-same");
  await checkPick("before-render", "repeat-open");
  await checkPick("before-answer", undefined, "badge");
  await checkPick("before-answer", undefined, "shortcut");
  await checkPick("before-answer", "unrelated-inbox");
  await checkPick("before-answer", "live-read");
  await checkPick("later-before-render");
  await checkPick("later-before-render", undefined, "badge");
  await checkPick("later-before-render", undefined, "shortcut");
});

// The people list is read once a reader points at the hand-on badge. A pointer entering is no
// press, so no scope of a person's is open then: the read still goes as the person's, whether it
// is new or a background read already waiting for a start that the budget never hands out.
for (const entry of ["cold pointer entry", "joining a queued users read"] as const) {
  test(`read ownership: HandOnControl lists people through an interactive read on ${entry} while admission stays shut`, async () => {
    await onFakeClock(async () => {
      const sent: { path: string; read: string | null }[] = [];
      const people = Promise.withResolvers<Response>();
      let claims = 0;
      const admission: ReadAdmission = {
        admit: ({ signal }) => {
          claims += 1;
          const { promise, reject } = Promise.withResolvers<never>();
          signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          return promise;
        },
      };
      const client = new DispatchQueryClient({
        api: createApiClient(
          async (input, init) => {
            const read = new Headers(init?.headers).get("Dispatch-Web-Read");
            sent.push({ path: String(input), read });
            return people.promise;
          },
          undefined,
          undefined,
          "initial",
          admission
        ),
        defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
      });
      const ask = answeredAsk({
        answer: null,
        asked_of: "alice",
        state: "open",
        waiting_on_person: "alice",
      });
      const { view } = renderCard(<AskHandOn ask={ask} assignee={null} />, client);
      const page = within(document.body);
      const user = userOnFakeClock();
      const trigger = () => page.getByRole("button", { name: /^Hand this question to/ });
      try {
        // An earlier press's scope, closed by its quiet wait.
        openInteractiveScope(client);
        await tick(READ_SCOPE_QUIET_MS * 2);
        expect(client.getQueryState(usersQuery().queryKey)?.fetchStatus).toBe("idle");
        expect(sent).toEqual([]);
        const asked = claims + (entry === "joining a queued users read" ? 2 : 1);
        act(() => {
          readInBackground(client, () => {
            void client.prefetchQuery(issueCoverageQuery("CORE-2"));
            if (entry === "joining a queued users read") void client.prefetchQuery(usersQuery());
          });
        });
        await onRealTurns(() => claims === asked, "the background reads waiting for a start");
        expect(sent).toEqual([]);

        await user.hover(trigger());
        await tick(0);
        expect(sent, "pointer entry sent no users read as the person's").toEqual([
          { path: "/api/v1/users", read: "interactive" },
        ]);
        await user.click(trigger());
        await act(async () => {
          people.resolve(Response.json({ users: [{ login: "alice" }, { login: "bob" }] }));
        });
        await tick(100, 25);
        expect(page.getByRole("option", { name: "bob" })).toBeInTheDocument();

        // The list is kept for the session: it opens again from the cache with no further read,
        // and the read nobody asked for stays the page's own.
        await user.keyboard("{Escape}");
        await tick(READ_SCOPE_QUIET_MS * 2);
        await user.click(trigger());
        expect(page.getByRole("option", { name: "bob" })).toBeInTheDocument();
        expect(sent).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
        expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
          "fetching"
        );
      } finally {
        await act(async () => {
          people.resolve(Response.json({ users: [] }));
          view.unmount();
          client.clear();
        });
      }
    });
  });
}

// Offline, the same reach enables the people read, and the network pauses that read's first
// fetch before its function runs or names a purpose. It is still the read the person reached for
// once the network returns, after the reach's quiet wait has passed twice over: it goes out at
// once as the person's, not as a background read waiting for a start that the budget never hands
// out, while the page's own read still waits.
test("read ownership: HandOnControl lists people through an interactive read on offline cold pointer entry once the network returns while admission stays shut", async () => {
  await onFakeClock(async () => {
    const sent: { path: string; read: string | null }[] = [];
    const people = Promise.withResolvers<Response>();
    let claims = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        claims += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (input, init) => {
          const read = new Headers(init?.headers).get("Dispatch-Web-Read");
          sent.push({ path: String(input), read });
          return people.promise;
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    const ask = answeredAsk({
      answer: null,
      asked_of: "alice",
      state: "open",
      waiting_on_person: "alice",
    });
    // The page watches presses from before its provider mounts, as `main.tsx` does.
    const stopWatching = watchReadGestures(client, window);
    const { view } = renderCard(<AskHandOn ask={ask} assignee={null} />, client);
    const page = within(document.body);
    const user = userOnFakeClock();
    const trigger = () => page.getByRole("button", { name: /^Hand this question to/ });
    try {
      // An earlier press's scope, closed by its quiet wait.
      openInteractiveScope(client);
      await tick(READ_SCOPE_QUIET_MS * 2);
      const target = client.getQueryCache().find({ exact: true, queryKey: usersQuery().queryKey });
      if (target === undefined) throw new Error("the hand-on badge's people query is missing");
      expect(target.state.data).toBeUndefined();
      expect(target.state.fetchStatus).toBe("idle");
      expect(target.promise).toBeUndefined();
      expect(sent).toEqual([]);
      // The page's own read asks for its start while the network is still up.
      const asked = claims + 1;
      act(() => {
        readInBackground(client, () => {
          void client.prefetchQuery(issueCoverageQuery("CORE-2"));
        });
      });
      await onRealTurns(() => claims === asked, "the background read waiting for a start");
      expect(sent).toEqual([]);

      act(() => {
        window.dispatchEvent(new Event("offline"));
        onlineManager.setOnline(false);
      });
      await user.hover(trigger());
      await tick(0);
      // The reach enabled the query's own observer, whose first fetch names no purpose and waits
      // for the network before its function runs.
      const out = target.promise;
      expect(out).toBeDefined();
      expect(target.state.fetchStatus).toBe("paused");
      expect(target.state.fetchMeta).toBeNull();
      await tick(READ_SCOPE_QUIET_MS * 2 + 1);
      expect(target.promise).toBe(out);
      expect(target.state.fetchStatus).toBe("paused");
      expect(sent).toEqual([]);
      expect(claims).toBe(asked);
      expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );

      act(() => {
        window.dispatchEvent(new Event("online"));
        onlineManager.setOnline(true);
      });
      await tick(0);
      expect(
        sent,
        "the offline reach's people read did not send as the person's once the network returned"
      ).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
      expect(target.promise).toBe(out);
      await user.click(trigger());
      await act(async () => {
        people.resolve(Response.json({ users: [{ login: "alice" }, { login: "bob" }] }));
      });
      await tick(100, 25);
      expect(page.getByRole("option", { name: "bob" })).toBeInTheDocument();

      // The list is kept for the session: it opens again from the cache with no further read,
      // and the read nobody asked for stays the page's own.
      await user.keyboard("{Escape}");
      await tick(READ_SCOPE_QUIET_MS * 2);
      await user.click(trigger());
      expect(page.getByRole("option", { name: "bob" })).toBeInTheDocument();
      expect(sent).toEqual([{ path: "/api/v1/users", read: "interactive" }]);
      expect(client.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );
    } finally {
      await act(async () => {
        stopWatching();
        people.resolve(Response.json({ users: [] }));
        view.unmount();
        client.clear();
        onlineManager.setOnline(true);
      });
    }
  });
});

// The scheduler owes an event's refresh of an ask's source but holds it back for the minimum
// interval since that source's last fetch began. Meanwhile the source is invalidated with no read
// out and no new answer. A pick of the person the card shows is then the person's explicit
// hand-on, and it writes, whether the refresh was owed as the picker opened or after it.
for (const owed of ["present as the picker opens", "arriving after the picker opens"] as const) {
  test(`read ownership: an explicit pick of the person shown writes while a refresh of the ask source is owed ${owed}`, async () => {
    await onFakeClock(async () => {
      const shared = new IDBFactory();
      const tab = openTab(shared);
      const ownerKey = ["asks", "CORE-1", "thread"];
      const ownerPath = "/api/v1/issues/CORE-1/asks?state=all&thread=1";
      const marked = answeredAsk({
        answer: null,
        asked_of: "bob",
        state: "open",
        waiting_on_person: "bob",
      });
      const row = { ...marked, thread: thread(marked, []) };
      const write = Promise.withResolvers<Response>();
      const sent: { method: string; path: string; read: string | null; body: unknown }[] = [];
      const unmatched: string[] = [];
      const transport = createApiClient(
        async (input, init) => {
          const path = String(input);
          const method = init?.method ?? "GET";
          sent.push({
            body: init?.body === undefined ? null : JSON.parse(String(init.body)),
            method,
            path,
            read: new Headers(init?.headers).get("Dispatch-Web-Read"),
          });
          if (path === ownerPath) return Response.json([row]);
          if (path === "/api/v1/issues/CORE-1/subscribers") return Response.json([]);
          if (path === "/api/v1/issues/CORE-1/coverage") return Response.json({});
          if (path === "/api/v1/agents") return Response.json([]);
          if (path.startsWith("/api/v1/agents/states?")) {
            return Response.json({ items: [], limit: 100, offset: 0, total: 0 });
          }
          if (path === "/api/v1/asks/ask-1") return Response.json(thread(marked, []));
          if (method === "PUT" && path === "/api/v1/asks/ask-1/asked-of") return write.promise;
          unmatched.push(`${method} ${path}`);
          return noRoute(method, path);
        },
        undefined,
        undefined,
        "initial",
        tab.admission
      );
      const client = new DispatchQueryClient({
        api: transport,
        defaultOptions: {
          mutations: { retry: false },
          queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
        },
      });
      client.setQueryData(ownerKey, [row]);
      client.setQueryData(usersQuery().queryKey, [{ login: "alice" }, { login: "bob" }]);
      client.setQueryData(whoAmIQuery().queryKey, {
        event_head: "0",
        kind: "user",
        login: "alice",
      });
      const handAskTo = answerAskHandOns().mockImplementation((id, input, bounds) =>
        transport.send(askHandOnRequest(id, input.asked_of), bounds)
      );
      const ownerRead = queryOptions({
        queryKey: ownerKey,
        queryFn: (context) => readerOf(context).listIssueAskThreads("CORE-1", "all"),
      });
      function OwnerCard() {
        const source = useQuery(ownerRead);
        const ask = source.data?.[0];
        return ask === undefined ? null : <AskCard ask={ask} initialThread={thread(ask, [])} />;
      }
      // The card's own reads go as the person's, so the shut budget below holds back only the
      // refresh.
      openInteractiveScope(client);
      const { view } = renderCard(<OwnerCard />, client);
      const user = userOnFakeClock();
      const page = within(document.body);
      try {
        await onRealTurns(() => readsOut(client) === 0, "the card's reads settled");
        trackQueryFetches(client);
        const startedAt = Date.now();
        await act(async () => {
          await client.fetchQuery({ ...ownerRead, staleTime: 0 });
        });
        const revision = client.getQueryState(ownerKey)?.dataUpdateCount;
        await budgetOf(shared, 0);
        sent.length = 0;
        const oweRefresh = () =>
          act(() => refreshQueries(client, [{ exact: true, queryKey: ownerKey }]));
        if (owed === "present as the picker opens") oweRefresh();

        await user.click(within(view.container).getByRole("button", { name: "More actions" }));
        await user.click(page.getByRole("menuitem", { name: /^Hand this question to/ }));
        const picker = page.getByRole("dialog", { name: "Hand this question to" });
        const bob = within(picker).getByRole("button", { name: /^bob/ });
        expect(within(bob).getByRole("img", { name: "Asked of now" })).toBeInTheDocument();
        if (owed === "arriving after the picker opens") {
          expect(client.getQueryState(ownerKey)?.isInvalidated).toBe(false);
          oweRefresh();
        }
        expect(client.getQueryState(ownerKey)).toMatchObject({
          dataUpdateCount: revision,
          fetchStatus: "idle",
          isInvalidated: true,
        });
        expect(Date.now() - startedAt).toBeLessThan(MIN_REFETCH_INTERVAL_MS);
        expect(sent).toEqual([]);

        await user.click(bob);
        let turns = 0;
        await onRealTurns(
          () =>
            sent.some(({ method }) => method === "PUT") ||
            (turns > 20 && client.isMutating() === 0),
          "the hand-on PUT sent",
          {
            each: () => {
              turns += 1;
            },
          }
        );
        expect(sent, "the pick of the person shown was dropped as a no-op").toEqual([
          {
            body: { asked_of: "bob" },
            method: "PUT",
            path: "/api/v1/asks/ask-1/asked-of",
            read: "write",
          },
        ]);
        expect(client.getQueryState(ownerKey)?.fetchStatus).toBe("idle");
        expect(unmatched).toEqual([]);
      } finally {
        await act(async () => {
          write.resolve(Response.json(marked));
          view.unmount();
          client.clear();
          await turn();
        });
        handAskTo.mockRestore();
      }
    });
  });
}

// The issue's open asks are a source of the ask too, which Dashboard's waiting list reads and
// nothing on this page renders. An invalidation refetches only what is rendered, so that cached
// source stays invalidated, with no read out and no new answer, until a list of it mounts again.
// Its owed refresh says nothing about whom the card shows the ask waiting on: a pick of the
// person the card shows writes nothing.
test("read ownership: a pick of the person shown writes nothing while a refresh is owed to an ask source nothing renders", async () => {
  await onFakeClock(async () => {
    const shared = new IDBFactory();
    const tab = openTab(shared);
    const ownerKey = ["asks", "CORE-1", "thread"];
    const unrenderedKey = ["asks", "CORE-1", "open"];
    const ownerPath = "/api/v1/issues/CORE-1/asks?state=all&thread=1";
    const marked = answeredAsk({
      answer: null,
      asked_of: "bob",
      state: "open",
      waiting_on_person: "bob",
    });
    const row = { ...marked, thread: thread(marked, []) };
    const sent: { method: string; path: string; read: string | null; body: unknown }[] = [];
    const unmatched: string[] = [];
    const transport = createApiClient(
      async (input, init) => {
        const path = String(input);
        const method = init?.method ?? "GET";
        sent.push({
          body: init?.body === undefined ? null : JSON.parse(String(init.body)),
          method,
          path,
          read: new Headers(init?.headers).get("Dispatch-Web-Read"),
        });
        if (path === ownerPath) return Response.json([row]);
        if (path === "/api/v1/issues/CORE-1/subscribers") return Response.json([]);
        if (path === "/api/v1/issues/CORE-1/coverage") return Response.json({});
        if (path === "/api/v1/agents") return Response.json([]);
        if (path.startsWith("/api/v1/agents/states?")) {
          return Response.json({ items: [], limit: 100, offset: 0, total: 0 });
        }
        if (path === "/api/v1/asks/ask-1") return Response.json(thread(marked, []));
        if (method === "PUT" && path === "/api/v1/asks/ask-1/asked-of") {
          return Response.json(marked);
        }
        unmatched.push(`${method} ${path}`);
        return noRoute(method, path);
      },
      undefined,
      undefined,
      "initial",
      tab.admission
    );
    const client = new DispatchQueryClient({
      api: transport,
      defaultOptions: {
        mutations: { retry: false },
        queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
      },
    });
    client.setQueryData(ownerKey, [row]);
    client.setQueryData(unrenderedKey, [marked]);
    client.setQueryData(usersQuery().queryKey, [{ login: "alice" }, { login: "bob" }]);
    client.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    const handAskTo = answerAskHandOns().mockImplementation((id, input, bounds) =>
      transport.send(askHandOnRequest(id, input.asked_of), bounds)
    );
    const ownerRead = queryOptions({
      queryKey: ownerKey,
      queryFn: (context) => readerOf(context).listIssueAskThreads("CORE-1", "all"),
    });
    function OwnerCard() {
      const source = useQuery(ownerRead);
      const ask = source.data?.[0];
      return ask === undefined ? null : <AskCard ask={ask} initialThread={thread(ask, [])} />;
    }
    // The card's own reads go as the person's, so the shut budget below holds back nothing the
    // card draws.
    openInteractiveScope(client);
    const { view } = renderCard(<OwnerCard />, client);
    const user = userOnFakeClock();
    const page = within(document.body);
    const unrendered = () => client.getQueryCache().find({ exact: true, queryKey: unrenderedKey });
    try {
      await onRealTurns(() => readsOut(client) === 0, "the card's reads settled");
      await budgetOf(shared, 0);
      sent.length = 0;
      act(() => {
        readInBackground(client, () => {
          void client.invalidateQueries({ exact: true, queryKey: unrenderedKey });
        });
      });
      expect(unrendered()?.isActive()).toBe(false);
      expect(unrendered()?.state).toMatchObject({ fetchStatus: "idle", isInvalidated: true });

      await user.click(within(view.container).getByRole("button", { name: "More actions" }));
      await user.click(page.getByRole("menuitem", { name: /^Hand this question to/ }));
      const picker = page.getByRole("dialog", { name: "Hand this question to" });
      const bob = within(picker).getByRole("button", { name: /^bob/ });
      expect(within(bob).getByRole("img", { name: "Asked of now" })).toBeInTheDocument();
      await user.click(bob);
      let turns = 0;
      await onRealTurns(
        () =>
          sent.some(({ method }) => method === "PUT") || (turns > 20 && client.isMutating() === 0),
        "the pick of the person shown settled",
        {
          each: () => {
            turns += 1;
          },
        }
      );
      expect(
        sent.filter(({ method }) => method === "PUT"),
        "a refresh owed to a source nothing renders sent a hand-on of the person shown"
      ).toEqual([]);
      expect(handAskTo).not.toHaveBeenCalled();
      expect(unrendered()?.isActive()).toBe(false);
      expect(unrendered()?.state).toMatchObject({ fetchStatus: "idle", isInvalidated: true });
      expect(unmatched).toEqual([]);
    } finally {
      await act(async () => {
        view.unmount();
        client.clear();
        await turn();
      });
      handAskTo.mockRestore();
    }
  });
});
