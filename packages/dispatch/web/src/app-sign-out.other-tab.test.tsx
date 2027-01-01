import { beforeAll, expect, jest, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { wholeText } from "./__tests__/whole-text";
import { ApiError } from "./api/client";
<<<<<<< branch
import {
  aliceWrite,
  assertSingleDelete,
  confirmDelete,
  deleteBytes,
  deleteMode,
  deletePath,
  expectBobOnFreshLoad,
  expectSavedDeleteVisible,
  identityAnswer,
  observeDeleteFetch,
  otherTab,
  pendingDeleteRow,
  renderApp,
  seedRefusedDelete,
  whoAmIReadWhenAsked,
} from "./app-sign-out-fixture";
||||||| below both
import { aliceWrite, otherTab, renderApp } from "./app-sign-out-fixture";
=======
import { DispatchQueryClient } from "./api/query-client";
import { limitBackgroundReads, readContext, waitForStart } from "./api/read-purpose";
import { aliceWrite, otherTab, renderApp } from "./app-sign-out-fixture";
>>>>>>> main
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { SIGN_OUT_SETTLE_MS, SignInChannel } from "./features/shell/sign-in-channel";
import { writesOf } from "./features/writes/write-store";
import { preloadRoute, routeAt } from "./route-loaders";
import "./features/margin/Margin";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await preloadRoute(routeAt("/"));
});

const managedIdentityRoutes = (["broadcast", "gone holder"] as const).flatMap((route) =>
  (["same login", "different login", "signed out", "unknown"] as const).map(
    (identity) => [route, identity] as const
  )
);

test.each(managedIdentityRoutes)(
  "%s verifies %s before releasing a held Delete",
  async (route, identity) => {
    jest.useFakeTimers();
    const alice = seedRefusedDelete("alice");
    const bob = seedRefusedDelete("bob");
    const id = "held-notes";
    let who: "alice" | "bob" | null | undefined = "alice";
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return identityAnswer(who);
      if (path === `${deletePath(id)}/text`) return deleteMode();
      if (method === "DELETE") return new Response(null, { status: 204 });
    });
    const app = renderApp({ queryClient: whoAmIReadWhenAsked() });
    const signer = otherTab("managed-delete-holder");
    try {
      try {
        await screen.findByRole("link", { name: /^alice$/u });
        await expectSavedDeleteVisible(app.queryClient, alice);
        expect(screen.queryByText(new RegExp(bob.label))).not.toBeInTheDocument();
        expect(deleteBytes(bob.key)).toBe(bob.raw);
        const writes = writesOf(app.queryClient);
        signer.say({ signingOut: "alice" });
        await waitFor(() => expect(writes.managedHold("alice")).toBeDefined());
        const press = confirmDelete(app.queryClient, id, "Delete notes held for another tab");
        const held = press.raw();
        expect(JSON.parse(held ?? "null")).toMatchObject({ phase: "N", turn: 1, attempts: 0 });
        expect(pendingDeleteRow(press.id)).toHaveTextContent(/waiting.*sign-in verification/i);
        expect(http.documentTraffic()).toEqual([]);

        who = (
          {
            "same login": "alice",
            "different login": "bob",
            "signed out": null,
            unknown: undefined,
          } as const
        )[identity];
        const before = http.requests.length;
        const verified = () =>
          http.requests.slice(before).filter(({ path }) => path === "/auth/whoami");
        if (route === "gone holder") signer.close();
        else if (identity === "signed out") signer.say({ signedOut: "alice" });
        else signer.say({ stillSignedIn: "alice" });
        await waitFor(() => expect(verified().length).toBeGreaterThan(0));
        await tick(0);
        if (route === "gone holder" && (identity === "same login" || identity === "unknown")) {
          expect(press.raw()).toBe(held);
          expect(http.documentTraffic()).toEqual([]);
          await tick(SIGN_OUT_SETTLE_MS);
          await waitFor(() => expect(verified()).toHaveLength(2));
          await tick(0);
        }

        if (identity === "unknown") {
          expect(press.raw()).toBe(held);
          expect(pendingDeleteRow(press.id)).toHaveTextContent(/waiting.*sign-in verification/i);
          expect(http.documentTraffic()).toEqual([]);
          who = "alice";
          await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
        }
        if (identity === "same login" || identity === "unknown") {
          await onRealTurns(() => http.deletes().length > 0, "a verified held Delete at fetch");
          await act(async () => press.settled);
          assertSingleDelete(http.documentTraffic(), press.key, id);
          expect(press.raw()).toBeNull();
          expect(deleteBytes(alice.key)).toBe(alice.raw);
        } else {
          await waitFor(() => expect(press.raw()).toBeNull());
          expect(deleteBytes(alice.key)).toBeNull();
          expect(pendingDeleteRow(press.id)).not.toBeInTheDocument();
          expect(http.documentTraffic()).toEqual([]);
        }
        expect(deleteBytes(bob.key)).toBe(bob.raw);
      } finally {
        signer.close();
        app.teardown();
      }
      const beforeBob = http.documentTraffic();
      who = "bob";
      await expectBobOnFreshLoad(bob);
      expect(http.documentTraffic()).toEqual(beforeBob);
    } finally {
      http.restore();
      realClock();
    }
  }
);

