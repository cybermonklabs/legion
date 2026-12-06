/**
 * The tab-work measure's one row (`bun run measure:tab-work`, `e2e/tools/tab-work.ts`): the work
 * of five tabs of one reader on the real server, for each page and each event class, and the
 * hidden, quiet and sign-in steps. The parts it is made of, and the rules each holds, are the
 * modules of `e2e/tab-work/`; this row drives a browser through them.
 *
 * It runs only from the runner: it reads the options file `DISPATCH_E2E_TAB_WORK` names, and is
 * skipped without it, so the suite's lanes list it and skip it. It imports `test` from
 * `@playwright/test`, not `./test`, whose `freshDatabase` fixture would empty the database the
 * runner seeded. It writes `tab-work.jsonl`, `verdict.json` and `raw/` into the run directory and
 * passes once it has written the verdict: the exit (0, 1 or 2) is the runner's, read from the file.
 *
 * The order of a run: the shape's check, the rows the class writes work on, the roster, the
 * agent's replay and the fake GitHub, the observer, the five pages and their load, the double read
 * of every shown read, the quiet step (which learns each timer read's schedule), the calibration
 * window, a window for each class, the hidden step, the server's reads of the issue that holds
 * each ask and document a hook window read, and last the sign-in step, whose sign-out ends the
 * reader's session generation. Every step of the page clock is the context's, once for all five
 * tabs, as `e2e/tab-work/window.ts` says.
 *
 * A tab whose renderer crashes is seen by `page.on("crash")` alone, never by a timeout. The row
 * notes the step or class window it crashed in and Chromium's words of it (from the log the
 * runner names), closes the tab, and steps, reads and waits on it no more, while every other tab
 * is measured through every step and class. A tab that, with no crash, receives no frame of a
 * window's marker or no heartbeat in the time `SILENCE_WAITS` gives went silent: the row notes the
 * step or class window, records it no more and steps, reads and waits on it no more, but leaves it
 * open. A tab whose renderer stops answering, with no crash, holds each call that waits on it, and
 * each call of the context's clock waits on every page the context holds open: so each such call
 * after the load is bounded by the load's time (`LOAD_TIMEOUT_MS`), and where the bound passes,
 * each open tab that answers no probe of its own in `HANG_PROBE_MS` stopped answering. The row
 * notes the step or class window and the call, closes the tab, steps, reads and waits on it no
 * more, and goes on with the call and with every other tab; where every tab answers, the bound's
 * passing is the run's own failure, and the row throws naming the call. `judgeLost`
 * (`e2e/tab-work/bounds.ts`) judges each loss.
 *
 * @stack real the server's own answers before and after each window, its event feed, the test
 * hook that publishes an event of each type, and its sockets, which no recording can give
 */

import { createHash, randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { DISPATCH_ASKS_HEADER, type EventType } from "@legion/contracts";
import {
  type Browser,
  type BrowserContext,
  type Dialog,
  expect,
  type Page,
  type Request,
  type Response,
  test,
} from "@playwright/test";

import { listedSession, setLiveSessions } from "./agents";
import * as api from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { issueDetailsButton } from "./issue-details";
import { railAgentRow } from "./rail";
import { shapeNamed } from "./shapes";
import { parseTabWorkArgs, stepsOf, type TabWorkOptions } from "./tab-work/args";
import {
  type AcceptedConfirm,
  broadRuleLines,
  type CrashWhere,
  crashWords,
  cutByCrash,
  field,
  type GroupUnknown,
  type GroupVerdict,
  HANG_PROBE_MS,
  type HiddenTab,
  issueOfOwnerAnswer,
  judgeHidden,
  judgeLists,
  judgeLive,
  judgeLost,
  judgePolls,
  judgeRequests,
  judgeSignIn,
  judgeSockets,
  type ListAnswer,
  type ListRead,
  type LiveTab,
  type LostTab,
  listAnswerOf,
  listFamilyOf,
  measureListAnswer,
  type OwnerIssueRead,
  ownerIssueRead,
  ownerOfRead,
  type PollsTab,
  type RequestsWindow,
  readJudgment,
  SIGNED_OUT_CLOCK_MS,
  SILENCE_WAITS,
  type SignedOutStop,
  type SignInSteps,
  TAB_WORK_GROUPS,
  unansweredPages,
  unreadAnswer,
  withCrashes,
  withinBound,
} from "./tab-work/bounds";
import {
  type ClassContext,
  type ClassTargets,
  classCall,
  makeClassEvent,
  PULL_REQUEST_URL,
  prepareTargets,
  TAB_WORK_CLASSES,
  templatedPayload,
} from "./tab-work/classes";
import {
  type ClassLine,
  formatLine,
  hiddenPart,
  summaryBlock,
  type TabWorkLine,
} from "./tab-work/line";
import { eventsBefore, openObserver } from "./tab-work/observer";
import {
  lastProseLine,
  markLocator,
  type PageSubjects,
  TAB_WORK_PAGES,
  TAB_WORK_WIDTH,
  type TabWorkPage,
} from "./tab-work/pages";
import {
  answerDigest,
  compareRoute,
  doubleRead,
  isShownRead,
  leftOutLines,
  readAnswer,
  readKey,
  requestKind,
  type ShownRead,
  SOCKET_PREFIX,
  type TabAnswer,
} from "./tab-work/reads";
import type { TabWorkRun, TabWorkVerdict } from "./tab-work/report";
import {
  accountSpan,
  afterStep,
  calibrationUnknowns,
  clientFrame,
  describeEvent,
  type EventReading,
  gridTime,
  heldCounts,
  isDocSocketAddress,
  isLiveSocketAddress,
  learnTimers,
  MAX_FLUSH_STEPS,
  MAX_OPEN_FLUSHES,
  nextMove,
  nextQuietMove,
  observedFromHead,
  QUIET_STEPS,
  type QuietRequest,
  receivesEvents,
  SETTLE_MS,
  type SpanRead,
  STEP_LIMIT_STEPS,
  serverFrame,
  settledWindow,
  stepWindow,
  subscriptionsOf,
  type TabLogEntry,
  type TimerRead,
  tabWroteSince,
  type WindowOpen,
  type WindowState,
  windowOpen,
  withoutOwnWrites,
} from "./tab-work/window";
import { asUser } from "./users";

const optionsFile = process.env.DISPATCH_E2E_TAB_WORK;

/** Chromium's own log, the file the runner names: a renderer that crashes writes why there, and
 *  Playwright's crash event carries no reason. */
const chromiumLog = process.env.DISPATCH_E2E_TAB_WORK_CHROMIUM_LOG;

/** What Chromium's log holds now; nothing where the runner named none, or Chromium wrote none. */
function chromiumLogBytes(): Buffer {
  return chromiumLog === undefined || !existsSync(chromiumLog)
    ? Buffer.alloc(0)
    : readFileSync(chromiumLog);
}

/** How long nothing may be in flight, in real time, before a step of the clock counts as done: a
 *  request a timer started reaches this process a few milliseconds after the step returns. */
const QUIET_MS = 300;

/** How long each change of the sign-in step is watched in real time: the page's own check of a
 *  lost sign-in waits at most 30 s (`SIGN_IN_CHECK_MS`, web/src/api/live-socket.ts), and a
 *  reconnect spreads over 2 s more. */
const SIGN_IN_SPAN_MS = 35_000;

/** The step the signed-out clock's 5 minutes run in: the steps that returned say how much of the
 *  clock ran where the run stopped early. */
const SIGNED_OUT_STEP_MS = 5_000;

/** The `/auth/whoami` requests since the third tab opened past which, once every settled signed-out
 *  tab is past it, the run stops: the bound is 0, so any count past the cap is the same breach and
 *  counting further proves nothing. */
const SIGNED_OUT_WHOAMI_CAP = 1_000;

/** The real time the signed-out clock's 5 minutes may take before the run stops: the step must
 *  return for the measure to write its verdict, and a tab that sends requests without a pause is
 *  past the cap long before, so this bound stops a run whose clock hangs on anything else. */
const SIGNED_OUT_REAL_MS = 180_000;

/** How long each step of the pages' load may take: at `production-10x` the issue page's reads of
 *  A's references and asks keep its main thread busy for about 80 s a render pass, so the load
 *  waits out several passes. */
const LOAD_TIMEOUT_MS = 600_000;

function text(value: unknown, key: string): string {
  const found = field(value, key);
  if (typeof found !== "string") throw new Error(`${key} is no string`);
  return found;
}

function list(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : [];
}

function message(error: unknown): string {
  return (error instanceof Error ? error.message : String(error)).slice(0, 400);
}

/** The subjects file `dispatch-seed --subjects` wrote. */
interface Subjects {
  readonly empty: boolean;
  readonly reader: string;
  readonly other: string;
  readonly project: string;
  readonly markerProject: string;
  readonly subjectIssue: string;
  readonly secondIssue: string;
  readonly markerIssue: string;
  readonly specSlug: string;
  readonly specArtifactId: string;
  readonly blockIds: readonly string[];
  readonly subjectAskId: string;
  readonly pullRequestUrl: string;
  readonly githubCardUrl: string;
  readonly roster: readonly string[];
}

function readSubjects(file: string): Subjects {
  const read: unknown = JSON.parse(readFileSync(file, "utf8"));
  const strings = (key: string) =>
    list(field(read, key)).filter((item) => typeof item === "string");
  if (field(read, "empty") === true) {
    return {
      blockIds: [],
      empty: true,
      githubCardUrl: "",
      markerIssue: "",
      markerProject: "",
      other: "",
      project: "",
      pullRequestUrl: "",
      reader: "",
      roster: [],
      secondIssue: "",
      specArtifactId: "",
      specSlug: "",
      subjectAskId: "",
      subjectIssue: "",
    };
  }
  return {
    blockIds: strings("block_ids"),
    empty: false,
    githubCardUrl: text(read, "github_card_url"),
    markerIssue: text(read, "marker_issue"),
    markerProject: text(read, "marker_project"),
    other: text(read, "other_person"),
    project: text(read, "project"),
    pullRequestUrl: text(read, "pull_request_url"),
    reader: text(read, "reader"),
    roster: strings("roster_sessions"),
    secondIssue: text(read, "second_issue"),
    specArtifactId: text(read, "spec_artifact_id"),
    specSlug: text(read, "spec_slug"),
    subjectAskId: text(read, "subject_ask_id"),
    subjectIssue: text(read, "subject_issue"),
  };
}

function readRunOptions(file: string): {
  options: TabWorkOptions;
  out: string;
  runMeta: TabWorkRun;
  subjects: string;
} {
  const read: unknown = JSON.parse(readFileSync(file, "utf8"));
  const argv = list(field(read, "argv")).filter((item) => typeof item === "string");
  const parsed = parseTabWorkArgs(argv);
  if (!parsed.parsed) throw new Error(`the options file's arguments: ${parsed.why}`);
  const dirty = field(read, "dirty");
  if (typeof dirty !== "boolean" && dirty !== "unknown") {
    throw new Error('dirty is neither a boolean nor "unknown"');
  }
  return {
    options: parsed.options,
    out: text(read, "out"),
    runMeta: {
      commit: text(read, "commit"),
      dirty,
      web: text(read, "web"),
    },
    subjects: text(read, "subjects"),
  };
}

/** The fake GitHub's answers for A's pull request, its checks and the card of A's comment. */
function githubSeed(subjects: Subjects) {
  const pull = PULL_REQUEST_URL.exec(subjects.pullRequestUrl);
  const card = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/issues\/(\d+)$/u.exec(
    subjects.githubCardUrl
  );
  if (
    pull?.[1] === undefined ||
    pull[2] === undefined ||
    card?.[1] === undefined ||
    card[2] === undefined
  ) {
    throw new Error("the subjects name no GitHub pull request and card of A");
  }
  const sha = "a".repeat(40);
  const repo = (name: string) => ({
    check_runs:
      name === pull[1]
        ? {
            [sha]: [
              {
                check_suite_id: 1,
                completed_at: "2026-01-01T00:00:00Z",
                conclusion: "success",
                id: 1,
                name: "ci",
                status: "completed",
              },
            ],
          }
        : {},
    contents: "read",
    installation_id: 1,
    issues:
      name === card[1]
        ? { [card[2] ?? ""]: { body: "A card the issue page draws.", title: "Tab work card" } }
        : {},
    pull_requests: "read",
    pulls:
      name === pull[1]
        ? { [pull[2] ?? ""]: { head_sha: sha, state: "open", title: "Tab work pull request" } }
        : {},
  });
  return Object.fromEntries([...new Set([pull[1], card[1]])].map((name) => [name, repo(name)]));
}

/** Sets the page's `document.visibilityState`, as a tab put behind another and brought back
 *  (`e2e/question-map-load.e2e.ts`). */
async function setHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((hide) => {
    if (hide) {
      Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    } else {
      Reflect.deleteProperty(document, "visibilityState");
    }
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, hidden);
}

async function eachLimited<T>(items: readonly T[], limit: number, run: (item: T) => Promise<void>) {
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(limit, items.length) }, async () => {
      while (next < items.length) {
        const item = items[next];
        next += 1;
        if (item !== undefined) await run(item);
      }
    })
  );
}

