/** Row assertions for this release and for the merge-base controls.
 *
 *  Every page runs this release. In a cross-build run (`DISPATCH_E2E_BINARY_B` on two processes)
 *  b serves the previous release's server: a row that puts a page's socket or the API there asserts
 *  its one-build result, but for the no-marker limit (`noMarkerLimited`), and a rollback row reads
 *  through b alone what this release stored, so no row asserts what a page of the previous release
 *  does.
 *  A page promoter of this release removes matching duplicate runs (R2).
 *
 *  mainResults keeps the losses the witness child recorded at main, separate from knownLoss's
 *  skip list; a case knownLoss lists asserts at the head, as at the merge base, exactly the
 *  losses, duplicates and extras measured in the merge base's records (`measuredAtMergeBase`); a
 *  case's `atMergeBase` keeps main's result measured for a case it did not record, or one that
 *  names more than the measurer reads.
 *  The marker-only producer's page-before-api row at the merge base asserts typed-word loss and
 *  records the rest.
 *  Merge-base mode asserts recorded and measured losses, doubled headers, deliberate deletes and
 *  the typed-word loss of the marker-only producer's page-before-api rows; every other row
 *  records and passes.
 *  The README gives the run commands and the full topology/expectation table. */

import { DOCUMENT_ANSWER_START_MESSAGE } from "@legion/contracts/dispatch-api-limits";

import { binaryB, harnessProcessCount } from "../harness-processes";
import {
  KEPT,
  type MeasuredResult,
  noMarkerLimitWhy,
  type OrderId,
  type StepEdit,
  type WitnessCase,
} from "./cases";
import type { AnswerTaking } from "./doc-wire";
import { type Judgement, netChange } from "./judge";
import { knownLoss } from "./known-losses";
import { measuredAtMergeBase } from "./merge-base-results";
import type { PlacementExpectation } from "./placement";
import type { RowExpectation } from "./row-expectation";
import { type Topology, type TopologyName, topologyOf, typistOf } from "./run-plan";

/** What `main` did in one case and order on one process count, as the witness child recorded it:
 *  the words it lost on every surface the record judged, or the header cells both promotions
 *  wrote, `AA1` and `AA2`, with no word lost. */
export interface MainResult {
  readonly lost: readonly string[];
  readonly doubled: boolean;
  /** The record document and the record's heading there. */
  readonly record: string;
}

const RECORDS = "dispatch://LINUX-3300/artifact/";

/** One recorded case: its documents on one process and on two, by order, and its result. */
interface Recorded {
  readonly id: string;
  readonly heading?: string;
  readonly lost: readonly string[];
  readonly doubled?: boolean;
  readonly documents: Readonly<Record<1 | 2, Readonly<Partial<Record<OrderId, string>>>>>;
}

const LISTS_ONE = "witness-list-kind-and-tab-one-process-md";
const LISTS_TWO = "witness-list-kind-and-tab-two-processes-1-md";
const LISTS_TWO_LATER = "witness-list-kind-and-tab-two-processes-2-md";
const TABLES_ONE = "witness-tables-one-process-md";
const TABLES_TWO = "witness-tables-two-processes-1-md";
const TABLES_TWO_LATER = "witness-tables-two-processes-2-md";
const REPAIR_ONE = "witness-repair-promotion-47db6179-one-process-md";
const REPAIR_TWO = "witness-repair-promotion-47db6179-two-processes-md";

/** Each case of these classes the witness child recorded, in each order it recorded: every order
 *  lost the word the page typed on every surface, and the two header deletes left `AA1` and `AA2`
 *  with no loss. */
