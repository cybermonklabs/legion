import { copyFile, mkdir, readdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type {
  Browser,
  BrowserContext,
  Page,
  Request as PlaywrightRequest,
  TestInfo,
} from "@playwright/test";
import {
  type ConversationObservation,
  FROZEN_THREAD_BASE,
  type PairBuild,
  type PairSeats,
  type ParityRecord,
  REPLY_PAIR_UPDATES,
  type ReplyCalibrationPair,
  type ReplyPairKey,
  type ReplyPairKind,
  type ReplyUpdate,
  type ReplyUpdatePair,
  type RetiredThreadStage,
  type RowResult,
  replyPairDifferences,
  retiredThreadDifferences,
  type Surface,
  summarizeCalibration,
  type Turn,
} from "./acceptance/inbox-thread-parity-compare";
import {
  baseUrl,
  createArtifactComment,
  createComment,
  createMessage,
  deleteComment,
  deleteMessage,
  editComment,
  editMessage,
  getAsk,
  listAgentMessages,
  replyToMessageDelivery,
} from "./api";
import {
  apiPinCookie,
  pagePinCookie,
  processPinHeader,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import {
  observePairPage,
  type PairIdentity,
  readEventReceipt,
  readQuietly,
  SETTLE_AFTER_RELEASE_MS,
  SETTLE_BOUND_MS,
  waitForSettledReads,
} from "./inbox-thread-pair-observations";
import { BASE_BASE, seatOf } from "./inbox-thread-pair-seats";
import {
  type ParitySeed,
  type ParityThread,
  seedRetiredTimingControl,
  seedThreadParity,
} from "./inbox-thread-parity-seed";
import {
  attachJson,
  type ControlledPaintPair,
  controlledPaintPair,
  expandThread,
  holdConversationEvents,
  installElementTimingCensus,
  launchPaintBrowsers,
  measureNativePaint,
  normalizedJson,
  observeRoutes,
  openPairedParityThreads,
  PAINT_BROWSER_FLAGS,
  PAINT_FRAME_INTERVAL_MS,
  type PaintStages,
  paintStages,
  type ReadStart,
  threadSelector,
  writeParity,
} from "./inbox-thread-parity-snapshot";
import { captureRetiredQuestion, watchRetiredReadiness } from "./inbox-thread-retired";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { expect } from "./test";
import { signIn } from "./users";

type EventHold = Awaited<ReturnType<typeof holdConversationEvents>>;

interface ResourcePhases {
  url: string;
  fetchStart: number;
  connectStart: number;
  connectEnd: number;
  requestStart: number;
  responseStart: number;
  responseEnd: number;
  protocol: string;
}

interface FetchCall {
  at: number;
  url: string;
  method: string;
  open: number;
  settledAt: number | null;
}

interface ReadTimingWindow extends Window {
  __readTiming?: () => {
    installedAt: number;
    openAtInstall: { path: string; calledAt: number }[];
    calls: FetchCall[];
    resources: ResourcePhases[];
  };
}

/** Records, on both pages from now until `read`, each API GET's browser network phases
 *  (Playwright's `request.timing()` and the page's own Resource Timing entry, matched by URL and
 *  start), its proxy attribution and process pin, and how many of the page's fetches were open
 *  when the app called it: whether a late read waited before `requestStart` (the browser's six
 *  connections per origin over HTTP/1.1) or after it (proxy or server). No verdict reads it. */
async function installReadTiming(pages: readonly [Page, Page]): Promise<{
  read: (releasedAt: number | null) => Promise<unknown[]>;
}> {
  const finished: PlaywrightRequest[][] = [[], []];
  const listeners = pages.map((page, side) => {
    const listener = (request: PlaywrightRequest) => finished[side].push(request);
    page.on("requestfinished", listener);
    return listener;
  });
  await Promise.all(
    pages.map((page) =>
      page.evaluate(() => {
        const now = () => performance.timeOrigin + performance.now();
        const observed = Reflect.get(window, "__pairObservation") as
          | { fetches: { path: string; calledAt: number; fetchFulfilledAt: number | null }[] }
          | undefined;
        const openAtInstall = (observed?.fetches ?? [])
          .filter((entry) => entry.fetchFulfilledAt === null)
          .map(({ path, calledAt }) => ({ path, calledAt }));
        const calls: FetchCall[] = [];
        let open = 0;
        const original = window.fetch;
        window.fetch = new Proxy(original, {
          apply(target, receiver, args: Parameters<typeof window.fetch>) {
            const [input, init] = args;
            const request = input instanceof Request ? input : null;
            const call: FetchCall = {
              at: now(),
              url: new URL(request?.url ?? String(input), location.href).href,
              method: (init?.method ?? request?.method ?? "GET").toUpperCase(),
              open,
              settledAt: null,
            };
            calls.push(call);
            open += 1;
            const answer = Reflect.apply(target, receiver, args) as Promise<Response>;
            void answer
              .catch(() => undefined)
              .finally(() => {
                open -= 1;
                call.settledAt = now();
              });
            return answer;
          },
        });
        const resources: ResourcePhases[] = [];
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries() as PerformanceResourceTiming[])
            resources.push({
              url: entry.name,
              fetchStart: performance.timeOrigin + entry.fetchStart,
              connectStart: performance.timeOrigin + entry.connectStart,
              connectEnd: performance.timeOrigin + entry.connectEnd,
              requestStart: performance.timeOrigin + entry.requestStart,
              responseStart: performance.timeOrigin + entry.responseStart,
              responseEnd: performance.timeOrigin + entry.responseEnd,
              protocol: entry.nextHopProtocol,
            });
        });
        observer.observe({ type: "resource" });
        const installedAt = now();
        (window as ReadTimingWindow).__readTiming = () => {
          observer.disconnect();
          window.fetch = original;
          return { installedAt, openAtInstall, calls, resources };
        };
      })
    )
  );
  return {
    read: (releasedAt) =>
      Promise.all(
        pages.map(async (page, side) => {
          page.off("requestfinished", listeners[side]);
          const probe = await page.evaluate(() => {
            const read = (window as ReadTimingWindow).__readTiming;
            if (read === undefined) throw new Error("the read-timing probe is not installed");
            return read();
          });
          const reads = await Promise.all(
            finished[side]
              .filter(
                (request) =>
                  request.method() === "GET" && new URL(request.url()).pathname.startsWith("/api/")
              )
              .map(async (request) => {
                const timing = request.timing();
                const response = await request.response();
                const resource = probe.resources
                  .filter((entry) => entry.url === request.url())
                  .sort(
                    (a, b) =>
                      Math.abs(a.fetchStart - timing.startTime) -
                      Math.abs(b.fetchStart - timing.startTime)
                  )[0];
                const call = probe.calls
                  .filter(
                    (entry) => entry.url === request.url() && entry.at <= timing.startTime + 1
                  )
                  .at(-1);
                return {
                  path: new URL(request.url()).pathname,
                  start: timing.startTime,
                  playwright: {
                    connectStart: timing.connectStart,
                    connectEnd: timing.connectEnd,
                    requestStart: timing.requestStart,
                    responseStart: timing.responseStart,
                    responseEnd: timing.responseEnd,
                  },
                  resource: resource ?? null,
                  openAtCall: call?.open ?? null,
                  status: response?.status() ?? null,
                  attribution: response?.headers()[responseAttributionHeader.toLowerCase()] ?? null,
                  pin: (await request.allHeaders())[processPinHeader.toLowerCase()] ?? null,
                };
              })
          );
          return {
            installedAt: probe.installedAt,
            openAtInstall: probe.openAtInstall,
            calls: probe.calls,
            reads: reads.filter((entry) => releasedAt === null || entry.start >= releasedAt),
          };
        })
      ),
  };
}

