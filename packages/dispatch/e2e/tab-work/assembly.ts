import { writeFileSync } from "node:fs";
import { join } from "node:path";

import { DISPATCH_ASKS_HEADER, type EventType } from "@legion/contracts";

import { stepsOf, type TabWorkOptions } from "./args";
import {
  broadRuleLines,
  type CrashWhere,
  cutByCrash,
  type GroupUnknown,
  type GroupVerdict,
  type HiddenTab,
  issueOfOwnerAnswer,
  judgeBytes,
  judgeHidden,
  judgeLists,
  judgeLive,
  judgeLost,
  judgePolls,
  judgeRequests,
  judgeSignIn,
  judgeSkipped,
  judgeSockets,
  judgeStop,
  type ListRead,
  type LiveTab,
  type LostTab,
  listFamilyOf,
  type OwnerIssueRead,
  type OwnerIssues,
  ownerIssueRead,
  ownerOfRead,
  type PollsTab,
  type RequestsWindow,
  type RunStop,
  readJudgment,
  type SignInSteps,
  type StepCompletion,
  TAB_WORK_GROUPS,
  withCrashes,
  withinDeadline,
} from "./bounds";
import { classCall, TAB_WORK_CLASSES } from "./classes";
import {
  type ClassLine,
  formatLine,
  hiddenPart,
  summaryBlock,
  type TabWorkLine,
  unknownSizesPart,
} from "./line";
import { answerStatus, failureLine, failureText } from "./orchestration";
import type { TabWorkPage } from "./pages";
import {
  leftOutLines,
  readAnswer,
  readKey,
  requestKind,
  type ShownRead,
  type TabAnswer,
} from "./reads";
import type { TabWorkRun, TabWorkVerdict } from "./report";
import {
  accountSpan,
  clientFrame,
  isDocSocketAddress,
  isLiveSocketAddress,
  type ServerFrameReading,
  type SpanRead,
  settlesOf,
  type TabLogEntry,
  type WindowState,
} from "./window";

/** A completed window and the observations needed to judge each page's work in it. */
export interface WindowOutcome {
  readonly classType: EventType | null;
  readonly state: WindowState;
  readonly extra: readonly string[];
  readonly openedSeq: number;
  readonly flushedSeq: number;
  readonly shownBefore: ReadonlyMap<TabWorkPage, ReadonlyMap<string, ShownRead>>;
  readonly before: ReadonlyMap<string, string>;
  readonly after: ReadonlyMap<string, string>;
}

/** A tab's loss and the end of its counted log. */
export type RecordedTabLoss = LostTab & { readonly seq: number };

/** Owner answers and failures for the completed hook windows, resolved once per ask or document. */
export interface OwnerIssueResolution {
  readonly ownerIssues: OwnerIssues;
  readonly ownerUnknowns: ReadonlyMap<string, string>;
}

/** A completed sign-in step, or the operation whose failure left the step unmeasured. */
export type SignInOutcome =
  | { readonly measured: true; readonly steps: SignInSteps }
  | { readonly measured: false; readonly why: string };

/** Captured state at the end of measurement, with owners resolved only for completed windows. */
export interface TabWorkReportInput {
  readonly out: string;
  readonly options: TabWorkOptions;
  readonly runMeta: TabWorkRun;
  readonly origin: string;
  readonly log: readonly TabLogEntry[];
  readonly observedFrames: readonly ServerFrameReading[];
  readonly loggedBeforeClose: number;
  readonly lost: readonly RecordedTabLoss[];
  readonly stop: RunStop | null;
  readonly planned: readonly CrashWhere[];
  readonly completion: ReadonlyMap<CrashWhere, StepCompletion>;
  readonly runUnknowns: readonly GroupUnknown[];
  readonly loadFrom: ReadonlyMap<TabWorkPage, number>;
  readonly loadTo: number;
  readonly drewAt: ReadonlyMap<TabWorkPage, string>;
  readonly entryChunks: ReadonlyMap<
    TabWorkPage,
    { readonly chunk: string | null; readonly hash: string | null }
  >;
  readonly quietSpan: { readonly from: number; readonly to: number } | null;
  readonly outcomes: readonly WindowOutcome[];
  readonly hiddenTabs: readonly HiddenTab[];
  readonly listReads: readonly ListRead[];
  readonly ownerIssues: OwnerIssues;
  readonly ownerUnknowns: ReadonlyMap<string, string>;
  readonly signIn: SignInOutcome | null;
}

