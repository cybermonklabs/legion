/** @stack real the base web bundle must open every Inbox thread kind against the candidate server, including its live socket and authenticated reads. */
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import type { DatadogRum } from "@datadog/browser-rum-slim";
import {
  NO_ROUTE_MESSAGE_PREFIX,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import type { BrowserContext, Page, Request, Response } from "@playwright/test";
import {
  isThreadRegistryRead,
  type Json,
  type ReversePinStage,
  reversePinDifferences,
} from "./acceptance/inbox-thread-parity-compare";
import { pollAgentListEvery, setLiveSessions } from "./agents";
import { baseUrl, rotateLiveSockets } from "./api";
import { apiPinCookie, binaryB, pagePinCookie, processPinHeader } from "./harness-processes";
import { inboxPane, selectRow } from "./inbox-pane";
import {
  agentRootWindow,
  evictAgentRoot,
  PARITY_KINDS,
  seedThreadParity,
} from "./inbox-thread-parity-seed";
import {
  normalizedJson,
  openParityThread,
  recordReversePinStage,
  waitForRegistryTitle,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import { THREAD_SESSION } from "./inbox-threads";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import { expect, test } from "./test";
import { signIn } from "./users";

const BASE = "d74020d5b382d8832dd4d0c84ea2475bffa7722f";

test.setTimeout(180_000);
test.use({ trace: "off" });
for (const kind of PARITY_KINDS) {
  // SLOW(>=2s): the historical bundle loads in an isolated context, reads one real seeded thread and opens its live subscriptions against A.
  test(`the base client opens ${kind} against the candidate server`, async ({ browser }, info) => {
    test.skip(
      binaryB === undefined,
      "only the old-client command of e2e/acceptance/README.md runs this, with the frozen base build"
    );
    if (binaryB === undefined) return;
    const commit = (await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim();
    expect(
      commit.startsWith(BASE),
      "B must be the frozen parity base, not another historical client"
    ).toBe(true);
    const context = await browser.newContext();
    try {
      await context.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "b" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ]);
      await signIn(context, "alice");
      const seed = await seedThreadParity(context, baseUrl);
      const page = await context.newPage();
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      const failedReads: string[] = [];
      page.on("response", (response) => {
        if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400)
          failedReads.push(`${response.status()} ${new URL(response.url()).pathname}`);
      });
      await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
      await page.goto("/?assignee=everyone");
      const surface = await openParityThread(page, seed, seed.threads[kind]);
      expect(surface.turns.length).toBeGreaterThan(0);
      await expect(inboxPane(page)).not.toContainText(/Could not load|Something went wrong/);
      await expect
        .poll(async () => {
          const sockets = (await (
            await fetch(new URL("/_proxy/sockets", baseUrl))
          ).json()) as ProxiedSocket[];
          return sockets.some(
            (socket) => socket.upstream === "a" && socket.path.startsWith("/ws/live")
          );
        })
        .toBe(true);
      const requests = (await (
        await fetch(new URL("/_proxy/requests", baseUrl))
      ).json()) as ProxiedRequest[];
      const pages = requests.filter(
        (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
      );
      const api = requests.filter(
        (request) => request.path.startsWith("/api/") || request.path.startsWith("/auth")
      );
      expect(pages.length).toBeGreaterThan(0);
      expect(pages.every((request) => request.upstream === "b")).toBe(true);
      expect(api.length).toBeGreaterThan(0);
      expect(api.every((request) => request.upstream === "a")).toBe(true);
      expect(errors).toEqual([]);
      expect(failedReads).toEqual([]);
      await writeParity(info, [
        {
          key: `old-client/${kind}`,
          surface,
          evidence: { base: commit, api: "a", page: "b", errors, failedReads },
        },
      ]);
    } finally {
      await context.close();
    }
  });
}

async function apiPin(context: BrowserContext, upstream: "a" | "b"): Promise<void> {
  await context.addCookies([{ name: apiPinCookie, url: baseUrl, value: upstream }]);
}

async function proxied(): Promise<ProxiedRequest[]> {
  return (await fetch(new URL("/_proxy/requests", baseUrl))).json();
}

async function liveOn(upstream: "a" | "b"): Promise<boolean> {
  const sockets: ProxiedSocket[] = await (await fetch(new URL("/_proxy/sockets", baseUrl))).json();
  return sockets.some(
    (socket) => socket.open && socket.upstream === upstream && socket.path.startsWith("/ws/live")
  );
}

async function windowAnswer(
  response: Response,
  root: string
): Promise<NonNullable<ReversePinStage["answer"]>> {
  expect(response.status()).toBe(200);
  const rows: { message: { id: string } }[] = await response.json();
  expect(Array.isArray(rows)).toBe(true);
  const url = new URL(response.url());
  const path = `${url.pathname}${url.search}`;
  const forwarded = (await proxied()).filter(
    (request) => request.method === "GET" && request.path === path
  );
  expect(forwarded.at(-1)?.upstream).toBe("b");
  // More than one root proves this is the old window, not a server that supports `root`.
  expect(rows.length).toBeGreaterThan(1);
  return { path, upstream: "b", holdsRoot: rows.some((row) => row.message.id === root) };
}

async function watchCompletedOpens(page: Page): Promise<() => Promise<number>> {
  await page.addInitScript(() => {
    const state = { marks: 0 };
    Object.defineProperty(window, "__reversePinOpenMarks", {
      configurable: true,
      get: () => state.marks,
    });
    let api: DatadogRum | undefined;
    Object.defineProperty(window, "DD_RUM", {
      configurable: true,
      get: () => api,
      set: (value: DatadogRum) => {
        const addAction = value.addAction.bind(value);
        value.addAction = (name, context) => {
          if (
            name === "dispatch.inbox.open" &&
            context !== undefined &&
            "duration_ms" in context &&
            typeof context.duration_ms === "number"
          )
            state.marks += 1;
          addAction(name, context);
        };
        api = value;
      },
    });
  });
  return () =>
    page.evaluate(() => {
      if (!("__reversePinOpenMarks" in window)) return 0;
      const count = window.__reversePinOpenMarks;
      return typeof count === "number" ? count : 0;
    });
}

for (const change of ["withdrawal", "registry rename", "reply"] as const) {
  // SLOW(>=2s): a real root is marked read on A, the socket and API move to B, and the protected refresh is checked against B's window.
  test(`the candidate client handles the base server's window after ${change} of an evicted root`, async ({
    browser,
  }, info) => {
    test.skip(binaryB === undefined, "the frozen-base two-build command alone supplies B");
    if (binaryB === undefined) return;
    expect((await readFile(join(dirname(binaryB), "COMMIT"), "utf8")).trim()).toBe(BASE);
    expect(process.env.DISPATCH_E2E_RUM_FIXTURE, "the Job records completed-result marks").toBe(
      "1"
    );
    const context = await browser.newContext();
    const writer = await browser.newContext();
    const releaseRoot = Promise.withResolvers<void>();
    const releaseRegistry = Promise.withResolvers<void>();
    let upstream: "a" | "b" = "a";
    try {
      for (const client of [context, writer]) {
        await client.addCookies([
          { name: pagePinCookie, url: baseUrl, value: "a" },
          { name: apiPinCookie, url: baseUrl, value: "a" },
        ]);
        await signIn(client, "alice");
      }
      await pollAgentListEvery(context, 1_000);
      const seed = await seedThreadParity(context, baseUrl);
      const thread = seed.threads.agent;
      await evictAgentRoot();
      expect((await agentRootWindow(thread.id, "a")).position).toBeGreaterThanOrEqual(50);
      const page = await context.newPage();
      const openMarks = await watchCompletedOpens(page);
      let heldRoot = false;
      let hold = true;
      const messagePath = `/api/v1/agents/${THREAD_SESSION.session_id}/messages`;
      const isRootRead = (url: URL) =>
        url.pathname === messagePath && url.searchParams.get("root") === thread.id;
      // The first read by root is held until the API pin changes, as a request that reaches the
      // load balancer after a process change does. Its answer is still B's real answer.
      await page.route(isRootRead, async (route) => {
        if (hold) {
          hold = false;
          heldRoot = true;
          await releaseRoot.promise;
          await route.continue({
            headers: { ...route.request().headers(), [processPinHeader]: upstream },
          });
        } else await route.continue();
      });
      const marks: Json[] = [];
      const errors: string[] = [];
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("request", (request) => {
        if (
          upstream === "b" &&
          request.method() === "PUT" &&
          new URL(request.url()).pathname === `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`
        )
          marks.push(normalizedJson(request.postDataJSON(), seed.aliases));
      });
      await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
      const marked = page.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname ===
            `/api/v1/me/agents/${THREAD_SESSION.session_id}/state`
      );
      await page.goto("/?assignee=everyone");
      await openParityThread(page, seed, thread);
      await expect.poll(openMarks).toBeGreaterThan(0);
      await expect(inboxPane(page).locator("[data-inbox-agent-composer]")).toBeVisible();
      await inboxPane(page).locator("[data-inbox-thread-turn]").last().scrollIntoViewIfNeeded();
      const mark = await marked;
      expect(mark.ok()).toBe(true);
      expect([...mark.request().postDataJSON().read_replies].sort()).toEqual(
        thread.members.slice(6).sort()
      );
      await expect.poll(async () => (await agentRootWindow(thread.id, "a")).position).toBe(-1);
      // A read mark refreshes the Inbox rows, not the cached session window. An unrelated new
      // conversation makes that window read again without bringing this root back into it.
      const unrelated = await writer.request.post(
        `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
        {
          headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
          data: {
            body: "A newer unrelated conversation refreshes the session window.",
            delivery: "aside",
          },
        }
      );
      expect(unrelated.status()).toBe(201);
      await expect
        .poll(() => heldRoot, {
          timeout: 15_000,
          message:
            "the unrelated conversation refreshes the session window and starts the root read",
        })
        .toBe(true);
      const beforeMarks = await openMarks();
      const firstOld = page.waitForResponse((response) => isRootRead(new URL(response.url())));
      upstream = "b";
      await apiPin(context, "b");
      releaseRoot.resolve();
      const firstAnswer = await windowAnswer(await firstOld, thread.id);
      expect(firstAnswer.holdsRoot).toBe(false);
      await rotateLiveSockets({ process: "a" });
      await expect.poll(() => liveOn("b"), { timeout: 15_000 }).toBe(true);
      const entries: ReversePinStage[] = [];
      const agreements: [string, boolean][] = [];
      const record = async (key: string, target: "a" | "b", answer: ReversePinStage["answer"]) => {
        const result = await recordReversePinStage(
          key,
          page,
          context,
          thread,
          seed.aliases,
          target,
          answer
        );
        entries.push(result.entry);
        agreements.push([key, result.agreed]);
        return result.entry;
      };
      await record("base-pinned", "b", firstAnswer);
      const protectedReads: Json[] = [];
      const renamed = "Release bot during a two-build release";
      let answer: NonNullable<ReversePinStage["answer"]>;
      if (change === "withdrawal") {
        const refreshed = page.waitForResponse(
          (response) => response.request().method() === "GET" && isRootRead(new URL(response.url()))
        );
        const configured = await writer.request.post(
          `/api/v1/agents/${THREAD_SESSION.session_id}/stream/_test/publish?as=interrupt`,
          {
            headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
            data: { v: 1, outcome: "stopped", withdrawn: [thread.id] },
          }
        );
        expect(configured.ok()).toBe(true);
        const stopped = await writer.request.post(
          `/api/v2/agents/${THREAD_SESSION.session_id}/interrupts`,
          {
            headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
            data: { turn_id: "reverse-pin/withdrawal" },
          }
        );
        expect(stopped.status()).toBe(200);
        expect(await stopped.json()).toMatchObject({ outcome: "stopped", withdrawn: [thread.id] });
        answer = await windowAnswer(await refreshed, thread.id);
        expect(answer.holdsRoot).toBe(false);
        protectedReads.push({ kind: "withdrawal", path: answer.path, upstream: answer.upstream });
      } else if (change === "registry rename") {
        let heldRegistry: Request | undefined;
        await page.route(
          (url) =>
            url.pathname === "/api/v1/agents/states" &&
            isThreadRegistryRead(url, THREAD_SESSION.session_id),
          async (route) => {
            if (heldRegistry !== undefined) return route.continue();
            heldRegistry = route.request();
            await releaseRegistry.promise;
            await route.continue({
              headers: { ...route.request().headers(), [processPinHeader]: "b" },
            });
          }
        );
        const registry = page.waitForResponse((response) => response.request() === heldRegistry);
        await setLiveSessions([{ ...THREAD_SESSION, title: renamed }]);
        await expect
          .poll(() => heldRegistry !== undefined, {
            timeout: 15_000,
            message: "the candidate's scoped registry read must reach the hold",
          })
          .toBe(true);
        releaseRegistry.resolve();
        const refreshed = await registry;
        expect(refreshed.status()).toBe(404);
        const refusal = await refreshed.json();
        expect(refusal.code).toBe("NOT_FOUND");
        expect(refusal.error).toBe(`${NO_ROUTE_MESSAGE_PREFIX}GET /api/v1/agents/states`);
        const registryUrl = new URL(refreshed.url());
        const registryPath = `${registryUrl.pathname}${registryUrl.search}`;
        expect(
          (await proxied())
            .filter((request) => request.method === "GET" && request.path === registryPath)
            .at(-1)?.upstream
        ).toBe("b");
        protectedReads.push({
          kind: "registry",
          path: registryPath,
          upstream: "b",
          status: refreshed.status(),
          code: refusal.code,
        });
        await expect(
          inboxPane(page).getByRole("status").filter({ hasText: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
        ).toBeVisible();
        // B's missing states route says nothing of the conversation: its actual root answer
        // must still show whether this selected root is outside the old window.
        const probe = page.waitForResponse((response) => isRootRead(new URL(response.url())));
        await page.evaluate(async (path) => {
          const response = await fetch(path, { headers: { "Dispatch-Trees": "1" } });
          await response.arrayBuffer();
        }, `${messagePath}?root=${thread.id}`);
        answer = await windowAnswer(await probe, thread.id);
        expect(answer.holdsRoot).toBe(false);
      } else {
        const body = "A new reply during a two-build release.";
        const refreshed = page.waitForResponse(
          async (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === messagePath &&
            JSON.stringify(await response.json()).includes(body)
        );
        const replied = await writer.request.post(
          `/api/v1/agents/${THREAD_SESSION.session_id}/messages`,
          {
            headers: { Origin: new URL(baseUrl).origin, "Idempotency-Key": randomUUID() },
            data: { body, delivery: "aside", in_reply_to: thread.id },
          }
        );
        expect(replied.status()).toBe(201);
        const reply: { id: string } = await replied.json();
        seed.aliases[reply.id] = "reverse-pin/reply";
        answer = await windowAnswer(await refreshed, thread.id);
        expect(answer.holdsRoot).toBe(true);
        protectedReads.push({ kind: "reply", path: answer.path, upstream: answer.upstream });
      }
      const checked = await record(change, "b", answer);
      await expect(inboxPane(page).getByTestId("agent-session-ended")).toHaveCount(0);
      expect(await openMarks()).toBe(beforeMarks);
      expect(marks).toEqual([]);
      const control = structuredClone(checked);
      control.release = false;
      control.stage.drawn.turns = [];
      const emptyWindowControl = reversePinDifferences(
        control,
        seed.aliases[thread.id] ?? thread.id
      );
      expect(emptyWindowControl.length).toBeGreaterThan(0);
      const returnedRegistry =
        change === "registry rename"
          ? waitForRegistryTitle(page, THREAD_SESSION.session_id, renamed)
          : undefined;
      upstream = "a";
      await apiPin(context, "a");
      await rotateLiveSockets({ process: "a" });
      await expect.poll(() => liveOn("a"), { timeout: 15_000 }).toBe(true);
      await selectRow(page, seed.threads["issue-comment"].row);
      await openParityThread(page, seed, thread);
      if (returnedRegistry !== undefined) {
        await returnedRegistry;
        await expect(inboxPane(page).getByText(renamed, { exact: true }).first()).toBeVisible();
      }
      await record("candidate-return", "a", null);
      const pages = (await proxied()).filter(
        (request) => request.path.startsWith("/?") || request.path.startsWith("/assets/")
      );
      expect(pages.length).toBeGreaterThan(0);
      expect(pages.every((request) => request.upstream === "a")).toBe(true);
      await writeParity(info, [
        {
          key: `new-client-old-server/${change}`,
          evidence: {
            base: BASE,
            page: "a",
            protectedReads: normalizedJson(protectedReads, seed.aliases),
            stages: normalizedJson(entries, seed.aliases),
            marks,
            completedBefore: beforeMarks,
            emptyWindowControl,
          },
        },
      ]);
      expect(agreements.filter(([, agreed]) => !agreed).map(([key]) => key)).toEqual([]);
      expect(errors).toEqual([]);
    } finally {
      releaseRoot.resolve();
      releaseRegistry.resolve();
      await context.close();
      await writer.close();
    }
  });
}