/** Whether the reply pairs record their Chromium traces and read timing. No verdict reads them. */
const TRACING = process.env.DISPATCH_E2E_THREAD_PAINT_TRACE === "1";
/** Whether the reply pairs record their scroll and React commit censuses and keep the builds'
 *  source maps: with the trace, or with the census alone, which adds no trace's load to a run
 *  that reproduces an untraced one. No verdict reads them. */
const RECORDING = TRACING || process.env.DISPATCH_E2E_THREAD_PAINT_CENSUS === "1";

interface ScrollCensusWindow extends Window {
  __scrollCensus?: {
    census: {
      installedAt: number;
      installed: unknown;
      frames: unknown[];
      scrolls: unknown[];
      calls: unknown[];
    };
    sample: () => unknown;
    stop: () => void;
  };
}

/** Records, on both pages from now until `read`, how the Inbox pane's scroller moves: its
 *  position and top turn at each witness read (one per commanded frame, once `followWitness`
 *  wraps the witness), every scroll event inside the pane with the turn then at its top, and every
 *  `scrollIntoView`, `scrollTo`, `scroll`, `scrollBy` or `scrollTop` write on an element inside the
 *  pane with its caller's stack. `read` adds each side's last witness state when asked. */
async function installScrollCensus(pages: readonly [Page, Page]): Promise<{
  followWitness: () => Promise<void>;
  read: (witness: boolean) => Promise<unknown[]>;
}> {
  await Promise.all(
    pages.map((page) =>
      page.evaluate(() => {
        const pane = () => document.querySelector('[data-testid="inbox-pane"]');
        const scroller = () => pane()?.querySelector("[data-inbox-pane-scroller]") ?? null;
        const inPane = (node: unknown): node is Element =>
          node instanceof Element && (pane()?.contains(node) ?? false);
        const describe = (node: Element) => {
          if (node === scroller()) return "scroller";
          const turn = node.closest("[data-inbox-thread-turn]");
          if (turn !== null) return `turn:${turn.getAttribute("data-inbox-thread-turn")}`;
          const id = node.getAttribute("data-testid");
          return `${node.tagName.toLowerCase()}${id === null ? "" : `[${id}]`}`;
        };
        const top = () => {
          const column = scroller();
          if (column === null) return null;
          const edge = column.getBoundingClientRect().top;
          for (const turn of pane()?.querySelectorAll("[data-inbox-thread-turn]") ?? []) {
            const rect = turn.getBoundingClientRect();
            if (rect.height > 0 && rect.bottom > edge + 1)
              return {
                turn: turn.getAttribute("data-inbox-thread-turn"),
                offset: Math.round(rect.top - edge),
              };
          }
          return null;
        };
        const sample = () => {
          const column = scroller();
          return {
            at: Date.now(),
            scrollTop: column?.scrollTop ?? null,
            scrollHeight: column?.scrollHeight ?? null,
            clientHeight: column?.clientHeight ?? null,
            top: top(),
          };
        };
        const census = {
          installedAt: Date.now(),
          installed: sample(),
          frames: [] as unknown[],
          scrolls: [] as unknown[],
          calls: [] as unknown[],
        };
        const onScroll = (event: Event) => {
          const target = event.target;
          if (!inPane(target)) return;
          census.scrolls.push({
            at: Date.now(),
            target: describe(target),
            scrollTop: target.scrollTop,
            top: top(),
          });
        };
        document.addEventListener("scroll", onScroll, { capture: true, passive: true });
        // The first three lines are the error, this stack reader and the wrapper.
        const stack = () =>
          (new Error().stack ?? "")
            .split("\n")
            .slice(3, 15)
            .map((line) => line.trim());
        const restores: (() => void)[] = [];
        for (const method of ["scrollIntoView", "scrollTo", "scroll", "scrollBy"]) {
          const original = Reflect.get(Element.prototype, method) as (
            this: Element,
            ...args: unknown[]
          ) => unknown;
          Reflect.set(Element.prototype, method, function (this: Element, ...args: unknown[]) {
            if (inPane(this))
              census.calls.push({
                at: Date.now(),
                method,
                target: describe(this),
                args: JSON.stringify(args)?.slice(0, 200) ?? null,
                scrollTopBefore: scroller()?.scrollTop ?? null,
                stack: stack(),
              });
            return Reflect.apply(original, this, args);
          });
          restores.push(() => Reflect.set(Element.prototype, method, original));
        }
        const scrollTop = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
        const { get, set } = scrollTop ?? {};
        if (scrollTop !== undefined && get !== undefined && set !== undefined) {
          Object.defineProperty(Element.prototype, "scrollTop", {
            ...scrollTop,
            set(this: Element, value: number) {
              if (inPane(this))
                census.calls.push({
                  at: Date.now(),
                  method: "scrollTop=",
                  target: describe(this),
                  args: String(value),
                  scrollTopBefore: get.call(this),
                  stack: stack(),
                });
              set.call(this, value);
            },
          });
          restores.push(() => Object.defineProperty(Element.prototype, "scrollTop", scrollTop));
        }
        Object.defineProperty(window, "__scrollCensus", {
          configurable: true,
          value: {
            census,
            sample,
            stop: () => {
              document.removeEventListener("scroll", onScroll, { capture: true });
              for (const restore of restores) restore();
            },
          },
        });
      })
    )
  );
  return {
    followWitness: async () => {
      await Promise.all(
        pages.map((page) =>
          page.evaluate(() => {
            const host = window as ScrollCensusWindow & ReplyWitnessWindow;
            const census = host.__scrollCensus;
            const witness = host.__paintWitness;
            if (census === undefined || witness === undefined)
              throw new Error("the scroll census follows a witness that is not installed");
            const read = witness.read;
            witness.read = () => {
              census.census.frames.push(census.sample());
              return read();
            };
          })
        )
      );
    },
    read: (witness) =>
      Promise.all(
        pages.map((page) =>
          page.evaluate((witness) => {
            const host = window as ScrollCensusWindow & ReplyWitnessWindow;
            const census = host.__scrollCensus;
            if (census === undefined) throw new Error("the scroll census is not installed");
            census.stop();
            return {
              ...census.census,
              ended: census.sample(),
              witness: witness ? (host.__paintWitness?.read() ?? null) : undefined,
            };
          }, witness)
        )
      ),
  };
}

interface ReactCommitWindow extends Window {
  __reactCommits?: {
    start: () => void;
    read: () => {
      types: { name: string; source: string }[];
      commits: {
        at: number;
        unmounted: number;
        total: number;
        rendered: [number, string | null, Record<string, string | number>, 0 | 1][];
      }[];
    };
  };
}

/** Installs, before the page's first navigation, a React DevTools hook (`__REACT_DEVTOOLS_
 *  GLOBAL_HOOK__`, which production React calls at each commit) that, once started, records each
 *  commit's components that rendered: their type (by index into a table of minified names and the
 *  start of each function's source, which the build's source maps name), key, id-like props and
 *  whether they mounted. A subtree React left untouched is skipped, as React DevTools skips it. */
