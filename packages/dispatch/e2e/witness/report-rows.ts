/** The deliberate-delete report check: the rows `witness c-report:<name>` of
 *  `e2e/concurrent-witness.multiprocess.e2e.ts`, one for each run of `reportRuns` (`cases.ts`),
 *  and for each run that reports two more with tracking off (`trackingTitles`). Each runs its case
 *  through `runWitness` on two processes of this tree's build, whose web app sends its real RUM
 *  SDK's batches through Dispatch's forward (`/api/v2/rum/forward`) to the round-robin proxy's
 *  receiver (`e2e/round-robin-proxy.ts`), which keeps every event it receives from the row's own
 *  start of its keeping to its stop (`keepingRumEvents`, `GET /_proxy/rum-events`); a row reads
 *  the deliberate-delete actions among them.
 *
 *  A row reaches the run's own writer pages through their prepared steps (`watchSteps`). Before a
 *  page's first step it requires the page's SDK to track the issue page's view for the writer's
 *  login, and from then on it logs every batch the SDK posts to the forward, with Dispatch's
 *  answer, and every line the page's structural carry warns. Tracking off is one of two states.
 *  With no consent (`@tracking-off`) the row takes the SDK's consent away
 *  (`setTrackingConsent("not-granted")`) and requires the SDK to track no session: the page's own
 *  tracking (`rumTracking`, `web/src/lib/rum.ts`) still holds, so the reporter builds its action
 *  and the SDK drops it. With no signed-in user (`@no-user`) the row has the app clear its RUM user
 *  and requires the SDK to track no session and no user: the page's own tracking is off, so the
 *  carry asks the reporter and builds nothing. The run's own reload of each writer page is the
 *  flush boundary: the SDK sends what it holds as the page exits, and its 30-second batch timer
 *  sends it sooner while the page is open. Each row requires every watched page to have flushed
 *  (`flushFailures`), and reads the receiver only once the run has closed every page and the proxy
 *  has forwarded no batch, and the receiver kept no event, for `RECEIVER_QUIET_MS`. A tracked
 *  page's batches are the ones Playwright reports of its context and the ones the proxy logged
 *  with the page's SDK session (`pageBatches`): Playwright can report no request of the batch the
 *  SDK sends as the page exits, though Dispatch forwards it.
 *
 *  A row that reports requires exactly one deliberate-delete action, sent by the reporting page's
 *  SDK for the writer's login and the issue page's view, whose context beside the page's build is
 *  the case and, for a fallback, the two lengths, and nothing else, and which holds no block id, no
 *  word or character of the case and no Yjs client of the room anywhere; with tracking off, no such
 *  action at all. Both hold the same document on every surface the record keeps (`misplacedOn`),
 *  and the frames that make the case (`caseEvidence`): the other writer's held step inserting one
 *  element with the deleted or replaced element's block id; for the fresh character and the
 *  fallback, the first frame the reporting page took of that step holding all of it, the one
 *  catch-up the carry needs; for the fresh character, the page's delete of the other writer's fresh
 *  character, within 60 s of its own deliberate delete; for a paste, the page's delete of the
 *  paste, within those 60 s, and no element left with that block id; for the fallback, one warning
 *  of the page naming the two lengths. A row of a fresh character the page keeps (`kept`) requires
 *  the same frames as the fresh character's, the page's take of them within the 60 s, no delete of
 *  that character and no deliberate-delete action. A row of a carry that deletes nothing, and of a
 *  page's own delete, runs with `witnessRow`'s own assertions and requires no deliberate-delete
 *  action of pages whose SDKs tracked their view. Every row attaches what it saw
 *  (`deliberate-delete-report.json`) beside the witness record. */