const recorded: readonly Recorded[] = [
  // The fixture producer's two replaces never read KEPT in either order (`pageBeforeApi` holds
  // the page's carry until both are appended), so its `page-before-api` rows, like its
  // `api-while-held` ones, are loss rows at main: item 2 reads KTARGET and KEPT is lost. Its
  // deletion controls are K-markdown-replace-rewrite and K-markdown-replace-delete-item.
  {
    documents: {
      1: { "api-while-held": LISTS_ONE, "page-before-api": LISTS_ONE },
      2: { "api-while-held": LISTS_TWO, "page-before-api": LISTS_TWO },
    },
    id: "K-markdown-replace",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": LISTS_ONE, "b-first": LISTS_ONE },
      2: { "a-first": LISTS_TWO, "b-first": LISTS_TWO, "both-local": LISTS_TWO },
    },
    heading: " — programmatic (A: programmatic-set-node-markup)",
    id: "K-set-markup",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": LISTS_ONE, "b-first": LISTS_ONE },
      2: { "a-first": LISTS_TWO, "b-first": LISTS_TWO_LATER, "both-local": LISTS_TWO_LATER },
    },
    id: "K-shift-tab",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": LISTS_ONE, "b-first": LISTS_ONE },
      2: { "a-first": LISTS_TWO_LATER, "b-first": LISTS_TWO_LATER, "both-local": LISTS_TWO_LATER },
    },
    id: "K-tab",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "api-while-held": TABLES_ONE, "page-before-api": TABLES_ONE },
      2: { "api-while-held": TABLES_TWO, "page-before-api": TABLES_TWO },
    },
    id: "T-api-delete-row",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": TABLES_ONE, "b-first": TABLES_ONE },
      2: {
        "a-first": TABLES_TWO_LATER,
        "b-first": TABLES_TWO_LATER,
        "both-local": TABLES_TWO_LATER,
      },
    },
    id: "T-menu-delete-type",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": REPAIR_ONE, "b-first": REPAIR_ONE },
      2: { "a-first": REPAIR_TWO, "b-first": REPAIR_TWO, "both-local": REPAIR_TWO },
    },
    heading: " — programmatic (A: programmatic-header-row-delete)",
    id: "T-repair-promote-type",
    lost: [KEPT],
  },
  {
    documents: {
      1: { "a-first": TABLES_ONE, "b-first": TABLES_ONE },
      2: {
        "a-first": TABLES_TWO_LATER,
        "b-first": TABLES_TWO_LATER,
        "both-local": TABLES_TWO_LATER,
      },
    },
    doubled: true,
    id: "T-two-header-deletes",
    lost: [],
  },
];

/** What `main` did in each case, order and process count the witness child recorded, keyed
 *  `<case> <order> <processes>`. A case or order it did not record, such as every variant the
 *  structural edits' checks added and K-tab's `b-offline`, has no entry. */
export const mainResults: ReadonlyMap<string, MainResult> = new Map(
  recorded.flatMap((entry) =>
    ([1, 2] as const).flatMap((processes) =>
      Object.entries(entry.documents[processes]).map(([order, document]): [string, MainResult] => [
        `${entry.id} ${order} ${processes}`,
        {
          doubled: entry.doubled === true,
          lost: entry.lost,
          record:
            `${RECORDS}${document}, under the heading ` +
            `\`${entry.id} ${order}, ${processes} process(es)${entry.heading ?? ""}\``,
        },
      ])
    )
  )
);

/** The header both promotions wrote at `main`: the first header cell reads `AA1`, strong on every
 *  character, the second `AA2`, and the body row below them is kept. */
export const doubledHeader: PlacementExpectation = {
  cell: { column: 0, row: 0 },
  table: {
    headerRows: 1,
    rows: [
      ["AA1", "AA2"],
      ["B1", "B2"],
    ],
  },
  words: [{ marks: ["strong"], word: "AA1" }],
};

/** A row as `rowExpectation` reads it. */
export interface RowPlace {
  readonly case: WitnessCase;
  readonly order: OrderId;
  readonly topology: Topology;
  /** Whether the run serves a server and dashboard built at the merge base. */
  readonly mergeBase: boolean;
}

/** The deliberate deletes beside a page that types elsewhere in the document: a body row and a
 *  list item, each by a page and by the API (the ordinary edits' check). */
export const deliberateDeletes: Readonly<Record<string, true>> = {
  "T-menu-delete-last-row": true,
  "T-api-delete-last-row": true,
  "K-delete-last-item": true,
  "K-api-delete-last-item": true,
};

/** The edits that remove an element whole. */
const removals: Readonly<Partial<Record<StepEdit["kind"], true>>> = {
  "row-removed": true,
  "item-removed": true,
  "list-removed": true,
  "table-removed": true,
};

