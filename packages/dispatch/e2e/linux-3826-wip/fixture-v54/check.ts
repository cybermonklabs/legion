import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

/** `native`: every row ends native with no problem. `estimate`: the eligibility-removal control,
 *  whose open never carries the identifier. `layout-removal`: the staged rows with the in-place
 *  layout removed, which still hold, keep and tag the paragraph. `excluded`: the excluded-layout
 *  control, which holds and keeps an untagged paragraph. Each control ends in estimates with no
 *  entry of the open after its arming cutoff: in the staged controls, none of the staged body,
 *  since the reply body's own completion carries the same thread's identifier. In every mode a
 *  void iteration (`heldPastBudget`) counts neither way, and the run still needs its full number
 *  of counted iterations. Every sequence named after the mode must have written its record. */
const MODES = ["native", "estimate", "layout-removal", "excluded"] as const;
type Mode = (typeof MODES)[number];

interface Entry {
  readonly connected?: boolean | null;
  readonly identifier: string;
  readonly renderTime: number;
  readonly role?: string | null;
  readonly stagedParagraph: boolean;
}

/** Whether each node a decision's block held was the same node after A->B->A. */
interface NodesKept {
  readonly article: boolean;
  readonly block: boolean;
  readonly bodiesKept: boolean;
  readonly card: boolean;
  readonly rowsKept: boolean;
}

interface Diagnostic {
  readonly at: number;
  readonly event: string;
  readonly cause?: string;
  readonly committedAt?: number;
  readonly identifier?: string | null;
  readonly renderTime?: number;
  readonly removed?: readonly {
    readonly identifier: string | null;
    readonly words: string | null;
  }[];
  readonly renewed?: boolean;
  readonly selectionId?: string;
  readonly started?: number;
  readonly tag?: string | null;
  readonly words?: string | null;
}

interface Record {
  /** The decision row's reopened decision. */
  readonly a?: string;
  readonly diagnostics?: readonly Diagnostic[];
  readonly edge?: {
    readonly completedAt: number | null;
    readonly paragraphKept: boolean | null;
    readonly tagAtMark?: string | null;
    readonly stagedWords?: string | null;
  };
  readonly entries?: readonly Entry[];
  readonly hold?: {
    readonly committedAt: number;
    readonly heldAt: number | null;
    readonly releasedAt: number | null;
  } | null;
  readonly inputs?: readonly { readonly at: number; readonly key: string | null }[];
  /** The instrument's failures: the overlay's hold that threw, rejected or expired, and the
   *  fixture's `renewal-hold-outlasted`, its claim that the iteration is void. */
  readonly instrumentFailures?: readonly { readonly event?: string }[];
  readonly iteration: number;
  readonly kept?: { readonly a: NodesKept; readonly b: NodesKept };
  readonly mark?: { readonly context: { readonly [field: string]: unknown } } | null;
  readonly outcome: string;
  /** The picture row's refresh, with no open waiting. */
  readonly picture?: {
    readonly refreshed: boolean;
    readonly removed: number;
    readonly same: boolean;
    readonly tagWrites: number;
    readonly taggedAtEnd: boolean | null;
    readonly taggedAtStart: boolean;
  };
  readonly prefix?: string;
}

interface Run {
  readonly iterations: number;
  readonly records: readonly Record[];
  readonly sequence: string;
  readonly summary?: { readonly problems?: readonly string[] };
}

/** The fixture's `HOLD_BUDGET_MS`: a staged row's renewal hold released later than this after the
 *  open's press leaves the iteration unable to show its result, since the reading dwell marks the
 *  thread read DWELL_MS (1000 ms) after the press and the watch ends on its estimate 1000 ms after
 *  its frame bound, which follows the press. The driver, not the product, releases the hold, so
 *  such an iteration is void: it counts neither way, and the row runs another. */
