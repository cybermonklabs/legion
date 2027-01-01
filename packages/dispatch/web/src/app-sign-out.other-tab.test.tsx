import { beforeAll, expect, jest, test } from "bun:test";
import { act, screen, waitFor } from "@testing-library/react";

import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { wholeText } from "./__tests__/whole-text";
import { ApiError } from "./api/client";
import { aliceWrite, otherTab, renderApp } from "./app-sign-out-fixture";
import { answerDraft, setAnswerDraft } from "./features/inbox/answer-drafts";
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

test("the writes held for a tab that went go on once whoami still names the person", async () => {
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
    realClock();
    signer.close();
    app.teardown();
  }
});

type SignedInUser = { event_head: string; kind: "user"; login: string };

const DISPATCHS_OWN = { code: "NO_IDENTITY", error: "unauthorized" };

async function holdingForAnotherTab() {
  const state: {
    parked?: { promise: Promise<SignedInUser>; resolve: (user: SignedInUser) => void };
    signedIn: boolean;
    unauthorized: { code?: string; error: string };
  } = { signedIn: true, unauthorized: DISPATCHS_OWN };
  const app = renderApp({
    whoAmI: async () => {
      const parked = state.parked;
      if (parked !== undefined) {
        state.parked = undefined;
        return parked.promise;
      }
      if (!state.signedIn) throw new ApiError(401, state.unauthorized);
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
    let asked: Promise<void> | undefined;
    act(() => {
      asked = app.queryClient.invalidateQueries({ queryKey: ["whoami"] });
    });
    await act(async () => goneRead.resolve({ event_head: "0", kind: "user", login: "alice" }));
    await act(async () => asked);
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

const words = "Alice's unsent answer";

for (const [when, letGo] of [
  ["as the tab signing out goes", false],
  ["just after a gone tab's hold was let go", true],
] as const) {
  const hiddenByAForeign401 = async () => {
    const holding = await holdingForAnotherTab();
    const { app, signer, state } = holding;
    act(() => setAnswerDraft("ask-1", words));
    if (letGo) {
      signer.close();
      await waitFor(() =>
        expect(screen.queryByText(/Waiting for a sign-out in another tab/)).not.toBeInTheDocument()
      );
    }
    state.signedIn = false;
    state.unauthorized = { error: "Unauthorized" };
    if (letGo) await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    else signer.close();
    await screen.findByRole("link", { name: "Sign in with Google" });
    return holding;
  };

  test(`a 401 that is not Dispatch's own, ${when}, hides the page and keeps the writes and the drafts`, async () => {
    jest.useFakeTimers();
    const { app, attempts, signer, state } = await hiddenByAForeign401();
    try {
      expect(screen.queryByText(wholeText("Signed in as alice"))).not.toBeInTheDocument();
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.label)
      ).toEqual(["CORE-1 set to done"]);
      expect(keptWrites()).toHaveLength(1);
      expect(answerDraft("ask-1")).toBe(words);
      const made = attempts.length;

      state.signedIn = true;
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByText(wholeText("Signed in as alice"));
      expect(answerDraft("ask-1")).toBe(words);
      await waitFor(() => expect(attempts.length).toBeGreaterThan(made));
      expect(keptWrites()).toHaveLength(1);
    } finally {
      realClock();
      signer.close();
      app.teardown();
    }
  });

  test(`Dispatch's own 401 after one that is not, ${when}, discards the writes and the drafts once`, async () => {
    jest.useFakeTimers();
    const { app, attempts, signer, state } = await hiddenByAForeign401();
    const signedOut: string[] = [];
    try {
      expect(keptWrites()).toHaveLength(1);
      writesOf(app.queryClient).onSignedOut((login) => signedOut.push(login));

      state.unauthorized = DISPATCHS_OWN;
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await discardedFor(app, attempts);
      expect(answerDraft("ask-1")).toBe("");
      expect(signedOut).toEqual(["alice"]);
    } finally {
      realClock();
      signer.close();
      app.teardown();
    }
  });
}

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
