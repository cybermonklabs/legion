import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { resolve } from "node:path";
import { expect } from "@playwright/test";
import { COMPLETION_ANCHORS, COMPLETION_RETRY_GATES } from "./foundation-completion-data";

export type CompletionMode = "mounted" | "removed" | "transition";
export type CompletionBranch = "owned" | "lost";

export interface CompletionDeclaration {
  readonly mode: CompletionMode;
  readonly anchor: string;
  readonly transition?: TransitionTuple;
}

export interface BaseCitation {
  readonly path: string;
  readonly excerpt: string;
}

export type NativeCheckpoint = "idle" | "pending" | "failed" | "rollback" | "retry" | "done";

export interface TransitionTuple {
  readonly host: string;
  readonly disclosure: string;
  readonly operation: string;
}

export interface NativeStateAnchor {
  readonly checkpoint: NativeCheckpoint;
  readonly drawn: "extant" | "absent" | "removed";
  readonly native: string;
  readonly placement: "origin" | "destination" | "absent";
}

export interface TransitionAnchor {
  readonly tuple: TransitionTuple;
  readonly widths: readonly number[];
  readonly states: readonly NativeStateAnchor[];
  readonly contents: readonly { readonly id: string; readonly place: string; readonly scope: "card" | "surface"; readonly readable?: true; readonly changes: string }[];
  readonly citations: readonly BaseCitation[];
  readonly unresolved?: string;
  readonly focus?: CompletionAnchor["focus"];
}

export interface CompletionAnchor {
  readonly mode: CompletionMode | "unresolved";
  readonly revision: string;
  readonly unresolved?: string;
  readonly lifetime: readonly BaseCitation[];
  readonly focus?: {
    readonly owned: { readonly outcome: string; readonly citations: readonly BaseCitation[] };
    readonly lost: { readonly outcome: string; readonly citations: readonly BaseCitation[] };
  };
  readonly transitions?: readonly TransitionAnchor[];
}

interface ResolvedCitation extends BaseCitation {
  readonly revision: string;
  readonly blob: string;
  readonly sha256: string;
  readonly firstLine: number;
  readonly lastLine: number;
}

export interface CompletionRecord {
  readonly caller: string;
  readonly declared: CompletionDeclaration;
  readonly baseMode: CompletionMode;
  readonly provenance: {
    readonly testedHead: string;
    readonly approvedBase: string;
    readonly mergeBase: string;
  };
  readonly lifetime: readonly ResolvedCitation[];
  readonly focus?: {
    readonly owned: { readonly outcome: string; readonly citations: readonly ResolvedCitation[] };
    readonly lost: { readonly outcome: string; readonly citations: readonly ResolvedCitation[] };
  };
  readonly transition?: Omit<TransitionAnchor, "citations" | "focus"> & {
    readonly citations: readonly ResolvedCitation[];
    readonly focus?: CompletionRecord["focus"];
  };
}

const repo = resolve(import.meta.dirname, "../../..");
const git = (...args: string[]): string =>
  execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trimEnd();
let provenance: CompletionRecord["provenance"] | undefined;
const sources = new Map<
  string,
  { readonly bytes: string; readonly blob: string; readonly sha256: string }
>();
const publishedRecords = new WeakSet<CompletionRecord>();

export function completionProvenance(): CompletionRecord["provenance"] {
  if (provenance !== undefined) return provenance;
  const approved = process.env.DISPATCH_HEADER_APPROVED_BASE;
  if (!approved)
    throw new Error(
      "c-states base resolution: DISPATCH_HEADER_APPROVED_BASE must name the approved base branch revision"
    );
  const testedHead = git("rev-parse", "HEAD");
  const approvedBase = git("rev-parse", "--verify", `${approved}^{commit}`);
  const mergeBase = git("merge-base", testedHead, approvedBase);
  expect(mergeBase, "c-states base resolution: one actual merge base").toMatch(/^[0-9a-f]{40}$/u);
  provenance = Object.freeze({ testedHead, approvedBase, mergeBase });
  return provenance;
}