const HOLD_BUDGET_MS = 800;
/** The fixture's `HOLD_START_LIMIT_MS`: only the interval the driver holds can void an iteration,
 *  never the product's timing, so a hold that started later than this after the press, on a late
 *  completion, voids nothing and the iteration counts as it ended. */
const HOLD_START_LIMIT_MS = 200;
/** The fixture's `MAX_VOIDS`: more void iterations than this fail the row. */
const MAX_VOIDS = 2;
const OUTLASTED_HOLD = "renewal-hold-outlasted";

/** Whether the record shows its renewal hold starting within the limit after the open's press and
 *  released past the budget. */
function heldPastBudget(record: Record): boolean {
  const press = record.inputs?.at(-1);
  const heldAt = record.hold?.heldAt;
  const releasedAt = record.hold?.releasedAt;
  return (
    press?.key === "j" &&
    typeof heldAt === "number" &&
    typeof releasedAt === "number" &&
    heldAt - press.at <= HOLD_START_LIMIT_MS &&
    releasedAt - press.at > HOLD_BUDGET_MS
  );
}

const selfTest = process.argv[2] === "--self-test";
const [directory, mode, ...required] = (
  selfTest ? ["", "native", "self-test"] : process.argv.slice(2)
) as [string | undefined, Mode | undefined, ...string[]];
if (
  directory === undefined ||
  mode === undefined ||
  !MODES.includes(mode) ||
  required.length === 0
) {
  throw new Error(
    `usage: check.ts <playwright-output> ${MODES.join("|")} <sequence>... | check.ts --self-test`
  );
}

/** What a control's iteration must show beyond its estimate. */
function controlProblems(record: Record, mode: Mode): string[] {
  const problems: string[] = [];
  const entries = record.entries ?? [];
  const committedAt = record.diagnostics?.findLast(
    (diagnostic) => diagnostic.event === "watch-armed"
  )?.committedAt;
  const prefix = record.prefix;
  if (typeof committedAt !== "number" || prefix === undefined) {
    return ["recorded no arming or identifier prefix"];
  }
  const fresh = entries.filter(
    (entry) =>
      entry.identifier.startsWith(prefix) &&
      entry.renderTime > committedAt &&
      (mode === "estimate" || entry.role === "a" || entry.stagedParagraph)
  );
  if (fresh.length > 0) problems.push("took an entry of the open after its arming");
  if (mode === "estimate") return problems;
  const hold = record.hold;
  if (
    hold === null ||
    hold === undefined ||
    hold.heldAt === null ||
    hold.releasedAt === null ||
    hold.heldAt <= hold.committedAt
  ) {
    problems.push("did not hold and release its completed renewal after the arming");
  }
  if (record.edge?.paragraphKept !== true || typeof record.edge?.completedAt !== "number") {
    problems.push("did not keep the staged paragraph to completion");
  }
  // A tag lives only while the open waits, so whether the staged paragraph kept the open's
  // identifier is read from the overlay's record of the tags the open's end removed.
  const words = record.edge?.stagedWords?.slice(0, 40);
  const tagged =
    words !== undefined &&
    (record.diagnostics ?? []).some(
      (diagnostic) =>
        diagnostic.event === "untagged" &&
        (diagnostic.removed ?? []).some(
          (removed) =>
            removed.identifier?.startsWith(prefix) === true &&
            removed.words?.startsWith(words) === true
        )
    );
  if (mode === "layout-removal" && !tagged) {
    problems.push("did not keep the open's identifier on the staged paragraph to the open's end");
  }
  if (mode === "excluded" && (words === undefined || tagged)) {
    problems.push("tagged the excluded paragraph, or recorded no staged paragraph");
  }
  return problems;
}

/** The page change each later-holder row must renew that holder on, and the fixture's note of the
 *  cause as it happened: a pass on any other cause, such as a background mutation, is no proof. */