/** Whether `witnessCase` in `order` is a deletion control: its order deletes a word on purpose as
 *  a later write replaces the text that held it (`PlacementExpectation.deleted`), it is one of the
 *  deliberate deletes beside typing, or it is a single-writer control that only removes elements. */
export function isDeletionControl(witnessCase: WitnessCase, order: OrderId): boolean {
  if ((witnessCase.placement?.[order]?.deleted ?? []).length > 0) return true;
  if (deliberateDeletes[witnessCase.id]) return true;
  return (
    witnessCase.line === 6 &&
    witnessCase.steps.length > 0 &&
    witnessCase.steps.every((step) => removals[step.edit.kind])
  );
}

/** `placement` as a field of an expectation, where it names one. */
function placed(placement: PlacementExpectation | undefined): { placement?: PlacementExpectation } {
  return placement === undefined ? {} : { placement };
}

/** The orders in which page B reconnects and takes the other writer's step in the answer to its
 *  reconnect. */
const reconnectOrders: Readonly<Partial<Record<OrderId, true>>> = {
  "b-away": true,
  "b-offline": true,
};

/** The decisions every row of the no-marker limit rests on, which its reason cites. */
export const noMarkerLimitDecision =
  "v34's fifth R5 limit, decided in dispatch://LINUX-3417/comment/5109fcaa-8687-4eb9-ab6d-65ab1caed7df " +
  "and dispatch://LINUX-3417/comment/b1fbb10a-4fe5-4332-8020-e7c2fcb0041a; it counts only once a " +
  "person approves spec v34, since R5 of the approved v33 asks R3 of this row";

/** Whether `row` stands for the no-marker compatibility limit (`noMarkerLimitWhy`): B reconnects,
 *  in `b-offline` or `b-away`, with its socket on b in `typist-on-b`, which runs only where b serves
 *  the previous release. A merge-base row asserts `main`'s result by its own route. */
export function noMarkerLimited(row: Pick<RowPlace, "mergeBase" | "order" | "topology">): boolean {
  return (
    !row.mergeBase &&
    row.topology.name === "typist-on-b" &&
    row.topology.writers.B === "b" &&
    reconnectOrders[row.order] === true
  );
}

/** What the Stateless messages B's reconnect was sent (`AnswerTaking.stateless`) must be for a row
 *  of a reconnecting order to read as its class, which `rowExpectation` gives the no-marker limit
 *  by topology alone: no answer-start message where B's socket is on b, which serves the previous
 *  release, and the answer-start message where it is on a serving this release's head, whose
 *  server writes it. Any other Stateless message, such as a refusal, says nothing of the marker.
 *  Answers why a run breaks that, naming the marker, so a run whose builds do not fit its class
 *  fails so, not as a word lost or kept. */
export function answerStartFault(
  row: Pick<RowPlace, "mergeBase" | "topology">,
  stateless: readonly string[]
): string | undefined {
  const on = row.topology.writers.B;
  if (on === "a" && !row.mergeBase) {
    if (stateless.includes(DOCUMENT_ANSWER_START_MESSAGE)) return undefined;
    return `no marker: B's reconnect on a was sent no answer-start message (Stateless messages ${JSON.stringify(stateless)}), so a's server does not write it and B cannot read the answer as one arrival`;
  }
  if (!stateless.includes(DOCUMENT_ANSWER_START_MESSAGE)) return undefined;
  return `marker present: B's reconnect on ${on} was sent the answer-start message (Stateless messages ${JSON.stringify(stateless)}), where the row's class needs a server that writes none`;
}

/** Why B's taking of the answer to its reconnect does not fit its row's class, where it does not:
 *  its Stateless messages do not fit the marker the class needs (`answerStartFault`), or A's copy
 *  and the delete of what it replaces did not come as the row's order brings them. In `b-away`
 *  the room relays B nothing, so the answer brings the copy in one message and the delete in a
 *  later one. In `b-offline` the room can relay A's whole step to the held reconnect before it
 *  answers, in one message; with no answer-start message the page holds every message up to the
 *  SyncStep2 and reads each with no carry for an element it deletes, so the copy and the delete
 *  need only both reach B by then. */