test.each([
  ["alice", "alice"],
  [null, "alice"],
  ["bob", "alice"],
  [null, null],
  [null, "bob"],
] as const)(
  "a stale gone-holder reply (%j) cannot settle the newer hold before a fresh reply (%j)",
  async (identity, verified) => {
    jest.useFakeTimers();
    const alice = seedRefusedDelete("alice");
    const bob = seedRefusedDelete("bob");
    const id = "new-hold-notes";
    const stale = Promise.withResolvers<Response>();
    const fresh = Promise.withResolvers<Response>();
    let who: () => Response | Promise<Response> = () => identityAnswer("alice");
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return who();
      if (path === `${deletePath(id)}/text`) return deleteMode();
      if (method === "DELETE") return new Response(null, { status: 204 });
    });
    const channelName = `dispatch-sign-in:${crypto.randomUUID()}`;
    const channel = new BroadcastChannel(channelName);
    const app = renderApp({
      queryClient: whoAmIReadWhenAsked(),
      signIns: new SignInChannel(channel, undefined),
    });
    const first = otherTab("first-delete-holder", [], channelName);
    const second = otherTab("second-delete-holder", [], channelName);
    const checks = () => http.requests.filter(({ path }) => path === "/auth/whoami").length;
    try {
      try {
        await screen.findByRole("link", { name: /^alice$/u });
        await expectSavedDeleteVisible(app.queryClient, alice);
        expect(screen.queryByText(new RegExp(bob.label))).not.toBeInTheDocument();
        expect(deleteBytes(bob.key)).toBe(bob.raw);
        first.say({ signingOut: "alice" });
        const writes = writesOf(app.queryClient);
        await waitFor(() => expect(writes.managedHold("alice")).toBeDefined());
        const oldHold = writes.managedHold("alice");
        const press = confirmDelete(app.queryClient, id, "Delete notes held by a new tab");
        void press.settled.catch(() => {});
        const held = press.raw();
        expect(JSON.parse(held ?? "null")).toMatchObject({ phase: "N", turn: 1 });
        await tick(0);
        const beforeGone = checks();
        first.close();
        await onRealTurns(() => checks() > beforeGone, "the first gone-holder identity request");
        expect(checks(), "the gone holder starts one identity request").toBe(beforeGone + 1);
        await tick(0);
        who = () => stale.promise;
        await tick(SIGN_OUT_SETTLE_MS);
        await onRealTurns(
          () => checks() > beforeGone + 1,
          "the second gone-holder identity request"
        );
        expect(checks(), "the gone holder retries once after the settle window").toBe(
          beforeGone + 2
        );

        second.say({ signingOut: "alice" });
        await waitFor(() => expect(writes.managedHold("alice")).not.toBe(oldHold));
        expect(writes.managedHold("alice")).toBeDefined();
        who = () => fresh.promise;
        await act(async () => {
          stale.resolve(identityAnswer(identity));
        });
        await tick(0);
        const refreshes = identity === "alice" ? 0 : 1;
        expect(checks()).toBe(beforeGone + 2 + refreshes);
        expect(press.raw()).toBe(held);
        expect(deleteBytes(alice.key)).toBe(alice.raw);
        expect(deleteBytes(bob.key)).toBe(bob.raw);
        expect(pendingDeleteRow(press.id)).toHaveTextContent(/waiting.*sign-in verification/i);
        expect(http.documentTraffic()).toEqual([]);

        await act(async () => fresh.resolve(identityAnswer(verified)));
        await tick(0);
        if (verified !== "alice") {
          expect(press.raw()).toBeNull();
          expect(deleteBytes(alice.key)).toBeNull();
          expect(deleteBytes(bob.key)).toBe(bob.raw);
          expect(writes.rows().some((row) => row.id === press.id)).toBe(false);
          expect(http.documentTraffic()).toEqual([]);
        } else {
          expect(press.raw()).toBe(held);
          expect(http.documentTraffic()).toEqual([]);
          who = () => identityAnswer("alice");
          second.say({ stillSignedIn: "alice" });
          await onRealTurns(
            () => checks() > beforeGone + 2 + refreshes,
            "the new holder's identity request"
          );
          expect(checks(), "the new holder starts one identity request").toBe(
            beforeGone + 3 + refreshes
          );
          await onRealTurns(
            () => http.deletes().length > 0,
            "the Delete after the new hold released"
          );
          await act(async () => press.settled);
          assertSingleDelete(http.documentTraffic(), press.key, id);
          expect(deleteBytes(alice.key)).toBe(alice.raw);
          expect(deleteBytes(bob.key)).toBe(bob.raw);
        }
      } finally {
        first.close();
        second.close();
        app.teardown();
        channel.close();
      }
      const beforeBob = http.documentTraffic();
      who = () => identityAnswer("bob");
      await expectBobOnFreshLoad(bob);
      expect(http.documentTraffic()).toEqual(beforeBob);
    } finally {
      stale.resolve(identityAnswer("alice"));
      fresh.resolve(identityAnswer("alice"));
      http.restore();
      realClock();
    }
  }
);