import { ISSUE_PATH } from "../../web/src/app-route-paths";
import { baseUrl } from "../api";
import {
  type DispatchProcess,
  entryChunkOf,
  harnessProcessCount,
  webDistOf,
} from "../harness-processes";
import { harnessSignIn } from "../harness-signin";
import type { ProxiedRequest, RumForward } from "../round-robin-proxy";
import { type Browser, expect, type Page, type Request, type TestInfo } from "../test";
import type { ReportExpectation, ReportRun, WitnessCase, WitnessStep } from "./cases";
import { updateOf, type WireFrame } from "./doc-wire";
import { mergeBaseMode } from "./expectations";
import { prepareSteps } from "./gestures";
import type { WitnessRecord } from "./record";
import {
  type ActionsWanted,
  actionFailures,
  type BatchRead,
  caseText,
  clientsOf,
  covers,
  deletesItem,
  deliberateDeletes,
  flushFailures,
  insertedElements,
  insertedTexts,
  nodesOf,
  type RumRead,
  structRanges,
} from "./report-evidence";
import { misplacedOn, recordedSurfaces, witnessRow } from "./rows";
import { runWitness } from "./run";
import {
  type PreparedRun,
  type PreparedStep,
  pageProcessOf,
  type Topology,
  topologyOf,
  writerLogins,
} from "./run-plan";
import { itemOrRowReading, textOf } from "./step-edits";

/** Where the page's SDK posts its batches (`proxy`, `web/src/lib/rum.ts`). */
const RUM_FORWARD_PATH = "/api/v2/rum/forward";

/** How long the proxy must forward no batch, and the receiver keep no new event, before a row
 *  reads the receiver: longer than the 5 s Dispatch's forward gives the intake (`rumClient`,
 *  `packages/envoy/internal/dispatch/routes/rum.go`). */
const RECEIVER_QUIET_MS = 6_000;

/** How long the page's log of deliberate deletes keeps an entry (`DELETION_LOG_WINDOW_MS`,
 *  `packages/proof-editor/src/structural-carry-log.ts`). */
const DELETION_WINDOW_MS = 60_000;

/** The start of each line the page's structural carry warns, and of the one it warns as an
 *  element takes the fallback (`structural-carry-plugin.ts`). */
const CARRY_WARNING = "structural carry:";
const FALLBACK_WARNING = "structural carry: matched no character of an element of ";

/** The tab a `@no-user` row speaks for on the app's sign-in channel (`SignInChannel`,
 *  `web/src/features/shell/sign-in-channel.ts`): no tab the page knows of. */
const SIGNED_OUT_TAB = "c-report-other-tab";

/** Why this run cannot hold the report check, or undefined where it can. The harness serves the
 *  RUM fixture only to two processes of this tree's server under dev sign-in
 *  (`DISPATCH_E2E_RUM_FIXTURE`, `e2e/harness-listeners.ts`), and the check measures this tree's
 *  reporter, so a page of another web dist on B or a merge-base build has none to measure; a
 *  cross-build run registers no report row. */
export const reportRestriction: string | undefined = (() => {
  if (harnessProcessCount !== 2) return "requires DISPATCH_E2E_PROCESSES=2: the proxy receives RUM";
  if (harnessSignIn !== "dev") return "the harness serves no RUM fixture under OIDC sign-in";
  if (webDistOf("a") !== webDistOf("b")) {
    return "B serves another web dist (DISPATCH_E2E_WEB_DIST_B), not the reporter checked";
  }
  if (mergeBaseMode) return "the merge base's reporter is not the one this check measures";
  return undefined;
})();

/** The real SDK on a page (`window.DD_RUM`), as a row calls it. */
interface PageRum {
  getInternalContext():
    | { readonly session_id?: string; readonly view?: { readonly name?: string } }
    | undefined;
  getUser(): { readonly id?: unknown };
  setTrackingConsent(consent: "granted" | "not-granted"): void;
}

/** One batch a page's SDK posted to Dispatch's forward: when, its events, and Dispatch's answer or
 *  the request's failure, where either came. */
interface PostedBatch {
  readonly at: number;
  readonly events: readonly RumRead[];
  answer?: number;
  failure?: string;
}

/** What a row saw of one writer page from the page's first step on. */
interface PageWatch {
  readonly writer: "A" | "B";
  readonly login: string;
  /** The process the page's assets come from, whose build the page's events name. */
  readonly process: DispatchProcess;
  /** The tracking the row left the page's RUM in before the page's first step. */
  readonly tracking: Tracking;
  /** The SDK's session as the page's first step began; null where the SDK tracks none. */
  readonly session: string | null;
  readonly batches: PostedBatch[];
  readonly warnings: { readonly at: number; readonly text: string }[];
  /** When each of the page's steps began. */
  readonly steps: { readonly at: number; readonly step: WitnessStep }[];
}

/** The RUM tracking of a row's pages: on; off with the SDK's consent taken away (`off`); or off
 *  with no signed-in user for the app's RUM (`no-user`). */