export function answerTakingFault(
  row: Pick<RowPlace, "mergeBase" | "order" | "topology">,
  taking: Pick<AnswerTaking, "copyAt" | "deleteAt" | "stateless">
): string | undefined {
  const fault = answerStartFault(row, taking.stateless);
  if (fault !== undefined) return fault;
  const { copyAt, deleteAt } = taking;
  if (row.order === "b-offline") {
    if (copyAt >= 0 && deleteAt >= 0) return undefined;
    return (
      "B did not take both A's copy and the delete of what it replaces by the answer's " +
      `SyncStep2: the copy in message ${copyAt}, the delete in message ${deleteAt}`
    );
  }
  if (copyAt >= 0 && deleteAt > copyAt) return undefined;
  return (
    "B did not take A's copy in one message and the delete of what it replaces in a later " +
    `one: the copy in message ${copyAt}, the delete in message ${deleteAt}`
  );
}

/** What `row` asserts of its run (`RowClass`), and why. */
export function rowExpectation(row: RowPlace): RowExpectation {
  const { order, topology } = row;
  const witnessCase = row.case;
  if (witnessCase.expected === "not producible") {
    return { class: "not producible", why: "the live schema cannot produce the step" };
  }
  // The case's own measured result for main, else the one `measure-merge-base.ts` read from the
  // merge base's records of this case and order.
  const measured =
    witnessCase.atMergeBase?.[order] ?? measuredAtMergeBase.get(`${witnessCase.id} ${order}`);
  const assertsNothing = (why: string, sources: string) =>
    new Error(
      `${witnessCase.id} ${order}: ${why}, and ${sources} names main's result, so the row would ` +
        "assert nothing"
    );
  const limitWhy = noMarkerLimited(row)
    ? `${witnessCase.noMarkerLimit ?? noMarkerLimitWhy}; ${noMarkerLimitDecision}`
    : undefined;
  const keptWhy = witnessCase.keepsMainResult ?? limitWhy;
  // A limit row of a case that names no result of its own takes the one the merge base measured.
  const keptAtMain = limitWhy === undefined ? witnessCase.atMergeBase?.[order] : measured;
  if (keptWhy !== undefined && keptAtMain !== undefined) {
    return {
      class: "lost as at main",
      namedLosses: keptAtMain.lost,
      placement: keptAtMain.placement,
      why: keptWhy,
    };
  }
  if (limitWhy !== undefined) throw assertsNothing(limitWhy, "no measured result");
  const placement = witnessCase.placement?.[order];
  const main = mainResults.get(`${witnessCase.id} ${order} ${topology.processes}`);
  const asMeasured = (result: MeasuredResult) => ({
    namedLosses: result.lost,
    placement: result.placement,
    ...(result.duplicated === undefined ? {} : { duplicated: result.duplicated }),
    ...(result.refused ? { refused: true as const } : {}),
  });
  const known = knownLoss.get(witnessCase.id);
  if (known !== undefined) {
    const why =
      `as at main: knownLoss records this loss at main (${known}); this change does not fix it, ` +
      "so the head loses exactly this";
    if (measured === undefined) throw assertsNothing(why, "no measured result");
    // It names no placement, so its duplicates and extras say which words stand, none included.
    return {
      class: "lost as at main",
      why,
      ...asMeasured(measured),
      duplicated: measured.duplicated ?? [],
      extra: measured.extra ?? [],
    };
  }
  const promoters = witnessCase.steps
    .filter(({ edit }) => edit.kind === "row-removed" && edit.text === "H1")
    .map(({ writer }) => writer);
  const deletes = isDeletionControl(witnessCase, order);
  const structural = witnessCase.placement !== undefined && witnessCase.line !== 6;
  const typist = typistOf(witnessCase);
  // The typists whose typed words the limit asserts lost: the one typist unless it names others.
  const limit = (
    why: string,
    typists: readonly ("A" | "B")[] = typist === undefined ? [] : [typist]
  ): RowExpectation => {
    if (main !== undefined) {
      return {
        class: "lost as at main",
        lost: main.lost,
        why: `${why}; ${main.record}`,
        ...(measured === undefined ? {} : { placement: measured.placement }),
        ...(measured?.duplicated === undefined ? {} : { duplicated: measured.duplicated }),
        ...(measured?.refused ? { refused: true as const } : {}),
      };
    }
    if (measured !== undefined) {
      return {
        class: "lost to a limit",
        why: `${why}; main's result, measured at the merge base`,
        ...asMeasured(measured),
      };
    }
    const steps = [
      ...(witnessCase.before ?? []),
      ...witnessCase.steps,
      ...(witnessCase.after ?? []),
    ];
    const own = steps.filter(({ writer }) => writer !== "api" && typists.includes(writer));
    // An Undo of the typist's delete brings back the fixture's words, which are no text it typed,
    // and main keeps them in some orders.
    const restored = new Set(
      own.filter(({ edit }) => edit.kind === "item-restored").flatMap(({ adds }) => adds)
    );
    const lost = netChange(own).added.filter((word) => !restored.has(word));
    if (lost.length === 0) {
      throw assertsNothing(why, "neither a main record nor a measured result");
    }
    return {
      class: "typed-word loss asserted; rest recorded",
      lost,
      why: `${why}; no main record for this variant: typed-word loss asserted; rest recorded`,
    };
  };
  const retypedByApi = witnessCase.steps.some(
    ({ edit, writer }) =>
      writer === "api" &&
      (edit.kind === "document-replaced" || edit.kind === "list-retyped-in-turn")
  );
  if (row.mergeBase) {
    if (promoters.length >= 2) {
      const why = main?.record ?? "decision D6: the API's and a page's promotions both stay";
      return { class: "doubled header", placement: doubledHeader, why };
    }
    if (deletes) {
      const why = "a deletion control: the same delete as with the change";
      return { class: "deletion control", why, ...placed(placement) };
    }
    if (main !== undefined) {
      return {
        class: "lost as at main",
        lost: main.lost,
        why: main.record,
        ...(measured === undefined ? {} : { placement: measured.placement }),
        ...(measured?.duplicated === undefined ? {} : { duplicated: measured.duplicated }),
        ...(measured?.refused ? { refused: true as const } : {}),
      };
    }
    if (measured !== undefined) {
      return {
        class: "lost as at main",
        why: "main's result, measured at the merge base",
        ...asMeasured(measured),
      };
    }
    // The fixture producer's rows have main records, so this row is the marker-only producer's.
    if (structural && retypedByApi && order === "page-before-api") {
      return limit(
        "the API's first read precedes the page's KEPT, and the page's " +
          "incoming frames stay held through its second write, so no read sees KEPT carried"
      );
    }
    return {
      class: "recorded only",
      why: "the witness child recorded no loss of this case and order at main",
    };
  }
  if (promoters.length >= 2) {
    const why = "R2: a page of this release promotes, so one copy of each matching run stays";
    return { class: "one copy", why, ...placed(placement) };
  }
  if (deletes) {
    const why = "a deletion control: the delete it names";
    return { class: "deletion control", why, ...placed(placement) };
  }
  const atMain = witnessCase.asAtMain?.[order];
  const kept = witnessCase.keptFragments?.[order];
  return {
    class: "preserved",
    why: preservedWhy(witnessCase),
    ...placed(placement),
    ...(atMain === undefined ? {} : { namedLosses: atMain.lost }),
    ...(kept === undefined ? {} : { duplicated: kept }),
  };
}

