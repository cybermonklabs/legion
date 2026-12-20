/**
 * The stage rules of the single-build Inbox thread comparison. The expected result is the base's
 * completed result: a base recording captures each open once, after its placement settles. A
 * candidate recording captures each open twice, at its completed-result mark (the stage that ends
 * the press) and after its placement settles, and both are held to that one base result. At the
 * mark, only a named document-context item may be absent; after placement, nothing may differ but
 * the corrections the comparison applies to the base for every stage.
 *
 * The rules read of a record only what `StageRecord` names and compare the rest of it whole:
 * `inbox-thread-parity-compare.ts` runs them, so they take no record type from it.
 */

export type ParityStage = "mark" | "placed";

/** The state a candidate never reached: its completed-result mark, or a settled placement. */
export interface CandidateFailure {
  kind: "no-mark" | "no-placement";
  detail: string;
}

/** What a recording adds to a record it captures in stages. */
export interface StageFields {
  /** Where the surface was captured. A record with no stage holds evidence captured once, the
   *  same way in both builds. */
  stage?: ParityStage;
  /** The surface is an Inbox open press's result, which a candidate also captures at its mark. */
  press?: true;
  failure?: CandidateFailure;
}

interface StageRecord extends StageFields {
  key: string;
  surface?: { actions: readonly { name: string }[] };
}

interface StagedRecording {
  records: StageRecord[];
}

/** A control both builds draw only while the open's document is shown, so it may be absent at the
 *  completed-result mark of a candidate that ends the press before the document places. */
interface DocumentContextItem {
  /** The parity kinds whose records may lack the item at the mark. */
  readonly kinds: readonly string[];
  /** The control's name in a surface's actions. */
  readonly action: string;
  readonly sources: { readonly base: string; readonly candidate: string };
  readonly effect: string;
}

const DOCUMENT_CONTEXT_AT_MARK: readonly DocumentContextItem[] = [
  {
    kinds: ["decision", "decision-reply"],
    action: "Skip to the answer",
    sources: {
      base: "packages/dispatch/web/src/features/inbox/ReadingPane.tsx at c2d5629723e750109bab17842fb8af5263079aa8: onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}",
      candidate:
        "packages/dispatch/web/src/features/inbox/ReadingPane.tsx at ce0c57e0723078811d0b3fb1d9a6105733d411c8: onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}",
    },
    effect:
      "scrolls the document column to the answer block: skipToBlock (features/inbox/PaneDocument.tsx) calls scrollBlockToTop (features/doc/scroll-block.ts)",
  },
];

/** A record's identity in a recording: an open's capture at its mark shares the key of its
 *  capture after placement. */
export function stageKey(record: Pick<StageRecord, "key" | "stage">): string {
  return record.stage === "mark" ? `${record.key}@mark` : record.key;
}

export function differences(base: unknown, candidate: unknown, path: string, out: string[]): void {
  if (Object.is(base, candidate)) return;
  if (
    base === null ||
    candidate === null ||
    typeof base !== "object" ||
    typeof candidate !== "object"
  ) {
    out.push(`${path}: ${JSON.stringify(base)} -> ${JSON.stringify(candidate)}`);
    return;
  }
  if (Array.isArray(base) !== Array.isArray(candidate)) {
    out.push(`${path}: different value kinds`);
    return;
  }
  const left = base as Record<string, unknown>;
  const right = candidate as Record<string, unknown>;
  const keys = new Set([...Object.keys(left), ...Object.keys(right)]);
  if (Array.isArray(base) && Array.isArray(candidate) && base.length !== candidate.length)
    out.push(`${path}.length: ${base.length} -> ${candidate.length}`);
  for (const key of keys) differences(left[key], right[key], `${path}.${key}`, out);
}

/** A base recording made as a candidate holds the base's intermediate stages, which are never
 *  the expected result. */
export function assertBaseStages(snapshot: StagedRecording): void {
  for (const record of snapshot.records) {
    if (record.stage === "mark" || record.failure !== undefined)
      throw new Error(`${stageKey(record)}: a base recording holds only completed results`);
  }
}

function expectedAtMark(
  completed: StageRecord["surface"],
  kind: string,
  mark: StageRecord["surface"]
) {
  if (completed === undefined || mark === undefined) return completed;
  const absent = DOCUMENT_CONTEXT_AT_MARK.filter(
    (item) =>
      item.kinds.includes(kind) && !mark.actions.some((action) => action.name === item.action)
  ).map((item) => item.action);
  return {
    ...completed,
    actions: completed.actions.filter((action) => !absent.includes(action.name)),
  };
}

/**
 * Holds each staged candidate record to the base record of its key, `expected` being the base
 * with the comparison's corrections applied. A candidate's failure entry is reported as a
 * candidate failure, and a staged record with neither a capture nor a failure as a missing one.
 * The records it returns are those captured once, for the ordinary comparison.
 */
export function compareStages<S extends StagedRecording>(
  expected: S,
  candidate: S,
  mode: "base" | "candidate" | "selected-agent-current"
): { failures: string[]; expected: S; candidate: S } {
  assertBaseStages(expected);
  if (mode === "base") {
    assertBaseStages(candidate);
    return { failures: [], expected, candidate };
  }
  const failures: string[] = [];
  const failed = new Set<string>();
  const captured = new Map<string, StageRecord>();
  for (const record of candidate.records) {
    const key = stageKey(record);
    if (record.failure !== undefined) {
      failures.push(`candidate failure: ${key}: ${record.failure.kind}: ${record.failure.detail}`);
      failed.add(key);
    } else if (record.stage !== undefined) {
      captured.set(key, record);
    }
  }
  for (const record of expected.records) {
    if (record.stage === undefined) continue;
    const marked = `${record.key}@mark`;
    for (const key of record.press === true ? [record.key, marked] : [record.key]) {
      const actual = captured.get(key);
      captured.delete(key);
      if (failed.has(key)) continue;
      if (actual === undefined) {
        failures.push(`missing record ${key}`);
      } else if (key === marked) {
        const kind = record.key.slice(0, record.key.indexOf("/"));
        const surface = expectedAtMark(record.surface, kind, actual.surface);
        differences({ key: record.key, stage: "mark", surface }, actual, key, failures);
      } else {
        differences(record, actual, key, failures);
      }
    }
  }
  for (const key of captured.keys()) failures.push(`unexpected record ${key}`);
  const once = (snapshot: S): S => ({
    ...snapshot,
    records: snapshot.records.filter(
      (record) => record.stage === undefined && !failed.has(stageKey(record))
    ),
  });
  return { failures, expected: once(expected), candidate: once(candidate) };
}

/** Control data derived from a base recording: each open's completed result also stands as its
 *  mark, so a control differs from the base only where the control names. */
export function withMarkStages<S extends StagedRecording>(snapshot: S): S {
  return {
    ...snapshot,
    records: snapshot.records.flatMap((record): StageRecord[] =>
      record.press === true && record.surface !== undefined
        ? [record, { key: record.key, stage: "mark", surface: structuredClone(record.surface) }]
        : [record]
    ),
  };
}