async function installReactCommitCensus(page: Page): Promise<void> {
  await page.addInitScript(() => {
    interface Fiber {
      tag: number;
      type: unknown;
      key: string | null;
      flags: number;
      alternate: Fiber | null;
      child: Fiber | null;
      sibling: Fiber | null;
      memoizedProps: unknown;
    }
    type Read = ReturnType<NonNullable<ReactCommitWindow["__reactCommits"]>["read"]>;
    // Function, class, forwardRef, memo and simple memo components.
    const COMPONENTS = new Set([0, 1, 11, 14, 15]);
    const PERFORMED_WORK = 1;
    const LIMIT = 3_000;
    const ID_PROPS = /^(item|askId|ask|blockId|artifactId|threadId|id|row|root|kind)$/;
    const indices = new Map<unknown, number>();
    const types: Read["types"] = [];
    let commits: Read["commits"] = [];
    let recording = false;
    let unmounted = 0;
    const component = (type: unknown): unknown =>
      type !== null && typeof type === "object"
        ? component(Reflect.get(type, "render") ?? Reflect.get(type, "type"))
        : type;
    const indexOf = (type: unknown) => {
      const known = indices.get(type);
      if (known !== undefined) return known;
      const index = types.length;
      indices.set(type, index);
      types.push(
        typeof type === "function"
          ? {
              name: String(Reflect.get(type, "displayName") ?? type.name),
              source: Function.prototype.toString.call(type).slice(0, 160),
            }
          : { name: String(type), source: "" }
      );
      return index;
    };
    const idProps = (props: unknown) => {
      const out: Record<string, string | number> = {};
      if (props !== null && typeof props === "object")
        for (const [name, value] of Object.entries(props))
          if (ID_PROPS.test(name) && (typeof value === "string" || typeof value === "number"))
            out[name] = typeof value === "string" ? value.slice(0, 80) : value;
      return out;
    };
    const walk = (first: Fiber | null, rendered: Read["commits"][number]["rendered"]) => {
      for (let fiber = first; fiber !== null; fiber = fiber.sibling) {
        const mounted = fiber.alternate === null;
        if (COMPONENTS.has(fiber.tag) && (mounted || (fiber.flags & PERFORMED_WORK) !== 0))
          rendered.push([
            indexOf(component(fiber.type)),
            fiber.key,
            idProps(fiber.memoizedProps),
            mounted ? 1 : 0,
          ]);
        if (mounted || fiber.child !== fiber.alternate?.child) walk(fiber.child, rendered);
      }
    };
    const renderers = new Map<number, unknown>();
    Object.defineProperty(window, "__REACT_DEVTOOLS_GLOBAL_HOOK__", {
      configurable: true,
      value: {
        supportsFiber: true,
        isDisabled: false,
        renderers,
        inject: (internals: unknown) => {
          renderers.set(renderers.size + 1, internals);
          return renderers.size;
        },
        onCommitFiberRoot: (_renderer: number, root: { current: Fiber }) => {
          if (!recording) return;
          const rendered: Read["commits"][number]["rendered"] = [];
          walk(root.current, rendered);
          commits.push({
            at: Date.now(),
            unmounted,
            total: rendered.length,
            rendered: rendered.slice(0, LIMIT),
          });
          unmounted = 0;
        },
        onCommitFiberUnmount: () => {
          if (recording) unmounted += 1;
        },
        onPostCommitFiberRoot: () => undefined,
        setStrictMode: () => undefined,
        checkDCE: () => undefined,
      },
    });
    const census: NonNullable<ReactCommitWindow["__reactCommits"]> = {
      start: () => {
        commits = [];
        unmounted = 0;
        recording = true;
      },
      read: () => {
        recording = false;
        return { types: structuredClone(types), commits };
      },
    };
    Object.defineProperty(window, "__reactCommits", { value: census });
  });
}

function onReactCommits<A extends "start" | "read">(page: Page, action: A) {
  return page.evaluate((action) => {
    const census = (window as ReactCommitWindow).__reactCommits;
    if (census === undefined) throw new Error("the React commit census is not installed");
    return action === "start" ? census.start() : census.read();
  }, action);
}

/** Copies each build's entry and chunk scripts (`assets/*.js`) with their hidden source maps
 *  (`build.sourcemap` "hidden", which the build's `hiddenSourceMaps` moves to `source-maps/` beside
 *  `assets/`) into the test's output, so a trace's script positions and the React commit census's
 *  function sources can be named offline. */
async function keepSourceMaps(info: TestInfo): Promise<void> {
  for (const build of ["a", "b"] as const) {
    const into = info.outputPath("source-maps", build);
    await mkdir(into, { recursive: true });
    for (const [directory, suffix] of [
      ["assets", ".js"],
      ["source-maps", ".js.map"],
    ] as const) {
      const from = join(webDistOf(build), directory);
      for (const name of await readdir(from))
        if (name.endsWith(suffix)) await copyFile(join(from, name), join(into, name));
    }
  }
}

/** The paths of the page's read-mark writes: a thread's mark, Mark all read, a document's last
 *  read version and an agent session's state. A GET of any of them is a read, not a mark. */
const READ_MARK_WRITES = [
  "^/api/v1/me/threads/[^/]+/read$",
  "^/api/v1/me/inbox/read$",
  "^/api/v1/me/documents/[^/]+/read$",
  "^/api/v1/me/agents/[^/]+/state$",
];

function isReadMarkWrite(method: string, url: string): boolean {
  const path = new URL(url).pathname;
  return (
    method.toUpperCase() !== "GET" &&
    READ_MARK_WRITES.some((pattern) => new RegExp(pattern).test(path))
  );
}

/** The live event each reply change appends. A message reply appends message.answered, never
 *  message.created: an issue reply through createMessage with in_reply_to (api/messages.go) and an
 *  agent's reply through POST /api/v1/messages/{id}/reply (api/message_delivery.go), in both
 *  builds. */
const REPLY_EVENTS: Record<"comment" | "message", Record<ReplyUpdate, string>> = {
  comment: { add: "comment.created", edit: "comment.edited", delete: "comment.deleted" },
  message: { add: "message.answered", edit: "message.edited", delete: "message.deleted" },
};

interface ReplyFixture {
  kind: ReplyPairKind;
  fixture: number;
  seats: PairSeats;
  thread: ParityThread;
  controlThread: ParityThread;
  retiredReadiness?: ReturnType<typeof watchRetiredReadiness>;
  aliases: Record<string, string>;
  pair: ControlledPaintPair;
  events: readonly [EventHold, EventHold];
  /** Each page's main-frame navigations since the thread was open. */
  navigations: () => { selected: number; control: number };
}

interface ReplyChange {
  selector: string;
  row: string;
  root: string;
  update: ReplyUpdate;
  text: string;
  previous: string | null;
}

interface ReplyWitnessWindow extends Window {
  __paintWitness?: {
    read: () => {
      matches: boolean;
      contentAt: number | null;
      observation: ConversationObservation;
      rect: { x: number; y: number; width: number; height: number } | null;
      change: { shown: boolean; inView: boolean };
      /** The page's turns as the comparison reads them, at the frame this read is made in. */
      content: Turn[];
    };
    stop: () => void;
  };
  __threadParity?: { read: () => Surface };
}

/** The GET reads that refresh `thread` in either build: the base's owner-wide comment or message
 *  list, the candidate's focused read, an ask's read and the agent conversation list. */
function isThreadRead(thread: ParityThread): (url: URL) => boolean {
  const paths = new Set<string>();
  if (thread.storage === "ask") paths.add(`/api/v1/asks/${thread.id}`);
  else if (thread.kind === "agent")
    paths.add(`/api/v1/agents/${THREAD_SESSION.session_id}/messages`);
  else if (thread.storage === "message") {
    paths.add(`/api/v1/issues/${thread.issue}/messages`);
    paths.add(`/api/v1/issues/${thread.issue}/messages/${thread.id}`);
  } else {
    paths.add(`/api/v1/comments/${thread.id}`);
    if (thread.issue !== null) paths.add(`/api/v1/issues/${thread.issue}/comments`);
    if (thread.artifact !== null) paths.add(`/api/v1/artifacts/${thread.artifact}/comments`);
  }
  return (url) => paths.has(url.pathname);
}

/** Leaves every read mark the page writes unanswered, so the reader's marks stay as seeded on
 *  both pages through every pair and neither page draws a refused mark's notice. The page's own
 *  `fetch` holds each mark until its signal aborts, which is how a held request ends too; every
 *  other call goes to the browser untouched. A `page.route` would instead pause every request of
 *  the page in Playwright until the browser's UI thread, which also encodes each frame capture,
 *  hands it over, so a slow capture on one side would delay that side's reads. */