test.each([false, true])(
  "completed sign-out blocks an in-flight Delete comparison (received start: %s)",
  async (receivedStart) => {
    jest.useFakeTimers();
    const id = "sign-out-during-delete";
    const mode = Promise.withResolvers<Response>();
    const identity = Promise.withResolvers<void>();
    let signedOut = false;
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") {
        return signedOut
          ? identity.promise.then(() => identityAnswer(null))
          : identityAnswer("alice");
      }
      if (path === `${deletePath(id)}/text`) return mode.promise;
      if (method === "DELETE") return new Response(null, { status: 204 });
    });
    const app = renderApp();
    const signer = otherTab("sign-out-during-delete");
    try {
      await screen.findByRole("link", { name: /^alice$/u });
      const writes = writesOf(app.queryClient);
      const press = confirmDelete(app.queryClient, id, "Delete notes during sign-out");
      void press.settled.catch(() => {});
      await waitFor(() => expect(http.documentTraffic()).toHaveLength(1));
      expect(http.documentTraffic()[0]).toMatchObject({
        method: "GET",
        path: `${deletePath(id)}/text`,
        cache: "no-store",
      });
      const saved = press.raw();
      expect(JSON.parse(saved ?? "null")).toMatchObject({ phase: "N", attempts: 0 });
      if (receivedStart) {
        signer.say({ signingOut: "alice" });
        await waitFor(() => expect(writes.managedHold("alice")).toBeDefined());
      } else {
        expect(writes.managedHold("alice")).toBeUndefined();
      }

      const before = http.requests.length;
      signedOut = true;
      signer.say({ signedOut: "alice" });
      await waitFor(() =>
        expect(http.requests.slice(before).some(({ path }) => path === "/auth/whoami")).toBe(true)
      );
      await act(async () => mode.resolve(deleteMode()));
      await tick(0);
      expect(http.deletes()).toEqual([]);
      expect(press.raw()).toBe(saved);
      await act(async () => identity.resolve());
      await waitFor(() => expect(press.raw()).toBeNull());
      expect(http.deletes()).toEqual([]);
    } finally {
      mode.resolve(deleteMode());
      identity.resolve();
      signer.close();
      app.teardown();
      http.restore();
      realClock();
    }
  }
);