/** A shown read's identity across tabs: its key and the two headers that change its answer. */
export function readId(shown: ShownRead): string {
  const header = (name: string) =>
    Object.entries(shown.tabHeaders).find(([key]) => key.toLowerCase() === name)?.[1] ?? "";
  const asks = header(DISPATCH_ASKS_HEADER.toLowerCase());
  return `${shown.key}\n${header("dispatch-trees")}\n${asks}`;
}

/** Runs the row's independent server reads at the same bounded concurrency in both phases. */
export async function eachLimited<T>(
  items: readonly T[],
  limit: number,
  run: (item: T) => Promise<void>
): Promise<void> {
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

/** Resolves only the owners read in completed hook windows. Each lookup waits at most `ms`, on
 *  every path, and its signal ends the read, its body included, once that passes. A failure, an
 *  answer of 500 or more, which says nothing of where the owner is, and a lookup with no answer
 *  leave the affected judgments UNKNOWN, and the report is still written. An answer below 500
 *  naming no issue, a refusal such as 403 or 404 among them, is another owner's read, not a failed
 *  lookup. */
export async function resolveOwnerIssues(
  input: Pick<TabWorkReportInput, "log" | "outcomes" | "stop" | "planned" | "lost" | "origin">,
  lookup: (held: OwnerIssueRead, signal: AbortSignal) => Promise<TabAnswer>,
  ms: number,
  diagnose: (line: string) => void
): Promise<OwnerIssueResolution> {
  const ownerReads = new Map<string, OwnerIssueRead>();
  for (const outcome of input.outcomes) {
    if (outcome.classType === null || TAB_WORK_CLASSES[outcome.classType].source !== "hook")
      continue;
    for (const entry of input.log.slice(outcome.openedSeq, outcome.flushedSeq)) {
      if (entry.entry !== "request") continue;
      const loss = input.lost.find((item) => item.page === entry.page);
      if (input.stop !== null && cutByCrash(loss, input.planned, outcome.classType)) continue;
      const url = new URL(entry.url);
      if (requestKind(url, input.origin) !== "dispatch") continue;
      const held = ownerIssueRead(ownerOfRead(readKey(entry.method, url)));
      if (held !== undefined) ownerReads.set(held.id, held);
    }
  }
  const ownerIssues = new Map<string, string>();
  const ownerUnknowns = new Map<string, string>();
  await eachLimited([...ownerReads.values()], 6, async (held) => {
    try {
      const answered = await withinDeadline(ms, (signal) => lookup(held, signal));
      if (!answered.settled) {
        const why = `${held.path}: the owner-issue lookup had no answer in ${ms / 1000} s`;
        ownerUnknowns.set(held.id, why);
        diagnose(why);
        return;
      }
      if (answered.value.status >= 500) {
        const why = `${held.path}: the owner-issue lookup answered ${answerStatus(answered.value)}`;
        ownerUnknowns.set(held.id, why);
        diagnose(why);
        return;
      }
      const issue = issueOfOwnerAnswer(held.kind, answered.value);
      if (issue !== null) {
        ownerIssues.set(held.id, issue);
      } else {
        diagnose(
          `${held.id}: the server named no issue that holds it (status ${answered.value.status}), so a hook window reads it as another owner's`
        );
      }
    } catch (error) {
      ownerUnknowns.set(
        held.id,
        `${held.path}: the owner-issue lookup failed: ${failureLine(error)}`
      );
      diagnose(`${held.path}: the owner-issue lookup failed:\n${failureText(error)}`);
    }
  });
  return { ownerIssues, ownerUnknowns };
}

/** Runs sign-in once. A failed operation leaves that group UNKNOWN without discarding completed
 *  tab measurements or claiming a renderer crash. The operation named is the last one `doing`
 *  named, which a close after a failure leaves alone (`inOwnResource` in `orchestration.ts`), so
 *  the first failure is the one reported. The full error remains in diagnostics. */
export async function runSignInStep(
  step: (doing: (what: string) => void) => Promise<SignInSteps>,
  diagnose: (line: string) => void
): Promise<SignInOutcome> {
  let what = "starting the sign-in step";
  try {
    const steps = await step((operation) => {
      what = operation;
    });
    return { measured: true, steps };
  } catch (error) {
    const why = `the sign-in step failed during ${what}: ${failureLine(error)}`;
    diagnose(`the sign-in step failed during ${what}:\n${failureText(error)}`);
    return { measured: false, why };
  }
}

/** Where the class windows write what each came to: each completed window's outcome and step, the
 *  run's own UNKNOWNs, the windows a refusal passed over, and one line of the run's progress. */
export interface ClassWindowRecord {
  readonly outcomes: WindowOutcome[];
  readonly completion: Map<CrashWhere, StepCompletion>;
  readonly runUnknowns: GroupUnknown[];
  readonly phase: (what: string) => void;
}

/** Runs the window of each of `classes` in order, each window's round its place after the
 *  calibration. A window that `runWindow` refuses before it opens is the run's UNKNOWN, and the run
 *  then opens no later class window: the refused window and each after it are skipped with that
 *  refusal as their cause, never completed, so no later failure or stop takes its place. */
export async function runClassWindows(
  classes: readonly EventType[],
  runWindow: (classType: EventType, round: number) => Promise<WindowOutcome | string>,
  record: ClassWindowRecord
): Promise<void> {
  for (const [at, classType] of classes.entries()) {
    const outcome = await runWindow(classType, at + 1);
    record.phase(
      `${classType}'s window (${typeof outcome === "string" ? outcome : [...outcome.state.unknowns.map((item) => item.why), ...outcome.extra].join("; ") || `event ${outcome.state.classEvent?.eventId}`})`
    );
    if (typeof outcome === "string") {
      record.runUnknowns.push({
        classType: null,
        group: "run",
        page: null,
        why: `${classType}: ${outcome}`,
      });
      const refused = `the window was refused: ${outcome}`;
      const notRun = `not run after ${classType}'s window was refused: ${outcome}`;
      for (const passed of classes.slice(at)) {
        record.completion.set(passed, {
          state: "skipped",
          why: passed === classType ? refused : notRun,
        });
      }
      return;
    }
    record.outcomes.push(outcome);
    record.completion.set(classType, { state: "completed" });
  }
}

/** The same versioned verdict for an empty shape and for a measured run. */
export function verdictOf(
  options: TabWorkOptions,
  runMeta: TabWorkRun,
  lines: readonly string[],
  summary: readonly string[],
  verdicts: readonly GroupVerdict[],
  unknowns: readonly GroupUnknown[]
): TabWorkVerdict {
  return {
    breaches: verdicts.flatMap((verdict) => verdict.breaches),
    broadRules: broadRuleLines(),
    checked: options.check,
    leftOut: leftOutLines(),
    lines,
    run: runMeta,
    shape: options.shape,
    summary,
    unknowns,
    verdictVersion: 2,
  };
}

/** The page lines, raw observations and observer frames on both completion paths. */
function writeObservations(
  out: string,
  lines: readonly string[],
  pages: ReadonlyMap<TabWorkPage, readonly TabLogEntry[]>,
  observer: readonly ServerFrameReading[]
): void {
  writeFileSync(join(out, "tab-work.jsonl"), `${lines.join("\n")}\n`);
  for (const [page, log] of pages) {
    writeFileSync(join(out, "raw", `${page}.json`), `${JSON.stringify(log)}\n`);
  }
  writeFileSync(join(out, "raw", "observer.json"), `${JSON.stringify(observer)}\n`);
}

/** A write failure propagates to the row, never a successful report of a missing verdict. */
export function writeVerdict(out: string, verdict: TabWorkVerdict): void {
  writeFileSync(join(out, "verdict.json"), `${JSON.stringify(verdict, null, 2)}\n`);
}

/** Judges and writes the row's captured state. This starts no measured work. A filesystem failure
 *  propagates: returning normally means that the actual observations and verdict were written. */
export function finalizeTabWorkReport(
  input: TabWorkReportInput,
  print: (line: string) => void = console.log
): TabWorkVerdict {
  const {
    options,
    runMeta,
    out,
    origin,
    log,
    observedFrames,
    loggedBeforeClose,
    lost,
    stop,
    planned,
    completion,
    loadFrom,
    loadTo,
    drewAt,
    entryChunks,
    quietSpan,
    outcomes,
    hiddenTabs,
    listReads,
    ownerIssues,
    ownerUnknowns,
    signIn,
  } = input;
  const pages = options.pages;
  const steps = stepsOf(options.check);
  const runUnknowns = [...input.runUnknowns];
  const lossOf = (page: TabWorkPage) => lost.find((item) => item.page === page);
  // Independent captures must see the same list-request multiset as the ordinary log on pages
  // measured to the end. A missed capture must not turn a measured count into a silent pass.
  for (const page of pages) {
    if (lossOf(page) !== undefined || stop !== null) continue;
    const logged = new Map<string, number>();
    const captured = new Map<string, number>();
    for (const entry of log) {
      if (entry.seq >= loggedBeforeClose) break;
      if (entry.entry !== "request" || entry.page !== page || entry.method !== "GET") continue;
      const key = readKey(entry.method, new URL(entry.url));
      if (listFamilyOf(key) !== undefined) logged.set(key, (logged.get(key) ?? 0) + 1);
    }
    for (const read of listReads) {
      if (read.page === page) captured.set(read.key, (captured.get(read.key) ?? 0) + 1);
    }
    for (const key of new Set([...logged.keys(), ...captured.keys()])) {
      const expected = logged.get(key) ?? 0;
      const seen = captured.get(key) ?? 0;
      if (expected !== seen) {
        runUnknowns.push({
          classType: null,
          group: "run",
          page,
          why: `original list response capture saw ${seen} requests to ${key}, but the page log recorded ${expected}`,
        });
      }
    }
  }

  // A stopped run's losses are judged against the whole plan, and those of a run that ended against
  // each step it completed or passed over, so a window skipped after a loss keeps that loss as its
  // cause. A skipped window keeps its own cause, and a later stop names only what it left.
  const reached = planned.filter((where) => completion.has(where));
  const judgedSteps = stop === null ? reached : planned;
  const stopped =
    stop === null ? null : judgeStop(stop, pages, planned, completion, lost, steps.signIn);
  runUnknowns.push(...(stopped?.unknowns.filter((item) => item.group === "run") ?? []));
  const skippedUnknowns = judgeSkipped(completion, pages, judgedSteps, lost);
  const coverageUnknowns = [...skippedUnknowns, ...(stopped?.unknowns ?? [])];
  // A tab's losses retain their own causes, including never-run windows after the run stops.
  const lostJudgments = lost.map((item) => ({
    judgment: judgeLost(item, judgedSteps),
    page: item.page,
  }));
  const lossesOf = (page: TabWorkPage) =>
    lostJudgments.filter((item) => item.page === page).map((item) => item.judgment);
  const cutShort = (page: TabWorkPage, where: CrashWhere) =>
    cutByCrash(lossOf(page), judgedSteps, where) ||
    (stop !== null && completion.get(where)?.state !== "completed");
  const cutUnknowns: GroupUnknown[] = [];
  const judgedHidden = hiddenTabs.filter((tab) => !cutShort(tab.page, "the hidden step"));

  // Page lines retain completed windows and the raw log retains partial ones as well.
  const requestsWindows: RequestsWindow[] = [];
  const classFrames = new Map<TabWorkPage, LiveTab["classFrames"][number][]>(
    pages.map((page) => [page, []])
  );
  const pageLogs = new Map(pages.map((page) => [page, log.filter((entry) => entry.page === page)]));
  const quietReads = new Map<TabWorkPage, readonly SpanRead[]>();
  if (quietSpan !== null) {
    for (const page of pages) {
      quietReads.set(page, accountSpan(log, page, quietSpan.from, quietSpan.to, origin).reads);
    }
  }
  /** The run's UNKNOWN of each printed read whose bytes could not be read, of every page. */
  const byteUnknowns: GroupUnknown[] = [];
  const lines: TabWorkLine[] = pages.map((page): TabWorkLine => {
    const load = accountSpan(log, page, loadFrom.get(page) ?? 0, loadTo, origin);
    const loadRequests = load.reads.reduce((sum, read) => sum + read.requests, 0);
    // A span the page's own loss or the run's stop cut short is UNKNOWN for that cause already, so
    // only a span measured to its end makes a byte UNKNOWN of its own.
    const pageBytes: GroupUnknown[] = [];
    if (!cutShort(page, "the load")) pageBytes.push(...judgeBytes(page, "the load", load.reads));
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
          unknownSizes: read.unknownSizes,
        }));
      const changedReads = [...before.values()]
        .filter((read) => outcome.before.get(readId(read)) !== outcome.after.get(readId(read)))
        .map((read) => read.key);
      if (!cutShort(page, classType)) pageBytes.push(...judgeBytes(page, classType, reads));
      const eventId = outcome.state.classEvent?.eventId ?? null;
      const unknowns = [
        ...outcome.state.unknowns
          .filter((item) => item.scope === "class" || (item.scope === "page" && item.page === page))
          .map((item) => item.why),
        ...outcome.extra,
        ...(ownerUnknowns.size === 0 || TAB_WORK_CLASSES[classType].source !== "hook"
          ? []
          : account.reads.flatMap((read) => {
              const held = ownerIssueRead(ownerOfRead(read.key));
              const why = held === undefined ? undefined : ownerUnknowns.get(held.id);
              return why === undefined ? [] : [why];
            })),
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
            ...unknownSizesPart(read.unknownSizes),
          })),
          settles: settlesOf(log, page, outcome.openedSeq, outcome.flushedSeq),
          source,
          unknown,
        },
      ];
    });
    if (quietSpan !== null && !cutShort(page, "the quiet step")) {
      pageBytes.push(...judgeBytes(page, "the quiet step", quietReads.get(page) ?? []));
    }
    const hidden = judgedHidden.find((tab) => tab.page === page);
    if (hidden !== undefined) {
      pageBytes.push(...judgeBytes(page, "the hidden step", hidden.readsAfterShow));
    }
    byteUnknowns.push(...pageBytes);
    const placed = [...coverageUnknowns.filter((item) => item.page === page), ...pageBytes];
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
          ...unknownSizesPart(read.unknownSizes),
        })),
        requests: loadRequests,
        ...unknownSizesPart(load.reads.reduce((sum, read) => sum + (read.unknownSizes ?? 0), 0)),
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
                ...unknownSizesPart(read.unknownSizes),
              })),
            },
      shape: options.shape,
      unknowns: [
        ...runUnknowns.filter((item) => item.page === page).map((item) => item.why),
        ...lossesOf(page).map((judgment) => judgment.why),
        ...placed.map(
          (item) =>
            `${item.group}${item.classType === null ? "" : ` ${item.classType}`}: ${item.why}`
        ),
      ],
    };
  });
  // A printed byte count the run could not read is its own UNKNOWN, beside every judged group.
  runUnknowns.push(...byteUnknowns);
  const printed = lines.map(formatLine);
  for (const line of printed) print(line);
  writeObservations(out, printed, pageLogs, observedFrames);

  const liveOf = (page: TabWorkPage): LiveTab => {
    let open = 0;
    let most = 0;
    let subscribedEventsView = false;
    const sockets = new Set<number>();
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
      lostBy: loss?.cause ?? (stop === null ? undefined : "stop"),
      mostOpenAtOnce: most,
      openAtEnd: loss === undefined && stop === null ? open : null,
      page,
      subscribedEventsView,
    };
  };
  const pollsTabs: PollsTab[] = [...quietReads]
    .filter(([page]) => !cutShort(page, "the quiet step"))
    .map(([page, reads]) => ({ page, reads }));
  const judged: GroupVerdict[] = [];
  for (const group of TAB_WORK_GROUPS) {
    if (group === "requests" && steps.windows) {
      const requests = judgeRequests(requestsWindows);
      judged.push({
        ...requests,
        unknowns: [...requests.unknowns, ...cutUnknowns, ...skippedUnknowns],
      });
    }
    if (group === "hidden" && steps.hidden) judged.push(judgeHidden(judgedHidden));
    if (group === "polls" && quietSpan !== null) judged.push(judgePolls(pollsTabs));
    if (group === "lists") judged.push(judgeLists(listReads));
    if (group === "live") {
      judged.push(
        judgeLive(
          pages
            .filter((page) => !cutByCrash(lossOf(page), judgedSteps, "the load"))
            .map(liveOf)
            .filter((tab) => stop === null || tab.liveSocketsOpened > 0)
        )
      );
    }
    if (group === "sign-in" && signIn !== null) {
      judged.push(
        signIn.measured
          ? judgeSignIn(signIn.steps)
          : {
              breaches: [],
              group: "sign-in",
              listedApart: [],
              unknowns: [{ classType: null, group: "sign-in", page: null, why: signIn.why }],
            }
      );
    }
    if (group === "sockets") {
      judged.push(
        judgeSockets(lines.map((line) => ({ docSockets: line.docSockets, page: line.page })))
      );
    }
  }
  const verdicts = withCrashes(judged, [
    ...lostJudgments.map((item) => item.judgment),
    ...(stopped === null ? [] : [stopped]),
  ]);
  const unknowns = [...runUnknowns, ...verdicts.flatMap((verdict) => verdict.unknowns)];
  const summary = summaryBlock(lines, verdicts, unknowns, options.check);
  for (const line of summary) print(line);
  const verdict = verdictOf(options, runMeta, printed, summary, verdicts, unknowns);
  writeVerdict(out, verdict);
  return verdict;
}