async function leaveReadMarksUnanswered(page: Page): Promise<void> {
  await page.addInitScript((patterns) => {
    const writes = patterns.map((pattern) => new RegExp(pattern));
    const held: string[] = [];
    Object.defineProperty(window, "__heldReadMarks", { value: held });
    window.fetch = new Proxy(window.fetch, {
      apply(target, receiver, args: Parameters<typeof fetch>) {
        const [input, init] = args;
        const request = input instanceof Request ? input : null;
        const method = (init?.method ?? request?.method ?? "GET").toUpperCase();
        const url = new URL(request?.url ?? String(input), location.href);
        if (method === "GET" || !writes.some((write) => write.test(url.pathname)))
          return Reflect.apply(target, receiver, args);
        held.push(`${method} ${url.pathname}`);
        const signal = init?.signal ?? request?.signal ?? null;
        return new Promise<Response>((_, reject) => {
          if (signal === null) return;
          if (signal.aborted) reject(signal.reason);
          else signal.addEventListener("abort", () => reject(signal.reason), { once: true });
        });
      },
    });
  }, READ_MARK_WRITES);
}

async function writeChange(
  thread: ParityThread,
  update: ReplyUpdate,
  body: string,
  reply: string | null,
  process?: PairBuild
): Promise<string> {
  const writer =
    thread.kind === "retired-decision" ? { ...asSession(), process } : { login: "bob", process };
  if (update !== "add") {
    if (reply === null) throw new Error(`a reply ${update} has no reply to change`);
    if (thread.storage === "message") {
      if (update === "edit") await editMessage(reply, { body }, writer);
      else await deleteMessage(reply, writer);
    } else if (update === "edit") await editComment(reply, { body }, writer);
    else await deleteComment(reply, writer);
    return reply;
  }
  if (thread.kind === "agent") {
    await replyToMessageDelivery(
      thread.id,
      { attempt: 1, body },
      { id: THREAD_SESSION.session_id, kind: "session" },
      { followUp: true }
    );
    const read = (await listAgentMessages(THREAD_SESSION.session_id)).find(
      (entry) => entry.message.id === thread.id
    );
    const added = read?.replies?.find((entry) => entry.body === body);
    if (added === undefined) throw new Error("the agent's delivery callback stored no reply");
    return added.id;
  }
  if (thread.storage === "message") {
    if (thread.issue === null) throw new Error("an issue message has no issue owner");
    return (await createMessage(thread.issue, { body, in_reply_to: thread.id }, writer)).id;
  }
  const input =
    thread.storage === "ask" ? { ask_id: thread.id, body } : { body, reply_to: thread.id };
  if (thread.artifact !== null)
    return (await createArtifactComment(thread.artifact, input, writer)).id;
  if (thread.issue === null) throw new Error("a comment thread has no owner");
  return (await createComment(thread.issue, input, writer)).id;
}

/** The entries the parity snapshot's read gives a question's own card and a decision's block, not
 *  a reply: retirement draws them otherwise by design. */
const DECISION_ENTRIES: Record<string, true> = { question: true, block: true };

/** What the parity snapshot's watch of the opened thread (`openPairedParityThreads`) reads of it
 *  now: its turns, ids named as the seed named them, and its folds. */
function readThreadSurface(page: Page): Promise<Surface> {
  return page.evaluate(() => {
    const watch = Reflect.get(window, "__threadParity") as { read: () => Surface } | undefined;
    if (watch === undefined) throw new Error("the opened thread is not watched");
    return watch.read();
  });
}

/** The page's turns once two reads agree, with the page's API reads in flight at the read that
 *  gave them, counted in the same evaluate. */
async function settledTurns(
  page: Page,
  selector: string
): Promise<{ value: Turn[]; inFlight: number }> {
  let inFlight = 0;
  let last = "";
  let turns: Turn[] = [];
  let waiting = "the thread was not read";
  await expect
    .poll(
      async () => {
        const state = await page.evaluate((selector) => {
          const host = window as ReplyWitnessWindow;
          const pane = document.querySelector('[data-testid="inbox-pane"]');
          const body = pane?.querySelector(selector);
          let waiting: string | null = null;
          if (pane === null) waiting = "the Inbox pane is absent";
          else if (body === null || body === undefined || !body.checkVisibility())
            waiting = "the thread is not drawn";
          else if (
            pane.querySelector(
              '[aria-busy="true"], [data-inbox-pane-early], [data-markdown-pending]'
            ) !== null
          )
            waiting = "the pane is still loading";
          else if (host.__threadParity === undefined) waiting = "the thread is not watched";
          else {
            // An ask's turn line names whom it waits on from the reader's identity, so a page
            // still reading it draws another line than the same page once it has the answer.
            const identity = Reflect.get(window, "__pairIdentity") as PairIdentity | undefined;
            if (identity === undefined || !identity.known || identity.inFlight > 0)
              waiting = "the reader's identity is not known on the page";
          }
          const reads = Reflect.get(window, "__pairReads") as { inFlight: number } | undefined;
          if (reads === undefined) throw new Error("the paired page observer is not installed");
          return {
            waiting,
            turns: waiting === null ? (host.__threadParity?.read().turns ?? []) : [],
            top: body?.getBoundingClientRect().top ?? null,
            inFlight: reads.inFlight,
          };
        }, selector);
        const { inFlight: readsOut, ...shown } = state;
        const json = JSON.stringify(shown);
        const agreed = state.waiting === null && json === last;
        last = json;
        waiting = state.waiting ?? "the thread changed between two reads";
        turns = state.turns;
        inFlight = readsOut;
        return agreed;
      },
      { timeout: 30_000, message: "the paired thread settles" }
    )
    .toBe(true)
    .catch((error: unknown) => {
      throw new Error(`the paired thread never settled: ${waiting}`, { cause: error });
    });
  return { value: turns, inFlight };
}

