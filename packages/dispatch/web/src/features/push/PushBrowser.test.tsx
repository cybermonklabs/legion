import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { plugin } from "bun";

import { installCountingStorage } from "../../__tests__/counting-storage";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { heldSession } from "../../__tests__/held-session";
import { noAnswer } from "../../__tests__/kept-page";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { wholeText } from "../../__tests__/whole-text";
import { ApiError, api, type MyInboxRead } from "../../api/client";
import { readState } from "../../api/page-error";
import { myInboxCountQuery, whoAmIQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, askSignInAgain, DispatchQueryClient } from "../../api/query-client";
import type { AuthenticatedUser, InboxRow } from "../../api/types";
import { renderApp } from "../../app-sign-out-fixture";
import { answerDraft, setAnswerDraft } from "../inbox/answer-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { signedInLogin } from "../writes/write-store";
import { enablePush, enrollmentStorage, pushDeviceQuery } from "./browser-push";
import { PushBrowser } from "./PushBrowser";
import "../margin/Margin";

beforeAll(async () => {
  plugin({
    name: "browser push storage",
    setup(build) {
      build.onResolve({ filter: /^\/push-label\.js$/ }, () => ({
        path: "/push-label.js",
        namespace: "push-browser-test",
      }));
      build.onLoad({ filter: /.*/, namespace: "push-browser-test" }, () => ({
        exports: {},
        loader: "object",
      }));
    },
  });
  await warmMarkdownRenderer();
});

function browserProperty(target: object, name: string, value: unknown): () => void {
  const original = Object.getOwnPropertyDescriptor(target, name);
  Object.defineProperty(target, name, { configurable: true, value });
  return () => {
    if (original === undefined) Reflect.deleteProperty(target, name);
    else Object.defineProperty(target, name, original);
  };
}

const PUBLIC_KEY = "AQID";

const named = (login: string): AuthenticatedUser => ({ event_head: "9", kind: "user", login });

function carolsDevice(lock: (run: () => Promise<unknown>) => Promise<unknown> = (run) => run()) {
  let enrolled: string | null = "carol";
  let unsubscribed = 0;
  const closeNotice = mock(() => {});
  const subscription = {
    endpoint: "https://push.example.test/device",
    options: { applicationServerKey: Uint8Array.from([1, 2, 3]).buffer },
    toJSON: () => ({ keys: { auth: "auth", p256dh: "p256dh" } }),
    unsubscribe: async () => {
      unsubscribed += 1;
      return true;
    },
  };
  const registration = {
    getNotifications: async () => [{ close: closeNotice }],
    pushManager: {
      getSubscription: async () => subscription,
      subscribe: async () => subscription,
    },
  };
  const restores = [
    browserProperty(globalThis, "dispatchPushLabel", {
      read: async () => (enrolled === null ? null : { label: "A shared laptop", login: enrolled }),
      write: async (next: { login: string } | null) => {
        enrolled = next?.login ?? null;
      },
    }),
    browserProperty(globalThis, "PushManager", class {}),
    browserProperty(globalThis, "Notification", {
      permission: "granted",
      requestPermission: async () => "granted",
    }),
    browserProperty(navigator, "serviceWorker", {
      getRegistration: async () => registration,
      ready: Promise.resolve(registration),
      register: async () => registration,
    }),
    browserProperty(navigator, "locks", {
      request: (name: string, run: () => Promise<unknown>) =>
        name === "dispatch-push" ? lock(run) : run(),
    }),
  ];
  return {
    closeNotice,
    enroll: async (login: string) => {
      enrolled = login;
    },
    restore: () => {
      for (const restore of restores.reverse()) restore();
    },
    seen: () => ({ enrolled, unsubscribed }),
  };
}

