import { expect, jest, spyOn, test } from "bun:test";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { ApiError, api } from "../api/client";
import { useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import type { LiveServerFrame } from "../api/types";
import { GitHubLink } from "../features/issue/GitHubLink";
import { Unfurl } from "../features/refs/Unfurl";
import { quietConsoleError } from "./act-warnings";
import { appQueryClient, inABrowser } from "./app-query-client";
import { realClock, tick } from "./fake-clock";
import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "./live-socket-harness";
import { restorePageVisibility, setPageHidden } from "./page-visibility";

const REPO = "acme/bounds";
const PULL = 7;
const ISSUE = 9;
const A = "a".repeat(40);
const B = "b".repeat(40);
const PULL_URL = `https://github.com/${REPO}/pull/${PULL}`;
const ISSUE_URL = `https://github.com/${REPO}/issues/${ISSUE}`;
const PULL_PATH = `repos/${REPO}/pulls/${PULL}`;
const SECOND = 1_000;
const MINUTE = 60_000;
const PROXY_FRESH_WINDOW = 15 * SECOND;
const PROXY_STALE_IF_ERROR = 10 * MINUTE;

type Run = { id: number; name: string; status: string; conclusion: string | null };
type Hit = { path: string; at: number; upstream?: 200 | 304 | 502 };

const pending: Run = { id: 1, name: "build", status: "in_progress", conclusion: null };
const passed: Run = { id: 1, name: "build", status: "completed", conclusion: "success" };
const rerunQueued: Run = { id: 2, name: "build", status: "queued", conclusion: null };
const rerunFailed: Run = { id: 2, name: "build", status: "completed", conclusion: "failure" };
const githubOnlyFailure: Run = {
  id: 1000,
  name: "unrecorded check",
  status: "completed",
  conclusion: "failure",
};

class GitHubProxy {
  readonly hits: Hit[] = [];
  readonly cache = new Map<string, { body: string; validated: number; stale: boolean }>();
  readonly pulls = new Map<
    number,
    { head: string; state: string; merged: boolean; title: string; stored: boolean }
  >();
  readonly issues = new Map<number, { title: string; body: string; state: string }>();
  readonly heads = new Map<string, { runs: Run[]; githubOnly: Run[]; whole: boolean }>();
  readonly unexpected: string[] = [];
  partialRecordOnce = false;
  storedReadFailsOnce = false;
  failing: { path: string; from: number; until: number } | undefined;

  dropCache(): void {
    for (const entry of this.cache.values()) entry.stale = true;
  }

  private answer(
    path: string,
    stored: boolean
  ): { body: object; storable: boolean; list: boolean } {
    let match = /^repos\/acme\/bounds\/pulls\/(\d+)$/.exec(path);
    if (match !== null) {
      const pull = this.pulls.get(Number(match[1]));
      if (pull === undefined) throw Error(`unseeded pull ${path}`);
      return {
        body: {
          title: pull.title,
          head: { sha: pull.head },
          state: pull.state,
          merged: pull.merged,
        },
        storable: pull.stored,
        list: false,
      };
    }
    match = /^repos\/acme\/bounds\/issues\/(\d+)$/.exec(path);
    if (match !== null) {
      const number = Number(match[1]);
      const pull = this.pulls.get(number);
      if (pull !== undefined)
        return {
          body: {
            title: `Unfurl ${pull.title}`,
            body: "",
            state: pull.state,
            pull_request: { merged_at: pull.merged ? "2026-12-30T00:00:00Z" : null },
          },
          storable: false,
          list: false,
        };
      const issue = this.issues.get(number);
      if (issue === undefined) throw Error(`unseeded issue ${path}`);
      return { body: { ...issue }, storable: false, list: false };
    }
    match = /^repos\/acme\/bounds\/commits\/([0-9a-f]{40})\/check-runs\?per_page=100&page=1$/.exec(
      path
    );
    if (match !== null) {
      const head = this.heads.get(match[1]);
      if (head === undefined) throw Error(`unseeded head ${path}`);
      return {
        body: { check_runs: stored ? head.runs : [...head.runs, ...head.githubOnly] },
        storable: head.whole,
        list: true,
      };
    }
    match =
      /^repos\/acme\/bounds\/actions\/runs\?head_sha=([0-9a-f]{40})&per_page=100&page=1$/.exec(
        path
      );
    if (match !== null) {
      const head = this.heads.get(match[1]);
      if (head === undefined) throw Error(`unseeded head ${path}`);
      return { body: { total_count: 0, workflow_runs: [] }, storable: head.whole, list: true };
    }
    throw Error(`unexpected GitHub card request: ${path}`);
  }

  read(
    pathWithSlash: string,
    init?: { readonly headers?: Readonly<Record<string, string>> }
  ): Promise<Response> {
    const path = pathWithSlash.replace(/^\/+/, "");
    const now = Date.now();
    const asked = new Headers(init?.headers);
    const source = asked.get("X-Dispatch-Source");
    const forced = (asked.get("Cache-Control") ?? "")
      .toLowerCase()
      .split(",")
      .some((directive) => directive.trim() === "no-cache");
    const seen = (upstream?: Hit["upstream"]) => this.hits.push({ path, at: now, upstream });
    const reply = (body: string, headers: Record<string, string>) =>
      Promise.resolve(new Response(body, { headers }));
    let github: ReturnType<GitHubProxy["answer"]>;
    try {
      github = this.answer(path, false);
    } catch (error) {
      seen(200);
      this.unexpected.push(path);
      return Promise.reject(error);
    }
    if (source !== "github" && github.storable && !this.storedReadFailsOnce) {
      seen();
      return reply(JSON.stringify(this.answer(path, true).body), { "X-Dispatch-Source": "stored" });
    }
    if (source !== "github" && github.storable) this.storedReadFailsOnce = false;
    const headers: Record<string, string> = { "X-Dispatch-Source": "github" };
    if (source === "github" && github.list) {
      headers["X-Dispatch-Record"] =
        this.partialRecordOnce || !github.storable ? "partial" : "whole";
      this.partialRecordOnce = false;
    }
    const body = JSON.stringify(github.body);
    const held = this.cache.get(path);
    if (!forced && held !== undefined && !held.stale && now - held.validated < PROXY_FRESH_WINDOW) {
      seen();
      return reply(held.body, headers);
    }
    const failing = this.failing;
    if (failing?.path === path && now >= failing.from && now < failing.until) {
      if (held !== undefined && !held.stale && now - held.validated <= PROXY_STALE_IF_ERROR) {
        seen(502);
        return reply(held.body, {
          ...headers,
          Age: String(Math.max(1, Math.floor((now - held.validated) / SECOND))),
        });
      }
      seen(502);
      return Promise.reject(
        new ApiError(502, { code: "GITHUB_UPSTREAM", error: "GitHub answered 503" })
      );
    }
    const changed = held?.body !== body;
    seen(changed ? 200 : 304);
    const checks = /^repos\/acme\/bounds\/commits\/([0-9a-f]{40})\/check-runs\?/.exec(path);
    if (changed && checks !== null)
      for (const [cached, entry] of this.cache)
        if (cached.startsWith(`repos/acme/bounds/actions/runs?head_sha=${checks[1]}&`))
          entry.stale = true;
    this.cache.set(path, { body, validated: now, stale: false });
    return reply(body, headers);
  }
}

function Feed({ children }: { children: ReactNode }) {
  useEventFeed();
  return children;
}

interface Tab {
  socket: FakeLiveSocket;
  sub: string;
  text(testId: string): string;
  deliver(frame: object): void;
  announceRecord(head: string, whole?: boolean): void;
  behind(): void;
  maxAgeReconnect(): void;
  close(): void;
}

function openTab(sockets: FakeLiveSockets, cards: ReactNode): Tab {
  const client = appQueryClient();
  const view = render(
    <QueryClientProvider client={client}>
      <Feed>{cards}</Feed>
    </QueryClientProvider>
  );
  const socket = sockets.latest();
  act(() => socket.open());
  const tab: Tab = {
    socket,
    sub: socket.subscribed("events").sub,
    text: (testId) => view.container.querySelector(`[data-testid="${testId}"]`)?.textContent ?? "",
    deliver: (frame) => act(() => tab.socket.receive(frame as LiveServerFrame)),
    announceRecord: (head, whole = true) =>
      tab.deliver({
        type: "github_head_changed",
        sub: tab.sub,
        repo: REPO,
        number: PULL,
        head,
        whole,
      }),
    behind: () => {
      const subscribes = tab.socket.subscribes().length;
      tab.deliver({ type: "ended", sub: tab.sub, reason: "behind" });
      expect(tab.socket.subscribes().length).toBeGreaterThan(subscribes);
      tab.sub = tab.socket.subscribed("events").sub;
      tab.deliver({ type: "events_start", sub: tab.sub, since: "0", replay_complete: true });
    },
    maxAgeReconnect: () => {
      const dropped = tab.socket;
      act(() => tab.socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
      tab.socket = sockets.latest();
      expect(tab.socket).not.toBe(dropped);
      act(() => tab.socket.open());
      tab.sub = tab.socket.subscribed("events").sub;
      tab.deliver({ type: "events_start", sub: tab.sub, since: "0", replay_complete: true });
    },
    close: () => {
      window.clearInterval(heartbeat);
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
    },
  };
  tab.deliver({ type: "events_start", sub: tab.sub, since: "0", replay_complete: false });
  const heartbeat = window.setInterval(
    () => tab.socket.receive({ type: "heartbeat", round_trip_ms: 0 }),
    10 * SECOND
  );
  return tab;
}

const pullCard = (
  <div data-testid="link">
    <GitHubLink link={{ kind: "github_pr", url: PULL_URL }} />
  </div>
);
const issueCard = (
  <div data-testid="issue">
    <GitHubLink link={{ kind: "url", url: ISSUE_URL }} />
  </div>
);
const unfurl = (url: string, testId: string) => (
  <div data-testid={testId}>
    <Unfurl body={url} />
  </div>
);

function tally(hits: readonly Hit[], from: number, to = Number.POSITIVE_INFINITY) {
  const inside = hits.filter((hit) => hit.at >= from && hit.at < to);
  return {
    proxy: inside.length,
    github: inside.filter((hit) => hit.upstream !== undefined).length,
    charged200: inside.filter((hit) => hit.upstream === 200).length,
    free304: inside.filter((hit) => hit.upstream === 304).length,
    failed502: inside.filter((hit) => hit.upstream === 502).length,
  };
}

function mostUpstreamOfOnePath(hits: readonly Hit[], from: number, to: number) {
  const counts = new Map<string, number>();
  for (const hit of hits)
    if (hit.upstream !== undefined && hit.at >= from && hit.at < to)
      counts.set(hit.path, (counts.get(hit.path) ?? 0) + 1);
  return Math.max(0, ...counts.values());
}

type Counts = ReturnType<typeof tally>;

function noMoreThanMain(counts: Counts, main: { github: number; charged200: number }): void {
  const seen = JSON.stringify(counts);
  expect(
    counts.github,
    `GitHub requests, 304 and 5xx answers included: ${seen}`
  ).toBeLessThanOrEqual(main.github);
  expect(counts.charged200, `charged GitHub requests: ${seen}`).toBeLessThanOrEqual(
    main.charged200
  );
}

function showTab(visible: boolean): void {
  act(() => focusManager.setFocused(visible));
  setPageHidden(!visible);
}

const rows = [
  "stored-idle",
  "stored-whole-notice",
  "two-tabs-mount",
  "transient-record-error",
  "issue-focus",
  "pull-change-without-events",
  "issue-edit-without-events",
  "stored-title-edit",
  "pending-github-only-failure",
  "long-upstream-outage",
  "reconnect-fan-out",
  "max-age-reconnect",
  "refocus-after-hidden",
  "rerun-after-completion",
] as const;

test.each([...rows])("GitHub card bound %s", (row) =>
  inABrowser(async () => {
    jest.useFakeTimers();
    const sockets = installFakeLiveSockets();
    const errors = quietConsoleError();
    const proxy = new GitHubProxy();
    const unseenPull = { head: A, state: "open", merged: false, title: "Pull v0", stored: false };
    proxy.pulls.set(PULL, unseenPull);
    proxy.issues.set(ISSUE, { title: "Issue v0", body: "", state: "open" });
    proxy.heads.set(A, { runs: [pending], githubOnly: [], whole: false });
    proxy.heads.set(B, { runs: [passed], githubOnly: [], whole: false });
    const github = spyOn(api, "githubRest").mockImplementation((path, init) =>
      proxy.read(path, init)
    );
    restorePageVisibility();
    focusManager.setFocused(true);
    const tabs: Tab[] = [];
    const started = Date.now();
    const at = async (offset: number, step = 500) => {
      const remaining = started + offset - Date.now();
      if (remaining < 0) throw Error(`crossed checkpoint ${offset} in ${row}`);
      await tick(remaining, step);
    };
    const storedPull = { ...unseenPull, stored: true };
    const storeSettledRecord = () => {
      proxy.pulls.set(PULL, storedPull);
      proxy.heads.set(A, { runs: [passed], githubOnly: [], whole: true });
    };
    try {
      switch (row) {
        case "stored-idle": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(5 * MINUTE);
          act(() => window.dispatchEvent(new Event("focus")));
          await at(10 * MINUTE);
          expect(tabs[0].text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, started), { github: 0, charged200: 0 });
          break;
        }
        case "stored-whole-notice": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(2 * MINUTE);
          const from = Date.now();
          tabs[0].announceRecord(A);
          await at(4 * MINUTE);
          expect(tabs[0].text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, from), { github: 0, charged200: 0 });
          break;
        }
        case "two-tabs-mount": {
          tabs.push(openTab(sockets, [pullCard, unfurl(PULL_URL, "unfurl")]));
          await at(5 * SECOND);
          tabs.push(openTab(sockets, [pullCard, unfurl(PULL_URL, "unfurl")]));
          await at(12 * SECOND);
          for (const tab of tabs) {
            expect(tab.text("link")).toContain("Pull v0");
            expect(tab.text("link")).toContain("checks: pending");
            expect(tab.text("unfurl")).toContain("Unfurl Pull v0");
          }
          expect(
            mostUpstreamOfOnePath(proxy.hits, started, started + 12 * SECOND)
          ).toBeLessThanOrEqual(1);
          noMoreThanMain(tally(proxy.hits, started), { github: 4, charged200: 4 });
          break;
        }
        case "transient-record-error": {
          storeSettledRecord();
          proxy.partialRecordOnce = true;
          proxy.storedReadFailsOnce = true;
          tabs.push(openTab(sockets, pullCard));
          await at(30 * MINUTE, 1_000);
          expect(tabs[0].text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, started), { github: 1, charged200: 1 });
          noMoreThanMain(tally(proxy.hits, started + MINUTE), { github: 0, charged200: 0 });
          break;
        }
        case "issue-focus": {
          tabs.push(openTab(sockets, [issueCard, unfurl(ISSUE_URL, "issue-unfurl")]));
          for (let focus = 1; focus <= 10; focus += 1) {
            await at(focus * 2 * SECOND);
            act(() => window.dispatchEvent(new Event("focus")));
            showTab(false);
            showTab(true);
          }
          await at(25 * SECOND);
          expect(tabs[0].text("issue")).toContain("Issue v0");
          expect(tabs[0].text("issue-unfurl")).toContain("Issue v0");
          expect(
            mostUpstreamOfOnePath(proxy.hits, started, started + 25 * SECOND)
          ).toBeLessThanOrEqual(1);
          noMoreThanMain(tally(proxy.hits, started), { github: 1, charged200: 1 });
          break;
        }
        case "pull-change-without-events": {
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.pulls.set(PULL, { ...unseenPull, head: B, title: "Pull v1" });
          await at(80 * SECOND);
          expect(tabs[0].text("link")).toContain("Pull v1");
          expect(tabs[0].text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, started), { github: 11, charged200: 6 });
          break;
        }
        case "issue-edit-without-events": {
          tabs.push(openTab(sockets, [issueCard, unfurl(ISSUE_URL, "issue-unfurl")]));
          await at(45 * SECOND);
          proxy.issues.set(ISSUE, { title: "Issue v1", body: "", state: "closed" });
          await at(80 * SECOND);
          expect(tabs[0].text("issue")).toContain("Issue v1");
          expect(tabs[0].text("issue")).toContain("closed");
          expect(tabs[0].text("issue-unfurl")).toContain("Issue v1");
          noMoreThanMain(tally(proxy.hits, started), { github: 3, charged200: 2 });
          break;
        }
        case "stored-title-edit": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.pulls.set(PULL, { ...storedPull, title: "Pull v1" });
          await at(80 * SECOND);
          expect(tabs[0].text("link")).toContain("Pull v1");
          noMoreThanMain(tally(proxy.hits, started), { github: 0, charged200: 0 });
          break;
        }
        case "pending-github-only-failure": {
          proxy.pulls.set(PULL, storedPull);
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.heads.set(A, { runs: [pending], githubOnly: [githubOnlyFailure], whole: false });
          await at(80 * SECOND);
          expect(tabs[0].text("link")).toContain("checks: failure");
          noMoreThanMain(tally(proxy.hits, started), { github: 6, charged200: 3 });
          break;
        }
        case "long-upstream-outage": {
          proxy.failing = {
            path: PULL_PATH,
            from: started + 20 * SECOND,
            until: started + 20 * MINUTE,
          };
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE);
          for (const visible of [false, true]) {
            showTab(visible);
            await tick(100, 100);
          }
          await at(19 * MINUTE, 1_000);
          proxy.pulls.set(PULL, { ...unseenPull, title: "Pull v1" });
          await at(21 * MINUTE, 1_000);
          expect(tabs[0].text("link")).toContain("Pull v1");
          noMoreThanMain(tally(proxy.hits, started), { github: 126, charged200: 4 });
          break;
        }
        case "reconnect-fan-out": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          tabs.push(openTab(sockets, pullCard));
          await at(5 * MINUTE);
          const from = Date.now();
          proxy.dropCache();
          for (const tab of tabs) tab.behind();
          await at(7 * MINUTE);
          for (const tab of tabs) expect(tab.text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, from), { github: 0, charged200: 0 });
          break;
        }
        case "max-age-reconnect": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(5 * MINUTE);
          const from = Date.now();
          tabs[0].maxAgeReconnect();
          await at(7 * MINUTE);
          expect(tabs[0].text("link")).toContain("checks: success");
          noMoreThanMain(tally(proxy.hits, from), { github: 0, charged200: 0 });
          break;
        }
        case "refocus-after-hidden": {
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE);
          showTab(false);
          const hiddenFrom = Date.now();
          await at(6 * MINUTE, 1_000);
          proxy.pulls.set(PULL, { ...unseenPull, title: "Pull v1" });
          await at(11 * MINUTE, 1_000);
          const shownFrom = Date.now();
          showTab(true);
          await tick(SECOND, 100);
          expect(tabs[0].text("link")).toContain("Pull v1");
          await tick(24 * SECOND);
          noMoreThanMain(tally(proxy.hits, started, hiddenFrom), { github: 6, charged200: 3 });
          noMoreThanMain(tally(proxy.hits, hiddenFrom, shownFrom), { github: 0, charged200: 0 });
          noMoreThanMain(tally(proxy.hits, shownFrom), { github: 3, charged200: 1 });
          break;
        }
        case "rerun-after-completion": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE);
          expect(tabs[0].text("link")).toContain("checks: success");
          await at(2 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunQueued], githubOnly: [], whole: false });
          tabs[0].announceRecord(A, false);
          await at(2 * MINUTE + 40 * SECOND);
          expect(tabs[0].text("link")).toContain("checks: pending");
          await at(4 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunFailed], githubOnly: [], whole: true });
          tabs[0].announceRecord(A);
          await at(4 * MINUTE + 40 * SECOND);
          expect(tabs[0].text("link")).toContain("checks: failure");
          noMoreThanMain(tally(proxy.hits, started), { github: 8, charged200: 2 });
          break;
        }
      }
      expect(proxy.unexpected).toEqual([]);
    } finally {
      for (const tab of tabs) tab.close();
      errors.mockRestore();
      github.mockRestore();
      sockets.restore();
      restorePageVisibility();
      focusManager.setFocused(undefined);
      realClock();
    }
  })
);