const OWN_CAUSES: { readonly [sequence: string]: { cause: string; note: string } | undefined } = {
  "image-b-after-load": { cause: "image-load", note: "force:image-loaded" },
  "no-target-b-after-scroll": { cause: "visibility", note: "force:b-shown" },
  "visible-b-after-fade": { cause: "transition", note: "force:b-faded" },
  "visible-b-after-resize": { cause: "visibility", note: "force:b-shown" },
  "visible-b-after-scroll": { cause: "visibility", note: "force:b-shown" },
};

function causeProblems(sequence: string, record: Record): string[] {
  const own = OWN_CAUSES[sequence];
  if (own === undefined) return [];
  const diagnostics = record.diagnostics ?? [];
  // The overlay and the fixture write one array in the order things happen; the page's clock is
  // coarse enough to give a cause and the change it raised the same time, so the order decides.
  const notedAt = diagnostics.findIndex((diagnostic) => diagnostic.event === own.note);
  if (notedAt === -1) return [`recorded no ${own.note}`];
  const isHolder = (diagnostic: Diagnostic) =>
    sequence === "image-b-after-load"
      ? diagnostic.tag === "IMG"
      : diagnostic.words?.includes("Paragraph B is the later holder") === true;
  const renewalAt = diagnostics.findIndex(
    (diagnostic, index) =>
      index > notedAt &&
      diagnostic.event === "decision" &&
      diagnostic.renewed === true &&
      isHolder(diagnostic)
  );
  if (renewalAt === -1) return ["renewed no later holder after its cause"];
  const renewal = diagnostics[renewalAt];
  const problems: string[] = [];
  const last = diagnostics
    .filter(
      (diagnostic, index) =>
        diagnostic.event === "page-change" && index > notedAt && index < renewalAt
    )
    .at(-1);
  if (last?.cause !== own.cause) {
    problems.push(
      `renewed the later holder on a ${last?.cause ?? "missing"} change, not ${own.cause}`
    );
  }
  // The holder's tag is gone after the open's end, so it is read from the entries the open accepted.
  const accepted = diagnostics.filter(
    (diagnostic) =>
      diagnostic.event === "accepted" &&
      record.prefix !== undefined &&
      diagnostic.identifier?.startsWith(record.prefix) === true &&
      typeof diagnostic.renderTime === "number" &&
      isHolder(diagnostic)
  );
  if (!accepted.some((diagnostic) => (diagnostic.renderTime as number) > renewal.at)) {
    problems.push("accepted no fresh paint of the later holder's own tag");
  }
  if (accepted.some((diagnostic) => (diagnostic.renderTime as number) <= renewal.at)) {
    problems.push("accepted a paint of the later holder from before its renewal");
  }
  return problems;
}

/** The holder rule's control: the later holder's own paint after its renewal passes; a paint of
 *  its tag from before that renewal, or of another element, is refused. */
function runSelfTest(): void {
  const prefix = "inbox-open:thread:";
  const holder = "Paragraph B is the later holder.";
  const base: Diagnostic[] = [
    { at: 10, event: "force:b-shown" },
    { at: 11, cause: "visibility", event: "page-change" },
    { at: 12, event: "decision", renewed: true, words: holder },
  ];
  const accepted = (renderTime: number, words: string): Diagnostic => ({
    at: renderTime + 1,
    event: "accepted",
    identifier: `${prefix}body:paint:1:text:0`,
    renderTime,
    tag: "P",
    words,
  });
  const cases = [
    { name: "own fresh paint", diagnostics: [...base, accepted(20, holder)], refused: false },
    {
      name: "stale tag",
      diagnostics: [...base, accepted(5, holder), accepted(20, holder)],
      refused: true,
    },
    {
      name: "other element",
      diagnostics: [...base, accepted(20, "Runbook note 1 opens")],
      refused: true,
    },
    {
      name: "cause and its change at one clock reading",
      diagnostics: [
        { at: 10, event: "force:b-shown" },
        { at: 10, cause: "visibility", event: "page-change" },
        ...base.slice(2),
        accepted(20, holder),
      ],
      refused: false,
    },
  ];
  for (const { diagnostics, name, refused } of cases) {
    const found = causeProblems("visible-b-after-scroll", {
      diagnostics,
      iteration: 1,
      outcome: "native",
      prefix,
    });
    if (found.length > 0 !== refused)
      throw new Error(`holder control ${name}: ${JSON.stringify(found)}`);
    console.log(JSON.stringify({ control: name, refused: found }));
  }
  for (const { name, record, refused, sequence } of holderCases()) {
    const found = holderProblems(sequence, record);
    if (found.length > 0 !== refused)
      throw new Error(`holder row control ${name}: ${JSON.stringify(found)}`);
    console.log(JSON.stringify({ control: name, refused: found }));
  }
  for (const { fails, mode, name, run } of voidCases()) {
    const { failure } = verdict(run, mode);
    if ((failure !== undefined) !== fails) throw new Error(`void control ${name}: ${failure}`);
    console.log(JSON.stringify({ control: name, failure: failure ?? null }));
  }
}