/** A shown read's identity across tabs: its key and the two headers that change its answer. */
function readId(shown: ShownRead): string {
  const header = (name: string) =>
    Object.entries(shown.tabHeaders).find(([key]) => key.toLowerCase() === name)?.[1] ?? "";
  const asks = header(DISPATCH_ASKS_HEADER.toLowerCase());
  return `${shown.key}\n${header("dispatch-trees")}\n${asks}`;
}

interface WindowOutcome {
  readonly classType: EventType | null;
  readonly state: WindowState;
  readonly extra: readonly string[];
  readonly openedSeq: number;
  readonly flushedSeq: number;
  readonly shownBefore: ReadonlyMap<TabWorkPage, ReadonlyMap<string, ShownRead>>;
  readonly before: ReadonlyMap<string, string>;
  readonly after: ReadonlyMap<string, string>;
}

/** What the wait before a window's open ended on: the head it read just before, and what
 *  `windowOpen` said once it no longer had the window wait for the observer. */
interface OpenCheck {
  readonly head: bigint;
  readonly move: Exclude<WindowOpen, { readonly open: "wait" }>;
}

function writeVerdict(out: string, verdict: TabWorkVerdict): void {
  writeFileSync(join(out, "verdict.json"), `${JSON.stringify(verdict, null, 2)}\n`);
}

/** The sign-in step's counting: each tab's `/auth/whoami` requests, and whether any request of its
 *  context is in flight. */
function signInTracker() {
  const inFlight = new Set<Request>();
  let lastActivity = Date.now();
  const whoami = new Map<Page, number>();
  const onWhoami = new Set<() => void>();
  const track = (page: Page) => {
    whoami.set(page, 0);
    page.on("request", (request) => {
      lastActivity = Date.now();
      const url = new URL(request.url());
      // Only Dispatch's own requests: the bound counts `/auth/whoami`, and a signed-out page's
      // assets and fonts say nothing of it.
      if (!/^\/(api|auth)\//u.test(url.pathname)) return;
      inFlight.add(request);
      if (url.pathname !== "/auth/whoami") return;
      whoami.set(page, (whoami.get(page) ?? 0) + 1);
      for (const heard of onWhoami) heard();
    });
    const end = (request: Request) => {
      lastActivity = Date.now();
      inFlight.delete(request);
    };
    page.on("requestfinished", end);
    page.on("requestfailed", end);
    // A load of another document ends every request of the one it replaces, and Playwright reports
    // no end for some of them (`watchInFlight`, e2e/traffic.ts): drop them as the frame commits.
    page.on("framenavigated", (frame) => {
      if (frame !== page.mainFrame()) return;
      for (const request of [...inFlight]) {
        if (request.frame() === frame && !request.isNavigationRequest()) inFlight.delete(request);
      }
    });
    return page;
  };
  const settle = async (what: string) => {
    await expect
      .poll(
        () =>
          Date.now() - lastActivity < QUIET_MS
            ? ["(a request started or ended under 300 ms ago)"]
            : [...inFlight].map((request) => `${request.method()} ${request.url()}`),
        { message: `${what}: a request is still in flight`, timeout: 120_000 }
      )
      .toEqual([]);
  };
  /** Whether the tabs go quiet within `ms`: signed-out tabs of this build under the context's
   *  clock can ask `/auth/whoami` without a pause (one probe on the `ci` shape counted 4,516 such
   *  requests in two minutes), and the bound counts those requests rather than waiting for a quiet
   *  that may not come. */
  const quietWithin = async (ms: number) => {
    try {
      await expect
        .poll(() => inFlight.size === 0 && Date.now() - lastActivity >= QUIET_MS, { timeout: ms })
        .toBe(true);
      return true;
    } catch {
      return false;
    }
  };
  /** Resolves once `holds` holds, read now and again at each `/auth/whoami` request of a tracked
   *  tab, so that a run of the clock can race it while its `runFor` does not return. */
  const whenWhoami = (holds: () => boolean) => {
    const held = Promise.withResolvers<void>();
    const check = () => {
      if (!holds()) return;
      onWhoami.delete(check);
      held.resolve();
    };
    onWhoami.add(check);
    check();
    return held.promise;
  };
  return {
    quietWithin,
    settle,
    track,
    whenWhoami,
    whoami: (page: Page) => whoami.get(page) ?? 0,
  };
}

/** Runs `context`'s clock over `SIGNED_OUT_CLOCK_MS` in steps of `SIGNED_OUT_STEP_MS`, and stops
 *  early once `passedCap` resolves or `SIGNED_OUT_REAL_MS` of real time has run, inside a step as
 *  well as between two: a signed-out tab that asks `/auth/whoami` without a pause can keep a
 *  step's `runFor` from returning at all. Answers how much of the clock ran in steps that returned,
 *  and why the run stopped, or null where it ran the whole 5 minutes. */
async function runSignedOutClock(
  context: BrowserContext,
  passedCap: Promise<void>
): Promise<{ clockMs: number; stop: SignedOutStop | null }> {
  const capped = passedCap.then((): SignedOutStop => "cap");
  const outOfTime = Promise.withResolvers<SignedOutStop>();
  // The measure's own bound on the run's real time: a clock that never returns would hold the row
  // and the verdict it writes, and the bound stops it there.
  const timer = setTimeout(() => outOfTime.resolve("real time"), SIGNED_OUT_REAL_MS);
  try {
    let clockMs = 0;
    while (clockMs < SIGNED_OUT_CLOCK_MS) {
      const step = context.clock.runFor(SIGNED_OUT_STEP_MS);
      const stop = await Promise.race([step.then(() => null), capped, outOfTime.promise]);
      if (stop !== null) {
        // The step given up on still runs in the pages, and the context's close ends it with a
        // rejection that nothing waits for.
        step.catch(() => undefined);
        return { clockMs, stop };
      }
      clockMs += SIGNED_OUT_STEP_MS;
    }
    return { clockMs, stop: null };
  } finally {
    clearTimeout(timer);
  }
}

/** The sign-in step, in contexts of its own: two tabs of the reader at `/` across three changes,
 *  then two settled signed-out tabs while a third opens and their clocks run 5 minutes, or until
 *  every settled tab is past `SIGNED_OUT_WHOAMI_CAP` or the run's real time is spent. `diagnose`
 *  names each dialog the sign-out's page opens, and what the step answered. */
async function signInStep(
  browser: Browser,
  subjects: Subjects,
  diagnose: (line: string) => void
): Promise<SignInSteps> {
  const tracker = signInTracker();
  const changes: { change: string; whoamiByTab: number[] }[] = [];
  const acceptedConfirms: AcceptedConfirm[] = [];
  const signedIn = await asUser(browser, subjects.reader, {
    viewport: { height: 900, width: TAB_WORK_WIDTH },
  });
  try {
    const first = tracker.track(await signedIn.newPage());
    const second = tracker.track(await signedIn.newPage());
    for (const page of [first, second]) await page.goto("/");
    await tracker.settle("the two signed-in tabs' load");
    const watch = async (change: string, act: () => Promise<void>) => {
      const from = [tracker.whoami(first), tracker.whoami(second)];
      await act();
      await tracker.settle(change);
      // The change's span is a time the claim is about: each tab's check of a lost sign-in.
      await sleep(SIGN_IN_SPAN_MS);
      await tracker.settle(change);
      changes.push({
        change,
        whoamiByTab: [
          tracker.whoami(first) - (from[0] ?? 0),
          tracker.whoami(second) - (from[1] ?? 0),
        ],
      });
    };
    const signsOut = `${subjects.reader} signs out`;
    await watch(signsOut, async () => {
      // The step's act is a reader who signs out, so while the act runs it accepts the one
      // `window.confirm` the page may ask first (below), which the `sign-in` group lists apart
      // (`judgeSignIn`). Any other dialog, and a second confirm, it dismisses, as Playwright does
      // a dialog no listener handles, so the step fails on it as it would with no listener; once
      // the act is over, no dialog of the page is answered unseen.
      let asked = false;
      const answer = (dialog: Dialog) => {
        if (dialog.type() === "confirm" && !asked) {
          asked = true;
          // `first` is tab 1 of `whoamiByTab`.
          acceptedConfirms.push({ change: signsOut, message: dialog.message(), tab: 1 });
          diagnose(`the sign-out asked "${dialog.message()}" (confirm); the step accepts`);
          void dialog.accept();
        } else {
          diagnose(
            `the sign-out's page opened a ${dialog.type()} "${dialog.message()}"; the step dismisses it`
          );
          void dialog.dismiss();
        }
      };
      first.on("dialog", answer);
      try {
        await first.getByRole("button", { name: "Sign out" }).click();
        // Before it signs out, the page asks the other tabs what the sign-out would discard there
        // (`SignInChannel.unsentElsewhere`), and where one does not answer in 300 ms of real time
        // (`OTHER_TABS_ANSWER_MS`; this context installs no clock) it asks the reader with
        // `window.confirm`. Playwright dismisses a dialog no listener handles, and Cancel keeps the
        // reader signed in.
        await expect(first.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
          timeout: LOAD_TIMEOUT_MS,
        });
      } finally {
        first.off("dialog", answer);
      }
    });
    await watch(`${subjects.reader} signs in`, async () => {
      await first.goto(api.devSignInPath(subjects.reader));
    });
    await watch(`${subjects.other} signs in in her place`, async () => {
      await first.goto(api.devSignInPath(subjects.other));
    });
  } finally {
    await signedIn.close();
    api.forgetSessions();
  }
  const signedOut = await browser.newContext({ viewport: { height: 900, width: TAB_WORK_WIDTH } });
  try {
    await signedOut.clock.install();
    const settled = [
      tracker.track(await signedOut.newPage()),
      tracker.track(await signedOut.newPage()),
    ];
    for (const page of settled) {
      await page.goto("/");
      await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
        timeout: LOAD_TIMEOUT_MS,
      });
    }
    await tracker.quietWithin(10_000);
    const from = settled.map((page) => tracker.whoami(page));
    const counted = () => settled.map((page, at) => tracker.whoami(page) - (from[at] ?? 0));
    const third = tracker.track(await signedOut.newPage());
    await third.goto("/");
    await expect(third.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
      timeout: LOAD_TIMEOUT_MS,
    });
    const run = await runSignedOutClock(
      signedOut,
      tracker.whenWhoami(() => counted().every((count) => count > SIGNED_OUT_WHOAMI_CAP))
    );
    // A run that stopped early leaves its last step running in the pages, so its counts are the
    // ones at the stop; a whole run's counts take in, as they land, the requests its last step
    // started.
    const atStop = run.stop === null ? null : counted();
    await tracker.quietWithin(10_000);
    return {
      acceptedConfirms,
      changes,
      settledSignedOutWhoami: atStop ?? counted(),
      signedOutClockMs: run.clockMs,
      signedOutStop: run.stop,
    };
  } finally {
    await signedOut.close();
  }
}