test("an older gone-holder 401 still discards an ordinary issue write under a newer hold", async () => {
  jest.useFakeTimers();
  const { app, attempts, signer, state } = await holdingForAnotherTab();
  const second = otherTab("new-ordinary-holder");
  try {
    expect(attempts).toHaveLength(1);
    const writes = writesOf(app.queryClient);
    const firstHold = writes.heldSignOut("alice");
    expect(firstHold).toBeDefined();
    const oldRead = Promise.withResolvers<SignedInUser>();
    state.parked = oldRead;
    signer.close();
    await waitFor(() => expect(state.parked).toBeUndefined());
    second.say({ signingOut: "alice" });
    await waitFor(() => expect(writes.heldSignOut("alice")).not.toBe(firstHold));
    expect(writes.heldSignOut("alice")).toBeDefined();
    state.signedIn = false;
    await act(async () => {
      oldRead.reject(new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" }));
    });
    await tick(0);
    const afterRefusal = writes.rows().map((row) => row.label);
    expect(keptWrites()).toEqual([]);
    const afterRead = {
      identity: app.queryClient.getQueryState(["whoami"])?.status,
      aliceVisible: screen.queryByRole("link", { name: /^alice$/u }) !== null,
    };
    void aliceWrite(app.queryClient, attempts, "A different ordinary write");
    await tick(500);
    expect({ afterRead, attempts }).toEqual({
      afterRead: { identity: "error", aliceVisible: false },
      attempts: ["CORE-1 set to done"],
    });
    second.say({ stillSignedIn: "alice" });
    await tick(8_000);
    expect({ afterRefusal, attempts: attempts.length }).toEqual({ afterRefusal: [], attempts: 1 });
  } finally {
    second.close();
    signer.close();
    app.teardown();
    realClock();
  }
});

test("the writes held for a tab that went are discarded once whoami says the sign-out landed", async () => {
  jest.useFakeTimers();
  let signedIn = true;
  const app = renderApp({
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const signer = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() =>
      expect(signer.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(attempts.length).toBeGreaterThan(0));

    signer.say({ signingOut: "alice" });
    await screen.findByText("CORE-1 set to done — Waiting for a sign-out in another tab");
    signedIn = false;
    signer.close();

    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
  } finally {
    realClock();
    app.teardown();
  }
});

test("another person's sign-in is followed at once, with one read for all tabs that report it, and the same person's within the budget", async () => {
  let login = "alice";
  const waits: boolean[] = [];
  const answer = Promise.withResolvers<void>();
  const app = renderApp({
    whoAmI: async () => {
      const start = waitForStart(readContext());
      waits.push(start !== undefined);
      await start;
      if (login === "bob") await answer.promise;
      return { event_head: "0", kind: "user", login };
    },
  });
  const told: unknown[] = [];
  const others = new BroadcastChannel("dispatch-sign-in");
  others.addEventListener("message", (event: MessageEvent) => told.push(event.data));
  const threeTabsReport = async (ask: string) => {
    waits.splice(0);
    for (let tab = 0; tab < 3; tab += 1) others.postMessage(login);
    others.postMessage({ ask, tab: "tab-2", unsentOf: "alice" });
    await waitFor(() => expect(told).toContainEqual(expect.objectContaining({ answer: ask })));
  };
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    limitBackgroundReads({ claim: () => Promise.withResolvers<number>().promise });

    login = "bob";
    await threeTabsReport("another person");
    expect(waits).toEqual([false]);
    answer.resolve();
    await screen.findByText(wholeText("Signed in as bob"));

    await threeTabsReport("the same person");
    expect(waits).toEqual([true]);
  } finally {
    limitBackgroundReads(undefined);
    others.close();
    app.teardown();
  }
});

for (const { code, opens, questions, when } of [
  {
    code: 1008,
    opens: true,
    questions: 2,
    when: "another tab reports it and Dispatch closes the socket before the answer",
  },
  {
    code: 1006,
    opens: false,
    questions: 2,
    when: "another tab reports it and Dispatch refuses the socket before the answer",
  },
  { code: 1008, opens: true, questions: 1, when: "only Dispatch tells it, by closing the socket" },
]) {
  test(`a tab follows a sign-out while the budget gives no start, when ${when}`, async () => {
    let signedIn = true;
    const waits: boolean[] = [];
    const answer = Promise.withResolvers<void>();
    const app = renderApp({
      queryClient: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      whoAmI: async () => {
        const start = waitForStart(readContext());
        waits.push(start !== undefined);
        await start;
        if (signedIn) return { event_head: "0", kind: "user", login: "alice" };
        await answer.promise;
        throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      },
    });
    const others = new BroadcastChannel("dispatch-sign-in");
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      const socket = await waitFor(() => app.sockets.latest());
      if (opens) act(() => socket.open());
      limitBackgroundReads({ claim: () => Promise.withResolvers<number>().promise });
      signedIn = false;
      waits.splice(0);

      if (questions === 2) {
        others.postMessage(null);
        await waitFor(() => expect(waits).toHaveLength(1));
      }
      act(() => socket.drop(code));
      await waitFor(() => expect(waits).toHaveLength(questions));
      expect(waits).not.toContain(true);
      answer.resolve();
      await screen.findByRole("link", { name: "Sign in with Google" });
    } finally {
      limitBackgroundReads(undefined);
      others.close();
      app.teardown();
    }
  });
}

