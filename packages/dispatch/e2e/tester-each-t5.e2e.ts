/** @stack real the review corpus is seeded in the server; the case cuts the live socket and gives one read of a page an error while every other read answers. */
import type { BrowserContext, WebSocketRoute } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { withIssuePage } from "./issue-page-option";
import { layoutRoutes } from "./layout-routes";
import { type LayoutSeed, seedLayoutStress } from "./layout-seed";
import { isLiveSocketUrl } from "./live-socket-watch";
import { reviewedRoutes } from "./review-routes";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

interface Opened {
  readonly find?: { readonly from: (seed: LayoutSeed) => string; readonly link: string };
  readonly name: string;
  readonly outline?: true;
  readonly path?: (seed: LayoutSeed) => string;
  readonly prepare?: ((context: BrowserContext) => Promise<void>) | undefined;
  readonly ready?: ((page: Page) => readonly Locator[]) | undefined;
}

function known(name: string): Opened {
  const route =
    reviewedRoutes.find((each) => each.name === name) ??
    layoutRoutes.find((each) => each.name === name);
  if (route === undefined) return { name };
  return {
    name,
    path: route.path,
    prepare: "prepare" in route ? route.prepare : undefined,
    ready: (page) => route.ready(page).slice(0, name === "issue-spec" ? 3 : undefined),
  };
}

const tab = (name: string, rest: string): Opened => ({
  name,
  path: (seed) => `/issues/${seed.issue}/${rest}`,
});
const outline = (name: string, rest: string): Opened => ({
  name,
  outline: true,
  path: (seed) => `/issues/${seed.issue}/${rest}`,
});

const PARTS: Record<string, readonly Opened[]> = {
  "the Inbox, agents and machines": [
    known("inbox"),
    known("done"),
    known("agents"),
    known("agent-workspace"),
    known("broadcasts"),
    known("broadcast"),
    known("machine"),
    known("agent-live"),
    known("agent-artifact"),
  ],
  "the tabs of an issue": [
    known("issue-dashboard"),
    known("issue-conversation"),
    known("issue-children"),
    known("issue-artifacts"),
    known("issue-artifact"),
    known("issue-activity"),
    tab("issue-collaborators", "collaborators"),
  ],
  "the views of an issue": [
    known("issue-spec"),
    known("issue-plan"),
    known("issue-verification"),
    known("issue-decisions"),
    tab("issue-threads", "threads?threads=1&section=all"),
    tab("issue-threads-agents", "threads?threads=1&section=agents"),
    {
      find: {
        from: (seed) => `/issues/${seed.issue}/threads?threads=1&section=all`,
        link: '[data-inbox-row] a[href*="/threads/"]',
      },
      name: "issue-thread-open",
    },
  ],
  "the views of an issue as a tree": [
    tab("tree-conversation", "conversation?conversation=tree"),
    tab("tree-spec", "spec?conversation=tree"),
    tab("tree-plan", "plan?conversation=tree"),
    tab("tree-verification", "verification?conversation=tree"),
    tab("tree-decisions", "decisions?conversation=tree"),
  ],
  "the new issue page": [
    outline("outline-conversation", "conversation"),
    outline("outline-spec", "spec"),
    outline("outline-plan", "plan"),
    outline("outline-verification", "verification"),
    outline("outline-decisions", "decisions"),
    outline("outline-threads", "threads"),
    outline("outline-dashboard", "dashboard"),
    outline("outline-activity", "activity"),
    outline("outline-children", "children"),
  ],
  "priorities, people and settings": [
    known("priorities"),
    known("priorities-in-flight"),
    known("priorities-backlog"),
    known("priority"),
    known("person"),
    known("settings"),
    known("credentials-machine"),
  ],
  "the pages of a project": [
    known("project-issues"),
    known("project-board"),
    known("project-documents"),
    known("project-finished"),
    known("project-access"),
    known("project-document"),
    known("project-architecture"),
    {
      find: {
        from: (seed) => `/projects/${seed.project}/architecture`,
        link: 'main a[href*="/architecture/"]',
      },
      name: "project-component",
    },
  ],
};