async function prepareReplyWitness(
  page: Page,
  change: ReplyChange,
  aliases: Record<string, string>
): Promise<{ scroller: number[]; focus: number[]; room: number }> {
  return page.evaluate(
    async ({ change, aliases }) => {
      const host = window as ReplyWitnessWindow;
      host.__paintWitness?.stop();
      const whoami: unknown = await (await fetch("/auth/whoami")).json();
      const reader =
        whoami !== null && typeof whoami === "object" && "login" in whoami
          ? String(whoami.login)
          : "";
      const words = (node: Element) => {
        const copy = node.cloneNode(true) as Element;
        for (const time of copy.querySelectorAll("time")) time.remove();
        return (copy.textContent ?? "").replace(/\s+/g, " ").trim();
      };
      const pane = () => document.querySelector('[data-testid="inbox-pane"]');
      const bodies = () => [...(pane()?.querySelectorAll(change.selector) ?? [])];
      const turns = () => {
        const owners = bodies();
        return [
          ...(pane()?.querySelectorAll("[data-inbox-thread-turn], [data-reply]") ?? []),
        ].filter((node) => owners.some((body) => body === node || body.contains(node)));
      };
      const holding = (text: string) => turns().find((node) => words(node).includes(text));
      const box = (node: Element) => {
        const rect = node.getBoundingClientRect();
        return { x: rect.x, y: rect.y, width: rect.width, height: rect.height };
      };
      const bound = () =>
        pane()?.querySelector("[data-inbox-pane-scroller]")?.getBoundingClientRect();
      const inView = (rect: { x: number; y: number; width: number; height: number }) => {
        const scroller = bound();
        return (
          document.visibilityState === "visible" &&
          scroller !== undefined &&
          rect.width > 0 &&
          rect.height > 0 &&
          rect.y >= Math.max(0, scroller.top) &&
          rect.y + rect.height <= Math.min(innerHeight, scroller.bottom) &&
          rect.x >= Math.max(0, scroller.left) &&
          rect.x + rect.width <= Math.min(innerWidth, scroller.right)
        );
      };
      const focus =
        change.update === "add"
          ? turns().at(-1)
          : holding(change.update === "edit" ? (change.previous ?? "") : change.text);
      if (focus === undefined) throw new Error(`the ${change.update}'s place is not drawn`);
      focus.scrollIntoView({
        block: change.update === "add" ? "start" : "center",
        behavior: "instant",
      });
      const focused = box(focus);
      const scroller = bound();
      if (scroller === undefined) throw new Error("the Inbox pane has no scroller");
      const removed = change.update === "delete" ? focused : null;
      if (removed !== null && !inView(removed))
        throw new Error("comparative proof unavailable: the reply to delete is not drawn in view");
      const minimum = turns().length - (change.update === "delete" ? 1 : 0);
      const marker = document.createElement("div");
      marker.setAttribute("aria-hidden", "true");
      marker.style.cssText =
        "position:fixed;left:0;top:0;width:6px;height:6px;background:#ff0000;z-index:2147483647;pointer-events:none";
      document.body.append(marker);
      const alias = (id: string) => aliases[id] ?? id;
      let contentAt: number | null = null;
      let state: Omit<
        ReturnType<NonNullable<ReplyWitnessWindow["__paintWitness"]>["read"]>,
        "content"
      >;
      const update = () => {
        const nodes = turns();
        const drawn = bodies().length > 0;
        const selected =
          document.querySelector(`[data-inbox-row="${change.row}"][data-inbox-selected="true"]`) !==
          null;
        const pending = bodies().some((body) => body.querySelector("[data-markdown-pending]"));
        const fold = [...(pane()?.querySelectorAll("button") ?? [])].find((button) =>
          /^Show (\d+ earlier repl(y|ies)|fewer replies)$/.test(words(button))
        );
        const target = change.update === "delete" ? undefined : holding(change.text);
        const rect = removed ?? (target === undefined ? null : box(target));
        const shown =
          change.update === "delete"
            ? holding(change.text) === undefined
            : target !== undefined &&
              target.querySelector("[data-markdown-pending]") === null &&
              (change.previous === null || holding(change.previous) === undefined);
        const visible = rect !== null && inView(rect);
        const matches =
          drawn && selected && !pending && nodes.length >= minimum && shown && visible;
        if (matches && contentAt === null) contentAt = Date.now();
        state = {
          matches,
          contentAt,
          rect,
          change: { shown, inView: visible },
          observation: {
            at: Date.now(),
            drawn: {
              reader,
              root: drawn ? alias(change.root) : null,
              selected,
              unavailable: selected && !pending && nodes.length === 0,
              pending,
              expanded: fold === undefined || fold.getAttribute("aria-expanded") === "true",
              turns: nodes.map((node, index) => {
                const deleted = node.querySelector("[data-post-deleted]") !== null;
                return {
                  id: alias(node.getAttribute("data-inbox-thread-turn") ?? `ask-reply/${index}`),
                  body: deleted ? "" : words(node),
                  deleted,
                  edited: /(^|\W)edited(\W|$)/.test(words(node)),
                  withdrawn: node.querySelector('[data-testid="agent-reply-withdrawn"]') !== null,
                  unread: node.hasAttribute("data-inbox-thread-unread"),
                };
              }),
            },
          },
        };
        const color = matches ? "rgb(0, 255, 0)" : "rgb(255, 0, 0)";
        if (marker.style.backgroundColor !== color) marker.style.backgroundColor = color;
      };
      const observer = new MutationObserver(update);
      observer.observe(document, {
        attributes: true,
        childList: true,
        characterData: true,
        subtree: true,
      });
      update();
      host.__paintWitness = {
        read: () => ({ ...state, content: host.__threadParity?.read().turns ?? [] }),
        stop: () => {
          observer.disconnect();
          marker.remove();
        },
      };
      return {
        scroller: [scroller.top, scroller.bottom],
        focus: [focused.y, focused.y + focused.height],
        room: scroller.bottom - (focused.y + focused.height),
      };
    },
    { change, aliases }
  );
}

/** Measures one reply update on both pages. A step that fails after both pages' drawn turns were
 *  read does not end the measurement: the pair records the error as `crashedAfterRead` and keeps
 *  its content result, and `failure` holds the error for the caller to raise once the pair is
 *  recorded. In a retired question's pair against the base's live control, `thread` holds where
 *  the retired page's folds, replies and New marks differ from the live control's at either
 *  stage. */