/** What each holder row's own record must show (`HOLDER_ROWS` in the fixture). The picture row:
 *  a refresh with no open waiting keeps the reply's picture element and writes no Inbox-open tag
 *  on it. The decision row: across A->B->A within one document, A keeps its block, its card and
 *  its bodies, each decision keeps its footer's article and option rows, and A's reopen is timed
 *  from its `k` press and ends inside its bound at a fresh entry after its watch armed. */
function holderProblems(sequence: string, record: Record): string[] {
  if (sequence === "picture-refresh-no-open") {
    const picture = record.picture;
    if (picture === undefined) return ["recorded no picture"];
    const problems: string[] = [];
    if (!picture.refreshed) problems.push("did not refresh the thread");
    if (!picture.same || picture.removed > 0) {
      problems.push("replaced the reply's picture in a refresh no open waited for");
    }
    if (picture.taggedAtStart || picture.taggedAtEnd !== false || picture.tagWrites > 0) {
      problems.push("wrote an Inbox-open tag on the picture while no open waited");
    }
    return problems;
  }
  if (sequence !== "decision-reopen-still-mounted") return [];
  const kept = record.kept;
  const armed = record.diagnostics?.findLast(
    (diagnostic) => diagnostic.event === "watch-armed" && diagnostic.selectionId === record.a
  );
  const press = record.inputs?.at(-1);
  const duration = record.mark?.context.duration_ms;
  const committedAt = armed?.committedAt;
  if (
    kept === undefined ||
    press === undefined ||
    typeof duration !== "number" ||
    typeof committedAt !== "number" ||
    typeof armed?.started !== "number" ||
    record.prefix === undefined
  ) {
    return ["recorded no kept nodes, press, arming or mark"];
  }
  const problems: string[] = [];
  if (!kept.a.block || !kept.a.card || !kept.a.bodiesKept) {
    problems.push("did not keep A's block, card or bodies across A->B->A");
  }
  if (!kept.a.article || !kept.a.rowsKept || !kept.b.card || !kept.b.article || !kept.b.rowsKept) {
    problems.push("did not keep each decision's card, footer article and option rows");
  }
  if (press.key !== "k" || Math.abs(armed.started - press.at) >= 0.05) {
    problems.push("did not time the reopen from its k press");
  }
  // The reopen's own claim starts at its press: a renewal under it (a Markdown body's renewal
  // decision, or the holders' rescan, `holder-renewal`) counts, whether or not the watch has armed;
  // one under an earlier open's claim does not, and no paint from before the press is accepted.
  const diagnostics = record.diagnostics ?? [];
  const renewal = diagnostics.find(
    (diagnostic) =>
      ((diagnostic.event === "decision" && diagnostic.renewed === true) ||
        diagnostic.event === "holder-renewal") &&
      diagnostic.at > press.at
  );
  if (renewal === undefined) problems.push("renewed nothing under the reopen's own claim");
  const prefix = record.prefix;
  if (
    diagnostics.some(
      (diagnostic) =>
        diagnostic.event === "accepted" &&
        diagnostic.identifier?.startsWith(prefix) === true &&
        typeof diagnostic.renderTime === "number" &&
        diagnostic.renderTime <= press.at
    )
  ) {
    problems.push("accepted a paint from before the reopen's press");
  }
  if (record.outcome !== "native" || record.mark?.context.over_bound_ms !== undefined) {
    problems.push("did not end native inside the reopen's bound");
  }
  if (
    renewal === undefined ||
    !(record.entries ?? []).some(
      (entry) =>
        entry.identifier.startsWith(prefix) &&
        entry.connected === true &&
        entry.renderTime > renewal.at &&
        Math.abs(entry.renderTime - (press.at + duration)) < 0.05
    )
  ) {
    problems.push("did not end at the fresh paint of the reopen's own renewal");
  }
  return problems;
}