export type Tracking = "on" | "off" | "no-user";

/** Every tracking a run that reports runs in, in witness mode. */
export const reportTrackings: readonly Tracking[] = ["on", "off", "no-user"];

/** What each tracking adds to a row's title after `witness c-report:<name>`. */
export const trackingTitles: Readonly<Record<Tracking, string>> = {
  "no-user": " @no-user",
  off: " @tracking-off",
  on: "",
};

/** The events of a batch's body, one JSON event a line, as the receiver parses it. */
function batchEvents(body: string | null): RumRead[] {
  return (body ?? "")
    .split("\n")
    .filter((line) => line !== "")
    .map((line): RumRead => {
      try {
        return JSON.parse(line) as RumRead;
      } catch {
        return { type: "unreadable" };
      }
    });
}

/** The updates of the frames `page` sent (`out`) or took (`in`), in the order the wire saw them,
 *  each with its frame. */
function updatesOf(frames: readonly WireFrame[], page: "A" | "B", direction: "in" | "out") {
  return frames
    .filter((entry) => entry.page === page && entry.direction === direction)
    .sort((a, b) => a.at - b.at)
    .flatMap((entry) => {
      const update = updateOf(entry.frame);
      return update === undefined ? [] : [{ entry, update }];
    });
}

/** What no RUM event of the row may hold of `record`'s run of `witnessCase`: the case's text with
 *  every block id the record's trees hold (`caseText`), and the Yjs client of every item a frame
 *  of the run named (`clientsOf`). */
function forbiddenOf(witnessCase: WitnessCase, record: WitnessRecord) {
  const trees = [
    ...Object.values(record.admitted).flatMap((admitted) => [admitted?.opened, admitted?.held]),
    record.stored.seed?.tree,
    record.stored.final?.tree,
  ];
  const updates = [...record.held, ...record.logs.frames].flatMap(({ frame }) => {
    const update = updateOf(frame);
    return update === undefined ? [] : [update];
  });
  return { clients: clientsOf(updates), forbidden: caseText(witnessCase, trees) };
}

/** When `writer`'s page took its held incoming frames: the last release of them the run noted. */
function deliveredAt(record: WitnessRecord, writer: "A" | "B"): number | undefined {
  const released = record.order.events.filter(
    ({ what }) => what === `released ${writer}'s incoming frames`
  );
  return released.at(-1)?.at;
}

/** Why the run's frames, store and page do not make `report`'s case, with what they hold, and
 *  when the page's deliberate delete began, where its case makes one. */