async function measureReplyUpdate(
  info: TestInfo,
  opened: ReplyFixture,
  update: ReplyUpdate,
  reply: readonly [string | null, string | null],
  readStart: ReadStart
): Promise<{
  ids: readonly [string, string];
  replyPair: ReplyUpdatePair;
  evidence: ParityRecord["evidence"];
  thread: string[];
  failure?: { error: unknown };
}> {
  const { pair, events, thread, controlThread, aliases } = opened;
  const threads = [thread, controlThread] as const;
  const stage = `${opened.kind}/${opened.fixture}/${update}`;
  const key = `reply-${opened.kind}-${opened.fixture}-${update}`;
  const selectors = threads.map((target) => threadSelector(target));
  const label = `Paired ${opened.kind} reply ${opened.fixture}`;
  const text = `${label} ${update === "add" ? "added" : "edited"}.`;
  const previous = update === "edit" ? `${label} added.` : null;
  // The content before the change is judged as the content after it is, once the reads settle;
  // with no release before it, this wait's bound runs from its own start.
  const beforeFrom = Date.now();
  const settledBefore = await pair.stages.run(
    `${stage}/before-settle`,
    () => waitForSettledReads(pair.pages, beforeFrom, beforeFrom + SETTLE_BOUND_MS),
    SETTLE_BOUND_MS + 5_000
  );
  const before = await Promise.all(
    pair.pages.map((page, side) =>
      pair.stages.run(
        `${stage}/${side}/before`,
        () => readQuietly(() => settledTurns(page, selectors[side]), beforeFrom + SETTLE_BOUND_MS),
        50_000
      )
    )
  );
  const retiredVersusLive =
    opened.kind === "retired-decision" &&
    opened.seats.selected === "a" &&
    opened.seats.control === "b";
  const threadBefore = retiredVersusLive
    ? await pair.stages.run(`${stage}/thread-before`, () =>
        Promise.all(pair.pages.map(readThreadSurface))
      )
    : undefined;
  const retiredReadiness = opened.retiredReadiness;
  const retiredBefore =
    retiredReadiness === undefined
      ? undefined
      : await pair.stages.run(
          `${stage}/retired-before-oracle`,
          async () =>
            captureRetiredQuestion(pair.pages[0], thread, aliases, await retiredReadiness.read()),
          15_000
        );
  const readTiming = TRACING
    ? await pair.stages.run(`${stage}/read-timing-install`, () => installReadTiming(pair.pages))
    : undefined;
  if (readTiming !== undefined)
    await pair.stages.run(`${stage}/trace-start`, () => pair.startTrace(info, `${key}-trace`));
  if (RECORDING)
    await pair.stages.run(`${stage}/react-commits-start`, () =>
      Promise.all(pair.pages.map((page) => onReactCommits(page, "start")))
    );
  for (const hold of events) hold.hold();
  let released = false;
  try {
    const mutatedAt = Date.now();
    const ids = await pair.stages.run(
      `${stage}/write`,
      async (): Promise<readonly [string, string]> => {
        if (thread.id === controlThread.id) {
          const id = await writeChange(thread, update, text, reply[0]);
          return [id, id];
        }
        const written = await Promise.all([
          writeChange(thread, update, text, reply[0], "a"),
          writeChange(controlThread, update, text, reply[1], "b"),
        ]);
        return [written[0], written[1]];
      },
      15_000
    );
    const answeredAt = Date.now();
    const type = REPLY_EVENTS[thread.storage === "message" ? "message" : "comment"][update];
    const matching = (hold: EventHold, side: number) =>
      hold.events().filter((event) => event.type === type && event.message === ids[side]);
    const named = (hold: EventHold, side: number) =>
      matching(hold, side).map((event) => `${event.type}:reply`);
    await pair.stages.run(
      `${stage}/events-held`,
      () =>
        expect
          .poll(() => events.every((hold, side) => named(hold, side).length > 0), {
            timeout: 10_000,
          })
          .toBe(true),
      12_000
    );
    const delivered = events.map(named);
    const arrivals = events.map((hold, side) =>
      matching(hold, side).map((event) => event.arrivedAt)
    );
    const held = events.map((hold) => hold.events());
    const receiptIds = events.map((hold, side) => matching(hold, side).map((event) => event.id));
    const scrolls = RECORDING
      ? await pair.stages.run(`${stage}/scroll-census-install`, () =>
          installScrollCensus(pair.pages)
        )
      : undefined;
    const focus = await Promise.all(
      pair.pages.map((page, side) =>
        pair.stages.run(`${stage}/${side}/witness-install`, () =>
          prepareReplyWitness(
            page,
            {
              selector: selectors[side],
              row: threads[side].row,
              root: threads[side].id,
              update,
              text,
              previous,
            },
            aliases
          )
        )
      )
    );
    if (scrolls !== undefined)
      await pair.stages.run(`${stage}/scroll-census-follow`, () => scrolls.followWitness());
    const censuses =
      process.env.DISPATCH_E2E_THREAD_PAINT_CENSUS === "1"
        ? await Promise.all(
            pair.pages.map((page, side) =>
              pair.stages.run(`${stage}/${side}/census-install`, () =>
                installElementTimingCensus(page, selectors[side])
              )
            )
          )
        : [];
    observeRoutes(pair.stages, `${stage}/routes-at-release`, pair.pages);
    const measuring = pair.stages
      .run(
        `${stage}/measure`,
        () =>
          measureNativePaint(
            pair,
            () => {
              released = true;
              for (const hold of pair.seated(events)) hold.release();
            },
            info,
            key,
            readStart,
            async (releasedAt) => {
              const receipts = await Promise.all(
                pair.pages.map((page, side) => readEventReceipt(page, receiptIds[side], releasedAt))
              );
              return [receipts[0], receipts[1]];
            }
          ),
        30_000
      )
      .finally(() => observeRoutes(pair.stages, `${stage}/routes-after-measure`, pair.pages));
    if (censuses.length > 0)
      await attachJson(info, `${key}-element-timing-census`, {
        releasedAt: await measuring.then(
          (result) => result.releasedAt,
          () => null
        ),
        sides: await Promise.all(
          censuses.map((read) => read().catch((error: unknown) => ({ error: String(error) })))
        ),
      });
    const releasedAt = await measuring.then(
      (result) => result.releasedAt,
      () => null
    );
    if (readTiming !== undefined) {
      await pair.stages.run(`${stage}/trace-stop`, () => pair.stopTrace(), 45_000, true);
      await attachJson(info, `${key}-read-timing`, {
        releasedAt,
        sides: await pair.stages.run(`${stage}/read-timing`, () => readTiming.read(releasedAt)),
      });
    }
    if (RECORDING) {
      const failed = await measuring.then(
        () => false,
        () => true
      );
      const censusAliases = {
        ...aliases,
        [ids[0]]: `${opened.kind}/paired-${opened.fixture}`,
        [ids[1]]: `${opened.kind}/paired-${opened.fixture}`,
      };
      const recorded = (operation: () => Promise<unknown>) =>
        operation().catch((error: unknown) => ({ error: String(error) }));
      if (scrolls !== undefined)
        await attachJson(
          info,
          `${key}-scroll-census`,
          normalizedJson(
            {
              releasedAt,
              failed,
              sides: await recorded(() =>
                pair.stages.run(`${stage}/scroll-census`, () => scrolls.read(failed), 10_000, true)
              ),
            },
            censusAliases
          )
        );
      await attachJson(
        info,
        `${key}-react-commits`,
        normalizedJson(
          {
            releasedAt,
            sides: await recorded(() =>
              pair.stages.run(
                `${stage}/react-commits`,
                () => Promise.all(pair.pages.map((page) => onReactCommits(page, "read"))),
                10_000,
                true
              )
            ),
          },
          censusAliases
        )
      );
    }
    const measured = await measuring;
    await writeFile(
      info.outputPath(`${key}-native.json`),
      JSON.stringify(normalizedJson(measured, aliases), null, 2)
    );
    const settledAt = await pair.stages.run(
      `${stage}/after-settle`,
      () =>
        waitForSettledReads(
          pair.pages,
          measured.releasedAt + SETTLE_AFTER_RELEASE_MS,
          measured.releasedAt + SETTLE_BOUND_MS
        ),
      SETTLE_BOUND_MS + 5_000
    );
    const after = await Promise.all(
      pair.pages.map((page, side) =>
        pair.stages.run(
          `${stage}/${side}/after`,
          () =>
            readQuietly(
              () => settledTurns(page, selectors[side]),
              measured.releasedAt + SETTLE_BOUND_MS
            ),
          50_000
        )
      )
    );
    const threadAfter =
      threadBefore === undefined
        ? undefined
        : await pair.stages.run(`${stage}/thread-after`, () =>
            Promise.all(pair.pages.map(readThreadSurface))
          );
    const navigations = opened.navigations();
    for (const id of ids) aliases[id] = `${opened.kind}/paired-${opened.fixture}`;
    let retiredAfter: Awaited<ReturnType<typeof captureRetiredQuestion>> | undefined;
    let stored: unknown[] | undefined;
    let failure: { error: unknown } | undefined;
    const delivery = {
      reads: normalizedJson(pair.readActivity(), aliases),
      observations: normalizedJson(measured.observations, aliases),
    };
    try {
      retiredAfter =
        retiredReadiness === undefined
          ? undefined
          : await pair.stages.run(
              `${stage}/retired-after-oracle`,
              async () =>
                captureRetiredQuestion(
                  pair.pages[0],
                  thread,
                  aliases,
                  await retiredReadiness.read(),
                  update === "delete"
                ),
              15_000
            );
      stored =
        opened.kind !== "retired-decision"
          ? undefined
          : await Promise.all(
              threads.map(async (target, side) => {
                const read = await getAsk(target.id, { login: "alice", process: "b" });
                if (read.replies === null) throw new Error("the written ask has no conversation");
                const saved = read.replies.find((entry) => entry.id === ids[side]);
                expect(saved?.ask_id).toBe(target.id);
                expect(saved?.issue_key).toBe(target.issue);
                expect(saved?.reply_to).toBeNull();
                expect(saved?.author).toMatchObject({
                  id: THREAD_SESSION.session_id,
                  kind: "session",
                });
                return saved;
              })
            );
      await writeFile(info.outputPath(`${key}-delivery.json`), JSON.stringify(delivery, null, 2));
    } catch (error) {
      failure = { error };
    }
    const named_ = (turns: Turn[]) =>
      turns.map((turn) => ({
        ...turn,
        id: aliases[turn.id] ?? turn.id,
        text: ids.reduce((text, id) => text.replaceAll(id, aliases[id]), turn.text),
      }));
    const threadStages = (side: 0 | 1): RetiredThreadStage[] =>
      threadBefore === undefined || threadAfter === undefined
        ? []
        : (
            [
              ["before", threadBefore[side]],
              ["after", threadAfter[side]],
            ] as const
          ).map(([name, surface]) => ({
            stage: name,
            turns: named_(surface.turns.filter((turn) => DECISION_ENTRIES[turn.id] !== true)),
            folds: surface.folds,
          }));
    const retiredThread =
      threadBefore === undefined ? undefined : { retired: threadStages(0), live: threadStages(1) };
    return {
      ids,
      replyPair: {
        thread: opened.kind,
        update,
        reader: "alice",
        reply: aliases[ids[0]],
        text,
        mutatedAt,
        answeredAt,
        releasedAt: measured.releasedAt,
        seats: opened.seats,
        observations: measured.observations,
        selected: measured.applications[0],
        control: measured.applications[1],
        selectedEvents: delivered[0],
        controlEvents: delivered[1],
        arrivals: { selected: arrivals[0], control: arrivals[1] },
        before: { selected: named_(before[0].value), control: named_(before[1].value) },
        after: { selected: named_(after[0].value), control: named_(after[1].value) },
        ...(measured.applications.every((application) => application.paintedFrame !== null)
          ? {
              witness: {
                selected: named_(measured.states[0].content ?? []),
                control: named_(measured.states[1].content ?? []),
              },
            }
          : {}),
        navigations,
        beforeSettledMs:
          settledBefore === null || before.some(({ quiet }) => !quiet)
            ? null
            : settledBefore - beforeFrom,
        settledMs:
          settledAt === null || after.some(({ quiet }) => !quiet)
            ? null
            : settledAt - measured.releasedAt,
        nativePaint: { selected: measured.evidence[0], control: measured.evidence[1] },
        readSetup: measured.readSetup,
        retired:
          opened.kind !== "retired-decision"
            ? undefined
            : {
                kind:
                  opened.seats.selected === "b"
                    ? "live-control-calibration"
                    : opened.seats.control === "a"
                      ? "retired-calibration"
                      : "retired-versus-live",
                selectedRoot: thread.id,
                controlRoot: controlThread.id,
                before: retiredBefore,
                after: retiredAfter,
                writes: { selected: ids[0], control: ids[1] },
              },
        crashedAfterRead: failure === undefined ? undefined : String(failure.error),
      },
      thread:
        retiredThread === undefined
          ? []
          : retiredThreadDifferences(
              retiredThread.retired,
              retiredThread.live,
              `reply-pair/${opened.kind}/${update}.thread`
            ),
      evidence: {
        focus: normalizedJson(focus, aliases),
        held: normalizedJson(held, aliases),
        latest: normalizedJson(measured.states, aliases),
        ...delivery,
        stored: normalizedJson(stored ?? null, aliases),
        ...(retiredThread === undefined
          ? {}
          : { retiredThread: normalizedJson(retiredThread, aliases) }),
      },
      failure,
    };
  } finally {
    if (!released) for (const hold of events) hold.release();
  }
}

