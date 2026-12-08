import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { type Sleep, sleep } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { useQuery } from "@tanstack/react-query";
import { act, within } from "@testing-library/react";
import { IDBFactory } from "fake-indexeddb";

import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ADMISSION_DATABASE,
  ADMISSION_KEY,
  ADMISSION_STORE,
  type AdmissionRecord,
  BackgroundAdmission,
} from "../../api/background-admission";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { inboxQuery, issueCoverageQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { readerOf, readInBackground } from "../../api/read-purpose";
import { AskHandOn } from "../ask-body/AskHandOn";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { AskCard } from "./AskCard";
import { answeredAsk, renderCard, thread } from "./ask-card-fixture";
import { issueAsk } from "./inbox-fixture";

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
    await turnsUntil(
      () => tabs.every((tab) => tab.waiting() === 0 || tab.waits.ends.size > 0),
      `every claim waiting for a token or over, on the way to ${what}`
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
type PickEdge =
  | "pending-same"
  | "pending-different"
  | "repeat-open"
  | "unrelated-inbox"
  | "live-read";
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
    const handAskTo = spyOn(api, "handAskTo").mockImplementation((...args) =>
      transport.handAskTo(...args)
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
        runUntil([tab], [tab.waits], () => queryClient.isFetching() === 0, "the card drawn")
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
      if (edge === "pending-same" || edge === "pending-different") {
        // The owner read and the first hand-on are still unanswered when the picker opens again.
        await user.click(more);
        await user.click(page.getByRole("menuitem", { name: /^Hand this question to/ }));
        const again = page.getByRole("dialog", { name: "Hand this question to" });
        expect(
          within(within(again).getByRole("button", { name: /^bob/ })).getByRole("img", {
            name: "Asked of now",
          })
        ).toBeInTheDocument();
        await user.click(
          within(again).getByRole("button", {
            name: edge === "pending-same" ? /^bob/ : /^alice/,
          })
        );
      }
      await act(async () => {
        refreshed = true;
        ownerAnswer.resolve(Response.json([row(current)]));
        writeAnswer.resolve(Response.json(after));
        nextWriteAnswer.resolve(Response.json(served));
        await turn();
      });
      await tick(0);
      if (edge === "pending-same" || edge === "pending-different") {
        await onRealTurns(() => queryClient.isMutating() === 0, "every hand-on settled");
        expect(sent.filter(({ method }) => method === "PUT")).toEqual([
          {
            body: { asked_of: "bob" },
            method: "PUT",
            path: "/api/v1/asks/ask-1/asked-of",
            read: "write",
          },
          ...(edge === "pending-different"
            ? [
                {
                  body: { asked_of: "alice" },
                  method: "PUT",
                  path: "/api/v1/asks/ask-1/asked-of",
                  read: "write",
                },
              ]
            : []),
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
  await checkPick("before-answer", "pending-different");
  await checkPick("before-render", "repeat-open");
  await checkPick("before-answer", undefined, "badge");
  await checkPick("before-answer", undefined, "shortcut");
  await checkPick("before-answer", "unrelated-inbox");
  await checkPick("before-answer", "live-read");
  await checkPick("later-before-render");
  await checkPick("later-before-render", undefined, "badge");
  await checkPick("later-before-render", undefined, "shortcut");
});
