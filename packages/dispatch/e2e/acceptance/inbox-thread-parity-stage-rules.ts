export type ParityStage = "mark" | "placed";

export interface CandidateFailure {
  kind: "no-mark" | "no-placement";
  detail: string;
}

export interface StageFields {
  stage?: ParityStage;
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

interface DocumentContextItem {
  readonly kinds: readonly string[];
  readonly action: string;
  readonly sources: { readonly base: string; readonly candidate: string };
  readonly effect: string;
}

const DOCUMENT_CONTEXT_AT_MARK: readonly DocumentContextItem[] = [
  {
    kinds: ["decision", "decision-reply"],
    action: "Skip to the answer",
    sources: {
      base: "packages/dispatch/web/src/features/inbox/ReadingPane.tsx at the frozen base, build B's commit (DISPATCH_E2E_THREAD_BASE): onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}",
      candidate:
        "packages/dispatch/web/src/features/inbox/ReadingPane.tsx in this tree: onSkipToAnswer={document.showsDocument ? document.skipToBlock : undefined}",
    },
    effect:
      "scrolls the document column to the answer block: skipToBlock (features/inbox/PaneDocument.tsx) calls scrollBlockToTop (features/doc/scroll-block.ts)",
  },
];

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