function caseEvidence(
  witnessCase: WitnessCase,
  report: ReportExpectation,
  record: WitnessRecord,
  watch: PageWatch
): {
  readonly facts: Record<string, unknown>;
  readonly failures: string[];
  readonly deliberateAt?: number;
} {
  const own = report.writer;
  const other = own === "A" ? "B" : "A";
  const facts: Record<string, unknown> = {};
  const failures: string[] = [];
  const opened = record.admitted[own]?.opened;
  const original =
    opened === null || opened === undefined
      ? undefined
      : nodesOf(opened).find((node) => itemOrRowReading(node, report.element));
  const blockId = original?.attrs?.blockId;
  if (original === undefined || typeof blockId !== "string") {
    failures.push(`${own}'s first tree holds no element reading ${report.element} with a block id`);
    return { facts, failures };
  }
  facts.blockId = blockId;

  // The other writer's held step writes a fresh element with that block id: the Tab's copy, or
  // the paste. Being among its held structs, it is no element the store held before.
  const sent = updatesOf(record.held, other, "out");
  const copies = sent
    .flatMap(({ update }) => insertedElements(update))
    .filter((element) => element.blockId === blockId);
  facts.copies = copies;
  const [copy] = copies;
  if (copy === undefined || copies.length > 1) {
    failures.push(
      `${other}'s held step inserts ${copies.length} element(s) with ${blockId}, not one`
    );
    return { facts, failures };
  }

  const ranges = sent.flatMap(({ update }) => structRanges(update));
  const took = updatesOf(record.logs.frames, own, "in")
    .map((taken) => ({ ...taken, ranges: structRanges(taken.update) }))
    .find((taken) => ranges.some((range) => covers(taken.ranges, range)));
  if (took === undefined) {
    failures.push(`${own} took no frame of ${other}'s held step`);
  } else {
    const whole = ranges.filter(
      (range) =>
        covers(took.ranges, range) &&
        covers(took.ranges, { client: range.client, clock: range.clock + range.length - 1 })
    );
    const { frame } = took.entry;
    facts.firstFrameTaken = {
      at: took.entry.at,
      connection: took.entry.connection,
      holds: `${whole.length} of ${ranges.length} structs of ${other}'s held step`,
      step: frame.kind === "sync" ? frame.step : frame.kind,
    };
    if (!covers(took.ranges, copy)) {
      failures.push(`the first frame ${own} took of ${other}'s step holds no ${other} element`);
    }
    if (report.case !== "paste" && whole.length !== ranges.length) {
      failures.push(
        `the first frame ${own} took of ${other}'s step holds ${whole.length} of its ${ranges.length} structs: the carry needs the whole step in one catch-up`
      );
    }
  }

  const sentAfter = updatesOf(
    record.logs.frames.filter(({ phase }) => phase === "after-merge"),
    own,
    "out"
  );
  let compensatedAt: number | undefined;
  let fallbackAt: number | undefined;
  if (report.case === "fresh-character") {
    const typed = witnessCase.steps.flatMap(({ edit }) =>
      edit.kind === "item-sunk-typed" ? [edit.typed] : []
    );
    const fresh = sent
      .flatMap(({ update }) => insertedTexts(update))
      .filter(({ client, text }) => client === copy.client && typed.includes(text));
    facts.fresh = fresh;
    const [character] = fresh;
    if (character === undefined || fresh.length > 1) {
      failures.push(
        `${other}'s held step inserts ${fresh.length} run(s) of ${typed.join()}, not one`
      );
    } else {
      const deleted = sentAfter.find(({ update }) => deletesItem(update, character));
      compensatedAt = deleted?.entry.at;
      if (report.kept === true && deleted !== undefined) {
        failures.push(`${own} deleted ${other}'s fresh ${character.text}, which it keeps`);
      }
      if (report.kept !== true && deleted === undefined) {
        failures.push(`${own} sent no delete of ${other}'s fresh ${character.text}`);
      }
    }
  }
  if (report.case === "paste") {
    const deleted = sentAfter.find(({ update }) => deletesItem(update, copy));
    compensatedAt = deleted?.entry.at;
    if (deleted === undefined) failures.push(`${own} sent no delete of ${other}'s paste`);
  }
  if (report.case === "alignment-fallback") {
    const [element, target] = report.lengths ?? [];
    const named = `${FALLBACK_WARNING}${element} characters with its target's ${target}:`;
    const fallbacks = watch.warnings.filter(({ text }) => text.startsWith(FALLBACK_WARNING));
    facts.warnings = watch.warnings;
    fallbackAt = fallbacks[0]?.at;
    if (fallbacks.length !== 1 || !fallbacks[0]?.text.startsWith(named)) {
      failures.push(
        `page ${own} warned of ${fallbacks.length} fallback(s), where one of ${element} characters with a target of ${target} was wanted`
      );
    }
  }

  const final = record.stored.final?.tree;
  const holders = (final === undefined ? [] : nodesOf(final))
    .filter(({ attrs }) => attrs?.blockId === blockId)
    .map(({ type }) => type);
  facts.storedWithBlockId = holders;
  const wanted = report.case === "paste" ? [] : [original.type];
  if (JSON.stringify(holders) !== JSON.stringify(wanted)) {
    failures.push(
      `the store holds ${JSON.stringify(holders)} with ${blockId}, not ${JSON.stringify(wanted)}`
    );
  }

  // The 60 s from the page's deliberate delete to the remote edit its log answers.
  // An outgoing compensation or a warning proves delivery already happened. Its timestamp is a
  // conservative upper bound on delivery, rather than the earlier time a frame was queued. A page
  // that keeps the fresh character writes nothing in answer, so the frame it took of the step, or
  // the release of its held frames where that came later, bounds the delivery instead.
  const taken =
    report.kept === true && took !== undefined
      ? Math.max(took.entry.at, deliveredAt(record, own) ?? took.entry.at)
      : undefined;
  const delivered = compensatedAt ?? fallbackAt ?? taken;
  facts.compensatingDeleteAt = compensatedAt ?? null;
  const deliberate = witnessCase.before?.find(
    (step) => step.writer === own && step.deletes.words.length > 0
  );
  const deliberateAt = watch.steps.find(({ step }) => step === deliberate)?.at;
  if (deliberate !== undefined) {
    const elapsed =
      deliberateAt === undefined || delivered === undefined ? undefined : delivered - deliberateAt;
    facts.window = {
      deliberateDeleteStartedAt: deliberateAt ?? null,
      elapsedMs: elapsed ?? null,
      remoteEditDeliveredAt: delivered ?? null,
    };
    if (elapsed === undefined || elapsed >= DELETION_WINDOW_MS) {
      failures.push(`${own} took ${other}'s step ${elapsed ?? "never"} ms after its own delete`);
    }
  }
  // The flush boundary: the run reloads the page after it took the other writer's step.
  const reload = record.logs.navigations.find(
    ({ at, by, page }) => page === own && by === "harness" && at > (delivered ?? Infinity)
  );
  facts.reloadedAt = reload?.at ?? null;
  if (reload === undefined) failures.push(`the run did not reload ${own} after it took the step`);
  return { deliberateAt, facts, failures };
}