/** Which line of the table a carried row stands on. */
function preservedWhy(witnessCase: WitnessCase): string {
  if (witnessCase.placement === undefined || witnessCase.line === 6) {
    return "no loss, less what the steps delete on purpose";
  }
  return "carried: every writer runs this release";
}

/** Why a judgement does not meet its row's class. Placement is read separately on each recorded
 *  tree; these checks also cover rooms, whose frames but not trees are kept in the record. */
export function resultFailures(want: RowExpectation, read: Judgement | null): string[] {
  if (read === null) return ["the record has no judgement"];
  if (want.class === "recorded only") return [];
  if (want.class === "not producible") {
    return read.verdict === "not producible" ? [] : ["the schema result was producible"];
  }
  if (read.verdict === "not producible") return ["no content judgement"];
  if (read.surfaces.length === 0) return ["no surface was judged"];
  const lost = read.lost.map(({ kind, surface, what }) => `${surface}: ${kind} ${what}`).sort();
  const deleted = want.placement?.deleted ?? [];
  const words = want.class === "lost as at main" ? (want.lost ?? []) : deleted;
  const wanted = read.surfaces
    .flatMap((surface) => [
      ...words.map((word) => `${surface}: word ${word}`),
      ...(want.namedLosses ?? []).map((loss) => `${surface}: ${loss}`),
    ])
    .sort();
  if (want.class === "typed-word loss asserted; rest recorded") {
    return read.surfaces.flatMap((surface) =>
      (want.lost ?? []).flatMap((word) =>
        lost.includes(`${surface}: word ${word}`) ? [] : [`${surface} kept typed word ${word}`]
      )
    );
  }
  const failures: string[] = [];
  if (JSON.stringify(lost) !== JSON.stringify(wanted)) {
    failures.push(`lost ${JSON.stringify(lost)}, wanted ${JSON.stringify(wanted)}`);
  }
  // `named`, each as the judge names a duplicate or an extra, on every surface and no other.
  const listFailures = (list: "duplicated" | "extra", named: readonly string[]): string[] => {
    const shown = read[list]
      .map(({ kind, surface, text, within }) => `${surface}: ${kind} ${text} within ${within}`)
      .sort();
    const wantedList = read.surfaces
      .flatMap((surface) => named.map((each) => `${surface}: ${each}`))
      .sort();
    return JSON.stringify(shown) === JSON.stringify(wantedList)
      ? []
      : [`${list} ${JSON.stringify(shown)}, wanted ${JSON.stringify(wantedList)}`];
  };
  // The doubled-header limit deliberately duplicates A; its exact placement is checked next. A
  // measured result names main's own duplicates, a kept fragment this release's, and every
  // surface must show exactly those.
  if (want.duplicated !== undefined) {
    failures.push(...listFailures("duplicated", want.duplicated));
  } else if (want.class !== "doubled header" && read.duplicated.length > 0) {
    failures.push(`duplicated: ${JSON.stringify(read.duplicated)}`);
  }
  // Named extras hold every surface to exactly those, a kept deleted word included; otherwise a
  // measured result's placement says which words stand, a deleted one that comes back included.
  if (want.extra !== undefined) {
    failures.push(...listFailures("extra", want.extra));
  } else if (want.class !== "lost as at main" && want.class !== "lost to a limit") {
    for (const extra of read.extra) {
      if (extra.kind === "deleted word") {
        failures.push(`${extra.surface} kept deliberately deleted word ${extra.text}`);
      }
    }
  }
  return failures;
}

