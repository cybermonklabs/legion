import { beforeAll, expect, test } from "bun:test";
import { useQuery } from "@tanstack/react-query";
import { act, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { signOutItem } from "./__tests__/account-menu";
import { onRealTurns } from "./__tests__/fake-clock";
import { afterFrameAndTasks } from "./__tests__/frames";
import { pressEachControlAtItsOwnPlace } from "./__tests__/press-places";
import { wholeText } from "./__tests__/whole-text";
import { whoAmIQuery } from "./api/queries";
import {
  assertDeleteWire,
  assertSingleDelete,
  confirmDelete,
  deleteBytes,
  deleteMode,
  deletePath,
  deleteSlot,
  earlierDeleteUncertain,
  expectBobOnFreshLoad,
  expectSavedDeleteVisible,
  identityAnswer,
  observeDeleteFetch,
  pendingDeleteRow,
  renderApp,
  seedRefusedDelete,
} from "./app-sign-out-fixture";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { writesOf } from "./features/writes/write-store";
import "./features/agent-view/AgentConversationPage";
import "./features/margin/Margin";

const signedInAsAlice = wholeText("Signed in as alice");

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test.each(["unknown then same", "signed out", "different login"] as const)(
  "a local sign-out with %s identity only lets a verified Alice Delete send",
  async (result) => {
    const user = userEvent.setup();
    const alice = seedRefusedDelete("alice");
    const bob = seedRefusedDelete("bob");
    const id = "local-notes";
    const lateText = `${deletePath("already-checking-notes")}/text`;
    const late = Promise.withResolvers<Response>();
    const logout = Promise.withResolvers<Response>();
    const check = Promise.withResolvers<Response>();
    let who: () => Response | Promise<Response> = () => identityAnswer("alice");
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return who();
      if (method === "POST" && path === "/auth/logout") return logout.promise;
      if (method === "GET" && path === lateText) return late.promise;
      if (path === `${deletePath(id)}/text`) return deleteMode();
      if (method === "DELETE") return new Response(null, { status: 204 });
    });
    const app = renderApp();
    try {
      try {
        await screen.findByText(signedInAsAlice);
        await expectSavedDeleteVisible(app.queryClient, alice);
        expect(screen.queryByText(new RegExp(bob.label))).not.toBeInTheDocument();
        expect(deleteBytes(bob.key)).toBe(bob.raw);
        const checking =
          result === "signed out"
            ? confirmDelete(
                app.queryClient,
                "already-checking-notes",
                "Delete notes already checking"
              )
            : undefined;
        const priorTraffic = checking === undefined ? [] : [`GET ${lateText}`];
        await waitFor(() =>
          expect(http.documentTraffic().map(({ method, path }) => `${method} ${path}`)).toEqual(
            priorTraffic
          )
        );

        await user.click(await signOutItem(user));
        await waitFor(() =>
          expect(http.requests.filter(({ path }) => path === "/auth/logout")).toHaveLength(1)
        );
        const queued = confirmDelete(app.queryClient, id, "Delete local notes");
        const initial = queued.raw();
        expect(JSON.parse(initial ?? "null")).toMatchObject({ phase: "N", turn: 1 });
        expect(pendingDeleteRow(queued.id)).toHaveTextContent(/waiting.*sign-in verification/i);
        const beforeHold = http.documentTraffic();
        expect(beforeHold.map(({ method, path }) => `${method} ${path}`)).toEqual(priorTraffic);

        who = () => check.promise.then((answer) => answer.clone());
        const checks = http.requests.filter(({ path }) => path === "/auth/whoami").length;
        await act(async () => {
          logout.resolve(
            result === "signed out"
              ? Response.json({ ok: true })
              : Response.json({ error: "Sign-out refused." }, { status: 403 })
          );
        });
        await waitFor(() =>
          expect(
            http.requests.filter(({ path }) => path === "/auth/whoami").length
          ).toBeGreaterThan(checks)
        );
        await act(async () => {
          check.resolve(
            identityAnswer(
              result === "signed out" ? null : result === "different login" ? "bob" : undefined
            )
          );
        });
        await afterFrameAndTasks();

        if (result === "unknown then same") {
          expect(queued.raw()).toBe(initial);
          expect(pendingDeleteRow(queued.id)).toHaveTextContent(/waiting.*sign-in verification/i);
          expect(http.documentTraffic()).toEqual([]);
          who = () => identityAnswer("alice");
          await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
          await onRealTurns(() => http.deletes().length > 0, "a verified local Delete at fetch");
          await act(async () => queued.settled);
          assertSingleDelete(http.documentTraffic(), queued.key, id);
          expect(queued.raw()).toBeNull();
          expect(deleteBytes(alice.key)).toBe(alice.raw);
        } else {
          if (result === "signed out") {
            await screen.findByRole("link", { name: "Sign in with Google" });
            if (checking === undefined) throw new Error("No older comparison to answer late.");
            expect(checking.raw()).toBeNull();
            await act(async () => {
              late.resolve(deleteMode());
            });
            await afterFrameAndTasks();
            expect(checking.raw()).toBeNull();
            expect(pendingDeleteRow(checking.id)).not.toBeInTheDocument();
          }
          await waitFor(() => expect(queued.raw()).toBeNull());
          expect(deleteBytes(alice.key)).toBeNull();
          expect(pendingDeleteRow(queued.id)).not.toBeInTheDocument();
          expect(http.documentTraffic()).toEqual(beforeHold);
        }
        expect(deleteBytes(bob.key)).toBe(bob.raw);
      } finally {
        app.teardown();
      }
      const beforeBob = http.documentTraffic();
      who = () => identityAnswer("bob");
      await expectBobOnFreshLoad(bob);
      expect(http.documentTraffic()).toEqual(beforeBob);
    } finally {
      logout.resolve(Response.json({ ok: true }));
      check.resolve(identityAnswer("alice"));
      late.resolve(deleteMode());
      http.restore();
    }
  }
);

