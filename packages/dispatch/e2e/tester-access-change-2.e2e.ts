/** @stack real a project is shared and an issue changes in the server; the case cuts the live socket, holds the next read and lets it fail or be refused. */
import type { WebSocketRoute } from "@playwright/test";

import {
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createMessage,
  createProject,
  patchIssue,
  putProjectAccessPerson,
  putStep,
} from "./api";
import { closeDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { putPlan } from "./issue-page-m";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { navigateInApp } from "./sends";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

type Answer = "answers" | 403 | 503;

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 50)}`;
  });

const alertsOf = async (page: Page) =>
  (await page.getByRole("alert").allInnerTexts()).map((line) =>
    line.replaceAll("\n", " ").slice(0, 120)
  );

const words = async (page: Page) =>
  (await page.locator("main").first().innerText()).replaceAll("\n", " | ").slice(0, 220);

async function server(page: Page) {
  const state = {
    answer: "answers" as Answer,
    failing: /^$/u,
    feed: [] as unknown[],
    hold: undefined as Promise<void> | undefined,
    incomplete: false,
    met: [] as string[],
    socket: true,
  };
  const sockets = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    if (!state.socket) {
      void route.close({ code: 1011 });
      return;
    }
    sockets.add(route);
    const upstream = route.connectToServer();
    route.onMessage((message) => upstream.send(message));
    upstream.onMessage((message) => {
      const text = String(message);
      if (text.includes('"events_start"')) {
        const frame = JSON.parse(text) as { replay_complete?: boolean };
        if (state.incomplete) frame.replay_complete = false;
        state.feed.push(frame.replay_complete);
        route.send(JSON.stringify(frame));
        return;
      }
      const change = /"(project\.access_changed|access_group\.changed)"/u.exec(text);
      if (change !== null) state.feed.push(change[1]);
      route.send(message);
    });
    upstream.onClose(
      (code, reason) =>
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        })
    );
  });
  await page.route("**/api/**", async (route) => {
    const { pathname, search } = new URL(route.request().url());
    if (
      route.request().method() !== "GET" ||
      !(state.failing.test(pathname) || state.failing.test(`${pathname}${search}`))
    )
      return route.fallback();
    const { answer, hold } = state;
    state.met.push(`${answer} ${pathname.split("/").slice(-2).join("/")}`);
    await hold;
    if (answer === "answers") return route.fallback();
    if (answer === 403)
      return route.fulfill({
        json: { code: "FORBIDDEN", error: "You cannot read this" },
        status: 403,
      });
    return route.fulfill({
      json: { code: "UNAVAILABLE", error: "Dispatch is starting" },
      status: 503,
    });
  });
  return {
    cut: async () => {
      for (const route of sockets) await route.close({ code: 1012 });
      sockets.clear();
    },
    state,
  };
}

const HANDOFF = "The handoff of the work.";
const TITLE = "The work that is finished";

async function seed() {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const issue = await createIssue({ project: "CORE", title: TITLE });
  await patchIssue(issue.key, { priority: 1 });
  await createHandoff(issue.key, "plan", { summary: HANDOFF });
  await putPlan(issue.key, [{ id: "t2", needs: [], steps: ["implementer"] }]);
  const day = new Date(Date.now() - 86_400_000).toISOString().slice(0, 10);
  await putStep(issue.key, crypto.randomUUID(), {
    agent: "legion-core-worker",
    ended_at: `${day}T10:00:00Z`,
    generation: 1,
    kind: "step",
    result: "passed",
    role: "implementer",
    started_at: `${day}T09:00:00Z`,
    step: 1,
    task: "t2",
    type: "implementation",
  });
  await patchIssue(issue.key, { status: "done" });
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key in ('CORE', 'OTHER')"
  );
  return issue.key;
}

const HISTORY = '[data-testid="issue-history"]';

async function open(browser: Browser, path: string) {
  const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  await withIssuePage(alice, "alice");
  const page = await alice.newPage();
  const link = await server(page);
  await page.goto(path);
  await expect
    .poll(() => link.state.feed.filter((each) => typeof each === "boolean").length, {
      message: "STEP the live feed runs",
      timeout: 20_000,
    })
    .toBeGreaterThan(0);
  return { alice, link, page };
}

const PARTS = {
  "the Done tab": {
    drawn: (page: Page) => [
      page.getByRole("link", { name: /^CORE-\d+ The work that is finished/u }),
    ],
    fails: /\/api\/v2\/issues\?.*include=plan_facts/u,
    path: () => "/projects/CORE/issues?view=done",
  },
  "the history": {
    drawn: (page: Page) => [
      page.locator(`${HISTORY} [data-event-seq]`),
      page.locator(`${HISTORY} [data-handoff-line]`),
      page.locator(`${HISTORY} [data-step-run]`),
    ],
    fails: /\/issues\/[^/]+\/(events|handoffs|steps)$/u,
    path: (key: string) => `/issues/${key}/activity`,
  },
} as const;

for (const [what, part] of Object.entries(PARTS))
  for (const changed of ["OTHER", "CORE"] as const)
    for (const answer of [503, 403, "answers"] as const) {
      // SLOW(>=2s): a page load, a change of access in the server, and a read that fails with its tries.
      test(`own access change 2: ${what} ${answer === 403 ? "goes when its next read is refused" : "stays drawn"} after a change of access to the project ${changed} whose next read ${answer === "answers" ? "answers late" : `answers ${answer}`}`, async ({
        browser,
      }) => {
        test.setTimeout(150_000);
        const key = await seed();
        const { alice, link, page } = await open(browser, part.path(key));
        try {
          const rows = part.drawn(page);
          for (const each of rows)
            await expect(each.first(), `STEP ${what} is drawn`).toBeVisible({ timeout: 30_000 });
          await page.waitForTimeout(2500);
          const control = page
            .locator(
              what === "the Done tab"
                ? "main table a:visible"
                : `${HISTORY} button:visible, ${HISTORY} a:visible`
            )
            .first();
          await control.focus();
          const before = await at(page);
          const state = async () => {
            const gone: number[] = [];
            for (const [index, each] of rows.entries())
              if ((await each.count()) === 0) gone.push(index);
            return `${gone.length === 0 ? "drawn" : `GONE ${gone.join(",")}`} focus ${await at(page)} alerts ${JSON.stringify(await alertsOf(page))}`;
          };
          const go = Promise.withResolvers<void>();
          link.state.failing = part.fails;
          link.state.answer = answer;
          link.state.hold = go.promise;
          link.state.met.length = 0;
          link.state.feed.length = 0;
          await putProjectAccessPerson(changed, "mallory@example.com", { login: "alice" });
          await expect
            .poll(() => link.state.feed.filter((each) => typeof each === "string").length, {
              message: "STEP the page got the change of access",
              timeout: 20_000,
            })
            .toBeGreaterThan(0);
          const seen: string[] = [];
          const watch = async (ms: number) => {
            const until = Date.now() + ms;
            while (Date.now() < until) {
              const now = await state();
              if (seen.at(-1) !== now) seen.push(now);
              await page.waitForTimeout(100);
            }
          };
          await watch(2500);
          const held = link.state.met.length;
          go.resolve();
          link.state.hold = undefined;
          await watch(answer === 503 ? 14_000 : 5000);
          const failed = seen.at(-1);
          const failedWords = await words(page);
          link.state.failing = /^$/u;
          const retry = page.getByRole("button", { name: /^Retry/u });
          for (
            let press = 0;
            answer === 503 && press < 6 && (await retry.count()) > 0;
            press += 1
          ) {
            await expect(retry.first()).toBeEnabled();
            await retry.first().focus();
            await page.keyboard.press("Enter");
            await page.waitForTimeout(1500);
          }
          await page.waitForTimeout(4000);
          const end = await state();
          console.log(
            `ACCESS-CHANGE ${what}/${changed}/${answer}: feed ${JSON.stringify(link.state.feed)} | from ${before} | held reads ${held}, reads ${JSON.stringify(link.state.met)} | ${seen.join(" > ")} | the page then ${failedWords} | end ${end}`
          );
          expect(link.state.met.length, "STEP the page asks again").toBeGreaterThan(0);
          if (answer === 403) {
            expect(failed, "a refused part goes").toContain("GONE");
            return;
          }
          expect
            .soft(
              seen.filter((each) => each.startsWith("GONE")),
              "what is drawn stays"
            )
            .toEqual([]);
          expect
            .soft(
              seen.filter((each) => each.includes("focus BODY")),
              "the focus stays"
            )
            .toEqual([]);
          if (answer === 503)
            expect
              .soft(failed, "a line says that it may be old")
              .toMatch(/Could(n't| not) refresh/u);
          expect(end, "it is whole again").toMatch(/^drawn focus (?!BODY).* alerts \[\]$/u);
        } finally {
          await alice.close();
        }
      });
    }

// SLOW(>=2s): the live feed is away for some seconds while the issue changes.
for (const answer of ["answers", 503] as const)
  test(`own closed history 2: opened again after a gap that Dispatch cannot fill, its next read ${answer === "answers" ? "answers: the entry made meanwhile is there" : "answers 503: the old rows stand under a line that says so"}`, async ({
    browser,
  }) => {
    test.setTimeout(150_000);
    const key = await seed();
    const { alice, link, page } = await open(browser, `/issues/${key}/activity`);
    try {
      const rows = page.locator(`${HISTORY} [data-event-seq]`);
      const last = async () => {
        const seqs = await rows.evaluateAll((all) =>
          all.map((each) => Number(each.getAttribute("data-event-seq")))
        );
        return seqs.length === 0 ? 0 : Math.max(...seqs);
      };
      await expect(rows.first(), "STEP the history is drawn").toBeVisible({ timeout: 30_000 });
      await page.waitForTimeout(2500);
      const before = await last();
      await navigateInApp(page, `/issues/${key}/conversation`);
      await closeDetails(page);
      await page.waitForTimeout(500);
      await expect(rows, "STEP the history is closed").toHaveCount(0);
      await page.waitForTimeout(1000);
      link.state.failing = /\/issues\/[^/]+\/events$/u;
      link.state.answer = "answers";
      link.state.incomplete = true;
      link.state.socket = false;
      link.state.feed.length = 0;
      link.state.met.length = 0;
      await link.cut();
      await patchIssue(key, { status: "todo" });
      await patchIssue(key, { title: `${TITLE} by a second name` });
      await page.waitForTimeout(3000);
      link.state.socket = true;
      await expect
        .poll(() => link.state.feed.includes(false), {
          message: "STEP the feed came back and cannot say what was missed",
          timeout: 30_000,
        })
        .toBe(true);
      await page.waitForTimeout(3000);
      const closedReads = link.state.met.length;
      link.state.answer = answer;
      await navigateInApp(page, `/issues/${key}/activity`);
      const seen: string[] = [];
      const until = Date.now() + (answer === 503 ? 15_000 : 6000);
      while (Date.now() < until) {
        const now = `last ${await last()} alerts ${JSON.stringify(await alertsOf(page))}`;
        if (seen.at(-1) !== now) seen.push(now);
        await page.waitForTimeout(100);
      }
      console.log(
        `CLOSED-HISTORY ${answer}: last before ${before} | reads while closed ${closedReads}, then ${JSON.stringify(link.state.met.slice(closedReads))} | ${seen.join(" > ")} | the page then ${(await page.locator(HISTORY).innerText()).replaceAll("\n", " | ").slice(0, 260)}`
      );
      const end = seen.at(-1) ?? "";
      if (answer === "answers") {
        expect(await last(), "the entry made meanwhile is drawn").toBeGreaterThan(before);
        return;
      }
      expect(end, "old rows stand under a line that says so").toMatch(
        /^last [1-9]\d* alerts .*Could.{1,4} refresh the activity/u
      );
    } finally {
      await alice.close();
    }
  });

for (const fails of ["its own read", "the read of the issue too"] as const)
  for (const ends of ["answers", 503, 403] as const) {
    // SLOW(>=2s): a read that fails with its tries, twice.
    test(`own old history: after a gap ${fails} gets no answer, one line says that it may be old, and Retry whose read ${ends === "answers" ? "answers" : `answers ${ends}`} keeps the focus`, async ({
      browser,
    }) => {
      test.setTimeout(150_000);
      const key = await seed();
      const { alice, link, page } = await open(browser, `/issues/${key}/activity`);
      try {
        const rows = page.locator(`${HISTORY} [data-event-seq]`);
        await expect(rows.first(), "STEP the history is drawn").toBeVisible({ timeout: 30_000 });
        await page.waitForTimeout(2500);
        const before = await rows.count();
        link.state.incomplete = true;
        link.state.answer = 503;
        link.state.failing =
          fails === "its own read" ? /\/issues\/[^/]+\/events$/u : /\/issues\/[^/]+(\/events)?$/u;
        link.state.met.length = 0;
        link.state.feed.length = 0;
        await link.cut();
        await expect
          .poll(() => link.state.feed.includes(false), {
            message: "STEP the feed came back and cannot say what was missed",
            timeout: 30_000,
          })
          .toBe(true);
        const line = page.getByRole("alert").filter({ hasText: /Could.{1,4} refresh/ });
        const until = Date.now() + 16_000;
        const seen: string[] = [];
        while (Date.now() < until) {
          const now = `rows ${await rows.count()} alerts ${JSON.stringify(await alertsOf(page))}`;
          if (seen.at(-1) !== now) seen.push(now);
          await page.waitForTimeout(150);
        }
        const retry = page.getByRole("button", { name: /^Retry/u });
        const there = (await retry.count()) > 0;
        console.log(
          `OLD-HISTORY ${fails}/${ends}: rows before ${before} | reads ${JSON.stringify(link.state.met)} | ${seen.join(" > ")} | Retry ${there}`
        );
        expect
          .soft(
            seen.filter((each) => !each.startsWith(`rows ${before} `)),
            "the rows stay"
          )
          .toEqual([]);
        await expect(line, "one line says that it may be old").toHaveCount(1);
        await expect(page.getByRole("alert"), "and no other").toHaveCount(1);
        await expect(retry, "with one Retry").toHaveCount(1);
        const go = Promise.withResolvers<void>();
        link.state.hold = go.promise;
        link.state.answer = ends;
        link.state.met.length = 0;
        await retry.focus();
        await page.keyboard.press("Enter");
        await expect
          .poll(() => link.state.met.length, { message: "STEP Retry reads" })
          .toBeGreaterThan(0);
        await page.waitForTimeout(500);
        const during = await page.evaluate(() => {
          const own = document.activeElement;
          return `${own?.getAttribute("aria-disabled")} "${own?.textContent?.trim().slice(0, 30)}" name "${own?.getAttribute("aria-label")}"`;
        });
        const sent = link.state.met.length;
        await page.keyboard.press("Enter");
        await page.waitForTimeout(300);
        const twice = link.state.met.length - sent;
        go.resolve();
        link.state.hold = undefined;
        await page.waitForTimeout(ends === 503 ? 12_000 : 5000);
        const end = `rows ${await rows.count()} focus ${await at(page)} alerts ${JSON.stringify(await alertsOf(page))}`;
        console.log(
          `OLD-HISTORY-RETRY ${fails}/${ends}: read ${JSON.stringify(link.state.met)} | during ${during} | second press ${twice} | end ${end}`
        );
        expect.soft(during, "Retry is held and says so").toMatch(/^true "Retrying/u);
        expect.soft(twice, "a second press reads nothing").toBe(0);
        expect(end, "the focus is never on the body").not.toContain("focus BODY");
        if (ends === "answers")
          expect(end).toMatch(new RegExp(`^rows ${before} .* alerts \\[\\]$`, "u"));
        if (ends === 503)
          expect(end).toMatch(new RegExp(`^rows ${before} focus BUTTON Retry.*refresh`, "u"));
        if (ends === 403) expect(end, "a refused history goes").toMatch(/^rows 0 /u);
      } finally {
        await alice.close();
      }
    });
  }

const LISTS = {
  comments: {
    make: (key: string, text: string) => createComment(key, { body: text }),
    path: "/comments",
  },
  messages: {
    make: (key: string, text: string) => createMessage(key, { body: text }),
    path: "/messages",
  },
  questions: {
    make: (key: string, text: string) =>
      createAsk(key, { options: [{ label: "Yes" }, { label: "No" }], question: text }),
    path: "/asks",
  },
} as const;

// SLOW(>=2s): a read that fails with its tries before Retry shows.
for (const [what, list] of Object.entries(LISTS))
  test(`own named Retry: Retry of the ${what} says by its name that it is busy while it reads`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    await createProject({ key: "CORE", name: "Core" });
    const { key } = await createIssue({ project: "CORE", title: "A conversation of lists" });
    await list.make(key, `Old words of the ${what}`);
    const state = { fails: false, hold: undefined as Promise<void> | undefined, reads: 0 };
    await page.route(
      (url) =>
        url.pathname.endsWith(`/issues/${key}${list.path}`) &&
        (what !== "questions" || url.searchParams.get("thread") === "1"),
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        state.reads += 1;
        const { fails, hold } = state;
        await hold;
        return fails
          ? route.fulfill({ json: { code: "UNAVAILABLE", error: "down" }, status: 503 })
          : route.fallback();
      }
    );
    await page.goto(`/issues/${key}/conversation`);
    await expect.poll(() => state.reads).toBeGreaterThan(0);
    await page.waitForTimeout(1500);
    state.fails = true;
    await list.make(key, `New words of the ${what}`);
    const retry = page.getByRole("button", { exact: true, name: `Retry loading the ${what}` });
    await expect(retry).toBeVisible({ timeout: 45_000 });
    const go = Promise.withResolvers<void>();
    state.hold = go.promise;
    state.fails = false;
    const before = state.reads;
    await retry.focus();
    await page.keyboard.press("Enter");
    await expect.poll(() => state.reads).toBeGreaterThan(before);
    await page.waitForTimeout(400);
    const spoken = await page.locator(":focus").ariaSnapshot();
    const busy = await page.getByRole("button", { name: /Retrying/u }).count();
    go.resolve();
    await expect(page.getByRole("button", { name: `Could not refresh the ${what}` })).toHaveCount(
      0
    );
    await expect(retry).toHaveCount(0, { timeout: 45_000 });
    await page.waitForTimeout(3000);
    const others = (await page.getByRole("alert").allInnerTexts()).map((line) =>
      line.replaceAll("\n", " ")
    );
    console.log(`NAMED-RETRY ${what} others: ${JSON.stringify(others)}`);
    console.log(
      `NAMED-RETRY ${what}: while it reads ${spoken.replaceAll("\n", " ")} | buttons named Retrying ${busy} | end ${await at(page)}`
    );
    expect(busy, "its name says that it is busy").toBe(1);
    expect(spoken, "and it is the control with the focus").toMatch(/Retrying/u);
    expect(await at(page), "the focus at the end").not.toBe("BODY");
  });