/** The real SDK of `page` now: its session, user and view, or null where the page has none. */
function sdkOf(page: Page) {
  return page.evaluate(() => {
    const rum = (window as Window & { DD_RUM?: PageRum }).DD_RUM;
    if (rum === undefined) return null;
    const context = rum.getInternalContext();
    const { id } = rum.getUser();
    return {
      session: context?.session_id ?? null,
      user: typeof id === "string" ? id : null,
      view: context?.view?.name ?? null,
    };
  });
}

/** Starts watching `writer`'s page before its first step: requires its SDK to track the issue
 *  page's view for the writer's login, logs each batch its context posts to the forward and each
 *  line its structural carry warns, and with tracking off takes the SDK's consent away, or has the
 *  app clear its RUM user, and requires the SDK to track no session, and in the second no user. */
async function watchPage(
  page: Page,
  writer: "A" | "B",
  topology: Topology,
  tracking: Tracking
): Promise<PageWatch> {
  const login = writerLogins[writer];
  const process = pageProcessOf(topology, writer);
  if (process === undefined) throw new Error(`the topology places no page ${writer}`);
  const batches: PostedBatch[] = [];
  const warnings: PageWatch["warnings"] = [];
  const posted = new Map<Request, PostedBatch>();
  const context = page.context();
  context.on("request", (request) => {
    if (request.method() !== "POST") return;
    if (new URL(request.url()).pathname !== RUM_FORWARD_PATH) return;
    const batch: PostedBatch = { at: Date.now(), events: batchEvents(request.postData()) };
    posted.set(request, batch);
    batches.push(batch);
  });
  context.on("requestfinished", (request) => {
    const batch = posted.get(request);
    if (batch === undefined) return;
    void request.response().then(
      (response) => {
        batch.answer = response?.status();
      },
      (error: unknown) => {
        batch.failure = error instanceof Error ? error.message : String(error);
      }
    );
  });
  context.on("requestfailed", (request) => {
    const batch = posted.get(request);
    if (batch !== undefined) batch.failure = request.failure()?.errorText ?? "failed";
  });
  page.on("console", (message) => {
    const text = message.text();
    if (message.type() === "warning" && text.startsWith(CARRY_WARNING)) {
      warnings.push({ at: Date.now(), text });
    }
  });
  await expect
    .poll(
      async () => {
        const sdk = await sdkOf(page);
        if (sdk === null) return "no SDK: the page serves no RUM";
        return { tracked: sdk.session !== null, user: sdk.user, view: sdk.view };
      },
      {
        message: `page ${writer}'s real RUM SDK tracks the issue page's view for ${login}`,
        timeout: 30_000,
      }
    )
    .toEqual({ tracked: true, user: login, view: ISSUE_PATH });
  if (tracking === "off") {
    await page.evaluate(() => {
      (window as Window & { DD_RUM?: PageRum }).DD_RUM?.setTrackingConsent("not-granted");
    });
    await expect
      .poll(async () => (await sdkOf(page))?.session ?? null, {
        message: `page ${writer}'s SDK tracks no session once its consent is taken away`,
        timeout: 15_000,
      })
      .toBeNull();
  }
  if (tracking === "no-user") {
    // The app clears its RUM user, and its own tracking with it (`setRumUser(undefined)`), when
    // another tab of the browser says the person signed out (`signedOut` in `app.tsx`). The
    // session cookie stays, so the page keeps editing, as a page does from that word until its
    // own sign-in check answers; nothing tells the app's RUM the user again before a reload.
    await page.evaluate(
      ({ signedOut, tab }) => {
        const channel = new BroadcastChannel("dispatch-sign-in");
        channel.postMessage({ signedOut, tab });
        channel.close();
      },
      { signedOut: login, tab: SIGNED_OUT_TAB }
    );
    await expect
      .poll(
        async () => {
          const sdk = await sdkOf(page);
          return sdk === null ? null : { session: sdk.session, user: sdk.user };
        },
        {
          message: `page ${writer}'s SDK tracks no session and no user once the app has no signed-in user for its RUM`,
          timeout: 15_000,
        }
      )
      .toEqual({ session: null, user: null });
  }
  const session = (await sdkOf(page))?.session ?? null;
  return { batches, login, process, session, steps: [], tracking, warnings, writer };
}

