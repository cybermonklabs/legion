import { expect, jest, spyOn, test } from "bun:test";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import { focusManager, notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { ApiError, api } from "../api/client";
import { useEventFeed } from "../api/event-feed";
import { liveSocketFor } from "../api/live-socket";
import { oneTaskNotifications } from "../api/notify-scheduler";
import type { LiveServerFrame } from "../api/types";
import { GitHubLink } from "../features/issue/GitHubLink";
import { Unfurl } from "../features/refs/Unfurl";
import { quietConsoleError } from "./act-warnings";
import { appQueryClient, inABrowser } from "./app-query-client";
import { realClock, tick } from "./fake-clock";
import { installFakeLiveSockets } from "./live-socket-harness";

const A = "a".repeat(40);
const B = "b".repeat(40);
const C = "c".repeat(40);
const REPO = "acme/matrix";
const NUMBER = 7;
const URL = `https://github.com/${REPO}/pull/${NUMBER}`;
const mixedCaseURL = `https://github.com/AcMe/MaTrIx/pull/${NUMBER}`;
const PULL_PATH = `repos/${REPO}/pulls/${NUMBER}`;
const UNFURL_PATH = `repos/${REPO}/issues/${NUMBER}`;
const MINUTE = 60_000;
const VISIBLE_WINDOW = 10 * MINUTE;
const FALLBACK_WINDOW = 10 * MINUTE;
const FRESH_WINDOW = 15_000;
const baseline = process.env.DISPATCH_GITHUB_MATRIX === "base";
const filterNotices = !baseline && process.env.DISPATCH_GITHUB_MATRIX !== "frozen";
const residualMinutes = [1, 3, 6, 10, 15, 30] as const;
type ResidualMinutes = (typeof residualMinutes)[number];
const newsOffsets = [2_000, 10_000, 20_000, 28_000] as const;
type NewsCase = `${"focus" | "notice"}-news-${(typeof newsOffsets)[number]}`;

type Check = "empty" | "pending" | "success" | "failure";
type PullState = "open" | "merged" | "closed";
type Timing =
  | "control"
  | "early-ci-fails"
  | "ci-without-dispatch-event"
  | "head-lag"
  | "finalization-lag"
  | "merge-without-finalized"
  | "failed-pull-read"
  | "failed-check-read"
  | "age"
  | "busy-ci"
  | "busy-with-durable"
  | "settled-idle"
  | "never-settles"
  | "visible-focus"
  | "short-focus"
  | "warm-mount"
  | "burst-ci"
  | "whole-with-unrecorded-failure"
  | "warm-whole"
  | "whole-then-focus"
  | "whole-to-incomplete"
  | "lost-whole"
  | "two-cards"
  | "hidden"
  | "rapid-ci"
  | "old-head-event"
  | "age-reopen"
  | "rate-limit"
  | "retry-with-notice"
  | "remount-after-notice"
  | `${"residual" | "settled"}-${ResidualMinutes}`
  | (typeof roundElevenCases)[number]
  | (typeof roundTwelveCases)[number]
  | (typeof roundFourteenCases)[number]
  | (typeof roundFifteenCases)[number]
  | (typeof storedRecordCases)[number]
  | (typeof coldMixedCases)[number]
  | NewsCase;
const roundElevenCases = [
  "trigger-burst",
  "unchanged-trigger-burst",
  "same-pull-alias",
  "tight-mixed",
  "whole-false-during-read",
  "accepted-then-former-head",
  "lost-reopen-signal",
  "pull-without-notice",
] as const;
const roundTwelveCases = [
  "case-unfurls",
  "obsolete-check-in-ready-batch",
  "check-resumes-after-missed-slots",
  "mixed-check-sources",
] as const;
const roundFourteenCases = ["pagination-cooldown", "cached-workflow"] as const;
const roundFifteenCases = ["mixed-loss", "workflow-prefix-invalidation"] as const;
const storedRecordCases = ["stored-flap", "stored-confirmed", "stored-flap-then-notice"] as const;
const coldMixedCases = ["cold-mixed-manual", "cold-mixed-check-sources"] as const;
type CardObservation = {
  link: string | null;
  state: string;
  checks: string;
  observedHead: string;
  unfurl: string | null;
};
type Entry = { body: string; validated: number; stale: boolean };
type Hit = {
  path: string;
  proxy: "stored" | "cache" | "upstream" | "kept";
  upstream?: 200 | 304 | 503;
  cacheControl: string | undefined;
  source: string | undefined;
  at: number;
  chargedBody?: string;
  reader?: "other";
};
type CheckFetch = { at: number; verify: boolean; from: number };
type VerdictChange = {
  at: number;
  verdict: string;
  whole: boolean | undefined;
  verifyPending: boolean | undefined;
};

class ProxyModel {
  readonly hits: Hit[] = [];
  readonly cache = new Map<string, Entry>();
  readonly checks = new Map<string, { state: Check; revision: number; whole: boolean }>([
    [A, { state: "pending", revision: 1, whole: false }],
    [B, { state: "empty", revision: 1, whole: false }],
    [C, { state: "failure", revision: 1, whole: false }],
  ]);
  readonly fail = new Map<string, "error" | "keep" | "rate">();
  missingFailure = false;
  head = A;
  state: PullState = "open";
  revision = 0;
  storedPull = false;
  updatedAt = Date.now();

  updatePull(head: string, state: PullState): void {
    this.head = head;
    this.state = state;
    this.updatedAt = Date.now();
    this.revision += 1;
  }

  result(head: string, state: Check, whole = false): void {
    const revision = (this.checks.get(head)?.revision ?? 0) + 1;
    this.checks.set(head, { state, revision, whole });
  }

  invalidate(head: string, state?: PullState) {
    for (const [path, entry] of this.cache) {
      if (
        path.includes(`/commits/${head}/`) ||
        path.includes(`head_sha=${head}`) ||
        (state !== undefined && path === PULL_PATH)
      )
        entry.stale = true;
    }
  }

  body(path: string, stored = false): object {
    if (path === PULL_PATH || path.toLowerCase() === UNFURL_PATH) {
      const title = `Pull ${this.head[0].toUpperCase()} v${this.revision} ${this.state}`;
      const state = this.state === "open" ? "open" : "closed";
      return path === PULL_PATH
        ? {
            title,
            head: { sha: this.head },
            state,
            merged: this.state === "merged",
            updated_at: new Date(this.updatedAt).toISOString(),
          }
        : {
            title: `Unfurl ${title}`,
            body: "",
            state,
            pull_request: {
              merged_at: this.state === "merged" ? new Date(this.updatedAt).toISOString() : null,
            },
          };
    }
    const parts = path.match(
      /\/commits\/([abc]+)\/check-runs\?|\/actions\/runs\?head_sha=([abc]+)/
    );
    const head = parts?.[1] ?? parts?.[2];
    if (head === undefined || head.length !== 40 || !path.endsWith("per_page=100&page=1"))
      throw Error(`unexpected real card request: ${path}`);
    const check = this.checks.get(head);
    if (check === undefined) throw Error(`unseeded head ${head}`);
    if (parts?.[2]) return { total_count: 0, workflow_runs: [] };
    return {
      check_runs:
        check.state === "empty"
          ? []
          : [
              {
                id: check.revision,
                name: `build ${check.revision}`,
                status: check.state === "pending" ? "in_progress" : "completed",
                conclusion: check.state === "pending" ? null : check.state,
              },
              ...(this.missingFailure && !stored && head === A
                ? [
                    {
                      id: 1000,
                      name: "unrecorded check",
                      status: "completed",
                      conclusion: "failure",
                    },
                  ]
                : []),
            ],
    };
  }

  prime(path: string): void {
    this.cache.set(path, {
      body: JSON.stringify(this.body(path)),
      validated: Date.now(),
      stale: false,
    });
  }

  read(
    pathWithSlash: string,
    init?: { readonly headers?: Readonly<Record<string, string>> }
  ): Promise<Response> {
    const path = pathWithSlash.replace(/^\/+/, "");
    const now = Date.now();
    const cacheControl = init?.headers?.["Cache-Control"];
    const source = init?.headers?.["X-Dispatch-Source"];
    const forced =
      cacheControl
        ?.toLowerCase()
        .split(",")
        .some((part) => part.trim() === "no-cache") ?? false;
    const body = JSON.stringify(this.body(path));
    const head = path.match(/\/commits\/([abc]+)\/check-runs\?|head_sha=([abc]+)/);
    const stored =
      (path === PULL_PATH && this.storedPull) ||
      (head !== null && this.checks.get(head[1] ?? head[2])?.whole === true);
    const seen = (proxy: Hit["proxy"], upstream?: Hit["upstream"]) =>
      this.hits.push({
        path,
        proxy,
        upstream,
        cacheControl,
        source,
        at: now,
        ...(upstream === 200 ? { chargedBody: body } : {}),
      });
    const reply = (json: string, headers: HeadersInit) =>
      Promise.resolve(new Response(json, { headers }));
    if (source !== "github" && stored) {
      seen("stored");
      return reply(JSON.stringify(this.body(path, true)), { "X-Dispatch-Source": "stored" });
    }
    const githubHeaders = {
      "X-Dispatch-Source": "github",
      ...(source === "github" && head !== null
        ? { "X-Dispatch-Record": stored ? "whole" : "partial" }
        : {}),
    };
    const held = this.cache.get(path);
    if (!forced && held !== undefined && !held.stale && now - held.validated < FRESH_WINDOW) {
      seen("cache");
      return reply(held.body, githubHeaders);
    }
    const fail = this.fail.get(path);
    if (fail !== undefined) {
      this.fail.delete(path);
      if (fail === "rate") {
        seen("upstream", 503);
        return Promise.reject(new ApiError(503, { code: "GITHUB_RATE_LIMITED" }, 12 * MINUTE));
      }
      if (
        fail === "keep" &&
        held !== undefined &&
        !held.stale &&
        now - held.validated <= FALLBACK_WINDOW
      ) {
        seen("kept", 503);
        return reply(held.body, {
          ...githubHeaders,
          Age: String(Math.max(1, Math.floor((now - held.validated) / 1_000))),
        });
      }
      seen("upstream", 503);
      return Promise.reject(new Error("fake GitHub upstream 503 with no usable kept answer"));
    }
    if (held?.body !== body && head?.[1]) {
      const paired = this.cache.get(
        `repos/${REPO}/actions/runs?head_sha=${head[1]}&per_page=100&page=1`
      );
      if (paired !== undefined) paired.stale = true;
    }
    seen("upstream", held?.body === body ? 304 : 200);
    this.cache.set(path, { body, validated: now, stale: false });
    return reply(body, githubHeaders);
  }
}

function Feed({ children }: { children: ReactNode }) {
  useEventFeed();
  return children;
}

function mountUnfurl(name: Timing) {
  return ["finalization-lag", "merge-without-finalized", "failed-pull-read", "warm-mount"].includes(
    name
  );
}

function tally(hits: readonly Hit[]) {
  return {
    proxy: hits.length,
    github: hits.filter((hit) => hit.upstream !== undefined).length,
    charged200: hits.filter((hit) => hit.upstream === 200).length,
    free304: hits.filter((hit) => hit.upstream === 304).length,
    upstream503: hits.filter((hit) => hit.upstream === 503).length,
    stored: hits.filter((hit) => hit.proxy === "stored").length,
    fresh: hits.filter((hit) => hit.proxy === "cache").length,
    kept: hits.filter((hit) => hit.proxy === "kept").length,
    pull: hits.filter((hit) => hit.path === PULL_PATH).length,
    lists: hits.filter(
      (hit) => hit.path.includes("/check-runs?") || hit.path.includes("/actions/runs?")
    ).length,
    unfurl: hits.filter((hit) => hit.path.toLowerCase() === UNFURL_PATH).length,
  };
}

const cases: Timing[] = [
  "control",
  "early-ci-fails",
  "ci-without-dispatch-event",
  "head-lag",
  "finalization-lag",
  "merge-without-finalized",
  "failed-pull-read",
  "failed-check-read",
  "age",
  "busy-ci",
  "busy-with-durable",
  "settled-idle",
  "never-settles",
  "visible-focus",
  "short-focus",
  "warm-mount",
  "burst-ci",
  "whole-with-unrecorded-failure",
  "warm-whole",
  "whole-then-focus",
  "whole-to-incomplete",
  "lost-whole",
  "two-cards",
  "hidden",
  "rapid-ci",
  "old-head-event",
  "age-reopen",
  "rate-limit",
  "retry-with-notice",
  "remount-after-notice",
  ...roundElevenCases,
  ...roundTwelveCases,
  ...roundFourteenCases,
  ...roundFifteenCases,
  ...storedRecordCases,
  ...coldMixedCases,
  ...residualMinutes.map((minute): Timing => `residual-${minute}`),
  ...residualMinutes.map((minute): Timing => `settled-${minute}`),
  ...newsOffsets.flatMap((offset): NewsCase[] => [`focus-news-${offset}`, `notice-news-${offset}`]),
];

test.each(cases)("GitHub card comparison %s", (name) =>
  inABrowser(async () => {
    jest.useFakeTimers();
    const sockets = installFakeLiveSockets();
    let heartbeat: number | undefined;
    const errors = quietConsoleError();
    const client = appQueryClient();
    const fake = new ProxyModel();
    // Every check-list refresh and every change of the card's check answer, for the floor and the
    // verdict timeline below. A refresh that starts while the answer owes a verification is marked.
    const checkFetches: CheckFetch[] = [];
    const verdictChanges: VerdictChange[] = [];
    const stopWatch = client.getQueryCache().subscribe((cacheEvent) => {
      if (cacheEvent.type !== "updated" || cacheEvent.query.queryKey[0] !== "github-link-checks")
        return;
      const cached = cacheEvent.query.state.data as
        | string
        | { verdict?: string; whole?: boolean; verifyPending?: boolean }
        | undefined;
      const data = typeof cached === "string" ? undefined : cached;
      const verdict = typeof cached === "string" ? cached : data?.verdict;
      if (cacheEvent.action.type === "fetch") {
        checkFetches.push({
          at: Date.now(),
          verify: data?.verifyPending === true,
          from: fake.hits.length,
        });
      } else if (cacheEvent.action.type === "success" && verdict !== undefined) {
        const last = verdictChanges.at(-1);
        if (
          last?.verdict !== verdict ||
          last.whole !== data?.whole ||
          last.verifyPending !== data?.verifyPending
        ) {
          verdictChanges.push({
            at: Date.now(),
            verdict,
            whole: data?.whole,
            verifyPending: data?.verifyPending,
          });
        }
      }
    });
    const probesStoredRecord = storedRecordCases.some((row) => row === name);
    const startsSettled =
      probesStoredRecord ||
      name.startsWith("settled-") ||
      [
        "visible-focus",
        "short-focus",
        "age",
        "warm-mount",
        "age-reopen",
        "lost-whole",
        "lost-reopen-signal",
        "pull-without-notice",
      ].includes(name);
    if (startsSettled) fake.result(A, "success");
    if (name === "lost-reopen-signal") fake.result(A, "success", true);
    if (["busy-ci", "busy-with-durable", "burst-ci", "rapid-ci"].includes(name))
      fake.storedPull = true;
    if (name === "age") fake.updatePull(A, "merged");
    if (name === "warm-mount") {
      fake.prime(PULL_PATH);
      fake.prime(UNFURL_PATH);
      fake.updatePull(A, "merged");
    }
    const coldMixed = coldMixedCases.some((row) => row === name);
    if (coldMixed) {
      const check = `repos/${REPO}/commits/${A}/check-runs?per_page=100&page=1`;
      const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`;
      const read = fake.read.bind(fake);
      fake.result(A, "success", true);
      if (name === "cold-mixed-manual") {
        let metadataReady = false;
        const body = fake.body.bind(fake);
        fake.body = (path, stored = false) => {
          if (path === check)
            return {
              check_runs: [
                { id: 20, name: "Build", status: "completed", conclusion: "success" },
                {
                  id: 21,
                  name: "Manual",
                  status: "completed",
                  conclusion: "failure",
                  check_suite: { id: 99 },
                  app: { id: 15368 },
                },
              ],
            };
          if (path === workflow && metadataReady)
            return {
              total_count: 1,
              workflow_runs: [
                {
                  check_suite_id: 99,
                  event: "workflow_dispatch",
                  path: ".github/workflows/manual.yml",
                },
              ],
            };
          return body(path, stored);
        };
        fake.read = async (path, init) => {
          const response = await read(path, init);
          if (path === workflow && !metadataReady) {
            metadataReady = true;
            fake.invalidate(A);
          }
          return response;
        };
      } else {
        fake.missingFailure = true;
      }
      const readLists = fake.read.bind(fake);
      fake.read = async (path, init) => {
        const response = await readLists(path, init);
        if (path === check && response.headers.get("X-Dispatch-Source") === "stored") {
          fake.result(A, "success", false);
        }
        return response;
      };
    }
    const github = spyOn(api, "githubRest").mockImplementation((path, init) =>
      fake.read(path, init)
    );
    const visibility = Object.getOwnPropertyDescriptor(document, "visibilityState");
    Object.defineProperty(document, "visibilityState", { value: "visible", configurable: true });
    focusManager.setFocused(true);
    const cards = (mounted: boolean) => (
      <QueryClientProvider client={client}>
        <Feed>
          {mounted && (
            <div data-testid="link">
              <GitHubLink link={{ kind: "github_pr", url: URL }} />
            </div>
          )}
          {name === "two-cards" && <GitHubLink link={{ kind: "github_pr", url: URL }} />}
          {name === "same-pull-alias" && (
            <div data-testid="alias">
              <GitHubLink link={{ kind: "github_pr", url: `${URL}/?tab=checks` }} />
            </div>
          )}
          {mountUnfurl(name) && (
            <div data-testid="unfurl">
              <Unfurl body={URL} />
            </div>
          )}
          {name === "case-unfurls" && (
            <>
              <div data-testid="unfurl">
                <Unfurl body={URL} />
              </div>
              <div data-testid="mixed-case-unfurl">
                <Unfurl body={mixedCaseURL} />
              </div>
            </>
          )}
        </Feed>
      </QueryClientProvider>
    );
    const view = render(cards(true));
    const inspect = (): CardObservation => ({
      link: view.getByTestId("link").textContent,
      state:
        ["open", "closed", "merged"].find((word) =>
          Array.from(view.getByTestId("link").querySelectorAll("span")).some(
            (span) => span.textContent === word
          )
        ) ?? "absent",
      checks:
        view
          .getByTestId("link")
          .textContent?.match(/checks: (no checks yet|pending|success|failure|unavailable)/)?.[1] ??
        "absent",
      observedHead:
        (client.getQueryData<{ head?: { sha: string } }>(["github-link", URL])?.head?.sha ??
          "")[0] ?? "absent",
      unfurl: view.queryByTestId("unfurl")?.textContent ?? null,
    });
    const visible = () => expect(document.visibilityState).toBe("visible");
    try {
      visible();
      let socket = sockets.latest();
      act(() => socket.open());
      let { sub } = socket.subscribed("events");
      const deliver = (frame: object) => act(() => socket.receive(frame as LiveServerFrame));
      deliver({ type: "events_start", sub, since: "0", replay_complete: false });
      heartbeat = window.setInterval(
        () => socket.receive({ type: "heartbeat", round_trip_ms: 0 }),
        10_000
      );
      let id = 0;
      const event = (type: string, payload: object) => {
        id += 1;
        deliver({
          type: "event",
          sub,
          id: String(id),
          event: {
            type,
            id,
            seq: id,
            actor: { kind: "system", id: "matrix" },
            issue_key: "CORE-1",
            project: "CORE",
            time: new Date().toISOString(),
            payload,
          },
        });
      };
      const check = (head: string) =>
        event("check.state_changed", {
          issue: "CORE-1",
          repo: REPO,
          head,
          pull_requests: [NUMBER],
          pull_request_refs: [{ repo: REPO, number: NUMBER }],
          check_artifact_id: null,
          check: null,
          check_version: null,
          checks: [],
          state: null,
          reason: "",
          roles: [],
          results: [],
          ci_case: "",
          serial: id + 1,
        });
      const finalized = () =>
        event("pull_request.finalized", {
          repository: REPO,
          number: NUMBER,
          head: A,
          merge: B,
          state: "merged",
          protected: true,
          base: "main",
        });
      let frames = 0;
      const verdictsSent = new Map<string, string>();
      const waiting = new Map<string, { state?: PullState; completeness?: boolean }>();
      const verdictOf = (head: string) => {
        const check = fake.checks.get(head);
        return `${check?.state}/${check?.whole}`;
      };
      const notice = (head: string, state?: PullState, completeness?: boolean) => {
        if (filterNotices) fake.invalidate(head, state);
        const prior = waiting.get(head);
        if (prior !== undefined) {
          if (state !== undefined) prior.state = state;
          if (completeness !== undefined) prior.completeness = completeness;
          return;
        }
        const batch = { state, completeness };
        waiting.set(head, batch);
        setTimeout(() => {
          waiting.delete(head);
          const verdict = verdictOf(head);
          if (filterNotices && batch.state === undefined && verdictsSent.get(head) === verdict)
            return;
          if (batch.state === undefined) verdictsSent.set(head, verdict);
          frames += 1;
          if (!baseline)
            deliver({
              type: "github_head_changed",
              sub,
              repo: REPO,
              number: NUMBER,
              head,
              state: batch.state,
              whole:
                batch.completeness ??
                (fake.checks.get(head)?.whole === true && batch.state === undefined
                  ? true
                  : undefined),
            });
        }, 10_000);
      };
      await tick(100, 100);
      const started = Date.now();
      const initial = inspect();
      expect(fake.hits.some((hit) => hit.path === PULL_PATH)).toBe(true);
      expect(initial.observedHead).toBe("a");
      expect(initial.link).toContain("Pull A");
      if (!coldMixed) expect(initial.checks).toBe(startsSettled ? "success" : "pending");
      if (mountUnfurl(name)) expect(initial.unfurl).toContain("Unfurl Pull A");
      const at = async (offset: number) => {
        const remaining = started + offset - Date.now();
        if (remaining < 0) throw Error(`crossed checkpoint ${offset} in ${name}`);
        await tick(remaining, 500);
      };
      let intermediate: CardObservation | undefined;
      let recovery: number | null = null;
      let observedFor: number | undefined;
      let residualAppearance: number | undefined;
      let lastListBeforeFailure: number | undefined;
      let focusedVerdict: string | undefined;
      let firstRateAt: number | undefined;
      let earlyRetryReads: number | undefined;
      let adjacentReads: { pull: number | undefined; checks: number | undefined } | undefined;
      let releasedCompleteness: boolean | undefined;
      let shortestGaps:
        | { pull: number | null; checkRuns: number | null; workflowRuns: number | null }
        | undefined;
      let unfurlMountCharges: number | undefined;
      let obsoleteReads: number | undefined;
      let newsWait: number | undefined;
      let checksAfterShow: number[] | undefined;
      let upstreamGaps: Record<string, number | null> | undefined;
      let trace: string[] | undefined;
      let stopTrace: (() => void) | undefined;
      let verified: CardObservation | undefined;
      let invalidatedAfterUpstream: boolean | undefined;
      const checkPath = `repos/${REPO}/commits/${A}/check-runs?per_page=100&page=1`;
      const listReads = () => fake.hits.filter((hit) => hit.path === checkPath);
      const changeVisibility = (state: "visible" | "hidden") => {
        Object.defineProperty(document, "visibilityState", { value: state, configurable: true });
        act(() => {
          focusManager.setFocused(state === "visible");
          window.dispatchEvent(new Event("visibilitychange"));
        });
      };
      const shortestGap = (path: string) => {
        const times = fake.hits.filter((hit) => hit.path === path).map((hit) => hit.at);
        return times.length < 2
          ? null
          : Math.min(...times.slice(1).map((time, index) => time - times[index]));
      };
      const behind = () => {
        deliver({ type: "ended", sub, reason: "behind" });
        ({ sub } = socket.subscribed("events"));
        deliver({ type: "events_start", sub, since: "0", replay_complete: true });
      };

      switch (name) {
        case "cold-mixed-manual":
        case "cold-mixed-check-sources":
          await at(29_500);
          intermediate = inspect();
          await at(31_000);
          verified = inspect();
          break;
        case "control":
          await at(2_000);
          fake.result(A, "success");
          check(A);
          break;
        case "early-ci-fails":
          await at(2_000);
          fake.updatePull(B, "open");
          check(B);
          await at(8_000);
          intermediate = inspect();
          await at(45_000);
          fake.result(B, "failure");
          notice(B);
          break;
        case "ci-without-dispatch-event":
          await at(45_000);
          fake.result(A, "success");
          notice(A);
          break;
        case "head-lag":
          fake.result(B, "success");
          await at(2_000);
          check(B);
          await at(7_000);
          fake.updatePull(B, "open");
          break;
        case "finalization-lag":
          await at(2_000);
          finalized();
          await at(7_000);
          fake.updatePull(A, "merged");
          break;
        case "merge-without-finalized":
          await at(45_000);
          fake.updatePull(A, "merged");
          notice(A, "merged");
          break;
        case "failed-pull-read":
          await at(2_000);
          fake.updatePull(A, "merged");
          fake.cache.delete(PULL_PATH);
          fake.fail.set(PULL_PATH, "error");
          finalized();
          await at(8_000);
          intermediate = inspect();
          break;
        case "failed-check-read": {
          await at(2_000);
          fake.result(A, "success");
          const path = `repos/${REPO}/commits/${A}/check-runs?per_page=100&page=1`;
          fake.cache.delete(path);
          fake.fail.set(path, "error");
          check(A);
          break;
        }
        case "age":
          await at(2_000);
          fake.updatePull(A, "merged");
          fake.fail.set(PULL_PATH, "keep");
          // The kept pull already says merged. Its title can update only if Age starts a reread.
          finalized();
          break;
        case "rapid-ci":
          for (let number = 0; number < 60; number += 1) {
            await at(2_000 + number * 10_000);
            const last = number === 59;
            fake.result(A, last ? "success" : "pending", last);
            notice(A);
          }
          break;
        case "old-head-event":
          fake.result(B, "success");
          await at(2_000);
          notice(B, "open");
          await at(13_000);
          check(A);
          await at(17_000);
          fake.updatePull(B, "open");
          break;
        case "remount-after-notice":
          await at(1_000);
          view.rerender(cards(false));
          fake.updatePull(A, "merged");
          notice(A, "merged");
          await at(12_000);
          view.rerender(cards(true));
          await at(35_000);
          intermediate = inspect();
          break;
        case "age-reopen":
        case "lost-whole":
          await at(2_000);
          if (name === "lost-whole") {
            fake.result(A, "success", true);
            fake.missingFailure = true;
            fake.invalidate(A);
          } else fake.result(A, "failure");
          act(() => socket.drop(LIVE_SOCKET_MAX_AGE_CLOSE));
          socket = sockets.latest();
          act(() => socket.open());
          ({ sub } = socket.subscribed("events"));
          deliver({ type: "events_start", sub, since: "0", replay_complete: true });
          await at(35_000);
          intermediate = inspect();
          // A pass entirely from the stored record is verified once the floor allows.
          if (name === "lost-whole") {
            await at(65_000);
            verified = inspect();
          }
          break;
        case "stored-flap":
        case "stored-confirmed":
        case "stored-flap-then-notice": {
          await at(2_000);
          notice(A);
          await at(26_000);
          if (name === "stored-confirmed") {
            const record = fake.checks.get(A);
            if (record === undefined) throw new Error("missing stored head");
            record.whole = true;
          } else {
            fake.result(A, "success", true);
            notice(A);
          }
          behind();
          await at(31_000);
          if (!baseline) {
            const stored = fake.hits.filter(
              (hit) => hit.at >= started + 26_000 && hit.proxy === "stored"
            );
            expect(stored.map(({ path, at }) => [path, at - started])).toEqual([
              [checkPath, 30_001],
              [`repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`, 30_001],
            ]);
          }
          if (name !== "stored-confirmed") {
            fake.result(A, "success", false);
            notice(A);
          }
          await at(39_000);
          expect(frames).toBe(baseline && name !== "stored-confirmed" ? 2 : 1);
          await at(61_000);
          verified = inspect();
          if (name !== "stored-confirmed") fake.missingFailure = true;
          await at(91_000);
          intermediate = inspect();
          if (name === "stored-flap-then-notice") {
            await at(105_000);
            fake.result(A, "failure", false);
            notice(A);
            await at(116_000);
            expect(frames).toBe(baseline ? 3 : 2);
          }
          break;
        }
        case "rate-limit": {
          await at(1_000);
          fake.fail.set(checkPath, "rate");
          await at(302_000);
          const rate = listReads().find((hit) => hit.upstream === 503);
          if (rate === undefined)
            throw Error("the periodic check did not reach the rate-limit control");
          firstRateAt = rate.at - started;
          await at(firstRateAt + 12 * MINUTE - 1_000);
          if (filterNotices) expect(fake.hits.filter((hit) => hit.at > rate.at)).toHaveLength(0);
          fake.result(A, "failure");
          await at(firstRateAt + 12 * MINUTE + 40_000);
          break;
        }
        case "retry-with-notice": {
          await at(1_000);
          fake.fail.set(checkPath, "rate");
          // This first notice prompts a read before the rate-limited interval starts.
          notice(A);
          await at(52_000);
          const rate = listReads().find((hit) => hit.upstream === 503);
          fake.result(A, "failure");
          notice(A);
          check(A);
          await at(70_000);
          act(() => window.dispatchEvent(new Event("focus")));
          view.rerender(cards(false));
          await at(72_000);
          view.rerender(cards(true));
          await at(74_000);
          await at(13 * MINUTE);
          if (rate !== undefined) {
            firstRateAt = rate.at - started;
            earlyRetryReads = fake.hits.filter(
              (hit) => hit.at > rate.at && hit.at < rate.at + 12 * MINUTE
            ).length;
          }
          break;
        }
        case "hidden":
          await at(1_000);
          Object.defineProperty(document, "visibilityState", {
            value: "hidden",
            configurable: true,
          });
          act(() => {
            focusManager.setFocused(false);
            window.dispatchEvent(new Event("visibilitychange"));
          });
          break;
        case "check-resumes-after-missed-slots": {
          const showAt = 13 * MINUTE;
          await at(1_000);
          changeVisibility("hidden");
          await at(showAt);
          fake.result(A, "failure");
          changeVisibility("visible");
          await at(15 * MINUTE + 2_000);
          checksAfterShow = listReads()
            .filter((hit) => hit.at >= started + showAt)
            .map((hit) => hit.at - started - showAt);
          break;
        }
        case "two-cards":
          break;
        case "burst-ci":
          for (let number = 0; number < 20; number += 1) {
            await at(4_000 + number * 5_000);
            const last = number === 19;
            fake.result(A, last ? "success" : "pending", last);
            notice(A);
          }
          break;
        case "busy-ci":
        case "busy-with-durable":
          for (let number = 0; number < 20; number += 1) {
            await at(2_000 + number * 23_000);
            const last = number === 19;
            fake.result(A, last ? "success" : "pending", last);
            notice(A);
            if (name === "busy-with-durable") check(A);
          }
          break;
        case "trigger-burst":
        case "unchanged-trigger-burst":
          for (let cycle = 0; cycle < 120; cycle++) {
            await at(2_000 + cycle * 30_000);
            if (name === "trigger-burst") fake.updatePull(A, "open");
            act(() => window.dispatchEvent(new Event("focus")));
            changeVisibility("hidden");
            await tick(100, 100);
            changeVisibility("visible");
            if (name === "trigger-burst") fake.result(A, cycle % 2 === 0 ? "pending" : "success");
            notice(A);
          }
          await at(60 * MINUTE);
          shortestGaps = {
            pull: shortestGap(PULL_PATH),
            checkRuns: shortestGap(checkPath),
            workflowRuns: shortestGap(
              `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`
            ),
          };
          break;
        case "tight-mixed": {
          await at(2_000);
          fake.result(A, "failure");
          notice(A);
          await at(11_900);
          fake.updatePull(A, "open");
          act(() => window.dispatchEvent(new Event("focus")));
          await at(35_000);
          const pull = fake.hits.find(
            (hit) => hit.path === PULL_PATH && hit.at >= started + 11_900
          );
          adjacentReads = {
            pull: pull?.at,
            checks: listReads().find((hit) => hit.at >= started + 11_900)?.at,
          };
          break;
        }
        case "accepted-then-former-head":
          await at(2_000);
          notice(A, "open");
          await at(28_000);
          expect(inspect().observedHead).toBe("a");
          await at(61_000);
          fake.result(B, "success");
          fake.updatePull(B, "open");
          act(() => window.dispatchEvent(new Event("focus")));
          await at(67_000);
          intermediate = inspect();
          if (!baseline) expect(intermediate.observedHead).toBe("b");
          await at(72_000);
          fake.updatePull(C, "open");
          check(C);
          break;
        case "whole-false-during-read": {
          const hold = Promise.withResolvers<void>();
          let held = false;
          const read = fake.read.bind(fake);
          if (!baseline) {
            fake.read = async (path, init) => {
              const result = read(path, init);
              if (
                !held &&
                path === checkPath &&
                init?.headers?.["X-Dispatch-Source"] === "github"
              ) {
                held = true;
                await hold.promise;
              }
              return result;
            };
          }
          await at(2_000);
          fake.result(A, "success", true);
          notice(A);
          await at(32_000);
          if (!baseline) expect(held).toBe(true);
          fake.result(A, "success");
          notice(A);
          await at(44_000);
          if (!baseline) expect(inspect().checks).toBe("pending");
          hold.resolve();
          await at(50_000);
          releasedCompleteness = client.getQueryData<{ whole?: boolean }>([
            "github-link-checks",
            URL,
            A,
          ])?.whole;
          expect(inspect().checks).toBe("success");
          fake.missingFailure = true;
          break;
        }
        case "lost-reopen-signal":
          await at(10_000);
          fake.result(A, "success");
          fake.missingFailure = true;
          fake.invalidate(A);
          await at(30 * MINUTE);
          intermediate = inspect();
          break;
        case "pull-without-notice":
          await at(2_000);
          fake.updatePull(A, "merged");
          break;
        case "same-pull-alias":
          break;
        case "case-unfurls":
          expect([initial.unfurl, view.getByTestId("mixed-case-unfurl").textContent]).toEqual([
            "Unfurl Pull A v0 open",
            "Unfurl Pull A v0 open",
          ]);
          unfurlMountCharges = tally(
            fake.hits.filter((hit) => hit.path.toLowerCase() === UNFURL_PATH)
          ).charged200;
          break;
        case "mixed-check-sources": {
          const read = fake.read.bind(fake);
          fake.read = async (path, init) => {
            const response = await read(path, init);
            if (path === checkPath && response.headers.get("X-Dispatch-Source") === "stored") {
              fake.result(A, "success", false);
            }
            return response;
          };
          await at(26_000);
          fake.result(A, "success", true);
          fake.missingFailure = true;
          deliver({ type: "ended", sub, reason: "behind" });
          ({ sub } = socket.subscribed("events"));
          deliver({ type: "events_start", sub, since: "0", replay_complete: true });
          break;
        }
        case "pagination-cooldown": {
          // Workflow pages 1 and 2 each answer after 16 s, inside the upstream and proxy deadlines.
          // A socket gap asks for a refresh while the card still waits for page 1.
          const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=`;
          const read = fake.read.bind(fake);
          const body = fake.body.bind(fake);
          const firstPage = Promise.withResolvers<void>();
          const secondPage = Promise.withResolvers<void>();
          let firstHeld = false;
          let secondHeld = false;
          const steps: string[] = [];
          trace = steps;
          stopTrace = client.getQueryCache().subscribe((cacheEvent) => {
            if (
              cacheEvent.type !== "updated" ||
              !["fetch", "success", "error"].includes(cacheEvent.action.type)
            )
              return;
            steps.push(
              `${Date.now() - started} ${String(cacheEvent.query.queryKey[0])} ${cacheEvent.action.type}`
            );
          });
          fake.body = (path, stored = false) => {
            const runs = (from: number) =>
              Array.from({ length: 100 }, (_, index) => ({ id: from + index }));
            if (path === `${workflow}1`) return { total_count: 200, workflow_runs: runs(1) };
            if (path === `${workflow}2`) return { total_count: 200, workflow_runs: runs(101) };
            if (path === `${workflow}3`) return { total_count: 200, workflow_runs: [] };
            return body(path, stored);
          };
          fake.read = async (path, init) => {
            const reply = read(path, init);
            const hit = fake.hits.at(-1);
            steps.push(
              `${Date.now() - started} request ${path.replace(`repos/${REPO}/`, "")} ${hit?.proxy} ${hit?.upstream ?? ""}`
            );
            if (path === `${workflow}1` && !firstHeld) {
              firstHeld = true;
              await firstPage.promise;
            } else if (path === `${workflow}2` && !secondHeld) {
              secondHeld = true;
              await secondPage.promise;
            }
            return reply;
          };
          await at(2_000);
          fake.result(A, "failure");
          notice(A);
          await at(32_000);
          expect(firstHeld).toBe(true);
          await at(43_000);
          behind();
          await at(46_000);
          firstPage.resolve();
          await tick(0);
          await at(60_000);
          expect(secondHeld).toBe(true);
          await at(62_000);
          secondPage.resolve();
          await tick(0);
          await at(100_000);
          intermediate = inspect();
          break;
        }
        case "cached-workflow": {
          // The proxy answers the first pass with stored check runs and a three-second-old cached
          // workflow page that lacks a new manual workflow run. GitHub's check runs include that
          // run's failed check, which the card leaves out once it reads the run's event.
          const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`;
          const read = fake.read.bind(fake);
          const body = fake.body.bind(fake);
          let manualRun = false;
          fake.body = (path, stored = false) => {
            if (manualRun && path === workflow) {
              return {
                total_count: 1,
                workflow_runs: [
                  {
                    check_suite_id: 99,
                    event: "workflow_dispatch",
                    path: ".github/workflows/manual.yml",
                  },
                ],
              };
            }
            if (manualRun && path === checkPath) {
              return {
                check_runs: [
                  {
                    id: 50,
                    name: "Build",
                    status: "completed",
                    conclusion: "success",
                    check_suite: { id: 42 },
                  },
                  ...(stored
                    ? []
                    : [
                        {
                          id: 51,
                          name: "Manual",
                          status: "completed",
                          conclusion: "failure",
                          check_suite: { id: 99 },
                        },
                      ]),
                ],
              };
            }
            return body(path, stored);
          };
          fake.read = async (path, init) => {
            const response = await read(path, init);
            if (path === checkPath && response.headers.get("X-Dispatch-Source") === "stored")
              fake.result(A, "success", false);
            return response;
          };
          await at(2_000);
          notice(A);
          await at(27_000);
          fake.prime(workflow);
          fake.result(A, "success", true);
          manualRun = true;
          await at(35_000);
          intermediate = inspect();
          await at(65_000);
          verified = inspect();
          break;
        }
        case "mixed-loss": {
          // The reviewer's round-14 probe. The record becomes incomplete just after the proxy answers
          // a check page from it, so the same pass reads the workflow runs from GitHub. A failure
          // that only GitHub lists appears at +60 s, and no notice reports it.
          const read = fake.read.bind(fake);
          fake.read = async (path, init) => {
            const response = await read(path, init);
            if (path === checkPath && response.headers.get("X-Dispatch-Source") === "stored")
              fake.result(A, "success", false);
            return response;
          };
          await at(26_000);
          fake.result(A, "success", true);
          behind();
          await at(35_000);
          intermediate = inspect();
          await at(60_000);
          fake.missingFailure = true;
          break;
        }
        case "workflow-prefix-invalidation": {
          // The reviewer's round-14 probe. Workflow page 1 reaches GitHub. A separate reader then gets
          // changed check runs, which invalidates that page and lists a manual run's metadata, and the
          // record becomes whole, so page 2 comes from it. The manual run's failed check is left out
          // only by a verdict that reads page 1 again.
          const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=`;
          const read = fake.read.bind(fake);
          const body = fake.body.bind(fake);
          let armed = false;
          let manualMetadata = false;
          fake.body = (path, stored = false) => {
            if (armed && path === `${workflow}1`) {
              const runs = Array.from({ length: 100 }, (_, index) => ({
                id: index + 1,
                check_suite_id: index + 1000,
                event: "pull_request",
                path: ".github/workflows/build.yml",
              }));
              if (manualMetadata)
                runs[0] = {
                  id: 1,
                  check_suite_id: 99,
                  event: "workflow_dispatch",
                  path: ".github/workflows/manual.yml",
                };
              return { total_count: 100, workflow_runs: runs };
            }
            if (path === `${workflow}2`) return { total_count: 100, workflow_runs: [] };
            if (armed && path === checkPath)
              return {
                check_runs: [
                  {
                    id: 50,
                    name: "Build",
                    status: "completed",
                    conclusion: "success",
                    check_suite: { id: 42 },
                  },
                  {
                    id: 51,
                    name: "Manual",
                    status: "completed",
                    conclusion: "failure",
                    check_suite: { id: 99 },
                  },
                  ...(manualMetadata
                    ? [
                        {
                          id: 52,
                          name: "Auxiliary",
                          status: "completed",
                          conclusion: "success",
                          check_suite: { id: 98 },
                        },
                      ]
                    : []),
                ],
              };
            return body(path, stored);
          };
          fake.read = async (path, init) => {
            const response = await read(path, init);
            if (armed && path === `${workflow}1` && !manualMetadata) {
              const upstream = fake.hits.at(-1)?.upstream;
              manualMetadata = true;
              await read(checkPath, {
                headers: { "Cache-Control": "no-cache", "X-Dispatch-Source": "github" },
              });
              const other = fake.hits.at(-1);
              if (other !== undefined) other.reader = "other";
              invalidatedAfterUpstream = upstream === 200 && fake.cache.get(path)?.stale === true;
              fake.result(A, "success", true);
            }
            return response;
          };
          await at(27_000);
          fake.result(A, "success", false);
          armed = true;
          behind();
          await at(35_000);
          intermediate = inspect();
          await at(60_001);
          verified = inspect();
          break;
        }
        case "obsolete-check-in-ready-batch": {
          if (!baseline) notifyManager.setScheduler(oneTaskNotifications());
          await at(21_000);
          changeVisibility("hidden");
          notice(A);
          await at(32_000);
          fake.fail.set(checkPath, "rate");
          fake.result(B, "failure");
          fake.updatePull(B, "open");
          check(B);
          await at(33_000);
          changeVisibility("visible");
          act(() => window.dispatchEvent(new Event("focus")));
          await at(70_000);
          intermediate = inspect();
          obsoleteReads = listReads().filter((hit) => hit.at >= started + 33_000).length;
          break;
        }
        case "visible-focus":
        case "short-focus": {
          const focusAt = name === "short-focus" ? 2_000 : 31_000;
          if (name === "short-focus") fake.updatePull(A, "merged");
          await at(focusAt);
          if (name === "visible-focus") fake.updatePull(A, "merged");
          act(() => window.dispatchEvent(new Event("focus")));
          await at(focusAt + 6_000);
          intermediate = inspect();
          break;
        }
        case "whole-with-unrecorded-failure":
        case "warm-whole":
        case "whole-then-focus":
          await at(2_000);
          notice(A);
          await at(72_000);
          fake.result(A, "success", true);
          notice(A);
          if (name === "warm-whole") {
            await at(73_000);
            fake.prime(checkPath);
            fake.prime(`repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`);
            await at(74_000);
          }
          fake.missingFailure = true;
          await at(100_000);
          intermediate = inspect();
          if (name === "whole-then-focus") {
            await at(113_000);
            act(() => window.dispatchEvent(new Event("focus")));
            await at(119_000);
            focusedVerdict = inspect().checks;
            await at(130_000);
            notice(A, "open");
          }
          break;
        case "whole-to-incomplete":
          await at(2_000);
          fake.result(A, "success", true);
          notice(A);
          await at(30_000);
          expect(inspect().checks).toBe("success");
          fake.updatePull(A, "closed");
          fake.result(A, "success");
          notice(A, "closed", false);
          await at(50_000);
          intermediate = inspect();
          fake.missingFailure = true;
          break;
        case "residual-1":
        case "residual-3":
        case "residual-6":
        case "residual-10":
        case "residual-15":
        case "residual-30":
        case "settled-1":
        case "settled-3":
        case "settled-6":
        case "settled-10":
        case "settled-15":
        case "settled-30": {
          await at(2_000);
          notice(A);
          const appear = 12_000 + Number(name.split("-")[1]) * MINUTE;
          await at(appear);
          const state = startsSettled ? "success" : "pending";
          expect(inspect().checks).toBe(state);
          expect(fake.checks.get(A)).toMatchObject({ state, whole: false });
          lastListBeforeFailure = [...fake.hits]
            .reverse()
            .find((hit) => hit.path.includes("/check-runs?"))?.at;
          if (lastListBeforeFailure !== undefined) lastListBeforeFailure -= started;
          fake.missingFailure = true;
          residualAppearance = appear - 12_000;
          while (Date.now() < started + appear + 10 * MINUTE) {
            await tick(500, 500);
            if (inspect().checks === "failure") {
              recovery = Date.now() - started - appear;
              break;
            }
          }
          observedFor = Date.now() - started - appear;
          break;
        }
        case "settled-idle":
        case "never-settles":
        case "warm-mount":
          break;
        default: {
          const [trigger, , offset] = name.split("-");
          const triggerAt = Number(offset);
          await at(triggerAt);
          let sawNews: () => boolean;
          if (trigger === "focus") {
            fake.updatePull(A, "open");
            sawNews = () => inspect().link?.includes("v1") === true;
            act(() => window.dispatchEvent(new Event("focus")));
          } else {
            fake.result(A, "failure");
            fake.invalidate(A);
            sawNews = () => inspect().checks === "failure";
            if (!baseline) {
              frames++;
              deliver({
                type: "github_head_changed",
                sub,
                repo: REPO,
                number: NUMBER,
                head: A,
                whole: false,
              });
            }
          }
          expect(sawNews()).toBe(false);
          const deadline = started + triggerAt + MINUTE;
          await tick(0);
          while (!sawNews() && Date.now() < deadline) await tick(100, 100);
          expect(sawNews()).toBe(true);
          newsWait = Date.now() - started - triggerAt;
          break;
        }
      }

      if (Date.now() < started + VISIBLE_WINDOW) await at(VISIBLE_WINDOW);
      if (name !== "hidden") visible();
      expect(sockets.latest()).toBe(socket);
      expect(socket.readyState).toBe(1);
      const ten = tally(fake.hits);
      // Upstream starts per page path, from the card's own requests: a separate reader's are left out.
      const upstreamGapsOf = (hits: readonly Hit[]) => {
        const starts = new Map<string, number[]>();
        for (const hit of hits) {
          if (hit.upstream !== undefined)
            starts.set(hit.path, [...(starts.get(hit.path) ?? []), hit.at]);
        }
        return Object.fromEntries(
          [...starts].map(([path, times]) => [
            path.replace(`repos/${REPO}/`, ""),
            times.length < 2
              ? null
              : Math.min(...times.slice(1).map((time, index) => time - times[index])),
          ])
        );
      };
      const cardHits = () => fake.hits.filter((hit) => hit.reader === undefined);
      if (
        probesStoredRecord ||
        [
          "mixed-check-sources",
          "pagination-cooldown",
          "cached-workflow",
          ...roundFifteenCases,
        ].includes(name)
      ) {
        upstreamGaps = upstreamGapsOf(cardHits());
      }
      stopTrace?.();
      const chargedReads =
        shortestGaps === undefined
          ? fake.hits
              .filter((hit) => hit.upstream === 200)
              .map(({ path, at, source, chargedBody }) => ({
                path,
                at: at - started,
                source,
                body: chargedBody,
              }))
          : undefined;
      if (name === "rapid-ci") await at(VISIBLE_WINDOW + 10_500);
      const end = inspect();
      if (shortestGaps !== undefined) await at(60 * MINUTE + 2_000);
      const revision120 =
        name === "trigger-burst"
          ? fake.hits.find((hit) => hit.path === PULL_PATH && hit.chargedBody?.includes(" v120 "))
          : undefined;
      const afterBurst =
        shortestGaps === undefined
          ? undefined
          : {
              counts: tally(fake.hits),
              end: inspect(),
              revision120PullAt: revision120 === undefined ? undefined : revision120.at - started,
            };
      let hour: typeof ten | undefined = shortestGaps === undefined ? undefined : ten;
      if (["never-settles", "two-cards", "hidden"].includes(name)) {
        await at(60 * MINUTE);
        expect(sockets.latest()).toBe(socket);
        expect(socket.readyState).toBe(1);
        hour = tally(fake.hits);
        if (name === "hidden" && filterNotices) {
          fake.result(A, "failure");
          Object.defineProperty(document, "visibilityState", {
            value: "visible",
            configurable: true,
          });
          act(() => {
            focusManager.setFocused(true);
            window.dispatchEvent(new Event("visibilitychange"));
          });
          await tick(1_000, 100);
          expect(inspect().checks).toBe("failure");
          expect(tally(fake.hits).lists - hour.lists).toBe(2);
        }
      }
      if (name === "age") expect(fake.hits.some((hit) => hit.proxy === "kept")).toBe(true);
      if (name === "failed-pull-read" || name === "failed-check-read") {
        expect(fake.hits.filter((hit) => hit.upstream === 503)).toHaveLength(1);
      }
      expect(ten.proxy).toBe(ten.stored + ten.fresh + ten.github);
      const pageGaps = upstreamGapsOf(cardHits());
      const otherReaderGaps =
        name === "workflow-prefix-invalidation" ? upstreamGapsOf(fake.hits) : undefined;
      // For each check refresh, the time from the last list request of the refresh before it to its
      // own first list request.
      const refreshGaps: { at: number; verify: boolean; gap: number | null }[] = [];
      let lastListAt: number | undefined;
      checkFetches.forEach((fetch, index) => {
        const pages = fake.hits
          .slice(fetch.from, checkFetches[index + 1]?.from)
          .filter(
            (hit) =>
              hit.reader === undefined &&
              (hit.path.includes("/check-runs?") || hit.path.includes("/actions/runs?"))
          );
        const first = pages[0];
        const lastPage = pages.at(-1);
        if (first === undefined || lastPage === undefined) return;
        refreshGaps.push({
          at: first.at - started,
          verify: fetch.verify,
          gap: lastListAt === undefined ? null : first.at - lastListAt,
        });
        lastListAt = lastPage.at;
      });
      const verdicts = verdictChanges.map((change) => ({ ...change, at: change.at - started }));
      console.log(
        `GITHUB_CARD_MATRIX ${JSON.stringify({
          name,
          initial,
          intermediate,
          verified,
          end,
          ten,
          hour,
          frames,
          residualAppearance,
          recovery,
          observedFor,
          lastListBeforeFailure,
          focusedVerdict,
          firstRateAt,
          earlyRetryReads,
          shortestGaps,
          afterBurst,
          newsWait,
          unfurlMountCharges,
          obsoleteReads,
          checksAfterShow,
          chargedReads,
          releasedCompleteness,
          upstreamGaps,
          pageGaps,
          otherReaderGaps,
          refreshGaps,
          verdicts,
          invalidatedAfterUpstream,
          trace,
          adjacentReads:
            adjacentReads === undefined
              ? undefined
              : {
                  pull: adjacentReads.pull === undefined ? null : adjacentReads.pull - started,
                  checks:
                    adjacentReads.checks === undefined ? null : adjacentReads.checks - started,
                },
        })}`
      );
      if (coldMixed) {
        const expected = name === "cold-mixed-manual" ? "success" : "failure";
        expect(verified?.checks).toBe(expected);
        expect(end.checks).toBe(expected);
        expect(initial.checks).toBe(baseline ? expected : "absent");
        expect(intermediate?.checks).toBe(baseline ? expected : "absent");
        if (!baseline) {
          expect(listReads()[0]).toMatchObject({ proxy: "stored", source: undefined });
          expect(refreshGaps.find((refresh) => refresh.verify)).toMatchObject({
            at: 29_999,
            gap: 30_000,
          });
          expect(verdicts[0]).toMatchObject({ verdict: expected, verifyPending: false });
          expect(verdicts[0]?.at ?? -1).toBeGreaterThanOrEqual(29_999);
        }
      }
      if (!baseline) {
        for (const [path, gap] of Object.entries(pageGaps)) {
          if (gap !== null && (path.includes("check-runs?") || path.includes("actions/runs?")))
            expect(gap, path).toBeGreaterThanOrEqual(30_000);
        }
        for (const refresh of refreshGaps) {
          if (refresh.gap !== null)
            expect(refresh.gap, `check refresh at +${refresh.at} ms`).toBeGreaterThanOrEqual(
              30_000
            );
        }
      }
      if (probesStoredRecord) {
        expect(verified?.checks).toBe("success");
        if (intermediate === undefined)
          throw new Error(`Missing post-verification observation for ${name}`);
        expect(intermediate.checks).toBe(name === "stored-confirmed" ? "success" : "failure");
        expect(end.checks).toBe(intermediate.checks);
        if (!baseline) {
          const afterStored = listReads().filter((hit) => hit.at >= started + 60_000);
          expect(afterStored[0]).toMatchObject({
            at: started + 60_001,
            source: "github",
            cacheControl: "no-cache",
          });
          if (name === "stored-confirmed") {
            expect(verdicts).toContainEqual({
              at: 30_001,
              verdict: "success",
              whole: false,
              verifyPending: true,
            });
            expect(verdicts).toContainEqual({
              at: 60_001,
              verdict: "success",
              whole: true,
              verifyPending: false,
            });
            expect(afterStored).toHaveLength(1);
          } else {
            expect(verdicts.find((change) => change.verdict === "failure")?.at).toBe(90_001);
            expect(afterStored[1]).toMatchObject({
              at: started + 90_001,
              source: "github",
              cacheControl: "no-cache",
            });
            if (name === "stored-flap-then-notice") {
              expect(afterStored.map((hit) => [hit.at - started, hit.source])).toEqual([
                [60_001, "github"],
                [90_001, "github"],
                [120_001, undefined],
                [415_101, undefined],
              ]);
            }
          }
          for (const path of [
            PULL_PATH,
            checkPath,
            `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`,
          ]) {
            expect(shortestGap(path) ?? Infinity, path).toBeGreaterThanOrEqual(30_000);
          }
        }
      }
      // The card shows no failure from the probe's change at +27 s on: a false failure in these rows.
      const failedAfterChange = verdicts.some(
        (change) => change.at >= 27_000 && change.verdict === "failure"
      );
      if (!baseline && name === "mixed-loss") {
        const afterGap = cardHits().filter((hit) => hit.at >= started + 26_000);
        const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`;
        expect(afterGap.find((hit) => hit.path === checkPath)?.proxy).toBe("stored");
        expect(afterGap.find((hit) => hit.path === workflow)?.proxy).not.toBe("stored");
        const starts = afterGap
          .filter((hit) => hit.path === workflow && hit.upstream !== undefined)
          .map((hit) => hit.at);
        expect(starts.filter((at) => at < (starts[0] ?? 0) + 30_000)).toHaveLength(1);
        expect(intermediate?.checks).toBe("pending");
        expect(end.checks).toBe("failure");
      }
      if (!baseline && name === "workflow-prefix-invalidation") {
        expect(invalidatedAfterUpstream).toBe(true);
        expect(
          cardHits().some(
            (hit) =>
              hit.at >= started + 27_000 && hit.path.endsWith("&page=2") && hit.proxy === "stored"
          )
        ).toBe(true);
        expect(intermediate?.checks).toBe("pending");
        expect(failedAfterChange).toBe(false);
        expect(verified?.checks).toBe("success");
        expect(end.checks).toBe("success");
      }
      if (name === "mixed-check-sources") {
        const workflow = `repos/${REPO}/actions/runs?head_sha=${A}&per_page=100&page=1`;
        const starts = fake.hits
          .filter(
            (hit) =>
              hit.path === workflow && hit.upstream !== undefined && hit.at >= started + 26_000
          )
          .map((hit) => hit.at - started);
        const first = starts[0];
        expect(first).toBeDefined();
        if (first === undefined) throw new Error("No upstream workflow read after the socket gap");
        const inWindow = starts.filter((time) => time < first + 30_000);
        console.log(
          `Mixed-source upstream workflow page 1 starts (ms): ${JSON.stringify(inWindow)}`
        );
        expect(end.checks).toBe("failure");
        if (!baseline) {
          expect(
            listReads().some((hit) => hit.at >= started + 26_000 && hit.proxy === "stored")
          ).toBe(true);
          expect(inWindow).toEqual([first]);
          expect(verdicts.filter(({ at }) => at <= 30_001).at(-1)?.verdict).toBe("pending");
          expect(verdicts.filter(({ at }) => at <= 60_001).at(-1)?.verdict).toBe("failure");
        }
      }
      if (name === "pagination-cooldown") {
        expect(end.checks).toBe("failure");
        if (!baseline) {
          expect(
            upstreamGaps?.[`actions/runs?head_sha=${A}&per_page=100&page=3`] ?? null
          ).not.toBeNull();
          for (const [path, gap] of Object.entries(upstreamGaps ?? {})) {
            if (gap !== null) expect(gap, path).toBeGreaterThanOrEqual(30_000);
          }
        }
      }
      if (!baseline && name === "cached-workflow") {
        expect(intermediate?.checks).toBe("pending");
        expect(failedAfterChange).toBe(false);
        expect(verified?.checks).toBe("success");
      }
      if (shortestGaps !== undefined) {
        for (const [resource, gap] of Object.entries(shortestGaps)) {
          expect(gap ?? -1, resource).toBeGreaterThanOrEqual(30_000);
        }
      }
      if (!baseline && name === "case-unfurls") expect(unfurlMountCharges).toBe(1);
      if (!baseline && name === "obsolete-check-in-ready-batch") {
        expect(intermediate?.observedHead).toBe("b");
        expect(obsoleteReads).toBe(0);
        expect(intermediate?.checks).toBe("failure");
      }
      if (name === "busy-ci" || name === "busy-with-durable") {
        expect({
          upstreamWithinBase: ten.github <= 30,
          chargedWithinBase: ten.charged200 <= 16,
        }).toEqual({ upstreamWithinBase: true, chargedWithinBase: true });
        if (filterNotices) expect(frames).toBe(2);
      }
      if (name === "warm-mount" || name === "visible-focus" || name === "remount-after-notice")
        expect(end.state).toBe("merged");
      if (name === "short-focus") {
        expect(end.state).toBe("merged");
        expect(intermediate?.state).toBe("open");
      }
      if (!baseline && name === "remount-after-notice") expect(intermediate?.state).toBe("merged");
      if (name === "old-head-event") expect(end.observedHead).toBe("b");
      if (name === "rapid-ci") expect(end.checks).toBe("success");
      if (name === "rate-limit") expect(end.checks).toBe("failure");
      if (!baseline && name === "whole-with-unrecorded-failure") expect(end.checks).toBe("failure");
      if (!baseline && (name === "warm-whole" || name === "whole-then-focus")) {
        expect(intermediate?.checks).toBe("failure");
        expect(end.checks).toBe("failure");
      }
      if (!baseline && name === "lost-whole") {
        expect(verified?.checks).toBe("failure");
        expect(end.checks).toBe("failure");
      }
      if (name === "whole-to-incomplete") {
        expect(intermediate?.checks).toBe("success");
        expect(end.state).toBe("closed");
        expect(end.checks).toBe("failure");
      }
      if (!baseline && name === "whole-then-focus") {
        expect(focusedVerdict).toBe("failure");
        const later = listReads().filter((hit) => hit.at >= started + 100_000);
        expect(later.map((hit) => hit.source)).toEqual(["github"]);
        expect(later[0]?.at).toBeLessThan(started + 145_000);
      }
      if (!baseline && name === "retry-with-notice") {
        expect(firstRateAt).toBeDefined();
        expect(earlyRetryReads).toBe(0);
        expect(end.checks).toBe("failure");
      }
      if (!baseline && name === "age-reopen") expect(intermediate?.checks).toBe("failure");
      if (!baseline && name === "two-cards") expect(hour?.lists).toBeLessThanOrEqual(32);
      if (!baseline && name === "hidden") expect(hour?.lists).toBe(2);
      if (name === "tight-mixed" && !baseline) {
        const firstPull = fake.hits.find((hit) => hit.path === PULL_PATH);
        const firstChecks = listReads()[0];
        expect((adjacentReads?.pull ?? 0) - (firstPull?.at ?? Infinity)).toBeGreaterThanOrEqual(
          30_000
        );
        expect((adjacentReads?.checks ?? 0) - (firstChecks?.at ?? Infinity)).toBeGreaterThanOrEqual(
          30_000
        );
        expect(end.checks).toBe("failure");
      }
      if (name === "same-pull-alias" && !baseline) {
        expect(view.getByTestId("alias").textContent).toContain("checks: pending");
        expect(ten.lists).toBe(6);
      }
      if (name === "whole-false-during-read") {
        if (!baseline) expect(releasedCompleteness).toBe(false);
        expect(end.checks).toBe("failure");
      }
      if (name === "accepted-then-former-head") expect(end.observedHead).toBe("c");
      if (!baseline && checksAfterShow !== undefined) {
        expect(checksAfterShow).toHaveLength(2);
        expect(checksAfterShow[0]).toBeLessThan(1_000);
        expect(checksAfterShow[1]).toBeGreaterThanOrEqual(119_000);
        expect(checksAfterShow[1]).toBeLessThanOrEqual(121_000);
        expect(end.checks).toBe("failure");
      }
      if (residualAppearance !== undefined) {
        expect(recovery ?? Infinity).toBeLessThanOrEqual(baseline ? 45_000 : 240_982);
      }
    } finally {
      window.clearInterval(heartbeat);
      if (name === "obsolete-check-in-ready-batch")
        notifyManager.setScheduler((notify) => notify());
      stopWatch();
      errors.mockRestore();
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      github.mockRestore();
      sockets.restore();
      if (visibility === undefined) Reflect.deleteProperty(document, "visibilityState");
      else Object.defineProperty(document, "visibilityState", visibility);
      focusManager.setFocused(undefined);
      realClock();
    }
  })
);
