import { beforeAll, expect, jest, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { wholeText } from "./__tests__/whole-text";
import { ApiError } from "./api/client";
import { DispatchQueryClient } from "./api/query-client";
import { limitBackgroundReads, readContext, waitForStart } from "./api/read-purpose";
import { aliceWrite, otherTab, renderApp } from "./app-sign-out-fixture";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { SIGN_OUT_SETTLE_MS } from "./features/shell/sign-in-channel";
import { writesOf } from "./features/writes/write-store";
import { preloadRoute, routeAt } from "./route-loaders";
import "./features/margin/Margin";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await preloadRoute(routeAt("/"));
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