const SAYS = /Could(n't|n’t| not) |could not be read|may be old|may have changed|unavailable/u;

async function server(page: Page) {
  const state = {
    asked: [] as string[],
    failing: undefined as string | undefined,
    gate: undefined as Promise<void> | undefined,
    held: undefined as string | undefined,
    status: 500,
    tries: 0,
  };
  const sockets = new Set<WebSocketRoute>();
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    sockets.add(route);
    const upstream = route.connectToServer();
    route.onMessage((message) => upstream.send(message));
    upstream.onMessage((message) => {
      const text = String(message);
      if (!text.includes('"events_start"')) {
        route.send(message);
        return;
      }
      const frame = JSON.parse(text) as { replay_complete?: boolean };
      if (sockets.size > 0 && cuts > 0) frame.replay_complete = false;
      route.send(JSON.stringify(frame));
    });
    upstream.onClose(
      (code, reason) =>
        void route.close({
          ...(code === undefined ? {} : { code }),
          ...(reason === undefined ? {} : { reason }),
        })
    );
  });
  let cuts = 0;
  await page.route("**/api/**", (route) => {
    const { pathname } = new URL(route.request().url());
    if (route.request().method() !== "GET") return route.fallback();
    state.asked.push(pathname);
    if (pathname === state.held) return Promise.resolve(state.gate).then(() => route.fallback());
    if (pathname !== state.failing) return route.fallback();
    state.tries += 1;
    return route.fulfill(
      state.status !== 500
        ? {
            json: { code: state.status === 403 ? "FORBIDDEN" : "GONE", error: "Not for you." },
            status: state.status,
          }
        : { json: { code: "INTERNAL", error: "internal" }, status: 500 }
    );
  });
  return {
    cut: async () => {
      cuts += 1;
      const open = [...sockets];
      sockets.clear();
      for (const route of open) await route.close({ code: 1012 });
    },
    state,
  };
}

const look = (page: Page) =>
  page.evaluate((says) => {
    const all = document.body.innerText
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line !== "");
    const lines = all.filter((line) => new RegExp(says, "u").test(line));
    return {
      all,
      length: (document.querySelector("main") as HTMLElement | null)?.innerText.length ?? 0,
      lines,
    };
  }, SAYS.source);

const short = (path: string, seed: LayoutSeed) =>
  path.replaceAll(seed.issue, "ISSUE").replaceAll(/[0-9a-f]{8}-[0-9a-f-]{27}/gu, "ID");