test("a push device's Bob answer removes Alice's page through an outage", async () => {
  const unlocked = Promise.withResolvers<void>();
  const bob = Promise.withResolvers<AuthenticatedUser>();
  let waiting = false;
  const device = carolsDevice(async (run) => {
    waiting = true;
    await unlocked.promise;
    return run();
  });
  const page = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const app = renderApp({
    queryClient: page,
    reloads: false,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await onRealTurns(
      () => screen.queryByText(wholeText("Signed in as alice")) !== null && waiting,
      "Alice's page to draw and its push read to wait for the browser lock"
    );
    act(() => setAnswerDraft("ask-1", "Alice's unsent answer"));
    let checks = 0;
    spyOn(api, "whoAmI").mockImplementation(() => {
      checks += 1;
      return checks === 1 ? bob.promise : Promise.reject(noAnswer());
    });
    await act(async () => unlocked.resolve());
    await onRealTurns(() => checks === 1, "the push device read to check its owner");
    await act(async () => bob.resolve(named("bob")));
    await act(() => page.fetchQuery(pushDeviceQuery("alice")));
    await act(() => page.invalidateQueries({ queryKey: ["whoami"] }));
    await act(() => page.invalidateQueries({ queryKey: ["push-device"] }));
    await act(() => page.invalidateQueries({ queryKey: ["whoami"] }));

    expect(screen.queryByText(wholeText("Signed in as alice")) !== null).toBe(false);
    expect(app.reload).toHaveBeenCalledTimes(1);
    expect(signedInLogin(page)).toBe("bob");
    expect(answerDraft("ask-1")).toBe("");
    expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });
    expect(app.leavePrompts).toBe(0);
  } finally {
    unlocked.resolve();
    app.teardown();
    device.restore();
    page.clear();
  }
});

for (const { newer, left } of [
  { newer: "none", left: { enrolled: "carol", unsubscribed: 0 } },
  { newer: "no answer", left: { enrolled: "carol", unsubscribed: 0 } },
  { newer: "bob", left: { enrolled: "carol", unsubscribed: 0 } },
  { newer: "alice", left: { enrolled: null, unsubscribed: 1 } },
] as const) {
  test(`a push device whose identity check is cancelled goes by no cached person (newer check: ${newer})`, async () => {
    const first = Promise.withResolvers<AuthenticatedUser>();
    const second = Promise.withResolvers<AuthenticatedUser>();
    let checks = 0;
    const identity = spyOn(api, "whoAmI").mockImplementation(() => {
      checks += 1;
      return checks === 1 ? first.promise : second.promise;
    });
    const device = carolsDevice();
    const client = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(whoAmIQuery().queryKey, named("alice"));
    const stop = new QueryObserver(client, whoAmIQuery()).subscribe(() => {});
    let finished = false;
    try {
      const read = client.fetchQuery(pushDeviceQuery("alice")).finally(() => {
        finished = true;
      });
      await onRealTurns(() => checks === 1, "the push device read to check its owner");
      if (newer === "none") {
        await client.cancelQueries({ queryKey: ["whoami"] });
        await realTurn();
        expect(finished).toBe(true);
      } else {
        const asked = askSignInAgain(client);
        await onRealTurns(() => checks === 2, "the newer identity check to start");
        await realTurn();
        expect(finished).toBe(false);
        expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });
        if (newer === "no answer") second.reject(noAnswer());
        else second.resolve(named(newer));
        await asked;
      }
      first.resolve(named("alice"));
      expect((await read).on).toBe(false);
      expect(device.seen()).toEqual(left);
      expect(device.closeNotice).toHaveBeenCalledTimes(newer === "alice" ? 1 : 0);
    } finally {
      stop();
      client.clear();
      device.restore();
      identity.mockRestore();
    }
  });
}

function takingTurns(): (run: () => Promise<unknown>) => Promise<unknown> {
  let last: Promise<unknown> = Promise.resolve();
  return (run) => {
    const turn = last.then(run);
    last = turn.catch(() => undefined);
    return turn;
  };
}

async function endsMeanwhile(work: Promise<unknown>): Promise<boolean> {
  let ended = false;
  const end = () => {
    ended = true;
  };
  work.then(end, end);
  for (let turn = 0; turn < 100 && !ended; turn += 1) await realTurn();
  return ended;
}