async function withPaintBrowsers<T>(
  stages: PaintStages,
  run: (native: readonly [Browser, Browser]) => Promise<T>
): Promise<T> {
  const native = await launchPaintBrowsers(stages);
  try {
    return await run(native);
  } finally {
    await stages
      .run(
        "browsers/close",
        () => Promise.all(native.map((browser) => browser.close())),
        5_000,
        true
      )
      .catch(() => undefined);
    await stages.save();
  }
}

async function seedWithWriter(browser: Browser, stages: PaintStages): Promise<ParitySeed> {
  const writer = await stages.run("seed/writer-context", () =>
    browser.newContext({ baseURL: baseUrl })
  );
  try {
    await stages.run("seed/writer-cookies", () =>
      writer.addCookies([
        { name: pagePinCookie, url: baseUrl, value: "a" },
        { name: apiPinCookie, url: baseUrl, value: "a" },
      ])
    );
    return await stages.run("seed/threads", () => seedThreadParity(writer, baseUrl), 45_000);
  } finally {
    await stages.run("seed/writer-close", () => writer.close(), 5_000, true).catch(() => undefined);
  }
}

/** Opens `kind`'s thread as alice on the pair's two pages, each of its build and in its seat's
 *  browser, pages opened together so neither side's first reads start later, and runs `run` on
 *  the pair, closing it afterwards. A candidate page opens the thread itself and a base page the
 *  base's control for it, which is the same thread but for a retired decision. A read mark that
 *  left a page and a failed cleanup are the row's own checks: `onRow` gets them before the row
 *  fails, so its records keep them. */
async function withReplyFixture<T>(
  native: readonly [Browser, Browser],
  stages: PaintStages,
  seats: PairSeats,
  seed: ParitySeed,
  kind: ReplyPairKind,
  fixture: number,
  run: (opened: ReplyFixture) => Promise<T>,
  onRow?: (row: RowResult) => void
): Promise<T> {
  const thread = seed.threads[kind];
  const name = `${kind}/${fixture}`;
  const retiredControl =
    kind === "retired-decision"
      ? await stages.run(
          "seed/retired-live-timing-control",
          () => seedRetiredTimingControl(seed),
          30_000
        )
      : undefined;
  const controlThread = retiredControl?.thread ?? thread;
  if (retiredControl !== undefined)
    stages.observe("retired/timing-control-matched-state", retiredControl.matched);
  const threads = [
    seats.selected === "a" ? thread : controlThread,
    seats.control === "a" ? thread : controlThread,
  ] as const;
  const contexts: BrowserContext[] = [];
  const cleanupErrors: string[] = [];
  const sentMarks: string[][] = [[], []];
  let pair: ControlledPaintPair | null = null;
  let outcome: { value: T } | { error: unknown } = {
    error: new Error("the reply fixture did not run"),
  };
  try {
    for (const side of [0, 1] as const) {
      const build = side === 0 ? seats.selected : seats.control;
      const context = await stages.run(`${name}/${side}/context`, () =>
        native[seatOf(seats, side)].newContext({ baseURL: baseUrl })
      );
      contexts.push(context);
      context.setDefaultTimeout(10_000);
      context.setDefaultNavigationTimeout(15_000);
      await stages.run(`${name}/${side}/cookies`, () =>
        context.addCookies([
          { name: pagePinCookie, url: baseUrl, value: build },
          { name: apiPinCookie, url: baseUrl, value: build },
        ])
      );
      await stages.run(`${name}/${side}/sign-in`, () => signIn(context, "alice"));
    }
    const reads = threads.map(isThreadRead);
    pair = await controlledPaintPair([contexts[0], contexts[1]], stages, seats.first, (url) =>
      reads.some((matches) => matches(url))
    );
    const activePair = pair;
    const pages = activePair.pages;
    const retiredReadiness =
      retiredControl !== undefined && seats.selected === "a"
        ? watchRetiredReadiness(pages[0], retiredControl.selected)
        : undefined;
    const events = [
      await stages.run(`${name}/0/event-hold`, () => holdConversationEvents(pages[0])),
      await stages.run(`${name}/1/event-hold`, () => holdConversationEvents(pages[1])),
    ] as const;
    for (const [side, page] of pages.entries()) {
      page.on("request", (request) => {
        if (isReadMarkWrite(request.method(), request.url()))
          sentMarks[side].push(`${request.method()} ${new URL(request.url()).pathname}`);
      });
      // The negative control: without the hold, a page's read mark goes out and this row fails.
      if (process.env.DISPATCH_E2E_THREAD_SEND_READ_MARKS !== "1")
        await stages.run(`${name}/${side}/read-marks`, () => leaveReadMarksUnanswered(page));
    }
    if (RECORDING)
      for (const [side, page] of pages.entries())
        await stages.run(`${name}/${side}/react-commit-census`, () =>
          installReactCommitCensus(page)
        );
    await Promise.all(pages.map((page) => observePairPage(page)));
    await Promise.all(
      pages.map((page, side) =>
        stages.run(`${name}/${side}/navigation`, () => page.goto("/?assignee=everyone"), 30_000)
      )
    );
    await stages.run(
      `${name}/paired-open`,
      () => openPairedParityThreads(activePair, seed, threads),
      30_000
    );
    // A document-hosted reply list stays where placement put it until a reader acts, so the
    // witness's scroll alone cannot bring an added reply into view; the fold click is that act.
    if (kind === "decision" || kind === "decision-reply" || kind === "retired-decision")
      await Promise.all(
        pages.map((page, side) =>
          stages.run(`${name}/${side}/expand`, async () => {
            stages.observe(`${name}/${side}/fold`, await expandThread(page, threads[side]));
          })
        )
      );
    // From the open on, every main-frame navigation, a history push included, is one a change
    // made: a reload, or a navigation away and back.
    const navigated = [0, 0];
    for (const [side, page] of pages.entries())
      page.on("framenavigated", (frame) => {
        if (frame !== page.mainFrame()) return;
        navigated[side] += 1;
        stages.observe(`${name}/${side === 0 ? "selected" : "control"}/main-frame-navigation-${navigated[side]}`, {
          at: Date.now(),
          url: frame.url(),
        });
      });
    outcome = {
      value: await run({
        kind,
        fixture,
        seats,
        thread: threads[0],
        controlThread: threads[1],
        retiredReadiness,
        aliases: { ...seed.aliases },
        pair,
        events,
        navigations: () => ({ selected: navigated[0], control: navigated[1] }),
      }),
    };
    // A read after the pairs were measured is the row's check, so a failure there reaches each
    // recorded pair instead of leaving them measured.
    for (const [side, page] of pages.entries())
      try {
        stages.observe(
          `${name}/${side}/held-read-marks`,
          await page.evaluate(() => Reflect.get(window, "__heldReadMarks") ?? null)
        );
      } catch (error) {
        cleanupErrors.push(`${name}/${side}/held-read-marks: ${String(error)}`);
      }
  } catch (error) {
    outcome = { error };
  } finally {
    if (pair !== null) {
      const stopping = pair;
      try {
        await stages.run(`${name}/paint-stop`, () => stopping.stop(), 12_000, true);
      } catch (error) {
        cleanupErrors.push(String(error));
      }
    }
    const closed = await Promise.allSettled(
      contexts.map((context, side) =>
        stages.run(`${name}/${side}/close`, () => context.close(), 5_000, true)
      )
    );
    cleanupErrors.push(
      ...closed.flatMap((result) => (result.status === "rejected" ? [String(result.reason)] : []))
    );
    if (sentMarks.some((side) => side.length > 0))
      cleanupErrors.unshift(`a read mark left a reply-pair page: ${JSON.stringify(sentMarks)}`);
    if (cleanupErrors.length > 0) onRow?.({ content: [], oracle: [], checks: cleanupErrors });
  }
  if ("error" in outcome) throw outcome.error;
  if (cleanupErrors.length > 0) throw new Error(cleanupErrors.join("\n"));
  return outcome.value;
}

