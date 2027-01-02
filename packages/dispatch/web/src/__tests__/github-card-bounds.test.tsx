import { expect, jest, spyOn, test } from "bun:test";
import type { LiveServerFrame } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { ApiError, api } from "../api/client";
import { useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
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
import { restorePageVisibility } from "./page-visibility";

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
  show(cards: ReactNode): void;
  deliver(frame: object): void;
  announceRecord(head: string, whole?: boolean): void;
  behind(replayComplete?: boolean): boolean;
  maxAgeReconnect(): boolean;
  close(): void;
}

function openTab(sockets: FakeLiveSockets, cards: ReactNode): Tab {
  const client = appQueryClient();
  const page = (shown: ReactNode) => (
    <QueryClientProvider client={client}>
      <Feed>{shown}</Feed>
    </QueryClientProvider>
  );
  const view = render(page(cards));
  const socket = sockets.latest();
  act(() => socket.open());
  const tab: Tab = {
    socket,
    sub: socket.subscribed("events").sub,
    text: (testId) => view.container.querySelector(`[data-testid="${testId}"]`)?.textContent ?? "",
    show: (shown) => view.rerender(page(shown)),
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
    behind: (replayComplete = true) => {
      const subscribes = tab.socket.subscribes().length;
      tab.deliver({ type: "ended", sub: tab.sub, reason: "behind" });
      if (tab.socket.subscribes().length <= subscribes) return false;
      tab.sub = tab.socket.subscribed("events").sub;
      tab.deliver({
        type: "events_start",
        sub: tab.sub,
        since: "0",
        replay_complete: replayComplete,
      });
      return true;
    },
    maxAgeReconnect: () => {
      const dropped = tab.socket;
      act(() => tab.socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
      if (sockets.latest() === dropped) return false;
      tab.socket = sockets.latest();
      act(() => tab.socket.open());
      tab.sub = tab.socket.subscribed("events").sub;
      tab.deliver({ type: "events_start", sub: tab.sub, since: "0", replay_complete: true });
      return true;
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

function setPageShown(shown: boolean): void {
  if (shown) restorePageVisibility();
  else Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function leavePage(): void {
  act(() => {
    window.dispatchEvent(new Event("blur"));
    setPageShown(false);
  });
}

function returnToPage(): void {
  act(() => {
    setPageShown(true);
    window.dispatchEvent(new Event("focus"));
  });
}

const bounds = (...windows: string[]) =>
  windows.flatMap((name) => [`${name}/github`, `${name}/charged`]);

const CHECKS = {
  "stored-idle": ["link", ...bounds("whole", "after-visit")],
  "stored-whole-notice": ["link", ...bounds("after-notice")],
  "two-tabs-mount": [
    ...["tab1", "tab2"].flatMap((tab) => [`${tab}/pull`, `${tab}/checks`, `${tab}/unfurl`]),
    "one-path",
    ...bounds("whole"),
  ],
  "transient-record-error": ["link", ...bounds("whole", "after-minute")],
  "issue-focus": ["issue", "unfurl", "one-path", ...bounds("whole", "after-first-visit")],
  "pull-change-without-events": ["pull", "checks", ...bounds("whole")],
  "issue-edit-without-events": ["issue", "state", "unfurl", ...bounds("whole")],
  "stored-title-edit": ["pull", ...bounds("whole")],
  "pending-github-only-failure": ["checks", ...bounds("whole")],
  "long-upstream-outage": ["pull", ...bounds("whole", "after-visit")],
  "reconnect-fan-out": [
    "tab1/resubscribe",
    "tab2/resubscribe",
    "tab1/checks",
    "tab2/checks",
    ...bounds("after-resume"),
  ],
  "max-age-reconnect": ["new-socket", "checks", ...bounds("after-reconnect")],
  "refocus-after-hidden": ["pull-within-1s", ...bounds("before-hide", "hidden", "after-show")],
  "rerun-after-completion": ["success", "pending", "failure", ...bounds("whole")],
  "rerun-without-delivery": ["success", "pending", "failure", ...bounds("whole")],
  "pull-link-without-events": ["pull", "checks", ...bounds("linked", "after-unlink")],
  "missed-replay-fan-out": [
    ...["tab1", "tab2"].flatMap((tab) => [`${tab}/resubscribe`, `${tab}/checks`, `${tab}/unfurl`]),
    ...bounds("after-resume-10s", "after-resume"),
  ],
} satisfies Record<string, readonly string[]>;

type Row = keyof typeof CHECKS;
type Main = { github: number; charged200: number };

test.each(Object.keys(CHECKS) as Row[])("GitHub card bound %s", (row) =>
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
    focusManager.setFocused(undefined);
    const tabs: Tab[] = [];
    const started = Date.now();
    const verdicts = new Map<string, string>();
    const check = (id: string, pass: boolean, failure: string): void => {
      verdicts.set(id, pass ? "pass" : failure);
    };
    const shows = (id: string, text: string, want: string): void => {
      check(id, text.includes(want), `no "${want}" in "${text}"`);
    };
    const bound = (id: string, from: number, main: Main, to = Number.POSITIVE_INFINITY) => {
      const counts = tally(proxy.hits, from, to);
      const seen = JSON.stringify(counts);
      check(
        `${id}/github`,
        counts.github <= main.github,
        `${counts.github} GitHub requests, 304 and 5xx answers included, over main's ${main.github}: ${seen}`
      );
      check(
        `${id}/charged`,
        counts.charged200 <= main.charged200,
        `${counts.charged200} charged GitHub requests over main's ${main.charged200}: ${seen}`
      );
    };
    const onePath = (id: string, from: number, to: number) => {
      const most = mostUpstreamOfOnePath(proxy.hits, from, to);
      check(id, most <= 1, `one path reached GitHub ${most} times`);
    };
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
          await at(5 * MINUTE + 15 * SECOND);
          const left = Date.now();
          leavePage();
          returnToPage();
          await at(10 * MINUTE);
          shows("link", tabs[0].text("link"), "checks: success");
          bound("whole", started, { github: 0, charged200: 0 });
          bound("after-visit", left, { github: 0, charged200: 0 });
          break;
        }
        case "stored-whole-notice": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(2 * MINUTE + 15 * SECOND);
          const from = Date.now();
          tabs[0].announceRecord(A);
          await at(4 * MINUTE + 15 * SECOND);
          shows("link", tabs[0].text("link"), "checks: success");
          bound("after-notice", from, { github: 0, charged200: 0 });
          break;
        }
        case "two-tabs-mount": {
          tabs.push(openTab(sockets, [pullCard, unfurl(PULL_URL, "unfurl")]));
          await at(5 * SECOND);
          tabs.push(openTab(sockets, [pullCard, unfurl(PULL_URL, "unfurl")]));
          await at(12 * SECOND);
          for (const [index, tab] of tabs.entries()) {
            shows(`tab${index + 1}/pull`, tab.text("link"), "Pull v0");
            shows(`tab${index + 1}/checks`, tab.text("link"), "checks: pending");
            shows(`tab${index + 1}/unfurl`, tab.text("unfurl"), "Unfurl Pull v0");
          }
          onePath("one-path", started, started + 12 * SECOND);
          bound("whole", started, { github: 4, charged200: 4 });
          break;
        }
        case "transient-record-error": {
          storeSettledRecord();
          proxy.partialRecordOnce = true;
          proxy.storedReadFailsOnce = true;
          tabs.push(openTab(sockets, pullCard));
          await at(30 * MINUTE, 1_000);
          shows("link", tabs[0].text("link"), "checks: success");
          bound("whole", started, { github: 1, charged200: 1 });
          bound("after-minute", started + MINUTE, { github: 0, charged200: 0 });
          break;
        }
        case "issue-focus": {
          tabs.push(openTab(sockets, [issueCard, unfurl(ISSUE_URL, "issue-unfurl")]));
          for (let visit = 1; visit <= 10; visit += 1) {
            await at(visit * 2 * SECOND);
            leavePage();
            returnToPage();
          }
          await at(25 * SECOND);
          shows("issue", tabs[0].text("issue"), "Issue v0");
          shows("unfurl", tabs[0].text("issue-unfurl"), "Issue v0");
          onePath("one-path", started, started + 25 * SECOND);
          bound("whole", started, { github: 1, charged200: 1 });
          bound("after-first-visit", started + 2 * SECOND, { github: 0, charged200: 0 });
          break;
        }
        case "pull-change-without-events": {
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.pulls.set(PULL, { ...unseenPull, head: B, title: "Pull v1" });
          await at(80 * SECOND);
          shows("pull", tabs[0].text("link"), "Pull v1");
          shows("checks", tabs[0].text("link"), "checks: success");
          bound("whole", started, { github: 11, charged200: 6 });
          break;
        }
        case "issue-edit-without-events": {
          tabs.push(openTab(sockets, [issueCard, unfurl(ISSUE_URL, "issue-unfurl")]));
          await at(45 * SECOND);
          proxy.issues.set(ISSUE, { title: "Issue v1", body: "", state: "closed" });
          await at(80 * SECOND);
          shows("issue", tabs[0].text("issue"), "Issue v1");
          shows("state", tabs[0].text("issue"), "closed");
          shows("unfurl", tabs[0].text("issue-unfurl"), "Issue v1");
          bound("whole", started, { github: 3, charged200: 2 });
          break;
        }
        case "stored-title-edit": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.pulls.set(PULL, { ...storedPull, title: "Pull v1" });
          await at(80 * SECOND);
          shows("pull", tabs[0].text("link"), "Pull v1");
          bound("whole", started, { github: 0, charged200: 0 });
          break;
        }
        case "pending-github-only-failure": {
          proxy.pulls.set(PULL, storedPull);
          tabs.push(openTab(sockets, pullCard));
          await at(45 * SECOND);
          proxy.heads.set(A, { runs: [pending], githubOnly: [githubOnlyFailure], whole: false });
          await at(80 * SECOND);
          shows("checks", tabs[0].text("link"), "checks: failure");
          bound("whole", started, { github: 6, charged200: 3 });
          break;
        }
        case "long-upstream-outage": {
          proxy.failing = {
            path: PULL_PATH,
            from: started + 20 * SECOND,
            until: started + 20 * MINUTE,
          };
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE + 15 * SECOND);
          const left = Date.now();
          leavePage();
          await tick(100, 100);
          returnToPage();
          await tick(100, 100);
          await at(19 * MINUTE, 1_000);
          proxy.pulls.set(PULL, { ...unseenPull, title: "Pull v1" });
          await at(21 * MINUTE, 1_000);
          shows("pull", tabs[0].text("link"), "Pull v1");
          bound("whole", started, { github: 126, charged200: 4 });
          bound("after-visit", left, { github: 117, charged200: 1 });
          break;
        }
        case "reconnect-fan-out": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          tabs.push(openTab(sockets, pullCard));
          await at(5 * MINUTE + 15 * SECOND);
          const from = Date.now();
          for (const [index, tab] of tabs.entries())
            check(`tab${index + 1}/resubscribe`, tab.behind(), "no subscribe frame after ended");
          await at(7 * MINUTE + 15 * SECOND);
          for (const [index, tab] of tabs.entries())
            shows(`tab${index + 1}/checks`, tab.text("link"), "checks: success");
          bound("after-resume", from, { github: 0, charged200: 0 });
          break;
        }
        case "max-age-reconnect": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(5 * MINUTE + 15 * SECOND);
          const from = Date.now();
          check("new-socket", tabs[0].maxAgeReconnect(), "no new socket after the max-age close");
          await at(7 * MINUTE + 15 * SECOND);
          shows("checks", tabs[0].text("link"), "checks: success");
          bound("after-reconnect", from, { github: 0, charged200: 0 });
          break;
        }
        case "refocus-after-hidden": {
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE + 15 * SECOND);
          const hiddenFrom = Date.now();
          leavePage();
          await at(6 * MINUTE, 1_000);
          proxy.pulls.set(PULL, { ...unseenPull, title: "Pull v1" });
          await at(11 * MINUTE + 15 * SECOND, 1_000);
          const shownFrom = Date.now();
          returnToPage();
          await tick(SECOND, 100);
          shows("pull-within-1s", tabs[0].text("link"), "Pull v1");
          await tick(24 * SECOND);
          bound("before-hide", started, { github: 9, charged200: 3 }, hiddenFrom);
          bound("hidden", hiddenFrom, { github: 0, charged200: 0 }, shownFrom);
          bound("after-show", shownFrom, { github: 3, charged200: 1 });
          break;
        }
        case "rerun-after-completion": {
          storeSettledRecord();
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE);
          shows("success", tabs[0].text("link"), "checks: success");
          await at(2 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunQueued], githubOnly: [], whole: false });
          tabs[0].announceRecord(A, false);
          await at(2 * MINUTE + 40 * SECOND);
          shows("pending", tabs[0].text("link"), "checks: pending");
          await at(4 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunFailed], githubOnly: [], whole: true });
          tabs[0].announceRecord(A);
          await at(4 * MINUTE + 40 * SECOND);
          shows("failure", tabs[0].text("link"), "checks: failure");
          bound("whole", started, { github: 8, charged200: 2 });
          break;
        }
        case "rerun-without-delivery": {
          proxy.heads.set(A, { runs: [passed], githubOnly: [], whole: false });
          tabs.push(openTab(sockets, pullCard));
          await at(MINUTE);
          shows("success", tabs[0].text("link"), "checks: success");
          await at(2 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunQueued], githubOnly: [], whole: false });
          await at(2 * MINUTE + 40 * SECOND);
          shows("pending", tabs[0].text("link"), "checks: pending");
          await at(4 * MINUTE + 5 * SECOND);
          proxy.heads.set(A, { runs: [passed, rerunFailed], githubOnly: [], whole: false });
          await at(4 * MINUTE + 40 * SECOND);
          shows("failure", tabs[0].text("link"), "checks: failure");
          bound("whole", started, { github: 30, charged200: 5 });
          break;
        }
        case "pull-link-without-events": {
          storeSettledRecord();
          tabs.push(openTab(sockets, null));
          await at(45 * SECOND);
          const linked = Date.now();
          tabs[0].show(pullCard);
          await at(50 * SECOND);
          shows("pull", tabs[0].text("link"), "Pull v0");
          shows("checks", tabs[0].text("link"), "checks: success");
          await at(2 * MINUTE);
          proxy.pulls.set(PULL, unseenPull);
          proxy.heads.set(A, { runs: [pending], githubOnly: [], whole: false });
          const unlinked = Date.now();
          tabs[0].show(null);
          await at(5 * MINUTE);
          bound("linked", linked, { github: 0, charged200: 0 }, unlinked);
          bound("after-unlink", unlinked, { github: 0, charged200: 0 });
          break;
        }
        case "missed-replay-fan-out": {
          storeSettledRecord();
          for (let open = 1; open <= 2; open += 1)
            tabs.push(openTab(sockets, [pullCard, unfurl(ISSUE_URL, "issue-unfurl")]));
          await at(5 * MINUTE + 15 * SECOND);
          const from = Date.now();
          proxy.dropCache();
          for (const [index, tab] of tabs.entries())
            check(
              `tab${index + 1}/resubscribe`,
              tab.behind(false),
              "no subscribe frame after ended"
            );
          await at(7 * MINUTE + 20 * SECOND);
          for (const [index, tab] of tabs.entries()) {
            shows(`tab${index + 1}/checks`, tab.text("link"), "checks: success");
            shows(`tab${index + 1}/unfurl`, tab.text("issue-unfurl"), "Issue v0");
          }
          bound("after-resume-10s", from, { github: 0, charged200: 0 }, from + 10 * SECOND);
          bound("after-resume", from, { github: 4, charged200: 0 }, from + 2 * MINUTE);
          break;
        }
      }
    } catch (error) {
      verdicts.set("completed", error instanceof Error ? error.message : String(error));
    } finally {
      for (const tab of tabs) tab.close();
      errors.mockRestore();
      github.mockRestore();
      sockets.restore();
      restorePageVisibility();
      focusManager.setFocused(undefined);
      realClock();
    }
    check("unknown-urls", proxy.unexpected.length === 0, proxy.unexpected.join(" "));
    expect(Object.fromEntries(verdicts)).toEqual(
      Object.fromEntries([...CHECKS[row], "unknown-urls"].map((id) => [id, "pass"]))
    );
  })
);