// A retry would run on the data the first attempt wrote, which the shape's check and the class
// writes' own rows refuse, so the row runs once.
test.describe.configure({ retries: 0 });

// Containers default to 64 MiB /dev/shm, which Chromium is told not to use. Chromium merges five
// same-origin tabs into one renderer process, one 4 GiB V8 heap for all five, so it is told to
// give each tab a renderer and a heap of its own. At production-10x the board's own renderer still
// runs out of its 4 GiB, which no flag raises, and the row names that crash as a breach. Chromium
// logs to the runner's file, where the renderer writes why it crashed.
test.use({
  launchOptions: {
    args: [
      "--disable-dev-shm-usage",
      "--process-per-tab",
      ...(chromiumLog === undefined ? [] : ["--enable-logging", `--log-file=${chromiumLog}`]),
    ],
    ...(chromiumLog === undefined ? {} : { env: { ...process.env, CHROME_LOG_FILE: chromiumLog } }),
  },
});

// SLOW(>=2s): it seeds nothing itself but drives five tabs over every event class, each window
// a real write, its frames and the tabs' refreshes, and runs the page clock through a quiet and a
// hidden step of 5 minutes each, stepping under the live socket's silence bound with a real
// heartbeat between steps, and watches three changes of sign-in in real time.
test("tab work of five pages, each event class, and the hidden, quiet and sign-in steps", async ({
  browser,
}) => {
  test.skip(optionsFile === undefined, "DISPATCH_E2E_TAB_WORK names no options file");
  if (optionsFile === undefined) return;
  // Hours, not minutes: at production-10x one window reads every shown read twice.
  test.setTimeout(6 * 60 * 60_000);
  const run = readRunOptions(optionsFile);
  const { options } = run;
  const steps = stepsOf(options.check);
  const subjects = readSubjects(run.subjects);
  const pages = options.pages;
  mkdirSync(join(run.out, "raw"), { recursive: true });
  const runUnknowns: GroupUnknown[] = [];
  const started = Date.now();
  /** Where Chromium's log stood as the run started, and since, as the last crash read it: a crash
   *  takes its words from what the log gained after. */
  let chromiumLogFrom = chromiumLogBytes().length;
  /** One line of the run's own progress on stderr, which no count reads. */
  const diagnose = (line: string) => console.error(`tab-work diagnostic: ${line}`);
  const phase = (what: string) =>
    diagnose(`${what} done at ${((Date.now() - started) / 1000).toFixed(1)} s`);
  const runUnknown = (why: string, page: TabWorkPage | null = null) =>
    runUnknowns.push({ classType: null, group: "run", page, why });
  const verdictOf = (
    lines: readonly string[],
    summary: readonly string[],
    verdicts: readonly GroupVerdict[],
    unknowns: readonly GroupUnknown[]
  ): TabWorkVerdict => ({
    breaches: verdicts.flatMap((verdict) => verdict.breaches),
    broadRules: broadRuleLines(),
    checked: options.check,
    leftOut: leftOutLines(),
    lines,
    run: run.runMeta,
    shape: options.shape,
    summary,
    unknowns,
    verdictVersion: 2,
  });

  if (subjects.empty) {
    const why = "the shape holds no row: no issue A, no read to count and no subject for a write";
    const unknowns: GroupUnknown[] = [
      { classType: null, group: "run", page: null, why },
      ...pages.map((page): GroupUnknown => ({ classType: null, group: "run", page, why })),
      ...options.classes.map(
        (classType): GroupUnknown => ({ classType, group: "run", page: null, why })
      ),
      ...options.check.map((group): GroupUnknown => ({ classType: null, group, page: null, why })),
    ];
    writeVerdict(
      run.out,
      verdictOf([], summaryBlock([], [], unknowns, options.check), [], unknowns)
    );
    return;
  }

  // The shape's check, as the reader, before anything is written.
  const counts = shapeNamed(options.shape);
  const reader = { login: subjects.reader };
  const bob = { login: subjects.other };
  const expectCount = (what: string, found: number, wanted: number) => {
    if (found !== wanted)
      runUnknown(`the shape's check: ${what} is ${found}, and the shape says ${wanted}`);
  };
  const specText = await api.getArtifactText(subjects.specArtifactId, reader);
  expectCount(
    "A's spec in bytes",
    Buffer.byteLength(specText.markdown),
    counts.subject_issue.spec_bytes
  );
  const seededComments = await api.listComments(subjects.subjectIssue, undefined, reader);
  expectCount("A's comments", seededComments.length, counts.subject_issue.comments);
  expectCount(
    "A's comments with a # candidate",
    seededComments.filter((comment) => comment.body.includes("#")).length,
    counts.subject_issue.candidates
  );
  const openAsks = (await api.getIssue(subjects.subjectIssue, reader)).open_asks ?? [];
  expectCount(
    "A's asks on no block",
    openAsks.filter((ask) => ask.block_id === null).length,
    counts.subject_issue.asks
  );
  expectCount(
    "A's block asks",
    openAsks.filter((ask) => ask.block_id !== null).length,
    counts.subject_issue.block_asks
  );
  expectCount(
    "P's issues",
    (await api.listIssues(subjects.project, reader)).length,
    counts.project_issues
  );
  const inboxRows = await api.getInbox(reader);
  expectCount("the Inbox's rows", inboxRows.length, counts.inbox_open_asks);
  expectCount(
    "the Inbox's rows that wait on the reader",
    inboxRows.filter((row) => row.asked_of === subjects.reader).length,
    counts.reader_waiting_asks
  );

  // The roster, the agent view's replay, and the fake GitHub.
  const viewed = subjects.roster[0];
  if (viewed === undefined) throw new Error("the subjects file lists no roster session");
  const otherSession = subjects.roster[1] ?? viewed;
  await setLiveSessions(subjects.roster.map((id, at) => listedSession(id, `Roster ${at + 1}`)));
  expectCount("the roster's rows", (await api.listAgents(reader)).length, counts.roster_agents);
  await api.putAgentState(viewed, { pinned: true }, reader);
  await api.publishAgentStreamFrame(
    viewed,
    {
      frames: [0, 1].map((index) => ({
        kind: "message",
        message: {
          at: 1_000 + index * 1_000,
          id: `m${index}`,
          parts: [{ text: `Turn ${index}: the relay carries this turn.`, type: "text" }],
          role: index === 0 ? "user" : "assistant",
          streaming: false,
        },
        seq: index + 1,
        v: 1,
      })),
      session_id: viewed,
      v: 1,
    },
    "replay"
  );
  await seedFakeGithub(githubSeed(subjects));

  const baseContext: Omit<ClassContext, "round" | "targets"> = {
    otherLogin: subjects.other,
    otherSession,
    projectKey: subjects.project,
    pullRequestUrl: subjects.pullRequestUrl,
    readerLogin: subjects.reader,
    rosterSession: viewed,
    secondIssue: subjects.secondIssue,
    specArtifactId: subjects.specArtifactId,
    specBlockId: subjects.blockIds[0] ?? "",
    specSlug: subjects.specSlug,
    subjectAskId: subjects.subjectAskId,
    subjectCommentId: seededComments[0]?.id ?? "",
    subjectIssue: subjects.subjectIssue,
  };
  const targets: ClassTargets = await prepareTargets(api, baseContext);
  const drawnComments = (await api.listComments(subjects.subjectIssue, undefined, reader))
    .filter((comment) => comment.reply_to === null && !comment.resolved)
    .sort((a, b) => a.created_at.localeCompare(b.created_at));
  const pageSubjects: PageSubjects = {
    lastCommentId: drawnComments.at(-1)?.id ?? "",
    projectKey: subjects.project,
    specLastLine: lastProseLine(specText.markdown),
    subjectAskId: subjects.subjectAskId,
    subjectIssue: subjects.subjectIssue,
  };

  // The recorder: one ordered log of what every tab did.
  const origin = new URL(api.baseUrl).origin;
  const log: TabLogEntry[] = [];
  /** Each request a settle waits on, and the tab that sent it. */
  const inFlight = new Map<Request, TabWorkPage>();
  /** What became of the answer to each request of a list read, by the request's id, taken as its
   *  read ended or as its page's crash cut it off: a request with none was still unanswered when
   *  the measure stopped reading its page, or at the run's end. */
  const listAnswers = new Map<number, ListAnswer>();
  const pending: Promise<unknown>[] = [];
  const lastFrame = new Map<TabWorkPage, number>();
  const frameCount = new Map<TabWorkPage, number>();
  const openLive = new Map<TabWorkPage, Set<number>>();
  const tabs = new Map<TabWorkPage, Page>();
  let lastActivity = Date.now();
  let nextRequest = 0;
  let nextSocket = 0;
  let clockIndex = 0;
  let grid = { originMs: 0 };
  // The steps and class windows the tabs have gone through, in order, the last the one they are
  // in now; and each loss of a tab, with how and where the measure lost it and how long the log
  // was. A tab that went silent can crash or stop answering after, so it is lost twice; its first
  // loss cuts it short.
  let stepNow: CrashWhere = "the load";
  const entered: CrashWhere[] = [stepNow];
  const enter = (where: CrashWhere) => {
    stepNow = where;
    entered.push(where);
  };
  const lost: (LostTab & { readonly seq: number })[] = [];
  /** Where in the log each write of a tab that went silent fell: no count reads it, and a window's
   *  own-write rule does. */
  const silentWrites: number[] = [];
  /** The first loss of `page`; undefined for a tab the measure still reads. */
  const lossOf = (page: TabWorkPage) => lost.find((item) => item.page === page);
  /** Whether the measure lost `page` to `cause`. */
  const lostTo = (page: TabWorkPage, cause: LostTab["cause"]) =>
    lost.some((item) => item.page === page && item.cause === cause);
  /** The closes of the tabs the measure closed, whose renderer crashed or stopped answering,
   *  which every clock call of the context waits for. */
  const closing: Promise<unknown>[] = [];
  /** Each tab the context holds open, which every clock call of the context waits on: a tab the
   *  measure closed leaves it, and a tab that went silent stays in it. */
  const opened = new Map<TabWorkPage, Page>();
  /** Whether the measure closed the tab `name`, since its renderer crashed or stopped answering:
   *  a call on it then fails, and the failure is its loss's. */
  const wasClosed = (name: TabWorkPage) => lostTo(name, "crash") || lostTo(name, "hung");
  /** Steps, reads and waits on the tab `name` no more: it leaves the tabs the clock and
   *  `setHidden` step, the live sockets a heartbeat waits on, and the requests a settle waits on. */
  const forget = (name: TabWorkPage) => {
    tabs.delete(name);
    openLive.delete(name);
    lastFrame.delete(name);
    for (const [request, page] of inFlight) if (page === name) inFlight.delete(request);
  };
  /** Forgets the tab `name` and closes it, so that it holds the context's clock no more. */
  const closeTab = (name: TabWorkPage, page: Page) => {
    forget(name);
    opened.delete(name);
    closing.push(page.close().catch(() => undefined));
  };
  /** Probes each tab the context holds open, once the call `what` waited the load's bound on
   *  them: a tab that answers no probe in `HANG_PROBE_MS` stopped answering at the step or class
   *  window the tabs are in. It is lost as hung and closed, which ends the call's wait on it. A tab
   *  that went silent is still open and still holds the clock, so it is probed too, and a hang is
   *  its second loss. Answers how many tabs it closed. */
  const loseHung = async (what: string): Promise<number> => {
    // The probe asks the page's main thread for one turn and nothing more, and its bound is
    // `HANG_PROBE_MS`, which `e2e/tab-work/bounds.ts` justifies.
    const hung = await unansweredPages(
      [...opened],
      ([, page]) => page.evaluate(() => true),
      HANG_PROBE_MS
    );
    for (const [name, page] of hung) {
      const silentAt = lossOf(name)?.where;
      const since = silentAt === undefined ? "" : `, silent since ${silentAt},`;
      lost.push({ cause: "hung", page: name, seq: log.length, where: stepNow });
      diagnose(
        `tab ${name}${since} stopped answering at ${stepNow}: ${what} had no answer in ${LOAD_TIMEOUT_MS / 1000} s, and the tab answered no probe in ${HANG_PROBE_MS / 1000} s; it is closed`
      );
      closeTab(name, page);
    }
    return hung.length;
  };
  /** Waits for `call`, the measure's `what`, a call after the load that waits on every tab the
   *  context holds open or on one, at most the load's bound (`LOAD_TIMEOUT_MS`) at a time. The
   *  bound alone tells a renderer that stopped answering: each time it passes, each tab that
   *  answers no probe is lost and closed (`loseHung`), which ends the call's wait on it, and the
   *  wait goes on. Where every tab answered and the call still has no answer, its wait is the
   *  run's own failure, and it throws naming the call. */
  const bounded = async <T>(what: string, call: Promise<T>): Promise<T> => {
    for (;;) {
      const waited = await withinBound(call, LOAD_TIMEOUT_MS);
      if (waited.settled) return waited.value;
      if ((await loseHung(what)) === 0) {
        // The call may have answered while the tabs answered their probes: then nothing held it.
        const late = await withinBound(call, 0);
        if (late.settled) return late.value;
        throw new Error(
          `${what}: no answer in ${LOAD_TIMEOUT_MS / 1000} s, and every tab the context holds open answered a probe in ${HANG_PROBE_MS / 1000} s`
        );
      }
    }
  };
  const record = (page: Page, name: TabWorkPage) => {
    openLive.set(name, new Set());
    const ids = new WeakMap<Request, number>();
    const isListRequest = (request: Request) =>
      request.method() === "GET" &&
      listFamilyOf(readKey("GET", new URL(request.url()))) !== undefined;
    // The crash is seen here alone. The tab is forgotten, and it is closed, since while it stays
    // open every clock call of its context fails `Target crashed`.
    page.on("crash", () => {
      const bytes = chromiumLogBytes();
      const words = crashWords(bytes.subarray(chromiumLogFrom).toString("utf8"));
      chromiumLogFrom = bytes.length;
      lost.push({ cause: "crash", page: name, seq: log.length, where: stepNow, words });
      diagnose(`tab ${name} crashed at ${stepNow}: ${words ?? "Chromium wrote no reason"}`);
      // Each list read of the tab still in flight loses its answer to the crash, now; a count its
      // answer still gives as its request ends replaces this.
      const unread = unreadAnswer(lossOf(name));
      for (const [request, owner] of inFlight) {
        const requestId = ids.get(request);
        if (owner === name && requestId !== undefined && isListRequest(request)) {
          listAnswers.set(requestId, unread);
        }
      }
      closeTab(name, page);
    });
    // A tab that went silent stays open, since it did not crash, and is recorded no more: what it
    // does after its silence is no work the measure counts, as a closed crashed tab does nothing.
    page.on("request", (request) => {
      // A tab that went silent is counted no more, but a write of its own still makes the reader's
      // events: it is kept apart, so a window does not read that event as a second one.
      if (lostTo(name, "silent")) {
        if (
          request.method() !== "GET" &&
          requestKind(new URL(request.url()), origin) === "dispatch"
        )
          silentWrites.push(log.length);
        return;
      }
      const requestId = nextRequest;
      nextRequest += 1;
      ids.set(request, requestId);
      lastActivity = Date.now();
      if (!new URL(request.url()).pathname.startsWith(SOCKET_PREFIX)) inFlight.set(request, name);
      log.push({
        entry: "request",
        method: request.method(),
        page: name,
        requestHeaders: request.headers(),
        requestId,
        seq: log.length,
        url: request.url(),
      });
    });
    const finished = (failed: boolean) => (request: Request) => {
      if (lostTo(name, "silent")) return;
      lastActivity = Date.now();
      inFlight.delete(request);
      const requestId = ids.get(request) ?? -1;
      const done = (async () => {
        const sizes = failed ? undefined : await request.sizes().catch(() => undefined);
        log.push({
          entry: "finished",
          failed,
          page: name,
          requestId,
          responseBytes: sizes?.responseBodySize ?? 0,
          seq: log.length,
        });
        if (!isListRequest(request)) return;
        // The answer's count, or the want of one, is taken now, as its read ends: an answer that
        // went unread takes the page's loss as it stands at this moment (`unreadAnswer`). A
        // request that failed brought no answer to read, and a tab the measure closed, crashed or
        // stopped answering, may no longer answer for its request. Chromium keeps at most 20 MB of
        // one body for the DevTools session Playwright reads it through
        // (`kDefaultResourceBufferSize`, inspector_network_agent.cc), so an answer that arrived to
        // a page still read may hold no body to read: that one is counted from the measure's own
        // read of the same request as the tab's viewer, the reader every tab is signed in as
        // (`measureListAnswer`).
        if (failed) {
          listAnswers.set(requestId, unreadAnswer(lossOf(name)));
          return;
        }
        const response = await request.response().catch((error: unknown) => {
          if (wasClosed(name)) return null;
          throw error;
        });
        const text = await response?.text().catch(() => undefined);
        if (text !== undefined) {
          listAnswers.set(requestId, listAnswerOf(text));
          return;
        }
        const loss = lossOf(name);
        if (loss !== undefined || response === null) {
          listAnswers.set(requestId, unreadAnswer(loss));
          return;
        }
        const url = new URL(request.url());
        const answered = await api
          .readAsTheTab(`${url.pathname}${url.search}`, subjects.reader, request.headers())
          .catch(() => undefined);
        listAnswers.set(requestId, measureListAnswer(answered));
      })();
      pending.push(done);
    };
    page.on("requestfinished", finished(false));
    page.on("requestfailed", finished(true));
    page.on("websocket", (socket) => {
      if (lostTo(name, "silent")) return;
      const id = nextSocket;
      nextSocket += 1;
      const live = isLiveSocketAddress(socket.url());
      if (live) openLive.get(name)?.add(id);
      log.push({
        entry: "socket-opened",
        page: name,
        seq: log.length,
        socket: id,
        url: socket.url(),
      });
      socket.on("framesent", ({ payload }) => {
        if (lostTo(name, "silent")) return;
        log.push({
          entry: "frame-sent",
          frameText: String(payload),
          page: name,
          seq: log.length,
          socket: id,
        });
      });
      socket.on("framereceived", ({ payload }) => {
        if (lostTo(name, "silent")) return;
        if (live) {
          lastFrame.set(name, clockIndex);
          frameCount.set(name, (frameCount.get(name) ?? 0) + 1);
        }
        log.push({
          entry: "frame-received",
          frameText: String(payload),
          page: name,
          seq: log.length,
          socket: id,
        });
      });
      socket.on("close", () => {
        if (lostTo(name, "silent")) return;
        openLive.get(name)?.delete(id);
        log.push({
          entry: "socket-closed",
          page: name,
          seq: log.length,
          socket: id,
          url: socket.url(),
        });
      });
    });
  };
  const settle = async (what: string, timeoutMs = 180_000) => {
    await expect
      .poll(
        () =>
          Date.now() - lastActivity < QUIET_MS
            ? ["(a request started or ended under 300 ms ago)"]
            : [...inFlight.keys()].map((request) => `${request.method()} ${request.url()}`),
        {
          intervals: [50, 100, 200],
          message: `${what}: a request is still in flight`,
          timeout: timeoutMs,
        }
      )
      .toEqual([]);
  };
  const liveTabs = () => pages.filter((page) => (openLive.get(page)?.size ?? 0) > 0);
  /** The pages the measure has not lost, which it still reads. */
  const measured = () => pages.filter((page) => lossOf(page) === undefined);
  const clockState = () => ({
    index: clockIndex,
    lastFrameIndex: Object.fromEntries(
      liveTabs().map((page) => [page, lastFrame.get(page) ?? clockIndex])
    ),
  });
  /** Notes each tab of `silent` as gone silent, with no crash, at the step or class window the
   *  tabs are in: it received no frame of what `missed` names in that wait's time. The tab is
   *  forgotten, as a crashed one, but left open. */
  const wentSilent = (silent: readonly TabWorkPage[], missed: keyof typeof SILENCE_WAITS) => {
    const wait = SILENCE_WAITS[missed];
    for (const name of silent) {
      lost.push({ cause: "silent", missed, page: name, seq: log.length, where: stepNow });
      diagnose(`tab ${name} went silent at ${stepNow}: no ${wait.what} in ${wait.ms / 1000} s`);
      forget(name);
    }
  };
  const heartbeat = async () => {
    const waiting = liveTabs();
    const seen = new Map(waiting.map((page) => [page, frameCount.get(page) ?? 0]));
    const unheard = () =>
      waiting.filter(
        (page) => lossOf(page) === undefined && (frameCount.get(page) ?? 0) <= (seen.get(page) ?? 0)
      );
    // A tab that crashes in the wait is waited on no more, and the wait's end is no failure.
    await expect
      .poll(unheard, {
        message: "a heartbeat on every tab's live socket",
        timeout: SILENCE_WAITS.heartbeat.ms,
      })
      .toEqual([])
      .catch(() => undefined);
    // Read once more after the wait, whether it ended in time or not: a tab that still received
    // no heartbeat went silent here.
    wentSilent(unheard(), "heartbeat");
  };
  const startedSince = (from: number) =>
    log.slice(from).flatMap((entry) => {
      if (entry.entry !== "request") return [];
      const url = new URL(entry.url);
      const kind = requestKind(url, origin);
      return kind === "dispatch" || kind === "auth" || kind === "github"
        ? [{ key: readKey(entry.method, url), page: entry.page }]
        : [];
    });

  const observer = await openObserver(browser, api.baseUrl);
  // The wait bounds how long the observer's events view takes to send `events_start`. The server
  // answers a subscribe at once, so a minute with no `events_start` is a refusal the observer did
  // not see, and the row ends rather than waiting out its hours.
  const noEventsStart = sleep(60_000).then(() => {
    throw new Error("the observer's events view sent no events_start in 60 s");
  });
  await Promise.race([observer.started, noEventsStart]);
  // The id the events view first started after: no event at or below it is the observer's to
  // receive, so a head at or below it needs no wait (`windowOpen`).
  const observerStart = observer.frames
    .map((text) => serverFrame(text))
    .find((frame) => frame.type === "events_start");
  const observerSince =
    observerStart?.type === "events_start" ? BigInt(observerStart.since) : undefined;
  if (observerSince === undefined) {
    throw new Error("the observer's events view started with no events_start frame");
  }
  const context: BrowserContext = await asUser(browser, subjects.reader, {
    viewport: { height: 900, width: TAB_WORK_WIDTH },
  });
  // Once, on the context: its clock is every page's of it.
  await context.clock.install();
  /** Runs one call of the context's clock, `what`, which waits on every tab the context holds
   *  open, each wait bounded as `bounded` bounds it. While a crashed tab stays open, every clock
   *  call of the context fails `Target crashed`, and so does one in flight as a tab crashes:
   *  Playwright 1.64.1 adds the call's init script to every page before it moves any page's clock,
   *  and that is the step a crashed page fails. Such a failure, once a crash was seen, is that
   *  crash, so the call runs once more after the crashed tab is closed. A tab that stops answering
   *  holds the call until its bound passes and `bounded` closes the tab. Where the close fails the
   *  call, it failed in that same first step, before any page's clock moved, and it runs once more
   *  as after a crash. Where the call then returns, the hung tab held it in the step that moves
   *  each page's clock, which drops a closed page's failure (`safeNonStallingEvaluateInAllFrames`),
   *  so every other tab's clock moved once and the call is not run again: a `runFor` run twice
   *  would move them twice. Any other failure is the run's. */
  const onClock = async (what: string, call: () => Promise<void>) => {
    const closes = `the close of each tab the measure closed, before ${what}`;
    await bounded(closes, Promise.all(closing));
    const lostFrom = lost.length;
    try {
      await bounded(what, call());
    } catch (error) {
      const crashed = closing.length > 0 && message(error).includes("Target crashed");
      const hung = lost.slice(lostFrom).some((item) => item.cause === "hung");
      if (!crashed && !hung) throw error;
      await bounded(closes, Promise.all(closing));
      await bounded(what, call());
    }
  };
  /** `setHidden` of every tab the measure still reads, each bounded as `bounded` bounds it; a tab
   *  that crashes or stops answering as it is set is set no more. */
  const setTabsHidden = async (hidden: boolean) => {
    for (const [name, page] of [...tabs]) {
      const what = `setHidden of the ${name} tab to ${hidden ? "hidden" : "shown"}`;
      await bounded(what, setHidden(page, hidden)).catch((error: unknown) => {
        if (!wasClosed(name)) throw error;
      });
    }
  };
  const drewAt = new Map<TabWorkPage, string>();
  const entryChunks = new Map<TabWorkPage, { chunk: string | null; hash: string | null }>();
  const loadFrom = new Map<TabWorkPage, number>();
  for (const name of pages) {
    const page = await context.newPage();
    tabs.set(name, page);
    opened.set(name, page);
    record(page, name);
    const assets = new Map<string, Response>();
    page.on("response", (response) => {
      const path = new URL(response.url()).pathname;
      if (path.startsWith("/assets/")) assets.set(path, response);
    });
    loadFrom.set(name, log.length);
    const entry = TAB_WORK_PAGES[name];
    try {
      const opened = await page.goto(entry.address(pageSubjects), { timeout: LOAD_TIMEOUT_MS });
      const html = (await opened?.text()) ?? "";
      const chunk = /<script\b[^>]*\btype="module"[^>]*\bsrc="([^"]+)"/u.exec(html)?.[1] ?? null;
      // No step reads the page through `settledState` (`e2e/settled.ts`), whose poll ends at the
      // project's 15 s expect timeout: at `production-10x` one render pass of the issue page blocks
      // its main thread for about 80 s, so that poll fails before the page answers once.
      for (const step of entry.steps) {
        if (step === "open-issue-details") {
          const button = issueDetailsButton(page);
          await expect(button, `the ${name} page's Details button`).toHaveAttribute(
            "aria-expanded",
            /^(true|false)$/u,
            { timeout: LOAD_TIMEOUT_MS }
          );
          // Details is clicked only where it is shut. The wait above held `aria-expanded` to
          // `true` or `false`, which the header sets from the reader's choice as it mounts, and
          // that choice does not change after, so this one read is of a settled state.
          const expanded = await button.getAttribute("aria-expanded", { timeout: LOAD_TIMEOUT_MS });
          if (expanded === "false") await button.click({ timeout: LOAD_TIMEOUT_MS });
          await expect(
            page.getByTestId("issue-header").getByTestId("issue-details"),
            `the ${name} page's Details panel`
          ).toBeVisible({ timeout: LOAD_TIMEOUT_MS });
        }
        // At a large shape the projects page parses its whole issue list before it draws the
        // Board button, and the agents page draws every agent before the rail's row.
        if (step === "open-board-view")
          await page
            .getByRole("button", { exact: true, name: "Board" })
            .click({ timeout: LOAD_TIMEOUT_MS });
        // At `TAB_WORK_WIDTH` the rail is the page's column, never a sheet behind the Menu
        // control, so its row's link is clicked with no `openRail`.
        if (step === "open-agent-from-rail")
          await railAgentRow(page, viewed).getByRole("link").click({ timeout: LOAD_TIMEOUT_MS });
      }
      await expect(
        markLocator(page, entry.mark(pageSubjects)),
        `the ${name} page's mark`
      ).toBeVisible({
        timeout: LOAD_TIMEOUT_MS,
      });
      drewAt.set(name, new URL(page.url()).pathname + new URL(page.url()).search);
      let hash: string | null = null;
      if (chunk !== null) {
        // A tab that crashes in the wait for its entry chunk is waited on no more.
        await expect
          .poll(() => assets.has(chunk) || lostTo(name, "crash"), {
            message: `no answer to ${chunk}`,
            timeout: 120_000,
          })
          .toBe(true);
        const body = await assets.get(chunk)?.body();
        hash = body === undefined ? null : createHash("sha256").update(body).digest("hex");
      }
      entryChunks.set(name, { chunk, hash });
    } catch (error) {
      // A tab whose renderer crashed at its load fails the step it was in: the crash is its
      // breach, and the next tab loads.
      if (!lostTo(name, "crash")) throw error;
    }
  }
  await settle("the load", LOAD_TIMEOUT_MS);
  phase("the load");
  // Each page's copy of the context's clock catches up with real time on a timer of its own, so a
  // page whose main thread is busy reads behind the others (at `production` the first page read
  // more than a step behind, and the pause refused to move another page back): the pause is set
  // past the latest of them. A busy page's running clock can still pass that origin before the
  // pause reaches it, so the pause is retried with wider slack if that happens.
  const pauseSlacksMs = [0, 10_000, 30_000, 60_000, 120_000, 300_000] as const;
  for (const [attempt, slackMs] of pauseSlacksMs.entries()) {
    // A tab that crashes or stops answering as its clock is read is read no more.
    const clocks = (
      await bounded(
        "page.evaluate of each tab's clock for the pause after the load",
        Promise.all(
          [...tabs].map(([name, page]) =>
            page
              .evaluate(() => Date.now())
              .catch((error: unknown) => {
                if (wasClosed(name)) return null;
                throw error;
              })
          )
        )
      )
    ).filter((clock): clock is number => clock !== null);
    if (clocks.length === 0 && closing.length === 0) throw new Error("no page opened");
    // Where every tab crashed, no page's clock is left to read, and the pause stands past real time.
    const latest = clocks.length === 0 ? Date.now() : Math.max(...clocks);
    const originMs = latest + SETTLE_MS + slackMs;
    if (attempt > 0) {
      diagnose(
        `the pause after the load: attempt ${attempt + 1}/${pauseSlacksMs.length}, slack ${slackMs / 1000} s, origin ${originMs}`
      );
    }
    try {
      await onClock("context.clock.pauseAt for the pause after the load", () =>
        context.clock.pauseAt(originMs)
      );
      grid = { originMs };
      break;
    } catch (error) {
      const errorMessage = error instanceof Error ? error.message : String(error);
      if (
        !errorMessage.includes("Cannot fast-forward to the past") ||
        attempt === pauseSlacksMs.length - 1
      ) {
        throw error;
      }
    }
  }
  clockIndex = 0;
  await settle("the pause after the load", LOAD_TIMEOUT_MS);
  const loadTo = log.length;

  // The shown reads of each tab, read again by the server as the tab's viewer.
  const shown = new Map<TabWorkPage, Map<string, ShownRead>>(
    pages.map((page) => [page, new Map()])
  );
  const addShown = (from: number, to: number) => {
    for (const entry of log.slice(from, to)) {
      if (entry.entry !== "request") continue;
      const url = new URL(entry.url);
      if (!isShownRead(entry.method, requestKind(url, origin))) continue;
      const key = readKey(entry.method, url);
      const reads = shown.get(entry.page);
      if (reads === undefined || reads.has(key)) continue;
      reads.set(key, {
        key,
        pathWithQuery: `${url.pathname}${url.search}`,
        route: compareRoute(entry.method, url.pathname),
        tabHeaders: entry.requestHeaders,
      });
    }
  };
  addShown(0, loadTo);
  /** The shown reads of each tab the measure has not lost: a lost tab's reads are read no more. */
  const snapshot = () =>
    new Map(
      [...shown]
        .filter(([page]) => lossOf(page) === undefined)
        .map(([page, reads]) => [page, new Map(reads)])
    );
  const uniqueReads = (reads: ReadonlyMap<TabWorkPage, ReadonlyMap<string, ShownRead>>) => {
    const unique = new Map<string, ShownRead>();
    for (const byKey of reads.values())
      for (const read of byKey.values()) unique.set(readId(read), read);
    return [...unique.entries()];
  };
  const answer = (read: ShownRead): Promise<TabAnswer> =>
    api.readAsTheTab(read.pathWithQuery, subjects.reader, read.tabHeaders);
  const digests = async (reads: ReadonlyMap<TabWorkPage, ReadonlyMap<string, ShownRead>>) => {
    const found = new Map<string, string>();
    await eachLimited(uniqueReads(reads), 6, async ([id, read]) => {
      found.set(id, answerDigest(read.route, await answer(read)));
    });
    return found;
  };

  // The double read after the load: a field that differs and is on neither list is UNKNOWN.
  await eachLimited(uniqueReads(snapshot()), 6, async ([, read]) => {
    const twice = doubleRead(read.key, read.route, await answer(read), await answer(read));
    for (const path of twice.unlisted) {
      runUnknown(
        `the double read after the load: ${read.key} changed ${path}, which no list of left-out fields holds`
      );
    }
  });

  // The quiet step: single steps of the clock, which also learn each tab's timer reads.
  let timers: readonly TimerRead[] = [];
  let quietSpan: { from: number; to: number } | null = null;
  if (steps.quiet) {
    enter("the quiet step");
    const from = log.length;
    const start = clockIndex;
    const quietRequests: QuietRequest[] = [];
    while (clockIndex < start + QUIET_STEPS) {
      const move = nextQuietMove(clockState());
      if (move.move === "heartbeat") {
        await heartbeat();
        continue;
      }
      if (move.move !== "jump") throw new Error(`the quiet step cannot ${move.move}`);
      const stepFrom = log.length;
      await onClock("context.clock.pauseAt for a jump of the quiet step", () =>
        context.clock.pauseAt(gridTime(grid, move.toIndex))
      );
      clockIndex = move.toIndex;
      await settle("a quiet step");
      for (const request of startedSince(stepFrom))
        quietRequests.push({ ...request, index: clockIndex });
    }
    quietSpan = { from, to: log.length };
    const learned = learnTimers(quietRequests, clockIndex);
    timers = learned.timers;
    const byRead = new Map<string, number[]>();
    for (const request of quietRequests) {
      const id = `${request.page} ${request.key}`;
      byRead.set(id, [...(byRead.get(id) ?? []), request.index]);
    }
    for (const [id, indices] of byRead) diagnose(`quiet ${id}: steps ${indices.join(",")}`);
    for (const timer of timers) {
      diagnose(
        `timer ${timer.page} ${timer.key}: every ${timer.minSteps}-${timer.maxSteps} steps, due ${timer.dueFrom}-${timer.dueTo}`
      );
    }
    // A read sent in one step of the quiet step shows no period, and no window is kept clear of
    // it (`LearnedTimers`, e2e/tab-work/window.ts): named here, not passed over.
    for (const once of learned.seenOnce) {
      diagnose(`sent once in the quiet step, at step ${once.index}: ${once.page} ${once.key}`);
    }
    phase("the quiet step");
  }

  /** Moves the clock to a point no timer read of any tab may fall due near; a refusal's reason. */
  const placeWindow = async (): Promise<string | null> => {
    for (let moves = 0; moves < 60; moves += 1) {
      // A crashed tab's timer reads fall due no more, and a silent tab's are recorded no more, so
      // no window is kept clear of them.
      const move = nextMove(
        clockState(),
        timers.filter((timer) => lossOf(timer.page) === undefined)
      );
      if (move.move === "open") return null;
      if (move.move === "refuse") {
        diagnose(
          `refused after ${moves} moves at step ${clockIndex}: ${move.timer.page} ${move.timer.key}`
        );
        return `the timer read ${move.timer.page} ${move.timer.key}, every ${move.timer.minSteps} steps, falls inside every window`;
      }
      if (move.move === "heartbeat") {
        await heartbeat();
        continue;
      }
      const from = log.length;
      const fromIndex = clockIndex;
      await onClock("context.clock.pauseAt for a jump past the timers", () =>
        context.clock.pauseAt(gridTime(grid, move.toIndex))
      );
      clockIndex = move.toIndex;
      await settle("a jump past the timers");
      timers = afterStep(timers, {
        fromIndex,
        jump: true,
        requests: startedSince(from),
        toIndex: clockIndex,
      });
    }
    return "the clock found no point for a window in 60 moves";
  };
  const stepOn = async (what: string) => {
    await onClock(`context.clock.runFor for ${what}`, () => context.clock.runFor(SETTLE_MS));
    clockIndex += 1;
    await settle(what);
  };
  /** How many of the observer's events it had received as the last step of the last `flush` began:
   *  an event it received after may have reached a tab once that step's clock had run, and the
   *  refreshes its frame asks for start only when the clock runs again (`windowOpen`). */
  let flushedThrough = 0;
  const flush = async (what: string): Promise<number> => {
    await stepOn(`${what}'s settle`);
    let flushSteps = 0;
    for (;;) {
      const from = log.length;
      const received = observer.events.length;
      await stepOn(`${what}'s flush`);
      flushSteps += 1;
      const started = startedSince(from);
      // A chain past three steps is rare; the run says what each such step started.
      if (flushSteps > 3 && started.length > 0) {
        diagnose(
          `${what}: flush step ${flushSteps} started ${started.map((item) => `${item.page} ${item.key}`).join(", ")}`
        );
      }
      if (started.length === 0 || flushSteps === MAX_FLUSH_STEPS) flushedThrough = received;
      if (started.length === 0) return flushSteps;
      if (flushSteps === MAX_FLUSH_STEPS) return flushSteps + 1;
    }
  };
  /** The `event_head` that `GET /auth/whoami` answers the reader: the id at or below which every
   *  event is final (`authWhoami`, packages/envoy/internal/dispatch/routes/router.go). It asks
   *  again while the answer is `EVENT_HEAD_UNAVAILABLE`, which ends on its own and which the
   *  server answers only once it has waited for a head itself, until `deadline`; any other answer
   *  that holds no head, or one still unavailable at the deadline, answers why the head could not
   *  be read. */
  const readHead = async (deadline: number): Promise<bigint | string> => {
    for (;;) {
      const answered = await api.readAsTheTab("/auth/whoami", subjects.reader, {});
      const head = field(answered.body, "event_head");
      if (answered.status === 200 && typeof head === "string" && /^\d+$/u.test(head)) {
        return BigInt(head);
      }
      const code = field(answered.body, "code");
      const unavailable = answered.status === 503 && code === "EVENT_HEAD_UNAVAILABLE";
      if (!unavailable || Date.now() >= deadline) {
        return `the head could not be read before the open: GET /auth/whoami answered ${answered.status}${typeof code === "string" ? ` ${code}` : ""}`;
      }
    }
  };
  /** Reads the head, then waits, the clock paused and at most until `deadline`, until
   *  `windowOpen` no longer has the window `what` wait for the observer: answers the head and what
   *  `windowOpen` says then, or why the wait passed its bound. */
  const caughtUp = async (what: string, deadline: number): Promise<OpenCheck | string> => {
    const head = await readHead(deadline);
    if (typeof head === "string") return head;
    const held = () =>
      windowOpen(head, { events: observer.events, flushedThrough, startedAfter: observerSince });
    const first = held();
    if (first.open !== "wait") return { head, move: first };
    diagnose(
      `${what}: the head is event ${head}, and the observer has not received event ${first.eventId}; the open waits for it`
    );
    const waitFrom = Date.now();
    if (deadline > waitFrom) {
      await expect
        .poll(() => held().open, {
          message: `the observer receives every event at or below ${head}`,
          timeout: deadline - waitFrom,
        })
        .not.toBe("wait")
        .catch(() => undefined);
    }
    // Read once more after the wait, whether it ended in time or not.
    const after = held();
    if (after.open === "wait") {
      return `the observer did not receive event ${after.eventId}, at or below the head ${head} read before the open, in the open's ${SILENCE_WAITS.marker.ms / 1000} s`;
    }
    diagnose(
      `${what}: the observer received every event through ${head} after ${((Date.now() - waitFrom) / 1000).toFixed(1)} s`
    );
    return { head, move: after };
  };

  const runWindow = async (
    classType: EventType | null,
    round: number
  ): Promise<WindowOutcome | string> => {
    const what = classType ?? "the calibration";
    enter(what);
    const extra: string[] = [];
    // The shown reads of each tab, read by the server before the window: once nothing is left to
    // flush, since a flush can start a tab's write.
    const readBefore = async (): Promise<Pick<WindowOutcome, "before" | "shownBefore">> => {
      const shownBefore = snapshot();
      return { before: await digests(shownBefore), shownBefore };
    };
    let readsBefore: Pick<WindowOutcome, "before" | "shownBefore"> | null = null;
    // The window opens only once the observer has received every event at or below the head and
    // the tabs have flushed the work of each that came after the clock last flushed (`windowOpen`).
    // Its waits, on the head and on the observer, share the marker's bound; the reads, flushes and
    // moves of the clock between them spend none of it.
    let waitLeftMs = SILENCE_WAITS.marker.ms;
    const waitToOpen = async (): Promise<OpenCheck | string> => {
      const from = Date.now();
      const check = await caughtUp(what, from + waitLeftMs);
      waitLeftMs -= Date.now() - from;
      return check;
    };
    /** The head the window opens over, once `windowOpen` says it may open: null where the head
     *  could not be read or a bound passed, which leaves the window UNKNOWN. */
    let openHead: bigint | null = null;
    for (let flushes = 0; ; flushes += 1) {
      const refusal = await placeWindow();
      if (refusal !== null) return refusal;
      let check = await waitToOpen();
      if (typeof check !== "string" && check.move.open === "ready") {
        // The reads before the window take time: the head is read again after them, just before
        // the open.
        readsBefore = await readBefore();
        check = await waitToOpen();
      }
      if (typeof check === "string") {
        extra.push(check);
        break;
      }
      const { move } = check;
      if (move.open === "ready") {
        openHead = check.head;
        break;
      }
      readsBefore = null;
      for (const event of move.late) {
        diagnose(
          `${what}: ${describeEvent(event)}, at or below the head, reached the observer after the clock last flushed`
        );
      }
      const late = move.late.map((event) => describeEvent(event)).join(", ");
      if (flushes === MAX_OPEN_FLUSHES) {
        extra.push(
          `the window did not open in ${MAX_OPEN_FLUSHES} flushes: ${late} reached the observer after the last`
        );
        break;
      }
      const flushFrom = log.length;
      const flushFromIndex = clockIndex;
      const flushSteps = await flush(`the open of ${what}'s window`);
      diagnose(
        `${what}: flush ${flushes + 1} before the open, for ${late}, took ${flushSteps} flush steps`
      );
      timers = afterStep(timers, {
        fromIndex: flushFromIndex,
        jump: false,
        requests: startedSince(flushFrom),
        toIndex: clockIndex,
      });
      // A flush that did not settle leaves the window UNKNOWN; the loop still places the window
      // again, since the flush moved the clock.
      if (flushSteps > MAX_FLUSH_STEPS) {
        extra.push(
          `flush ${flushes + 1} before the open did not settle in ${MAX_FLUSH_STEPS} flush steps`
        );
      }
    }
    const { before, shownBefore } = readsBefore ?? (await readBefore());
    let state = settledWindow(classType, subjects.markerProject);
    const fromIndex = clockIndex;
    const openedSeq = log.length;
    const openAt = gridTime(grid, clockIndex + 1);
    await onClock(
      `context.clock.pauseAt for the open of ${classType ?? "the calibration"}'s window`,
      () => context.clock.pauseAt(openAt)
    );
    clockIndex += 1;
    state = stepWindow(state, { input: "open", seq: openedSeq });
    // A window that opened over a head begins at the observer's first event above it, which was
    // committed after the head was read, wherever the observer received it (`observedFromHead`).
    const observedFrom =
      openHead === null ? observer.events.length : observedFromHead(observer.events, openHead);
    const gapsFrom = observer.gaps.length;
    if (classType === null) {
      state = stepWindow(state, { call: "the marker alone", input: "write-returned" });
    } else {
      const call = classCall(classType);
      try {
        await makeClassEvent(api, classType, { ...baseContext, round, targets });
        state = stepWindow(state, { call, input: "write-returned" });
      } catch (error) {
        state = stepWindow(state, { answer: message(error), call, input: "write-failed" });
      }
    }
    const marker = await api.publishTestEvent(
      "handoff.recorded",
      { issue: subjects.markerIssue },
      templatedPayload("handoff.recorded", { handoff_id: randomUUID() })
    );
    const markerId = String(marker.id);
    state = stepWindow(state, { eventId: markerId, input: "marker-written" });
    let between: readonly EventReading[] | undefined;
    await expect
      .poll(
        () => {
          between = eventsBefore(observer, observedFrom, markerId);
          return between !== undefined;
        },
        { message: "the observer receives the marker", timeout: 60_000 }
      )
      .toBe(true);
    // A resume Dispatch replayed nothing of, while the window was open, may have skipped an event
    // of the window: the window is UNKNOWN for it rather than judged on what the observer kept.
    for (const gap of observer.gaps.slice(gapsFrom)) {
      extra.push(
        `the observer's events view resumed after event ${gap.resumedAfter} with no replay through event ${gap.startedAfter}`
      );
    }
    // A measured tab can write its own read state as the class event's frame reaches it, before
    // the marker: an event the reader is the actor of, after the first of the class's type, made
    // while a tab had sent a write in the window, is that tab's work and no second event.
    const tabWroteBy = () => tabWroteSince(log, silentWrites, openedSeq, origin);
    const observed = withoutOwnWrites(between ?? [], classType, subjects.reader, tabWroteBy());
    state = stepWindow(state, { between: observed, input: "observer-saw-marker" });
    // Read once for both inputs: nothing between them awaits, so the log is the same for each. A
    // tab the measure lost holds no view and receives nothing more.
    const reading = measured();
    const held = new Map(reading.map((page) => [page, subscriptionsOf(log, page)]));
    const views = Object.fromEntries(
      reading.map((page) => [
        page,
        [...(held.get(page)?.values() ?? [])].flatMap((byView) =>
          [...byView.values()].map((view) => view.viewKind)
        ),
      ])
    );
    state = stepWindow(state, { input: "tab-views", views });
    const receivers = reading.filter((page) => receivesEvents(held.get(page) ?? new Map()));
    if (state.phase === "class-seen")
      state = stepWindow(state, { input: "receivers", pages: receivers });
    const unreached = () =>
      receivers.filter(
        (page) =>
          lossOf(page) === undefined &&
          !accountSpan(log, page, openedSeq, log.length, origin).events.some(
            (event) => event.eventId === markerId
          )
      );
    // A tab that crashes in the wait is waited on no more, and the wait's end is no failure.
    await expect
      .poll(unreached, {
        message: "every tab that holds the events view receives the marker",
        timeout: SILENCE_WAITS.marker.ms,
      })
      .toEqual([])
      .catch(() => undefined);
    // Read once more after the wait, whether it ended in time or not: a tab that still holds no
    // frame of the marker went silent in this window.
    wentSilent(unreached(), "marker");
    const flushSteps = await flush(classType ?? "the calibration");
    const flushedSeq = log.length;
    // A measured tab's own write in the window - the issue page marking what it read, after the
    // class event drew - is the tab's work, counted with its requests, and no second event: an
    // event the reader is the actor of, made while a tab had sent a write in the window.
    const tabWrote = tabWroteBy();
    for (const page of pages) {
      for (const event of accountSpan(log, page, openedSeq, flushedSeq, origin).events) {
        const own =
          tabWrote &&
          event.actorId === subjects.reader &&
          event.eventId !== markerId &&
          event.eventId !== state.classEvent?.eventId;
        if (own) {
          diagnose(
            `${classType ?? "the calibration"}: event ${event.eventId} (${event.eventType}) is a tab's own write`
          );
          continue;
        }
        state = stepWindow(state, { event, input: "tab-frame", page });
      }
    }
    // A tab the measure lost in the window, to a crash or to silence, receives no frame more, so
    // it is waited on for the class event's no more.
    const waitingOn = state.waitingOn.filter((page) => lossOf(page) === undefined);
    if (state.phase === "class-seen" && waitingOn.length < state.waitingOn.length)
      state = stepWindow(state, { input: "receivers", pages: waitingOn });
    state = stepWindow(state, { flushSteps, input: "flushed", seq: flushedSeq });
    const after = await digests(shownBefore);
    state = stepWindow(state, { input: "judged" });
    timers = afterStep(timers, {
      fromIndex,
      jump: false,
      requests: startedSince(openedSeq),
      toIndex: clockIndex,
    });
    // The window's own write makes the ask (its publish mints the id, `inboxAskOpened`), so no
    // Inbox answer before the window can hold it: the answer after it is the one that can.
    if (classType === "ask.opened" && state.classEvent !== null) {
      const id = field(state.classEvent.payload, "id");
      const inboxAfter = JSON.stringify(await api.getInbox(reader));
      if (typeof id !== "string" || inboxAfter.includes(id)) {
        extra.push(`the Inbox answer after the window holds the published ask ${String(id)}`);
      }
    }
    addShown(openedSeq, flushedSeq);
    return { after, before, classType, extra, flushedSeq, openedSeq, shownBefore, state };
  };

  const outcomes: WindowOutcome[] = [];
  if (steps.windows) {
    const calibration = await runWindow(null, 0);
    phase(
      `the calibration (${typeof calibration === "string" ? calibration : calibration.state.unknowns.map((item) => item.why).join("; ") || "silent"})`
    );
    if (typeof calibration === "string") runUnknown(calibration);
    else {
      for (const item of calibration.state.unknowns) runUnknown(item.why, item.page);
      for (const why of calibration.extra) runUnknown(why);
      const changed = pages.flatMap((page) =>
        [...(calibration.shownBefore.get(page)?.values() ?? [])]
          .filter(
            (read) => calibration.before.get(readId(read)) !== calibration.after.get(readId(read))
          )
          .map((read) => ({ key: read.key, page }))
      );
      const accounts = pages.map((page) =>
        accountSpan(log, page, calibration.openedSeq, calibration.flushedSeq, origin)
      );
      runUnknowns.push(
        ...calibrationUnknowns(accounts, changed).map(
          (item): GroupUnknown => ({
            classType: null,
            group: "run",
            page: item.page,
            why: item.why,
          })
        )
      );
    }
    for (const [at, classType] of options.classes.entries()) {
      const outcome = await runWindow(classType, at + 1);
      phase(
        `${classType}'s window (${typeof outcome === "string" ? outcome : [...outcome.state.unknowns.map((item) => item.why), ...outcome.extra].join("; ") || `event ${outcome.state.classEvent?.eventId}`})`
      );
      if (typeof outcome === "string") {
        runUnknown(`${classType}: ${outcome}`);
        break;
      }
      outcomes.push(outcome);
    }
  }

  // The hidden step: every tab hidden, ten product writes, 5 minutes of the clock, shown again.
  const hiddenTabs: HiddenTab[] = [];
  if (steps.hidden) {
    enter("the hidden step");
    const shownBefore = snapshot();
    const before = await digests(shownBefore);
    await setTabsHidden(true);
    await settle("hiding the tabs");
    const hiddenFrom = log.length;
    for (let round = 1; round <= 2; round += 1) {
      await api.createComment(subjects.subjectIssue, { body: `A hidden step note ${round}.` }, bob);
      await api.editArtifact(
        subjects.specArtifactId,
        { ops: [{ after: "end", markdown: `Hidden step note ${round}.\n`, op: "insert" }] },
        bob
      );
      await api.patchIssue(
        subjects.secondIssue,
        { title: `Second issue, hidden step ${round}` },
        bob
      );
      await api.createAsk(
        subjects.secondIssue,
        { question: `Hidden step question ${round} on B?` },
        bob
      );
      await api.createAsk(
        subjects.secondIssue,
        { question: `Hidden step question ${round} by a session?` },
        { actor: { id: viewed, kind: "session" }, as: "agent" }
      );
    }
    await settle("the hidden step's writes");
    // Jumps as long as the live socket's silence bound allows, a real heartbeat between them: no
    // timer is learned here, and a tab whose socket is closed holds the clock back not at all.
    const end = clockIndex + QUIET_STEPS;
    while (clockIndex < end) {
      const frames = Object.values(clockState().lastFrameIndex);
      const to = frames.length === 0 ? end : Math.min(end, Math.min(...frames) + STEP_LIMIT_STEPS);
      if (to <= clockIndex) {
        await heartbeat();
        continue;
      }
      await onClock("context.clock.pauseAt for a jump of the hidden step", () =>
        context.clock.pauseAt(gridTime(grid, to))
      );
      clockIndex = to;
      await settle("a hidden step");
    }
    phase("the hidden step's five minutes");
    const fiveMinutes = log.length;
    const after = await digests(shownBefore);
    // From before the first tab is shown: a request it makes as it is shown is a read once shown.
    const shownFrom = log.length;
    await setTabsHidden(false);
    await settle("showing the tabs");
    await flush("showing the tabs");
    const shownTo = log.length;
    for (const page of pages) {
      const held = heldCounts(subscriptionsOf(log, page, fiveMinutes));
      const isRead = (kind: string) => kind === "dispatch" || kind === "auth";
      hiddenTabs.push({
        agentStreamsAtFiveMinutes: held.agentStreams,
        changedWhileHidden: [...(shownBefore.get(page)?.values() ?? [])]
          .filter((read) => before.get(readId(read)) !== after.get(readId(read)))
          .map((read) => read.key),
        page,
        readsAfterShow: accountSpan(log, page, shownFrom, shownTo, origin)
          .reads.filter((read) => isRead(read.kind))
          .map(({ bytes, key, requests }) => ({ bytes, key, requests })),
        requestsWhileHidden: accountSpan(log, page, hiddenFrom, fiveMinutes, origin)
          .reads.filter((read) => isRead(read.kind))
          .flatMap((read) => Array.from({ length: read.requests }, () => read.key)),
        subscribedAtLoad: log
          .slice(loadFrom.get(page) ?? 0, loadTo)
          .some(
            (entry) =>
              entry.entry === "frame-sent" &&
              entry.page === page &&
              clientFrame(entry.frameText).type === "subscribe"
          ),
        viewsAtFiveMinutes: held.views,
      });
    }
  }
  await bounded("the answers of the tabs' list reads", Promise.all(pending));
  writeFileSync(
    join(run.out, "raw", "observer.json"),
    `${JSON.stringify(observer.frames.map((frame) => serverFrame(frame)))}\n`
  );
  // The tabs' own sockets end here: what closes as the context closes is the measure's teardown,
  // which no count of a tab holds.
  const loggedBeforeClose = log.length;
  await context.close();
  await observer.close();

  // The issue that holds each ask and document the reads of a hook window name, read once for each
  // id from the server as the reader, before the sign-in step signs the reader out: the hook-window
  // rule judges a read of the event's own issue by it (`isOwnersRead`). An id the server does not
  // answer, or that no issue holds, stays unresolved.
  const ownerReads = new Map<string, OwnerIssueRead>();
  for (const outcome of outcomes) {
    if (outcome.classType === null || TAB_WORK_CLASSES[outcome.classType].source !== "hook")
      continue;
    for (const entry of log.slice(outcome.openedSeq, outcome.flushedSeq)) {
      if (entry.entry !== "request") continue;
      const url = new URL(entry.url);
      if (requestKind(url, origin) !== "dispatch") continue;
      const held = ownerIssueRead(ownerOfRead(readKey(entry.method, url)));
      if (held !== undefined) ownerReads.set(held.id, held);
    }
  }
  const ownerIssues = new Map<string, string>();
  await eachLimited([...ownerReads.values()], 6, async (held) => {
    const answered = await api.readAsTheTab(held.path, subjects.reader, {});
    const issue = issueOfOwnerAnswer(held.kind, answered);
    if (issue === null) {
      diagnose(
        `${held.id}: the server named no issue that holds it (status ${answered.status}), so a hook window reads it as another owner's`
      );
    } else ownerIssues.set(held.id, issue);
  });

  // The sign-in step, the last of the browser, in contexts of its own.
  const signIn = steps.signIn ? await signInStep(browser, subjects, diagnose) : null;
  if (signIn !== null) phase("the sign-in step");

  // Each loss of a tab, judged: the breach that names a crash, and an UNKNOWN of each class window
  // and group the loss cut short. What the tab measured before its loss is judged below as any
  // tab's, and what the loss cut short is judged by no group.
  const lostJudgments = lost.map((item) => ({
    judgment: judgeLost(item, entered),
    page: item.page,
  }));
  /** The judgments of the losses of `page`: none for a tab the measure read to the end. */
  const lossesOf = (page: TabWorkPage) =>
    lostJudgments.filter((item) => item.page === page).map((item) => item.judgment);
  /** Whether the page's step `where` was cut short by its loss. */
  const cutShort = (page: TabWorkPage, where: CrashWhere) =>
    cutByCrash(lossOf(page), entered, where);
  /** The UNKNOWN of each class window a loss cut short, where the window is UNKNOWN for a cause
   *  beside the loss: it stands on its own, with no crash as its cause. */
  const cutUnknowns: GroupUnknown[] = [];
  const judgedHidden = hiddenTabs.filter((tab) => !cutShort(tab.page, "the hidden step"));

  // The lines, printed before any bound is judged.
  const requestsWindows: RequestsWindow[] = [];
  const classFrames = new Map<TabWorkPage, LiveTab["classFrames"][number][]>(
    pages.map((page) => [page, []])
  );
  const pageLogs = new Map(pages.map((page) => [page, log.filter((entry) => entry.page === page)]));
  /** Each page's reads over the quiet step, which its line prints and `polls` judges. */
  const quietReads = new Map<TabWorkPage, readonly SpanRead[]>();
  if (quietSpan !== null) {
    for (const page of pages) {
      quietReads.set(page, accountSpan(log, page, quietSpan.from, quietSpan.to, origin).reads);
    }
  }
  const lines: TabWorkLine[] = pages.map((page): TabWorkLine => {
    const load = accountSpan(log, page, loadFrom.get(page) ?? 0, loadTo, origin);
    const loadRequests = load.reads.reduce((sum, read) => sum + read.requests, 0);
    const classes = outcomes.flatMap((outcome): ClassLine[] => {
      const classType = outcome.classType;
      if (classType === null) return [];
      const account = accountSpan(log, page, outcome.openedSeq, outcome.flushedSeq, origin);
      const before = outcome.shownBefore.get(page) ?? new Map<string, ShownRead>();
      const shownKeys = new Set(before.keys());
      const across = (key: string) => {
        const read = before.get(key);
        return read === undefined
          ? undefined
          : {
              afterDigest: outcome.after.get(readId(read)) ?? "",
              beforeDigest: outcome.before.get(readId(read)) ?? "",
              key,
            };
      };
      const reads = account.reads
        .filter((read) => read.kind !== "github")
        .map((read) => ({
          answer: readAnswer(read.key, shownKeys, across(read.key)),
          bytes: read.bytes,
          key: read.key,
          requests: read.requests,
        }));
      const changedReads = [...before.values()]
        .filter((read) => outcome.before.get(readId(read)) !== outcome.after.get(readId(read)))
        .map((read) => read.key);
      const eventId = outcome.state.classEvent?.eventId ?? null;
      const unknowns = [
        ...outcome.state.unknowns
          .filter((item) => item.scope === "class" || (item.scope === "page" && item.page === page))
          .map((item) => item.why),
        ...outcome.extra,
      ];
      const windowUnknown = unknowns.length === 0 ? null : [...new Set(unknowns)].join("; ");
      const lossUnknowns = lossesOf(page)
        .flatMap((judgment) => judgment.unknowns)
        .filter((item) => item.group === "requests" && item.classType === classType)
        .map((item) => item.why);
      const unknown =
        lossUnknowns.length === 0
          ? windowUnknown
          : [...lossUnknowns, ...(windowUnknown === null ? [] : [windowUnknown])].join("; ");
      const source = TAB_WORK_CLASSES[classType].source;
      const window: RequestsWindow = {
        classType,
        event: outcome.state.classEvent,
        loadRequests,
        ownerIssues,
        page,
        reads: reads.map(({ answer: judged, key, requests }) => ({
          answer: judged,
          key,
          requests,
        })),
        source,
        windowUnknown,
      };
      const eventFrames = account.events.filter((event) => event.eventId === eventId).length;
      if (lossUnknowns.length === 0) {
        requestsWindows.push(window);
        classFrames
          .get(page)
          ?.push({ changedShownReads: changedReads.length, classType, eventFrames });
      } else if (windowUnknown !== null) {
        cutUnknowns.push({ classType, group: "requests", page, why: windowUnknown });
      }
      return [
        {
          call: classCall(classType),
          changedReads,
          classType,
          eventFrames,
          eventId,
          framesReceived: account.framesReceived,
          reads: reads.map((read) => ({
            bytes: read.bytes,
            judged: readJudgment(window, read),
            key: read.key,
            requests: read.requests,
          })),
          source,
          unknown,
        },
      ];
    });
    const hidden = judgedHidden.find((tab) => tab.page === page);
    const pageLog = pageLogs.get(page) ?? [];
    return {
      classes,
      docSockets: pageLog.filter(
        (entry) => entry.entry === "socket-opened" && isDocSocketAddress(entry.url)
      ).length,
      drewAt: drewAt.get(page) ?? "",
      entryChunk: entryChunks.get(page)?.chunk ?? null,
      entryChunkHash: entryChunks.get(page)?.hash ?? null,
      hidden: hidden === undefined ? null : hiddenPart(hidden),
      liveSockets: pageLog.filter(
        (entry) => entry.entry === "socket-opened" && isLiveSocketAddress(entry.url)
      ).length,
      load: {
        bytes: load.reads.reduce((sum, read) => sum + read.bytes, 0),
        reads: load.reads.map((read) => ({
          bytes: read.bytes,
          key: read.key,
          requests: read.requests,
        })),
        requests: loadRequests,
      },
      page,
      polls:
        quietSpan === null || cutShort(page, "the quiet step")
          ? null
          : {
              reads: (quietReads.get(page) ?? []).map((read) => ({
                bytes: read.bytes,
                key: read.key,
                kind: read.kind,
                requests: read.requests,
              })),
            },
      shape: options.shape,
      unknowns: [
        ...runUnknowns.filter((item) => item.page === page).map((item) => item.why),
        ...lossesOf(page).map((judgment) => judgment.why),
      ],
    };
  });
  const printed = lines.map(formatLine);
  for (const line of printed) console.log(line);
  writeFileSync(join(run.out, "tab-work.jsonl"), `${printed.join("\n")}\n`);
  for (const page of pages) {
    writeFileSync(
      join(run.out, "raw", `${page}.json`),
      `${JSON.stringify(pageLogs.get(page) ?? [])}\n`
    );
  }

  // The bounds, judged only now.
  const liveOf = (page: TabWorkPage): LiveTab => {
    let open = 0;
    let most = 0;
    let subscribedEventsView = false;
    const sockets = new Set<number>();
    // What closed as the context closed is the measure's teardown, and no tab's; and a lost tab's
    // sockets count up to its loss, since what closed as it crashed is no work of the tab's, and
    // the measure records a silent tab no more.
    const loss = lossOf(page);
    const endSeq = loss?.seq ?? loggedBeforeClose;
    for (const entry of pageLogs.get(page) ?? []) {
      if (entry.seq >= endSeq) break;
      if (entry.entry === "socket-opened" && isLiveSocketAddress(entry.url)) {
        sockets.add(entry.socket);
        open += 1;
        most = Math.max(most, open);
      } else if (entry.entry === "socket-closed" && sockets.has(entry.socket)) {
        open -= 1;
      } else if (entry.entry === "frame-sent" && sockets.has(entry.socket)) {
        const frame = clientFrame(entry.frameText);
        if (frame.type === "subscribe" && frame.viewKind === "events") subscribedEventsView = true;
      }
    }
    return {
      classFrames: classFrames.get(page) ?? [],
      liveSocketsOpened: sockets.size,
      lostBy: loss?.cause,
      mostOpenAtOnce: most,
      openAtEnd: loss === undefined ? open : null,
      page,
      subscribedEventsView,
    };
  };
  const listReads: ListRead[] = log.flatMap((entry) => {
    if (entry.entry !== "request" || entry.method !== "GET") return [];
    const key = readKey(entry.method, new URL(entry.url));
    if (listFamilyOf(key) === undefined) return [];
    // A request with no answer recorded was still unanswered when the measure stopped reading its
    // page, or at the run's end: its items went uncounted, and no crash was seen to cut it off.
    const answer: ListAnswer = listAnswers.get(entry.requestId) ?? { itemsAnswered: null };
    return [{ ...answer, key, page: entry.page }];
  });
  const pollsTabs: PollsTab[] = [...quietReads]
    .filter(([page]) => !cutShort(page, "the quiet step"))
    .map(([page, reads]) => ({ page, reads }));
  const judged: GroupVerdict[] = [];
  for (const group of TAB_WORK_GROUPS) {
    if (group === "requests" && steps.windows) {
      const requests = judgeRequests(requestsWindows);
      judged.push({ ...requests, unknowns: [...requests.unknowns, ...cutUnknowns] });
    }
    if (group === "hidden" && steps.hidden) judged.push(judgeHidden(judgedHidden));
    if (group === "polls" && quietSpan !== null) judged.push(judgePolls(pollsTabs));
    if (group === "lists") judged.push(judgeLists(listReads));
    // A tab whose renderer crashed at its load is held to no bound of `live`: its load was cut
    // short, so a socket it had not opened yet is no zero count, and its crash's UNKNOWN stands.
    if (group === "live") {
      judged.push(judgeLive(pages.filter((page) => !cutShort(page, "the load")).map(liveOf)));
    }
    if (group === "sign-in" && signIn !== null) judged.push(judgeSignIn(signIn));
    if (group === "sockets") {
      judged.push(
        judgeSockets(lines.map((line) => ({ docSockets: line.docSockets, page: line.page })))
      );
    }
  }
  const verdicts = withCrashes(
    judged,
    lostJudgments.map((item) => item.judgment)
  );
  const unknowns = [...runUnknowns, ...verdicts.flatMap((verdict) => verdict.unknowns)];
  const summary = summaryBlock(lines, verdicts, unknowns, options.check);
  for (const line of summary) console.log(line);
  writeVerdict(run.out, verdictOf(printed, summary, verdicts, unknowns));
});