/** The holder rows' controls: a clean record passes, and each changed fact is refused. */
function holderCases(): { name: string; record: Record; refused: boolean; sequence: string }[] {
  const picture = {
    refreshed: true,
    removed: 0,
    same: true,
    tagWrites: 0,
    taggedAtEnd: false,
    taggedAtStart: false,
  };
  const pictureRecord = (changed: Partial<typeof picture>): Record => ({
    iteration: 1,
    outcome: "native",
    picture: { ...picture, ...changed },
  });
  const nodes: NodesKept = { article: true, block: true, bodiesKept: true, card: true, rowsKept: true };
  const prefix = "inbox-open:ask-a:";
  const decision = (
    changed: {
      a?: Partial<NodesKept>;
      acceptedStale?: boolean;
      b?: Partial<NodesKept>;
      renderTime?: number;
      renewedUnderEarlierClaim?: boolean;
      started?: number;
    } = {}
  ): Record => {
    const armed: Diagnostic = {
      at: 100,
      committedAt: 100,
      event: "watch-armed",
      selectionId: "ask-a",
      started: changed.started ?? 90,
    };
    // This open's press is at 90; a renewal at 85 runs under the earlier open's claim.
    const renewal: Diagnostic = {
      at: changed.renewedUnderEarlierClaim ? 85 : 95,
      event: "holder-renewal",
    };
    const stale: Diagnostic[] = changed.acceptedStale
      ? [{ at: 101, event: "accepted", identifier: `${prefix}q`, renderTime: 80 }]
      : [];
    return {
      a: "ask-a",
      diagnostics: [renewal, armed, ...stale],
      entries: [
        { connected: true, identifier: `${prefix}q`, renderTime: changed.renderTime ?? 130, stagedParagraph: false },
      ],
      inputs: [{ at: 90, key: "k" }],
      iteration: 1,
      kept: { a: { ...nodes, ...changed.a }, b: { ...nodes, ...changed.b } },
      mark: { context: { duration_ms: 40 } },
      outcome: "native",
      prefix,
    };
  };
  const pictureRow = "picture-refresh-no-open";
  const decisionRow = "decision-reopen-still-mounted";
  return [
    { name: "picture kept", record: pictureRecord({}), refused: false, sequence: pictureRow },
    { name: "picture tagged", record: pictureRecord({ taggedAtStart: true }), refused: true, sequence: pictureRow },
    { name: "picture replaced", record: pictureRecord({ same: false }), refused: true, sequence: pictureRow },
    { name: "decision renewed before its arming, under its own claim", record: decision(), refused: false, sequence: decisionRow },
    { name: "A body node changed", record: decision({ a: { bodiesKept: false } }), refused: true, sequence: decisionRow },
    { name: "A option row changed", record: decision({ a: { rowsKept: false } }), refused: true, sequence: decisionRow },
    { name: "B footer article changed", record: decision({ b: { article: false } }), refused: true, sequence: decisionRow },
    { name: "entry before the renewal", record: decision({ renderTime: 93 }), refused: true, sequence: decisionRow },
    { name: "press start moved", record: decision({ started: 80 }), refused: true, sequence: decisionRow },
    {
      name: "renewal only under an earlier open's claim",
      record: decision({ renewedUnderEarlierClaim: true }),
      refused: true,
      sequence: decisionRow,
    },
    {
      name: "a paint from before the press accepted",
      record: decision({ acceptedStale: true }),
      refused: true,
      sequence: decisionRow,
    },
  ];
}