function resolveCitation(citation: BaseCitation, revision: string): ResolvedCitation {
  expect(
    citation.path,
    "c-states base resolution: repository-relative source/case reference"
  ).toMatch(/^packages\/.+\.(?:tsx?|json)$/u);
  expect(citation.path.split("/"), "c-states base resolution: no parent path").not.toContain("..");
  expect(
    citation.excerpt.trim().length,
    "c-states base resolution: decisive excerpt"
  ).toBeGreaterThan(0);
  const reference = `${revision}:${citation.path}`;
  let source = sources.get(reference);
  if (source === undefined) {
    try {
      const bytes = execFileSync("git", ["show", reference], { cwd: repo, encoding: "utf8" });
      source = {
        bytes,
        blob: git("rev-parse", reference),
        sha256: createHash("sha256").update(bytes).digest("hex"),
      };
      sources.set(reference, source);
    } catch (cause) {
      throw new Error(`c-states base resolution: ${reference} does not resolve`, { cause });
    }
  }
  const { bytes, blob, sha256 } = source;
  const at = bytes.indexOf(citation.excerpt);
  expect(
    at,
    `c-states base resolution: exact immutable excerpt in ${revision}:${citation.path}`
  ).toBeGreaterThanOrEqual(0);
  const firstLine = bytes.slice(0, at).split("\n").length;
  return {
    ...citation,
    revision,
    blob,
    sha256,
    firstLine,
    lastLine: firstLine + citation.excerpt.split("\n").length - 1,
  };
}

function resolveAnchor(caller: string, declaration: CompletionDeclaration): CompletionRecord {
  const anchor: CompletionAnchor | undefined = COMPLETION_ANCHORS[declaration.anchor];
  if (anchor === undefined)
    throw new Error(`c-states base resolution: missing completion anchor ${declaration.anchor}`);
  const actual = completionProvenance();
  expect(anchor.revision, `${caller}: anchor resolves at the actual merge base`).toBe(
    actual.mergeBase
  );
  expect(declaration.anchor, `${caller}: independently bound caller anchor`).toBe(caller);
  expect(anchor.lifetime.length, `${caller}: decisive lifetime source support`).toBeGreaterThan(0);
  const lifetime = anchor.lifetime.map((citation) => resolveCitation(citation, actual.mergeBase));
  if (anchor.mode === "removed" && anchor.focus === undefined) {
    throw new Error(`${caller}: unresolved owned/lost base focus support`);
  }
  const focus =
    anchor.focus === undefined
      ? undefined
      : {
          owned: {
            outcome: anchor.focus.owned.outcome,
            citations: anchor.focus.owned.citations.map((citation) =>
              resolveCitation(citation, actual.mergeBase)
            ),
          },
          lost: {
            outcome: anchor.focus.lost.outcome,
            citations: anchor.focus.lost.citations.map((citation) =>
              resolveCitation(citation, actual.mergeBase)
            ),
          },
        };
  if (anchor.mode === "unresolved") {
    throw new Error(
      `${caller}: independent source-support reading is unresolved: ${anchor.unresolved}\n${JSON.stringify(lifetime, null, 2)}`
    );
  }
  expect(declaration.mode, `${caller}: declared/base mode comparison`).toBe(anchor.mode);
  let transition: CompletionRecord["transition"];
  if (anchor.mode === "transition") {
    if (declaration.transition === undefined)
      throw new Error(`${caller}: state/anchor support requires an explicit host/disclosure/operation tuple`);
    const tuple = declaration.transition;
    const matches = (anchor.transitions ?? []).filter((candidate) =>
      candidate.tuple.host === tuple.host &&
      candidate.tuple.disclosure === tuple.disclosure &&
      candidate.tuple.operation === tuple.operation
    );
    expect(matches.length, `${caller}: exactly one applicable actual-base transition tuple`).toBe(1);
    const selected = matches[0];
    if (selected === undefined) throw new Error(`${caller}: unsupported transition tuple`);
    expect(selected.states.map((state) => state.checkpoint), `${caller}: complete native state declaration`).toEqual(
      ["idle", "pending", "failed", "rollback", "retry", "done"]
    );
    expect(selected.citations.length, `${caller}: decisive state/host source support`).toBeGreaterThan(0);
    const { focus: transitionFocus, citations: transitionCitations, ...definition } = selected;
    transition = {
      ...definition,
      citations: transitionCitations.map((citation) => resolveCitation(citation, actual.mergeBase)),
      ...(transitionFocus === undefined ? {} : {
        focus: {
          owned: { ...transitionFocus.owned, citations: transitionFocus.owned.citations.map((citation) => resolveCitation(citation, actual.mergeBase)) },
          lost: { ...transitionFocus.lost, citations: transitionFocus.lost.citations.map((citation) => resolveCitation(citation, actual.mergeBase)) },
        },
      }),
    };
    if (selected.unresolved !== undefined)
      throw new Error(`${caller}: independent source-support reading is unresolved for ${JSON.stringify(selected.tuple)}: ${selected.unresolved}`);
    if (selected.states.some((state) => state.drawn === "removed") && selected.focus === undefined)
      throw new Error(`${caller}: unresolved owned/lost native-removal outcome for ${JSON.stringify(selected.tuple)}`);
  } else {
    expect(declaration.transition, `${caller}: retained/removed anchors authorize no native-transition exception`).toBeUndefined();
  }
  for (const branch of focus === undefined ? [] : [focus.owned, focus.lost]) {
    expect(branch.outcome.trim().length, `${caller}: anchored focus outcome`).toBeGreaterThan(0);
    expect(branch.citations.length, `${caller}: decisive focus source support`).toBeGreaterThan(0);
  }
  return {
    caller,
    declared: { ...declaration },
    baseMode: anchor.mode,
    provenance: actual,
    lifetime,
    ...(focus === undefined ? {} : { focus }),
    ...(transition === undefined ? {} : { transition }),
  };
}