/** Whether the run serves a server and dashboard built at the merge base, so its rows are classed
 *  by what `main` does (`DISPATCH_E2E_WITNESS_MERGE_BASE=1`). */
export const mergeBaseMode = process.env.DISPATCH_E2E_WITNESS_MERGE_BASE === "1";

/** Whether process b serves the previous release (`DISPATCH_E2E_BINARY_B` on two processes). */
export const crossBuildRun = harnessProcessCount === 2 && binaryB !== undefined;

/** Default titles stay unchanged. Variants are grep-able; merge-base titles also state the class
 *  whose assertion the row uses, as does its attached record. */
export function witnessTitle(
  witnessCase: WitnessCase,
  order: OrderId,
  processes: 1 | 2,
  variant: TopologyName | "rollback" = "default"
): string {
  const base = `witness ${witnessCase.id}${witnessCase.control === undefined ? ` ${order}` : ""}`;
  const suffix = variant === "default" ? "" : ` @${variant}`;
  if (!mergeBaseMode) return `${base}${suffix}`;
  const name = variant === "rollback" ? "all-on-a" : variant;
  const expected = rowExpectation({
    case: witnessCase,
    mergeBase: true,
    order,
    topology: topologyOf(witnessCase, processes, name),
  });
  return `${base}${suffix} [main: ${expected.class}]`;
}