/** A run's summary line and the first reason it fails in `mode`, if any. A void iteration keeps its
 *  record and is listed, but counts neither way, in a row and in a control alike: a control can
 *  neither pass nor fail through one. */
function verdict(run: Run, mode: Mode): { failure: string | undefined; summary: object } {
  const expected = mode === "native" ? "native" : "estimate";
  const counts = { native: 0, estimate: 0, noMark: 0, overBound: 0 };
  const voids: number[] = [];
  let instrumentFailures = 0;
  const refusals: string[] = [];
  for (const record of run.records) {
    const key = record.outcome as keyof typeof counts;
    if (!(key in counts)) throw new Error(`unknown outcome ${key} in ${run.sequence}`);
    const failures = record.instrumentFailures ?? [];
    instrumentFailures += failures.filter(({ event }) => event !== OUTLASTED_HOLD).length;
    if (heldPastBudget(record)) {
      voids.push(record.iteration);
      continue;
    }
    if (failures.some(({ event }) => event === OUTLASTED_HOLD)) {
      refusals.push(
        `iteration ${record.iteration} claimed a void, but its hold did not start within ${HOLD_START_LIMIT_MS} ms of its press and end more than ${HOLD_BUDGET_MS} ms after it`
      );
    }
    counts[key]++;
    const found =
      mode === "native"
        ? [...causeProblems(run.sequence, record), ...holderProblems(run.sequence, record)]
        : controlProblems(record, mode);
    for (const problem of found) refusals.push(`iteration ${record.iteration} ${problem}`);
  }
  const counted = run.records.length - voids.length;
  const problems = run.summary?.problems ?? [];
  const failure =
    instrumentFailures > 0
      ? `${run.sequence}: an instrument failure is never evidence`
      : voids.length > MAX_VOIDS
        ? `${run.sequence}: ${voids.length} void iterations, more than ${MAX_VOIDS}`
        : counted !== run.iterations || counts[expected] !== run.iterations
          ? `${run.sequence}: each of ${run.iterations} counted iterations must end ${expected}, and ${counts[expected]} of ${counted} counted did, beside ${voids.length} void`
          : refusals.length > 0
            ? `${run.sequence}: ${JSON.stringify(refusals)}`
            : // A removal control makes the positive assertion fail by design; its outcome is checked here.
              mode === "native" && problems.length > 0
              ? JSON.stringify(problems)
              : undefined;
  return {
    failure,
    summary: {
      counts,
      instrumentFailures,
      refusals,
      voids,
      iterations: run.iterations,
      mode,
      sequence: run.sequence,
    },
  };
}

/** The void rule's controls: an iteration held past the budget counts neither way, in a row or a
 *  control; a void claimed within the budget, or on a hold that started late, is refused; a late
 *  hold voids nothing; more than MAX_VOIDS voids, or a void that leaves the run short of counted
 *  iterations, fail it. */