/** The pairs of `kind` in `seats`' pairing: each reply update, measured in order on one fixture
 *  and written to `parity.json` as `reply-pair/<kind>/<update>`, including any recorded before a
 *  failure. */
export async function recordReplyPairs(
  browser: Browser,
  info: TestInfo,
  kind: ReplyPairKind,
  seats: PairSeats,
  updates: readonly ReplyUpdate[] = REPLY_PAIR_UPDATES[kind]
): Promise<ParityRecord[]> {
  if (RECORDING) await keepSourceMaps(info);
  const stages = paintStages(info, "native-paint-stages", 150_000);
  const records: ParityRecord[] = [];
  try {
    await withPaintBrowsers(stages, async (native) => {
      const seed = await seedWithWriter(browser, stages);
      await withReplyFixture(
        native,
        stages,
        seats,
        seed,
        kind,
        1,
        async (opened) => {
          let reply: readonly [string | null, string | null] = [null, null];
          for (const update of updates) {
            const measured = await measureReplyUpdate(info, opened, update, reply, "scheduled");
            reply = measured.ids;
            records.push({
              key: `reply-pair/${kind}/${update}`,
              replyPair: measured.replyPair,
              evidence: measured.evidence,
              // What the retired page drew of its thread unlike the live control is content.
              ...(measured.thread.length === 0
                ? {}
                : { row: { content: measured.thread, oracle: [], checks: [] } }),
            });
            if (measured.failure !== undefined) throw measured.failure.error;
          }
        },
        (row) => {
          for (const record of records)
            record.row = {
              content: [...(record.row?.content ?? []), ...row.content],
              oracle: [...(record.row?.oracle ?? []), ...row.oracle],
              checks: [...(record.row?.checks ?? []), ...row.checks],
            };
        }
      );
    });
  } finally {
    if (records.length > 0) await writeParity(info, records);
  }
  return records;
}

/** The identical-build calibration of `kind`'s reply pairs: `fixtureCount` independent fixtures
 *  on the frozen base against itself, quiescent at each release. Every declared pair is kept,
 *  an incomplete one with its error. */
export async function calibrateReplyPairs(
  browser: Browser,
  info: TestInfo,
  kind: ReplyPairKind,
  fixtureCount: number,
  updates: readonly ReplyUpdate[] = REPLY_PAIR_UPDATES[kind]
): Promise<void> {
  const stages = paintStages(info, "native-paint-stages", fixtureCount === 1 ? 120_000 : 480_000);
  const pairs: ReplyCalibrationPair[] = [];
  const runtimes: unknown[] = [];
  const path = info.outputPath("paint-calibration.json");
  const currentReport = () => ({
    mode:
      fixtureCount === 1 ? "one-fixture-instrument-probe" : "identical-build-instrument-diagnostic",
    base: FROZEN_THREAD_BASE,
    declaredFixtures: fixtureCount,
    declaredPairKinds: fixtureCount * updates.length,
    flags: [...PAINT_BROWSER_FLAGS],
    frameIntervalMs: PAINT_FRAME_INTERVAL_MS,
    runtimes,
    pairs,
    summary: summarizeCalibration(pairs),
  });
  const saveReport = () => writeFile(path, JSON.stringify(currentReport(), null, 2));
  const incomplete = (fixture: number, error: unknown) => {
    for (const update of updates) {
      const pairKind: ReplyPairKey = `${kind}/${update}`;
      const recorded = pairs.find((pair) => pair.fixture === fixture && pair.kind === pairKind);
      if (recorded === undefined)
        pairs.push({
          fixture,
          kind: pairKind,
          complete: false,
          update: null,
          instrumentFailures: [],
          error: String(error),
        });
      else if (recorded.error === null) recorded.error = String(error);
    }
  };
  try {
    await withPaintBrowsers(stages, async (native) => {
      const seed = await seedWithWriter(browser, stages);
      for (let fixture = 1; fixture <= fixtureCount; fixture += 1) {
        try {
          await withReplyFixture(native, stages, BASE_BASE, seed, kind, fixture, async (opened) => {
            runtimes.push({
              fixture,
              version: opened.pair.version,
              browserVersion: opened.pair.browserVersion,
            });
            let reply: readonly [string | null, string | null] = [null, null];
            for (const update of updates) {
              const pairKind: ReplyPairKey = `${kind}/${update}`;
              const measured = await measureReplyUpdate(info, opened, update, reply, "quiescent");
              reply = measured.ids;
              pairs.push({
                fixture,
                kind: pairKind,
                complete:
                  measured.replyPair.selected.paintedFrame !== null &&
                  measured.replyPair.control.paintedFrame !== null,
                update: measured.replyPair,
                instrumentFailures: replyPairDifferences(measured.replyPair, pairKind, true),
                error: measured.failure === undefined ? null : String(measured.failure.error),
              });
              await saveReport();
              if (measured.failure !== undefined) throw measured.failure.error;
            }
          });
        } catch (error) {
          incomplete(fixture, error);
        }
        await saveReport();
      }
    });
  } catch (error) {
    for (let fixture = 1; fixture <= fixtureCount; fixture += 1) incomplete(fixture, error);
    throw error;
  } finally {
    await saveReport();
    await info.attach("paint-calibration", { path, contentType: "application/json" });
  }
  const report = currentReport();
  expect(pairs).toHaveLength(fixtureCount * updates.length);
  if (fixtureCount === 1)
    expect(report.summary.comparativeProofAvailable, JSON.stringify(report, null, 2)).toBe(true);
}