/** `prepared` with each page step watched: before a page's first step, `watchPage` starts on the
 *  run's own page, and each step's start is logged in `pages`. */
function watchSteps(
  prepared: PreparedRun,
  topology: Topology,
  tracking: Tracking,
  pages: Map<"A" | "B", PageWatch>
): PreparedRun {
  const watched = (each: PreparedStep): PreparedStep => ({
    ...each,
    run: async (place) => {
      const { writer } = each.step;
      if (writer !== "api" && place.page !== undefined) {
        const watch =
          pages.get(writer) ?? (await watchPage(place.page, writer, topology, tracking));
        pages.set(writer, watch);
        watch.steps.push({ at: Date.now(), step: each.step });
      }
      return each.run(place);
    },
  });
  return {
    after: prepared.after.map(watched),
    before: prepared.before.map(watched),
    steps: prepared.steps.map(watched),
  };
}

/** Has the receiver keep every RUM event from now on, dropping what it kept before, or stop
 *  keeping them and drop what it kept. */
async function keepingRumEvents(keeping: "start" | "stop"): Promise<void> {
  const path = `/_proxy/rum-events/${keeping}`;
  const answer = await fetch(new URL(path, baseUrl), { method: "POST" });
  if (answer.status !== 204) throw new Error(`POST ${path} answered ${answer.status}`);
}

/** What the receiver held when a row read it, and the batches the proxy forwarded in the row. */
interface Received {
  readonly at: number;
  readonly events: readonly RumRead[];
  readonly forwarded: number;
  readonly forwards: readonly RumForward[];
}

/** What the receiver holds once the proxy has forwarded no batch, and the receiver kept no event,
 *  for `RECEIVER_QUIET_MS`. */
async function receivedOnceQuiet(): Promise<Received> {
  const list = async <T>(path: string): Promise<T[]> => {
    const answer = await fetch(new URL(path, baseUrl));
    if (answer.status !== 200) throw new Error(`${path} answered ${answer.status}`);
    return (await answer.json()) as T[];
  };
  let read: Received = { at: Date.now(), events: [], forwarded: 0, forwards: [] };
  let last = "";
  let changedAt = Date.now();
  await expect
    .poll(
      async () => {
        const [events, requests] = await Promise.all([
          list<RumRead>("/_proxy/rum-events"),
          list<ProxiedRequest>("/_proxy/requests"),
        ]);
        const forwards = requests.filter(
          ({ method, path }) => method === "POST" && path.startsWith(RUM_FORWARD_PATH)
        );
        const now = `${events.length} ${forwards.length}`;
        if (now !== last) {
          last = now;
          changedAt = Date.now();
        }
        read = {
          at: Date.now(),
          events,
          forwarded: forwards.length,
          forwards: forwards.flatMap(({ rum }) => (rum === undefined ? [] : [rum])),
        };
        return Date.now() - changedAt >= RECEIVER_QUIET_MS;
      },
      {
        intervals: [500, 1_000],
        message: `the proxy forwarded no RUM batch and the receiver kept no event for ${RECEIVER_QUIET_MS} ms`,
        timeout: 60_000,
      }
    )
    .toBe(true);
  return read;
}

/** What a row attaches of what the receiver kept: each action whole, and how many events of each
 *  type it kept; and the batches the proxy forwarded. */