async function checkingCarolsDevice() {
  const answer = Promise.withResolvers<AuthenticatedUser>();
  let checks = 0;
  const spies = [
    spyOn(api, "whoAmI").mockImplementation(() => {
      checks += 1;
      return answer.promise;
    }),
    spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: PUBLIC_KEY }),
    spyOn(api, "postPushSubscription").mockResolvedValue({ id: "device" }),
    spyOn(api, "deletePushSubscription").mockResolvedValue({ value: null }),
  ];
  const device = carolsDevice(takingTurns());
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.mount();
  client.setQueryData(whoAmIQuery().queryKey, named("alice"));
  const stop = new QueryObserver(client, whoAmIQuery()).subscribe(() => {});
  const read = client.fetchQuery(pushDeviceQuery("alice"));
  await onRealTurns(() => checks === 1, "the push device read to check its owner");
  return {
    answer,
    client,
    device,
    end: async (...work: Promise<unknown>[]) => {
      answer.resolve(named("alice"));
      await Promise.allSettled([read, ...work]);
      stop();
      client.unmount();
      client.clear();
      device.restore();
      for (const spy of spies) spy.mockRestore();
    },
    read,
  };
}

for (const [waits, wait, go] of [
  ["its answer is out", async () => {}, () => {}],
  [
    "a newer check waits for the network",
    async (client: QueryClient) => {
      onlineManager.setOnline(false);
      void askSignInAgain(client);
      await onRealTurns(
        () => client.getQueryState(whoAmIQuery().queryKey)?.fetchStatus === "paused",
        "the newer check to wait for the network"
      );
    },
    () => onlineManager.setOnline(true),
  ],
  [
    "a newer check waits for a hidden page to show",
    async (client: QueryClient) => {
      void client.cancelQueries({ queryKey: ["whoami"] });
      await pauseRead(client, whoAmIQuery().queryKey);
    },
    resumeReads,
  ],
] as const) {
  test(`a push device's identity check holds no browser lock while ${waits}, and then removes an enrollment still another login's`, async () => {
    const online = onlineManager.isOnline();
    const { answer, client, device, end, read } = await checkingCarolsDevice();
    let other: Promise<unknown> = Promise.resolve();
    try {
      await wait(client);
      other = navigator.locks.request("dispatch-push", async () => {});
      expect(await endsMeanwhile(other), "the lock's next user waits for the check").toBe(true);
      expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });

      go();
      answer.resolve(named("alice"));
      expect((await read).on).toBe(false);
      expect(device.seen()).toEqual({ enrolled: null, unsubscribed: 1 });
    } finally {
      go();
      onlineManager.setOnline(online);
      await end(other);
    }
  });
}

for (const [change, answered, left] of [
  ["turned on for the same login", "alice", { enrolled: "alice", on: true, unsubscribed: 1 }],
  ["turned on for the same login", "no answer", { enrolled: "alice", on: true, unsubscribed: 1 }],
  ["enrolled for a third login", "alice", { enrolled: "dave", on: false, unsubscribed: 0 }],
] as const) {
  test(`a push device ${change} while its identity check runs keeps that enrollment (check: ${answered})`, async () => {
    const { answer, client, device, end, read } = await checkingCarolsDevice();
    const other =
      left.enrolled === "alice"
        ? enablePush(PUBLIC_KEY, "alice", client)
        : navigator.locks.request("dispatch-push", () => device.enroll("dave"));
    try {
      expect(await endsMeanwhile(other), "the enrollment waits for the check").toBe(true);
      if (answered === "alice") answer.resolve(named("alice"));
      else answer.reject(noAnswer());
      const { on } = await read;
      expect({ ...device.seen(), on }).toEqual(left);
    } finally {
      await end(other);
    }
  });
}

test("a push device's identity check asks once, and a later ordinary check keeps its retries", async () => {
  jest.useFakeTimers();
  let checks = 0;
  const identity = spyOn(api, "whoAmI").mockImplementation(() => {
    checks += 1;
    return Promise.reject(noAnswer());
  });
  const device = carolsDevice();
  const client = new DispatchQueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  client.setQueryData(whoAmIQuery().queryKey, named("alice"));
  const stop = new QueryObserver(client, whoAmIQuery()).subscribe(() => {});
  try {
    const read = client.fetchQuery(pushDeviceQuery("alice"));
    await onRealTurns(() => checks > 0, "the push device read to check its owner");
    await tick(2_000);
    await act(() => read);
    expect(checks).toBe(1);

    const ordinary = client.invalidateQueries({ queryKey: ["whoami"] });
    await tick(2_000);
    await act(() => ordinary);
    expect(checks).toBe(4);
    expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });
  } finally {
    stop();
    client.clear();
    device.restore();
    identity.mockRestore();
    realClock();
  }
});