export function validateCompletionRecord(record: CompletionRecord): void {
  const resolved = resolveAnchor(record.caller, record.declared);
  // Resolve supplied references before comparing support, so missing and merely unrelated citations fail different boundaries.
  for (const citation of [
    ...record.lifetime,
    ...(record.focus?.owned.citations ?? []),
    ...(record.focus?.lost.citations ?? []),
    ...(record.transition?.citations ?? []),
    ...(record.transition?.focus?.owned.citations ?? []),
    ...(record.transition?.focus?.lost.citations ?? []),
  ]) {
    expect(
      citation.revision,
      `${record.caller}: base resolution uses the actual immutable merge-base revision`
    ).toBe(resolved.provenance.mergeBase);
    resolveCitation(citation, citation.revision);
  }
  expect(record.baseMode, `${record.caller}: declared/base mode comparison`).toBe(
    resolved.baseMode
  );
  expect(record.provenance, `${record.caller}: tested-head/approved-base provenance`).toEqual(
    resolved.provenance
  );
  expect(
    record.lifetime,
    `${record.caller}: independent source-support lifetime comparison; read the decisive immutable excerpts`
  ).toEqual(resolved.lifetime);
  expect(
    record.focus,
    `${record.caller}: independent source-support focus comparison; read the decisive immutable excerpts`
  ).toEqual(resolved.focus);
  expect(
    record.transition,
    `${record.caller}: independent source-support state/host/content comparison; read the decisive immutable excerpts`
  ).toEqual(resolved.transition);
}

export function completionRecord(
  caller: string,
  declaration: CompletionDeclaration
): CompletionRecord {
  const record = resolveAnchor(caller, declaration);
  validateCompletionRecord(record);
  publishedRecords.add(record);
  return freezeCompletionEvidence(record);
}

export function validateUnpublishedCompletionCopy(record: CompletionRecord): void {
  validateCompletionRecord(record);
}

export function assertPublishedCompletionRecord(record: CompletionRecord): void {
  validateCompletionRecord(record);
  if (!publishedRecords.has(record))
    throw new Error(
      "Unpublished completion-record copies cannot replace driver-issued browser evidence"
    );
}

export type RetryTransportEvidence =
  | { readonly mode: "pre-transmission" }
  | { readonly mode: "real-response"; readonly caller: string; readonly revision: string; readonly citations: readonly ResolvedCitation[] };

export function retryTransportRecord(caller: string, mode: RetryTransportEvidence["mode"]): RetryTransportEvidence {
  if (mode === "pre-transmission") return Object.freeze({ mode });
  const support = COMPLETION_RETRY_GATES[caller];
  if (support === undefined) throw new Error(`${caller}: no actual-base real-response retry-gate support`);
  const actual = completionProvenance();
  expect(support.revision, `${caller}: real-response gate uses the actual merge base`).toBe(actual.mergeBase);
  expect(support.citations.length, `${caller}: decisive real-response gate source/case support`).toBeGreaterThan(0);
  return freezeCompletionEvidence({
    mode, caller, revision: actual.mergeBase,
    citations: support.citations.map((citation) => resolveCitation(citation, actual.mergeBase)),
  });
}

export function freezeCompletionEvidence<T>(value: T): T {
  if (value !== null && typeof value === "object") {
    for (const child of Object.values(value)) freezeCompletionEvidence(child);
    Object.freeze(value);
  }
  return value;
}