function receivedEvidence(received: Received) {
  const eventsByType: Record<string, number> = {};
  for (const { type } of received.events) {
    eventsByType[String(type)] = (eventsByType[String(type)] ?? 0) + 1;
  }
  return {
    actions: received.events.filter(({ type }) => type === "action"),
    at: received.at,
    eventsByType,
    forwarded: received.forwarded,
    forwards: received.forwards,
  };
}

/** The batches of a page whose SDK tracks `session`: `watched`, which Playwright reported of the
 *  page's context, and each batch the proxy forwarded with an event of that session. */
export function pageBatches(
  watched: readonly BatchRead[],
  session: string | null,
  forwards: readonly RumForward[]
): readonly BatchRead[] {
  if (session === null) return watched;
  return [...watched, ...forwards.filter(({ sessions }) => sessions.includes(session))];
}

/** Why the watched pages of `record`'s run did not each flush its RUM batch (`flushFailures`). */
function unflushed(
  pages: ReadonlyMap<"A" | "B", PageWatch>,
  record: WitnessRecord,
  forwards: readonly RumForward[]
): string[] {
  return [...pages.values()].flatMap((watch) =>
    flushFailures({
      batches: pageBatches(watch.batches, watch.session, forwards),
      delivered: deliveredAt(record, watch.writer),
      reloads: record.logs.navigations
        .filter(({ by, page }) => page === watch.writer && by === "harness")
        .map(({ at }) => at),
      tracked: watch.tracking === "on",
      writer: watch.writer,
    })
  );
}

/** What a row attaches of a watched page: each step's start, the tracking the row left its RUM
 *  in, each batch with each deliberate-delete action whole and every other event by its type and
 *  date, and each warning. */
function pageEvidence(watch: PageWatch) {
  return {
    batches: watch.batches.map(({ answer, at, events, failure }) => ({
      answer: answer ?? null,
      at,
      deliberateDeletes: deliberateDeletes(events),
      events: events.map(({ action, date, type }) => ({
        action: action?.type ?? null,
        date: date ?? null,
        name: action?.target?.name ?? null,
        type: type ?? null,
      })),
      failure: failure ?? null,
    })),
    login: watch.login,
    process: watch.process,
    steps: watch.steps.map(({ at, step }) => ({ at, does: step.does, edit: step.edit })),
    tracking: watch.tracking,
    warnings: watch.warnings,
    writer: watch.writer,
  };
}

async function attachEvidence(testInfo: TestInfo, evidence: unknown): Promise<void> {
  await testInfo.attach("deliberate-delete-report.json", {
    body: JSON.stringify(evidence, null, 2),
    contentType: "application/json",
  });
}

/** Runs `run`, which reports or keeps (`ReportExpectation.kept`), with the pages' RUM tracking as
 *  `tracking` says, and holds it to the document, the frames of its case, each watched page's
 *  flush and the actions the receiver kept. */