test("a push device's identity check ends while the browser is offline, and an ordinary check still waits", async () => {
  const online = onlineManager.isOnline();
  const unlocked = Promise.withResolvers<void>();
  let checks = 0;
  let waiting = false;
  const identity = spyOn(api, "whoAmI").mockImplementation(() => {
    checks += 1;
    return Promise.reject(noAnswer());
  });
  const device = carolsDevice(async (run) => {
    waiting = true;
    await unlocked.promise;
    return run();
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, named("alice"));
  let finished = false;
  try {
    const read = client.fetchQuery(pushDeviceQuery("alice")).finally(() => {
      finished = true;
    });
    await onRealTurns(() => waiting, "the push device read to wait for the browser lock");
    onlineManager.setOnline(false);
    unlocked.resolve();
    await onRealTurns(() => finished, "the push device read to end offline");
    expect((await read).on).toBe(false);
    expect(checks).toBe(1);
    expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });

    void client.invalidateQueries({ queryKey: ["whoami"], refetchType: "all" });
    await realTurn();
    expect(client.getQueryState(whoAmIQuery().queryKey)?.fetchStatus).toBe("paused");
    expect(checks).toBe(1);
  } finally {
    unlocked.resolve();
    client.clear();
    onlineManager.setOnline(online);
    device.restore();
    identity.mockRestore();
  }
});

for (const signedIn of [true, false]) {
  test(`the moved page closes local notifications without reading the Inbox (signed in: ${signedIn})`, async () => {
    const close = mock(() => {});
    const getRegistration = mock(async () => ({ getNotifications: async () => [{ close }] }));
    const original = Object.getOwnPropertyDescriptor(navigator, "serviceWorker");
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: { getRegistration },
    });
    const redirect = { former: true, origins: ["https://dispatch.example.test"] };
    const app = renderApp({
      whoAmI: async () => {
        if (!signedIn)
          throw new ApiError(401, { code: "AUTH_REQUIRED", error: "Sign in", ...redirect });
        return { event_head: "0", kind: "user", login: "alice", ...redirect };
      },
    });
    try {
      await screen.findByText("Dispatch moved");
      await waitFor(() => expect(close).toHaveBeenCalledTimes(1));
      expect(getRegistration).toHaveBeenCalledWith("/");
      expect(api.getInbox).not.toHaveBeenCalled();
    } finally {
      app.teardown();
      if (original) Object.defineProperty(navigator, "serviceWorker", original);
      else Reflect.deleteProperty(navigator, "serviceWorker");
    }
  });
}

function countAnswer(count: number): MyInboxRead {
  return {
    answer: {
      counts: { asks_waiting: count, by_type: {}, needs_you: count, threads_unread: 0 },
      items: [],
    },
    asOf: "2026-01-01T00:00:00.000Z",
  };
}

const badgePage = "/native-badge-witness";

