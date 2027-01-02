/** @stack real two handoffs are stored in the server; the case cuts the live socket, holds the list's read and refuses the open handoff's own read. */
import type { WebSocketRoute } from "@playwright/test";

import { createHandoff, createIssue, createProject } from "./api";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

type Answer = "answers" | 401 | 403 | 404 | 500;
interface Rule {
  readonly answer: Answer;
  readonly hold?: Promise<void>;
  readonly of: RegExp;
}

async function server(page: Page) {
  const state = {
    rules: [] as Rule[],
    feed: [] as unknown[],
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
    upstream.onClose((code, reason) => void route.close({ ...(code === undefined ? {} : { code }), ...(reason === undefined ? {} : { reason }) }));
  });
  await page.route("**/api/**", async (route) => {
    const { pathname } = new URL(route.request().url());
    const rule = route.request().method() === "GET" ? state.rules.find(({ of }) => of.test(pathname)) : undefined;
    if (rule === undefined) return route.fallback();
    const { answer, hold } = rule;
    state.met.push(`${answer} ${pathname.split("/").slice(-2).join("/")}`);
    await hold;
    if (answer === "answers") return route.fallback();
    if (answer === 403) return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot read this" }, status: 403 });
    if (answer === 401) return route.fulfill({ json: { code: "UNAUTHORIZED", error: "sign in" }, status: 401 });
    if (answer === 404) return route.fulfill({ json: { code: "NOT_FOUND", error: "not found" }, status: 404 });
    return route.fulfill({ json: { code: "INTERNAL", error: "internal" }, status: 500 });
  });
  return {
    cut: async () => {
      for (const route of sockets) await route.close({ code: 1012 });
      sockets.clear();
    },
    state,
  };
}


const TEXT = "The checkpoint writer renames into place";
const AUTHOR = "The refused author";

for (const refusal of [401, 403, 404] as const) {
  // SLOW(>=2s): a page load, then three reads of one handoff that are refused, held and fail with their tries.
  test(`own refused handoff: its author stays away while it is read again and when that read fails, after a ${refusal}`, async ({ browser }) => {
    test.setTimeout(150_000);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "A handoff that is refused" });
    const by = { id: "refused-author", kind: "session" as const, origin: { session_title: AUTHOR } };
    await createHandoff(issue.key, "implement", { phase: "implement", summary: "First pass", verified: false }, by);
    const open = await createHandoff(issue.key, "implement", { phase: "implement", summary: TEXT, verified: true }, by);
    const alice = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
    try {
      const page = await alice.newPage();
      const link = await server(page);
      await page.goto(`/issues/${issue.key}/threads/${open.id}?threads=1&section=agents`);
      const pane = page.locator("#issue-threads-panel [data-testid='inbox-pane']");
      const handoff = page.locator(`[data-issue-threads-handoff="${open.id}"]`);
      await expect(handoff.getByText(TEXT), "STEP the handoff is open").toBeVisible({ timeout: 30_000 });
      await page.waitForTimeout(2500);
      const shown = async () => {
        const box = ((await pane.count()) === 0 ? "NO PANE" : ((await pane.first().textContent({ timeout: 2000 }).catch(() => null)) ?? "NO PANE")).replace(/\s+/gu, " ").trim();
        return { author: box.includes(AUTHOR), text: box.includes(TEXT), words: box.slice(0, 220) };
      };
      const first = await shown();
      console.log(`AUTHOR ${refusal} before ${JSON.stringify(first)} pane ${await pane.count()}`);
      expect(first.author, "STEP the author is on the open handoff").toBe(true);

      const list = Promise.withResolvers<void>();
      const of = new RegExp(`/handoffs/${open.id}$`, "u");
      const listRule: Rule = { answer: "answers", hold: list.promise, of: new RegExp(`/issues/${issue.key}/handoffs$`, "u") };
      const met = () => link.state.met.filter((each) => each.includes(open.id)).length;
      const reread = async (what: string) => {
        const before = met();
        link.state.incomplete = true;
        await link.cut();
        await expect.poll(met, { message: `STEP the handoff is read again: ${what}`, timeout: 30_000 }).toBeGreaterThan(before);
      };
      const phase = async (what: string, ms: number) => {
        const seen: string[] = [];
        let last = await shown();
        const until = Date.now() + ms;
        while (Date.now() < until) {
          last = await shown();
          const now = `${last.author ? "AUTHOR" : "no author"} ${last.text ? "TEXT" : "no text"}`;
          if (seen.at(-1) !== now) seen.push(now);
          await page.waitForTimeout(50);
        }
        console.log(`AUTHOR ${refusal} ${what}: ${JSON.stringify(seen)} last ${JSON.stringify(last.words)}`);
        return seen;
      };

      link.state.rules = [listRule, { answer: refusal, of }];
      await reread("refused");
      const refused = await phase("refused", 3000);
      expect.soft(refused.at(-1), "the refusal takes the text and the author").toBe("no author no text");

      const answer = Promise.withResolvers<void>();
      link.state.rules = [listRule, { answer: 500, hold: answer.promise, of }];
      await reread("out");
      const out = await phase("while it is read again", 3000);
      expect.soft(out, "the author stays away while the handoff is read again").toEqual(["no author no text"]);

      answer.resolve();
      const failed = await phase("after the read failed", 12_000);
      expect.soft(failed, "the author stays away when that read fails").toEqual(["no author no text"]);

      link.state.rules = [];
      list.resolve();
      await reread("answers").catch(() => undefined);
      await page.waitForTimeout(200);
      link.state.incomplete = true;
      await link.cut();
      const back = await phase("once a read answers", 8000);
      expect.soft(back.at(-1), "a read that answers brings both back").toBe("AUTHOR TEXT");
    } finally {
      await alice.close();
    }
  });
}