test("the writes held for a tab that went go on once whoami still names the person, also where the budget gives no start", async () => {
  jest.useFakeTimers();
  const app = renderApp({
    whoAmI: async () => {
      await waitForStart(readContext());
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const signer = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    limitBackgroundReads({ claim: () => Promise.withResolvers<number>().promise });
    await waitFor(() =>
      expect(signer.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(attempts.length).toBeGreaterThan(0));

    signer.say({ signingOut: "alice" });
    await screen.findByText("CORE-1 set to done — Waiting for a sign-out in another tab");
    const held = attempts.length;
    signer.close();

    await tick(SIGN_OUT_SETTLE_MS - 500);
    expect(attempts).toHaveLength(held);
    expect(
      screen.getByText("CORE-1 set to done — Waiting for a sign-out in another tab")
    ).toBeTruthy();

    await waitFor(() => expect(attempts.length).toBeGreaterThan(held));
    expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument();
    expect(
      writesOf(app.queryClient)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to done"]);
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
  } finally {
    limitBackgroundReads(undefined);
    realClock();
    signer.close();
    app.teardown();
  }
});

type SignedInUser = { event_head: string; kind: "user"; login: string };

async function holdingForAnotherTab() {
  const state: {
    parked?: { promise: Promise<SignedInUser>; resolve: (user: SignedInUser) => void };
    signedIn: boolean;
  } = { signedIn: true };
  const app = renderApp({
    queryClient: whoAmIReadWhenAsked(),
    whoAmI: async () => {
      const parked = state.parked;
      if (parked !== undefined) {
        state.parked = undefined;
        return parked.promise;
      }
      if (!state.signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const signer = otherTab("tab-2");
  await screen.findByText(wholeText("Signed in as alice"));
  await waitFor(() => expect(signer.told).toContainEqual(expect.objectContaining({ here: true })));
  const attempts: string[] = [];
  void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
  await waitFor(() => expect(attempts.length).toBeGreaterThan(0));
  signer.say({ signingOut: "alice" });
  await screen.findByText("CORE-1 set to done — Waiting for a sign-out in another tab");
  return { app, attempts, signer, state };
}

async function discardedFor(app: ReturnType<typeof renderApp>, attempts: string[]) {
  await screen.findByRole("link", { name: "Sign in with Google" });
  expect(writesOf(app.queryClient).rows()).toEqual([]);
  expect(keptWrites()).toEqual([]);
  expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();
  const made = attempts.length;
  await tick(2_500);
  expect(attempts).toHaveLength(made);
}

test("a 401 while another tab's sign-out holds the writes discards them, before that tab goes", async () => {
  jest.useFakeTimers();
  const { app, attempts, signer, state } = await holdingForAnotherTab();
  try {
    state.signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await discardedFor(app, attempts);
    signer.close();
    await tick(200);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
  } finally {
    realClock();
    signer.close();
    app.teardown();
  }
});

test("a 401 while another tab's sign-out holds the writes discards them, after that tab goes", async () => {
  jest.useFakeTimers();
  const { app, attempts, signer, state } = await holdingForAnotherTab();
  try {
    const goneRead = Promise.withResolvers<SignedInUser>();
    state.parked = goneRead;
    signer.close();
    await waitFor(() => expect(state.parked).toBeUndefined());
    state.signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await act(async () => goneRead.resolve({ event_head: "0", kind: "user", login: "alice" }));
    await discardedFor(app, attempts);
  } finally {
    realClock();
    signer.close();
    app.teardown();
  }
});

test("a 401 just after a gone tab's hold was let go discards the writes it held", async () => {
  jest.useFakeTimers();
  const { app, attempts, signer, state } = await holdingForAnotherTab();
  try {
    signer.close();
    await waitFor(() =>
      expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument()
    );
    state.signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await discardedFor(app, attempts);
  } finally {
    realClock();
    signer.close();
    app.teardown();
  }
});

test("a sign-out begun while a gone tab's hold is being decided keeps the writes held", async () => {
  jest.useFakeTimers();
  const { app, attempts, signer } = await holdingForAnotherTab();
  const second = otherTab("tab-3");
  try {
    const held = attempts.length;
    signer.close();
    await waitFor(() =>
      expect(second.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    second.say({ signingOut: "alice" });

    await tick(SIGN_OUT_SETTLE_MS + 1_500);
    expect(attempts).toHaveLength(held);
    expect(
      screen.getByText("CORE-1 set to done — Waiting for a sign-out in another tab")
    ).toBeTruthy();

    second.say({ stillSignedIn: "alice" });
    await waitFor(() => expect(attempts.length).toBeGreaterThan(held));
    expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument();
  } finally {
    realClock();
    second.close();
    signer.close();
    app.teardown();
  }
});

test("a 401 with no other tab's sign-out holding the writes keeps them", async () => {
  jest.useFakeTimers();
  const { app, signer, state } = await holdingForAnotherTab();
  try {
    signer.say({ stillSignedIn: "alice" });
    await waitFor(() =>
      expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument()
    );
    state.signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const kept = await screen.findByRole("region", { name: "Kept changes" });
    expect(kept).toHaveTextContent("CORE-1 set to done");
    expect(keptWrites()).toHaveLength(1);
  } finally {
    realClock();
    signer.close();
    app.teardown();
  }
});

test("a tab holding writes for another tab's sign-out resumes them once its lease lapses", async () => {
  jest.useFakeTimers();
  const app = renderApp({
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const signer = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() =>
      expect(signer.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(attempts.length).toBeGreaterThan(0));

    signer.say({ signingOut: "alice" });
    const waiting = "CORE-1 set to done — Waiting for a sign-out in another tab";
    await onRealTurns(
      () => screen.queryByText(waiting) !== null,
      "alice's write to say it waits for the other tab's sign-out"
    );
    expect(screen.getByText(waiting)).toBeInTheDocument();
    const made = attempts.length;

    const STEP_MS = 100;
    const TURNS_PER_STEP = 20;
    let held = 0;
    let turns = 0;
    await onRealTurns(
      () => attempts.length > made,
      "alice's held writes to resume once the lease lapses",
      {
        each: () => {
          if (turns % TURNS_PER_STEP === 0) {
            act(() => jest.advanceTimersByTime(STEP_MS));
            held += STEP_MS;
          }
          turns += 1;
        },
        state: () => `the clock moved ${held} ms past the hold, in steps of ${STEP_MS} ms`,
      }
    );
    expect(attempts.length).toBeGreaterThan(made);
    expect(held).toBeGreaterThanOrEqual(SIGN_OUT_SETTLE_MS + 5_500);
    expect(held).toBeLessThanOrEqual(SIGN_OUT_SETTLE_MS + 6_500);
    expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument();
  } finally {
    realClock();
    signer.close();
    app.teardown();
  }
});