export async function reportRow(
  fixtures: { readonly browser: Browser; readonly testInfo: TestInfo },
  run: ReportRun,
  tracking: Tracking
): Promise<void> {
  const { report } = run;
  if (report === undefined) throw new Error(`${run.name} reports nothing: quietRow runs it`);
  const rowStartedAt = Date.now();
  const topology = topologyOf(run.case, 2);
  const pages = new Map<"A" | "B", PageWatch>();
  const evidence: Record<string, unknown> = { run: run.name, tracking };
  await keepingRumEvents("start");
  try {
    const prepared = await prepareSteps(fixtures, run.case, topology);
    const record = await runWitness(
      { ...fixtures, rowStartedAt },
      {
        ...watchSteps(prepared, topology, tracking, pages),
        case: run.case,
        order: run.order,
        topology,
      }
    );
    const received = await receivedOnceQuiet();
    evidence.received = receivedEvidence(received);
    const watch = pages.get(report.writer);
    if (watch === undefined) throw new Error(`the row watched no step of page ${report.writer}`);

    const placement = run.case.placement?.[run.order];
    if (placement === undefined) throw new Error(`${run.case.id} names no placement for its order`);
    const budget = fixtures.testInfo.timeout > 0 ? fixtures.testInfo.timeout : 600_000;
    const surfaces = await recordedSurfaces(record, rowStartedAt + budget);
    expect(misplacedOn(surfaces, placement), `where ${run.name} leaves the document`).toEqual([]);
    expect(
      surfaces.map(({ name, tree }) => ({
        intro: textOf(tree?.content?.[0]),
        name,
        roots: tree?.content?.map(({ type }) => type),
      })),
      "the whole document is Intro followed by the one expected list or table"
    ).toEqual(
      surfaces.map(({ name }) => ({
        intro: "Intro",
        name,
        roots: ["paragraph", "table" in placement ? "table" : "bullet_list"],
      }))
    );

    const made = caseEvidence(run.case, report, record, watch);
    evidence.made = made.facts;
    expect(made.failures, `the frames, store and page of ${run.name}`).toEqual([]);
    expect([...pages.keys()].sort(), "the writer pages the row watched").toEqual(["A", "B"]);
    expect(unflushed(pages, record, received.forwards), "each watched page's flush").toEqual([]);

    const fields: ActionsWanted["fields"] =
      report.lengths === undefined
        ? { case: report.case }
        : {
            case: report.case,
            element_length: report.lengths[0],
            target_length: report.lengths[1],
          };
    const wanted: ActionsWanted = {
      build: entryChunkOf(webDistOf(watch.process)),
      count: tracking === "on" && report.kept !== true ? 1 : 0,
      fields,
      login: watch.login,
      ...forbiddenOf(run.case, record),
    };
    evidence.wanted = { ...wanted, forbidden: wanted.forbidden.length };
    expect(actionFailures(received.events, wanted), "the actions the receiver kept").toEqual([]);
    // Each deliberate-delete action a writer page's SDK was seen posting is one the receiver
    // kept: a batch the page sent as it exited may go unseen, never one it sent with tracking off.
    const posted = [...pages.values()].flatMap((page) =>
      page.batches.flatMap(({ events }) => deliberateDeletes(events))
    );
    expect(
      actionFailures(posted, { ...wanted, count: Math.min(posted.length, wanted.count) }),
      "the actions the pages' SDKs posted"
    ).toEqual([]);
    const [sent] = deliberateDeletes(received.events);
    if (typeof sent?.date === "number" && made.deliberateAt !== undefined) {
      evidence.actionAfterDeliberateDeleteMs = sent.date - made.deliberateAt;
      expect(
        sent.date - made.deliberateAt,
        "the action within 60 s of the deliberate delete"
      ).toBeLessThan(DELETION_WINDOW_MS);
    }
  } finally {
    await attachEvidence(fixtures.testInfo, {
      ...evidence,
      pages: [...pages.values()].map(pageEvidence),
    });
    await keepingRumEvents("stop");
  }
}

/** Runs `run`, which reports nothing, with `witnessRow`'s own assertions and the SDK's consent
 *  kept, and requires each watched page's flush and no deliberate-delete action of either page,
 *  read after the run reloaded every writer page. */
export async function quietRow(
  fixtures: { readonly browser: Browser; readonly testInfo: TestInfo },
  run: ReportRun
): Promise<void> {
  const topology = topologyOf(run.case, 2);
  const pages = new Map<"A" | "B", PageWatch>();
  const evidence: Record<string, unknown> = { run: run.name, tracking: "on" };
  await keepingRumEvents("start");
  try {
    const record = await witnessRow(fixtures, run.case, run.order, 2, "default", (prepared) =>
      watchSteps(prepared, topology, "on", pages)
    );
    const received = await receivedOnceQuiet();
    evidence.received = receivedEvidence(received);
    const nobody = { build: "", clients: [], count: 0, fields: {}, forbidden: [], login: "" };
    expect(actionFailures(received.events, nobody), "the actions the receiver kept").toEqual([]);
    expect([...pages.keys()].sort(), "the writer pages the row watched").toEqual(["A", "B"]);
    expect(unflushed(pages, record, received.forwards), "each watched page's flush").toEqual([]);
    expect(
      [...pages.values()].flatMap(({ batches }) =>
        batches.flatMap(({ events }) => deliberateDeletes(events))
      ),
      "the deliberate-delete actions the pages' SDKs posted"
    ).toEqual([]);
  } finally {
    await attachEvidence(fixtures.testInfo, {
      ...evidence,
      pages: [...pages.values()].map(pageEvidence),
    });
    await keepingRumEvents("stop");
  }
}