for (const first of ["clear", "count"] as const) {
  test(`a confirmed account switch replaces the native badge when ${first} finishes first`, async () => {
    const storage = installCountingStorage();
    const clear = Promise.withResolvers<void>();
    const nextCount = Promise.withResolvers<MyInboxRead>();
    const nextIdentity = Promise.withResolvers<AuthenticatedUser>();
    const badgeWrites: (number | null)[] = [];
    let clearStarted = false;
    let countStarted = false;
    let sameLoginChecks = 0;
    let switchChecks = 0;
    const turns = takingTurns();
    const restore = [
      browserProperty(navigator, "setAppBadge", async (count: number) => {
        badgeWrites.push(count);
      }),
      browserProperty(navigator, "clearAppBadge", async () => {
        clearStarted = true;
        await clear.promise;
        badgeWrites.push(null);
      }),
      browserProperty(globalThis, "PushManager", undefined),
      browserProperty(navigator, "serviceWorker", { getRegistration: async () => undefined }),
      browserProperty(navigator, "locks", {
        request: (_name: string, run: () => Promise<unknown>) => turns(run),
      }),
    ];
    let identity = async () => named("alice");
    const inbox = spyOn(api, "getMyInbox").mockResolvedValue(countAnswer(7));
    const app = renderApp({
      at: badgePage,
      reloads: first === "clear",
      whoAmI: () => identity(),
    });
    const oldPage = app.queryClient;
    const countRead = { ...myInboxCountQuery(), staleTime: 0 };
    const editor = first === "count" ? heldSession("account-switch-badge") : undefined;
    try {
      await onRealTurns(
        () => screen.queryByText(wholeText("Signed in as alice")) !== null,
        "the first reader's signed-in shell to show"
      );
      await onRealTurns(() => badgeWrites.at(-1) === 7, "Alice's native badge to show seven");
      expect(inbox).toHaveBeenCalledWith({ shape: "counts" });

      identity = async () => {
        sameLoginChecks += 1;
        throw noAnswer();
      };
      await act(() => askSignInAgain(app.queryClient));
      expect(sameLoginChecks).toBeGreaterThan(0);
      expect(app.reload).not.toHaveBeenCalled();
      expect(badgeWrites).toEqual([7]);
      expect(clearStarted).toBe(false);

      identity = async () => named("alice");
      await act(() => askSignInAgain(app.queryClient));
      inbox.mockRejectedValueOnce(new ApiError(503, { error: "Inbox count did not load" }));
      await act(async () => {
        await expect(app.queryClient.fetchQuery(countRead)).rejects.toBeInstanceOf(ApiError);
      });
      expect(readState(app.queryClient, countRead.queryKey).kind).toBe("old");
      expect(app.reload).not.toHaveBeenCalled();
      expect(badgeWrites).toEqual([7]);
      expect(clearStarted).toBe(false);

      identity = () => {
        switchChecks += 1;
        return nextIdentity.promise;
      };
      let check = Promise.resolve();
      await act(async () => {
        check = askSignInAgain(oldPage);
        await realTurn();
      });
      await onRealTurns(() => switchChecks > 0, "the account-switch read to be outstanding");
      expect(badgeWrites).toEqual([7]);
      expect(clearStarted).toBe(false);

      inbox.mockImplementation((options) => {
        if (options?.shape === "counts") countStarted = true;
        return nextCount.promise;
      });
      await act(async () => {
        nextIdentity.resolve(named("bob"));
        await check;
      });
      await onRealTurns(
        () => screen.queryByText(wholeText("Signed in as alice")) === null,
        "the old signed-in shell to leave"
      );
      await onRealTurns(() => clearStarted, "the old native badge to start clearing");
      if (editor) {
        await onRealTurns(
          () => editor.asked() === 1,
          "the editor save to start during badge clear"
        );
      }
      await act(realTurn);
      expect(signedInLogin(oldPage)).toBe("bob");
      expect(app.reload).not.toHaveBeenCalled();
      expect(app.queryClient).toBe(oldPage);
      expect(badgeWrites).toEqual([7]);

      if (first === "clear") {
        await act(async () => {
          clear.resolve();
          await realTurn();
        });
        await onRealTurns(() => badgeWrites.at(-1) === null, "Alice's native badge to clear");
        expect(badgeWrites).toEqual([7, null]);
        await onRealTurns(
          () => screen.queryByText(wholeText("Signed in as bob")) !== null,
          "the next reader's signed-in shell to show after reload"
        );
        expect(app.queryClient).not.toBe(oldPage);
        await onRealTurns(() => countStarted, "the reloaded page's count read to be outstanding");
        expect(app.queryClient.getQueryState(countRead.queryKey)?.fetchStatus).toBe("fetching");
        expect(app.queryClient.getQueryData(countRead.queryKey)).toBeUndefined();
        await act(async () => nextCount.resolve(countAnswer(3)));
      } else {
        await act(async () => {
          void oldPage.fetchQuery(countRead);
          await realTurn();
        });
        await onRealTurns(() => countStarted, "the confirmed login's explicit count read to start");
        await act(async () => {
          nextCount.resolve(countAnswer(3));
          await realTurn();
        });
        await onRealTurns(
          () => oldPage.getQueryData(countRead.queryKey)?.asks_waiting === 3,
          "the confirmed reader's count to settle in the old page"
        );
        expect(oldPage.getQueryData(countRead.queryKey)?.asks_waiting).toBe(3);
        const badgeView = render(
          <QueryClientProvider client={oldPage}>
            <PushBrowser login="bob" />
          </QueryClientProvider>
        );
        expect(badgeWrites).toEqual([7]);
        const device = carolsDevice(turns);
        const post = spyOn(api, "postPushSubscription").mockImplementation(async () => {
          expect(badgeWrites).toContain(null);
          return { id: "device" };
        });
        const remove = spyOn(api, "deletePushSubscription").mockResolvedValue({ value: null });
        const enrollment = enablePush(PUBLIC_KEY, "bob", oldPage);
        try {
          await act(realTurn);
          expect(app.reload).not.toHaveBeenCalled();
          expect(badgeWrites).toEqual([7]);
          expect(post).not.toHaveBeenCalled();
          expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });
          await act(async () => {
            clear.resolve();
            expect((await enrollment).on).toBe(true);
          });
          expect(post).toHaveBeenCalledTimes(1);
          expect(device.seen().enrolled).toBe("bob");
          await onRealTurns(
            () => badgeWrites.at(-1) === 3,
            "Bob's mounted badge to show three after clear"
          );
          expect(app.reload).not.toHaveBeenCalled();
          await act(async () => editor?.answer({ unsaved: [] }));
        } finally {
          clear.resolve();
          await enrollment.catch(() => undefined);
          badgeView.unmount();
          remove.mockRestore();
          post.mockRestore();
          device.restore();
        }
      }
      await onRealTurns(() => badgeWrites.at(-1) === 3, "Bob's native badge to show three");
      await onRealTurns(() => app.reload.mock.calls.length > 0, "the page to reload after clear");
      expect(badgeWrites).toEqual([7, null, 3]);
      expect(app.reload).toHaveBeenCalledTimes(1);
    } finally {
      await act(async () => {
        nextIdentity.resolve(named("alice"));
        nextCount.resolve(countAnswer(3));
        clear.resolve();
        editor?.answer({ unsaved: [] });
      });
      editor?.close();
      app.teardown();
      inbox.mockRestore();
      for (const property of restore.reverse()) property();
      storage.restore();
    }
  });
}