const active = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}`;
  });

/** Puts the focus on the Retry beside a line, and answers whether it found one. */
const focusRetryOf = (page: Page, line: string) =>
  page.evaluate((words) => {
    const said = [...document.querySelectorAll<HTMLElement>("body *")].filter((each) =>
      (each.textContent ?? "").trim().startsWith(words.slice(0, 40))
    );
    for (const at of said.reverse())
      for (
        let box: HTMLElement | null = at, up = 0;
        box !== null && up < 4;
        box = box.parentElement, up += 1
      ) {
        const retry = [...box.querySelectorAll<HTMLElement>("button")].find((each) =>
          /^Retry/u.test((each.getAttribute("aria-label") ?? each.textContent ?? "").trim())
        );
        if (retry !== undefined) {
          retry.focus({ preventScroll: true });
          if (document.activeElement === retry) return true;
        }
      }
    return false;
  }, line);

for (const status of [500, 403, 410] as const)
  for (const [part, routes] of Object.entries(PARTS)) {
    // SLOW(>=2s): the review corpus is seeded once, then each page is opened once for each read that it repeats.
    test(`own each t5 ${status}: ${part}`, async ({ browser }) => {
      test.setTimeout(3_000_000);
      const seed = await seedLayoutStress({ boundMs: expectTimeout });
      const silent: string[] = [];
      for (const route of routes) {
        const person = async () => {
          const context = await asUser(browser, "alice", {
            viewport: { height: 900, width: 1440 },
          });
          if (route.outline) await withIssuePage(context, "alice");
          await route.prepare?.(context);
          return context;
        };
        try {
          let path = route.path?.(seed);
          if (route.find !== undefined) {
            const finder = await person();
            const from = await finder.newPage();
            await from.goto(route.find.from(seed));
            const link = from.locator(route.find.link).first();
            await link.waitFor({ timeout: 20_000 }).catch(() => undefined);
            path =
              (await link.count()) === 0
                ? undefined
                : ((await link.getAttribute("href")) ?? undefined);
            if (path?.includes("/threads/") === true && !path.includes("threads=1"))
              path += `${path.includes("?") ? "&" : "?"}threads=1`;
            await finder.close();
          }
          if (path === undefined) {
            console.log(`READ ${route.name}: NO ADDRESS`);
            continue;
          }
          const address = path;
          const open = async () => {
            const context = await person();
            const page = await context.newPage();
            const link = await server(page);
            await page.goto(address);
            if (route.ready === undefined)
              await expect
                .poll(async () => (await look(page)).length, { timeout: 20_000 })
                .toBeGreaterThan(60)
                .catch(() => undefined);
            else
              for (const fact of route.ready(page))
                await fact
                  .first()
                  .waitFor({ timeout: 20_000 })
                  .catch(() => undefined);
            await page.waitForTimeout(3500);
            return { context, link, page };
          };
          const first = await open();
          const at = first.link.state.asked.length;
          await first.link.cut();
          await first.page.waitForTimeout(9000);
          const loaded = new Set(first.link.state.asked.slice(0, at));
          const again = [...new Set(first.link.state.asked.slice(at))].filter((each) =>
            loaded.has(each)
          );
          const plain = await look(first.page);
          console.log(
            `READ ${route.name} at ${short(address, seed)}: text ${plain.length} | lines ${JSON.stringify(plain.lines)} | reads again ${again.length} of ${loaded.size} | only once ${JSON.stringify([...loaded].filter((each) => !again.includes(each)).map((each) => short(each, seed)))}`
          );
          await first.context.close();
          for (let from = 0; from < again.length; from += 5) {
            await Promise.all(
              again.slice(from, from + 5).map(async (failing) => {
                const { context, link, page } = await open();
                const before = await look(page);
                link.state.status = status;
                link.state.failing = failing;
                await link.cut();
                const until = Date.now() + 45_000;
                let spent = 0;
                let seen = 0;
                let after = before;
                while (Date.now() < until) {
                  await page.waitForTimeout(250);
                  after = await look(page);
                  if (
                    link.state.tries >= 1 &&
                    after.lines.some((line) => !before.lines.includes(line))
                  )
                    break;
                  if (link.state.tries !== seen) {
                    seen = link.state.tries;
                    spent = Date.now();
                  }
                  if (seen > 0 && Date.now() - spent > 6000) break;
                }
                await page.waitForTimeout(600);
                after = await look(page);
                const lines = after.lines.filter((line) => !before.lines.includes(line));
                const says =
                  lines.length === 0
                    ? "SILENT"
                    : `LINE ${JSON.stringify(lines.map((line) => line.slice(0, 90)))}`;
                const gone = [...new Set(before.all)].filter(
                  (each) =>
                    !after.all.includes(each) &&
                    each.length > 9 &&
                    !/\b(?:ago|now|\d+[smh])\b/u.test(each)
                );
                const kept = `gone ${gone.length} ${JSON.stringify(gone.slice(0, 3).map((each) => each.slice(0, 50)))}`;
                let retried = "";
                const line = lines[0];
                if (line !== undefined) {
                  if (await focusRetryOf(page, line)) {
                    const gate = Promise.withResolvers<void>();
                    link.state.gate = gate.promise;
                    link.state.held = failing;
                    link.state.failing = undefined;
                    await page.keyboard.press("Enter");
                    await page.waitForTimeout(500);
                    const during = await active(page);
                    gate.resolve();
                    await page.waitForTimeout(2500);
                    const end = await look(page);
                    const left = end.lines.filter((each) => lines.includes(each));
                    const missing = gone.filter((each) => !end.all.includes(each)).length;
                    retried = ` | retry: ${during} > ${await active(page)}, ${left.length === 0 ? "line gone" : `STILL ${JSON.stringify(left)}`}, ${missing} still missing`;
                  } else retried = " | NO RETRY";
                }
                console.log(
                  `READ ${route.name} ${status} | ${short(failing, seed)} | tries ${link.state.tries} | text ${before.length} to ${after.length} ${kept} | ${says}${retried}`
                );
                if (lines.length === 0 && link.state.tries > 0)
                  silent.push(`${route.name} ${short(failing, seed)}`);
                await context.close();
              })
            );
          }
        } catch (error) {
          console.log(`READ ${route.name}: STOPPED ${String(error).slice(0, 300)}`);
          silent.push(`${route.name} stopped`);
        }
      }
      console.log(`READ SILENT ${status} in ${part}: ${JSON.stringify(silent)}`);
      expect(
        silent.filter((each) => each.endsWith("stopped")),
        "STEP each page was read"
      ).toEqual([]);
    });
  }