test("a second whoami observer cannot leave the former login's Delete saved", async () => {
  const alice = seedRefusedDelete("alice");
  const bob = seedRefusedDelete("bob");
  let login: "alice" | "bob" = "alice";
  const http = observeDeleteFetch(({ path, method }) => {
    if (path === "/auth/whoami") return identityAnswer(login);
    if (method === "DELETE") return new Response(null, { status: 204 });
  });
  const app = renderApp();
  try {
    await screen.findByText(signedInAsAlice);
    await expectSavedDeleteVisible(app.queryClient, alice);
    const other = renderHook(() =>
      useQuery({ ...whoAmIQuery(), staleTime: Infinity }, app.queryClient)
    );
    try {
      expect(other.result.current.data?.login).toBe("alice");
      login = "bob";
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByText(wholeText("Signed in as bob"));
      expect(other.result.current.data?.login).toBe("bob");
      await expectSavedDeleteVisible(app.queryClient, bob);
      expect(screen.queryByText(new RegExp(alice.label))).not.toBeInTheDocument();
      expect(http.documentTraffic()).toEqual([]);
      expect(deleteBytes(alice.key)).toBeNull();
    } finally {
      other.unmount();
    }
  } finally {
    app.teardown();
    http.restore();
  }
});

test.each([
  ["GET", false, "R", 0],
  ["GET", true, "U", 1],
  ["DELETE", false, "R", 1],
  ["DELETE", true, "U", 2],
] as const)(
  "a %s 401 (earlier possible send: %s) saves %s before refresh and does not restart after sign-in",
  async (failedMethod, earlier, phase, deleteCount) => {
    const id = "expired-session-notes";
    const text = `${deletePath(id)}/text`;
    const refresh = Promise.withResolvers<Response>();
    const unauthorized = Promise.withResolvers<Response>();
    const unauthorizedStarted = Promise.withResolvers<void>();
    const refuse = () => {
      unauthorizedStarted.resolve();
      return unauthorized.promise;
    };
    let who: () => Response | Promise<Response> = () => identityAnswer("alice");
    let seedEarlier = earlier;
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return who();
      if (method === "GET" && path === text) {
        return !seedEarlier && failedMethod === "GET" ? refuse() : deleteMode();
      }
      if (method === "DELETE") {
        return seedEarlier ? earlierDeleteUncertain() : refuse();
      }
    });
    const app = renderApp();
    try {
      await screen.findByText(signedInAsAlice);
      const pressed = confirmDelete(app.queryClient, id, "Delete expired-session notes");
      const writes = writesOf(app.queryClient);
      if (earlier) {
        await act(async () => {
          await pressed.settled.catch(() => {});
        });
        expect(JSON.parse(pressed.raw() ?? "null")).toMatchObject({
          phase: "U",
          turn: 1,
          priorPossible: true,
          outcome: { kind: "unknown" },
        });
        assertSingleDelete(http.documentTraffic(), pressed.key, id);
        act(() => writes.unclaim(pressed.id));
        seedEarlier = false;
        const row = pendingDeleteRow(pressed.id);
        if (row === null) throw new Error("No earlier Delete notice to Retry.");
        await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
      }
      await act(async () => {
        await unauthorizedStarted.promise;
      });
      if (earlier && failedMethod === "GET") {
        const before = http.requests.length;
        await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
        expect(http.requests.slice(before).map(({ path }) => path)).toContain("/auth/whoami");
      }
      const first = http.requests.length;
      who = () => refresh.promise.then((answer) => answer.clone());
      await act(async () => {
        unauthorized.resolve(identityAnswer(null));
      });
      const checks = () => http.requests.slice(first).filter(({ path }) => path === "/auth/whoami");
      await waitFor(() => expect(checks().length).toBeGreaterThan(0));
      const check = checks()[0];
      const ended = check?.saved.get(deleteSlot(pressed.key));
      if (typeof ended !== "string") throw new Error("The 401 ended without a saved Delete.");
      expect(checks().map(({ saved }) => saved.get(deleteSlot(pressed.key)))).toEqual(
        checks().map(() => ended)
      );
      const turn = earlier ? 2 : 1;
      expect(JSON.parse(ended)).toMatchObject({
        phase,
        login: "alice",
        id,
        turn,
        wireRevision: deleteCount,
        attempts: failedMethod === "DELETE" ? 1 : 0,
        priorPossible: earlier,
        outcome: { kind: "api", status: 401, code: "NO_IDENTITY" },
      });
      expect(pressed.raw()).toBe(ended);
      const traffic = http.documentTraffic();
      const expected = [`GET ${text}`];
      if (earlier) expected.push(`DELETE ${deletePath(id)}`, `GET ${text}`);
      if (failedMethod === "DELETE") expected.push(`DELETE ${deletePath(id)}`);
      expect(traffic.map(({ method, path }) => `${method} ${path}`)).toEqual(expected);
      for (const request of traffic) {
        if (request.method === "GET") expect(request.cache).toBe("no-store");
      }
      expect(http.deletes()).toHaveLength(deleteCount);
      for (const [index, attempt] of http.deletes().entries()) {
        assertDeleteWire(attempt, pressed.key, id, index === 0 ? 1 : 2);
      }

      act(() => writes.unclaim(pressed.id));
      await act(async () => {
        refresh.resolve(identityAnswer(null));
      });
      await screen.findByRole("link", { name: "Sign in with Google" });
      expect(pressed.raw()).toBe(ended);
      who = () => identityAnswer("alice");
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByText(signedInAsAlice);
      await waitFor(() => expect(pendingDeleteRow(pressed.id)).toHaveTextContent("Sign in again."));
      await afterFrameAndTasks();
      expect(pressed.raw()).toBe(ended);
      expect(http.documentTraffic()).toEqual(traffic);
    } finally {
      app.teardown();
      unauthorized.resolve(identityAnswer(null));
      refresh.resolve(identityAnswer("alice"));
      http.restore();
    }
  }
);