for (const keepsBadge of [false, true]) {
  test(
    keepsBadge
      ? "a cold page keeps its reader's legacy badge after an unanswered count"
      : "a cold page clears a former enrollment's legacy badge while the count is held",
    async () => {
      const storage = installCountingStorage();
      const device = carolsDevice(takingTurns());
      const login = keepsBadge ? "carol" : "bob";
      const counts = myInboxCountQuery().queryKey;
      const pushDevice = pushDeviceQuery(login).queryKey;
      const count = Promise.withResolvers<MyInboxRead>();
      const writes: (number | null)[] = [];
      const restoreShow = browserProperty(navigator, "setAppBadge", async (value: number) => {
        writes.push(value);
      });
      const restoreClear = browserProperty(navigator, "clearAppBadge", async () => {
        writes.push(null);
      });
      const inbox = spyOn(api, "getMyInbox").mockImplementation(() => count.promise);
      const pushKey = spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null });

      let teardown: (() => void) | undefined;
      try {
        await navigator.setAppBadge(7);
        expect(writes).toEqual([7]);
        expect(window.localStorage.getItem("dispatch.app-badge-reader")).toBeNull();
        expect((await (await enrollmentStorage()).read())?.login).toBe("carol");

        const app = renderApp({ at: badgePage, whoAmI: async () => named(login) });
        teardown = app.teardown;
        await onRealTurns(
          () => screen.queryByText(wholeText(`Signed in as ${login}`)) !== null,
          "the confirmed reader's cold page to show"
        );
        expect(signedInLogin(app.queryClient)).toBe(login);
        await onRealTurns(
          () => app.queryClient.getQueryState(counts)?.fetchStatus === "fetching",
          "the cold page's count read to be outstanding"
        );
        expect(inbox).toHaveBeenCalledWith({ shape: "counts" });
        await onRealTurns(
          () => app.queryClient.getQueryState(pushDevice)?.status === "success",
          "the mounted page to settle its push enrollment"
        );
        await act(async () => navigator.locks.request("dispatch-push", async () => {}));
        expect(device.seen()).toEqual(
          keepsBadge ? { enrolled: "carol", unsubscribed: 0 } : { enrolled: null, unsubscribed: 1 }
        );
        expect(app.queryClient.getQueryData(counts)).toBeUndefined();
        expect(app.reload).not.toHaveBeenCalled();

        if (keepsBadge) {
          await act(async () => {
            count.reject(new ApiError(503, { error: "Inbox count did not load" }));
            await realTurn();
          });
          await onRealTurns(
            () => app.queryClient.getQueryState(counts)?.status === "error",
            "the unanswered count to reach the shell"
          );
          expect(writes).toEqual([7]);
        } else {
          expect(app.queryClient.getQueryState(counts)?.fetchStatus).toBe("fetching");
          expect(
            writes.at(-1),
            "the legacy native number should disappear before a fresh count"
          ).toBeNull();
          expect(writes).toEqual([7, null]);
        }
      } finally {
        teardown?.();
        await act(async () => {
          count.resolve(countAnswer(3));
          await realTurn();
        });
        pushKey.mockRestore();
        inbox.mockRestore();
        restoreClear();
        restoreShow();
        device.restore();
        storage.restore();
      }
    }
  );
}