function voidCases(): { fails: boolean; mode: Mode; name: string; run: Run }[] {
  const prefix = "inbox-open:thread:";
  const words = "Runbook note 1 opens with one sentence.";
  // The press is at 100; `releasedAfter` and `heldAfter` are the hold's release and start, in ms
  // after it.
  const staged = (
    iteration: number,
    outcome: string,
    releasedAfter: number,
    claimed = false,
    heldAfter = 21
  ): Record => ({
    diagnostics: [
      { at: 105, committedAt: 105, event: "watch-armed" },
      {
        at: 110 + releasedAfter,
        event: "untagged",
        removed: [{ identifier: `${prefix}body:paint:1:text:0`, words }],
      },
    ],
    edge: { completedAt: 120, paragraphKept: true, stagedWords: words },
    entries: [],
    hold: { committedAt: 105, heldAt: 100 + heldAfter, releasedAt: 100 + releasedAfter },
    inputs: [{ at: 100, key: "j" }],
    instrumentFailures: claimed ? [{ event: OUTLASTED_HOLD }] : [],
    iteration,
    outcome,
    prefix,
  });
  const row = (iterations: number, records: Record[]): Run => ({
    iterations,
    records,
    sequence: "staged-focused-caret",
  });
  return [
    {
      name: "three counted iterations beside a void",
      mode: "native",
      run: row(3, [
        staged(1, "native", 60),
        staged(2, "estimate", 950, true),
        staged(3, "native", 60),
        staged(4, "native", 60),
      ]),
      fails: false,
    },
    {
      name: "a void claimed within the budget",
      mode: "native",
      run: row(3, [
        staged(1, "native", 60),
        staged(2, "native", 700, true),
        staged(3, "native", 60),
      ]),
      fails: true,
    },
    {
      name: "a void claimed on a hold that started more than 200 ms after the press",
      mode: "native",
      run: row(3, [
        staged(1, "native", 60),
        staged(2, "native", 950, true, 250),
        staged(3, "native", 60),
      ]),
      fails: true,
    },
    {
      name: "an estimate whose hold started late and outlasted the budget",
      mode: "native",
      run: row(3, [
        staged(1, "native", 60),
        staged(2, "estimate", 950, false, 250),
        staged(3, "native", 60),
      ]),
      fails: true,
    },
    {
      name: "a void that leaves the row a counted iteration short",
      mode: "native",
      run: row(3, [staged(1, "native", 60), staged(2, "native", 1066), staged(3, "native", 60)]),
      fails: true,
    },
    {
      name: "more than two voids",
      mode: "native",
      run: row(3, [
        staged(1, "native", 950, true),
        staged(2, "native", 950, true),
        staged(3, "native", 950, true),
        staged(4, "native", 60),
        staged(5, "native", 60),
        staged(6, "native", 60),
      ]),
      fails: true,
    },
    {
      name: "a control passing only through a void",
      mode: "layout-removal",
      run: row(1, [staged(1, "estimate", 950, true)]),
      fails: true,
    },
    {
      name: "a control failing only through a void",
      mode: "layout-removal",
      run: row(1, [staged(1, "native", 950, true), staged(2, "estimate", 60)]),
      fails: false,
    },
  ];
}

let files = 0;
const seen = new Set<string>();
function check(directory: string, mode: Mode): void {
  for (const child of readdirSync(directory, { withFileTypes: true })) {
    if (child.name === "attachments") continue;
    const path = join(directory, child.name);
    if (child.isDirectory()) check(path, mode);
    else if (child.name.endsWith(".json") && child.name !== ".last-run.json") {
      const run = JSON.parse(readFileSync(path, "utf8"));
      if (!Array.isArray(run.records) || typeof run.iterations !== "number") continue;
      files++;
      seen.add(run.sequence);
      const { failure, summary } = verdict(run, mode);
      console.log(JSON.stringify({ ...summary, path }));
      if (failure !== undefined) throw new Error(failure);
    }
  }
}
if (selfTest) {
  runSelfTest();
} else {
  check(directory, mode);
  const missing = required.filter((sequence) => !seen.has(sequence));
  if (files === 0 || missing.length > 0) {
    throw new Error(`the run wrote no forced fixture record for ${JSON.stringify(missing)}`);
  }
  console.log(`checked ${files} forced fixture records: ${mode}`);
}