test.each([
  ["clears a legacy badge before removing a former enrollment", true],
  ["keeps the legacy badge owner after a rejected clear", false],
] as const)("a device check %s", async (_description, clearsBadge) => {
  const storage = installCountingStorage();
  const device = carolsDevice(takingTurns());
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const identity = spyOn(api, "whoAmI").mockResolvedValue(named("bob"));
  const clear = Promise.withResolvers<void>();
  const retry = Promise.withResolvers<void>();
  const writes: (number | null)[] = [];
  let clearing = 0;
  let settled = false;
  let enabling: Promise<unknown> | undefined;
  const restoreShow = browserProperty(navigator, "setAppBadge", async (value: number) => {
    writes.push(value);
  });
  const restoreClear = browserProperty(navigator, "clearAppBadge", async () => {
    clearing += 1;
    await (clearing === 1 ? clear.promise : retry.promise);
    writes.push(null);
  });
  const post = spyOn(api, "postPushSubscription").mockResolvedValue({ id: "device" });
  const remove = spyOn(api, "deletePushSubscription").mockResolvedValue({ value: null });
  const read = navigator
    .setAppBadge(7)
    .then(() => client.fetchQuery(pushDeviceQuery("bob")))
    .finally(() => {
      settled = true;
    });
  try {
    await onRealTurns(() => clearing > 0 || settled, "the device check to start its badge clear");
    expect(signedInLogin(client)).toBe("bob");
    expect(clearing).toBe(1);
    expect(settled).toBe(false);
    expect(writes).toEqual([7]);
    expect(device.seen()).toEqual({ enrolled: "carol", unsubscribed: 0 });

    if (clearsBadge) clear.resolve();
    else clear.reject(new Error("Badge clear was refused"));
    expect((await read).on).toBe(false);
    expect(writes).toEqual(clearsBadge ? [7, null] : [7]);
    expect(device.seen()).toEqual({ enrolled: null, unsubscribed: 1 });
    expect(device.closeNotice).toHaveBeenCalledTimes(1);

    if (!clearsBadge) {
      const enabled = enablePush(PUBLIC_KEY, "bob", client);
      enabling = enabled;
      await onRealTurns(
        () => clearing > 1 || post.mock.calls.length > 0,
        "the newer enrollment to retry the badge clear"
      );
      expect(clearing).toBe(2);
      expect(post).not.toHaveBeenCalled();
      expect(writes).toEqual([7]);
      retry.resolve();
      expect((await enabled).on).toBe(true);
      expect(writes).toEqual([7, null]);
      expect(post).toHaveBeenCalledTimes(1);
    }
  } finally {
    clear.resolve();
    retry.resolve();
    await read.catch(() => undefined);
    await enabling?.catch(() => undefined);
    remove.mockRestore();
    post.mockRestore();
    identity.mockRestore();
    client.clear();
    restoreClear();
    restoreShow();
    device.restore();
    storage.restore();
  }
});

test("the app badge clears on a definitive count refusal and comes back after a fresh read", async () => {
  const storage = installCountingStorage();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, named("alice"));
  const read = { ...myInboxCountQuery(), staleTime: 0 };
  const show = mock(async (_count: number) => {});
  const clear = mock(async () => {});
  const restoreShow = browserProperty(navigator, "setAppBadge", show);
  const restoreClear = browserProperty(navigator, "clearAppBadge", clear);
  const readInbox = spyOn(api, "getMyInbox").mockResolvedValue(countAnswer(2));
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  const fail = async (status: number) => {
    readInbox.mockRejectedValueOnce(new ApiError(status, { error: "Inbox count did not load" }));
    await act(async () => {
      await expect(client.fetchQuery(read)).rejects.toBeInstanceOf(ApiError);
    });
  };
  try {
    await act(() => client.fetchQuery(read));
    await waitFor(() => expect(show).toHaveBeenCalledWith(2));
    expect(readInbox).toHaveBeenCalledWith({ shape: "counts" });

    await fail(503);
    expect(readState(client, read.queryKey).kind).toBe("old");
    expect(show.mock.calls).toEqual([[2]]);
    expect(clear).not.toHaveBeenCalled();

    await fail(403);
    expect(readState(client, read.queryKey).kind).toBe("refused");
    await waitFor(() => expect(clear).toHaveBeenCalledTimes(1), { timeout: 1000 });

    readInbox.mockResolvedValue(countAnswer(1));
    await act(() => client.fetchQuery(read));
    await waitFor(() => expect(show.mock.calls).toEqual([[2], [1]]));
  } finally {
    view.unmount();
    readInbox.mockRestore();
    restoreClear();
    restoreShow();
    storage.restore();
    client.clear();
  }
});

test("a count that stays at one still closes the ask that stopped waiting", async () => {
  const first = { id: "first", waiting_on: "human", waiting_on_person: "alice" } as InboxRow;
  const second = { ...first, id: "second" };
  const closeFirst = mock(() => {});
  const closeSecond = mock(() => {});
  const notifications = [{ tag: "ask-first", close: closeFirst }];
  const registration = {
    getNotifications: async () => notifications.slice(),
  } as unknown as ServiceWorkerRegistration;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const device = pushDeviceQuery("alice").queryKey;
  const count = myInboxCountQuery().queryKey;
  const waitingOne = { asks_waiting: 1, by_type: {}, needs_you: 1, threads_unread: 0 };
  client.setQueryData(device, { registration, on: false, subscription: null });
  client.setQueryData(count, waitingOne, { updatedAt: 1 });
  const inbox = spyOn(api, "getInbox").mockResolvedValue([first]);
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(inbox).toHaveBeenCalledTimes(1));
    expect(closeFirst).not.toHaveBeenCalled();
    notifications.push({ tag: "ask-second", close: closeSecond });
    inbox.mockResolvedValue([second]);
    await act(async () => {
      client.setQueryData(count, waitingOne, { updatedAt: 2 });
    });
    await waitFor(() => expect(closeFirst).toHaveBeenCalledTimes(1));
    expect(closeSecond).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    inbox.mockRestore();
    client.clear();
  }
});

test("an Inbox read cannot close a notification shown after that read started", async () => {
  const closeOld = mock(() => {});
  const closeNew = mock(() => {});
  const old = { tag: "ask-repeat", data: { as_of: "2026-01-01T00:00:00.000Z" }, close: closeOld };
  const fresh = { ...old, data: { as_of: "2026-01-01T00:00:02.000Z" }, close: closeNew };
  const read = mock(async () => [old]);
  const registration = { getNotifications: read } as unknown as ServiceWorkerRegistration;
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(pushDeviceQuery("alice").queryKey, {
    registration,
    on: false,
    subscription: null,
  });
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: 0,
    threads_unread: 0,
  });
  const answer = Promise.withResolvers<InboxRow[]>();
  const inbox = spyOn(api, "getInbox").mockImplementation(() => answer.promise);
  const view = render(
    <QueryClientProvider client={client}>
      <PushBrowser login="alice" />
    </QueryClientProvider>
  );
  try {
    await waitFor(() => expect(inbox).toHaveBeenCalledTimes(1));
    read.mockResolvedValue([fresh]);
    await act(async () => {
      answer.resolve([]);
    });
    expect(read).toHaveBeenCalledTimes(2);
    expect(closeOld).not.toHaveBeenCalled();
    expect(closeNew).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    inbox.mockRestore();
    client.clear();
  }
});
