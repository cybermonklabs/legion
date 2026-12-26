import type { ArtifactDeleteMode } from "../../api/client";
import { artifactDeleteSegment } from "../../api/paths";
import { type Shape, shape } from "../writes/tab-storage";
import type { KeptWrite } from "../writes/write-storage";

export const DOCUMENT_DELETE = "document-delete";
const noRouteAttempts = 4;

const text: Shape<string> = (value): value is string =>
  typeof value === "string" && value.trim() !== "";
const count: Shape<number> = (value): value is number =>
  typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
const approval = shape.record({ deleteCount: count, recoverable: shape.boolean });
const legacyPermanentApproval = shape.record({
  deleteCount: shape.oneOf(null),
  recoverable: shape.oneOf(false),
});
const owner = shape.record({ kind: shape.oneOf("issue", "project"), key: text });
export type DocumentDeleteOwner = { readonly kind: "issue" | "project"; readonly key: string };

const outcome = shape.either(
  shape.record({
    kind: shape.oneOf("route", "unknown", "confirm", "check"),
    message: shape.string,
  }),
  shape.record({ kind: shape.oneOf("changed"), message: text, observed: approval }),
  shape.record({
    kind: shape.oneOf("api"),
    message: text,
    status: count,
    code: shape.nullable(text),
  })
);

export type DeleteOutcome = typeof outcome extends Shape<infer T> ? T : never;

const recordShape = shape.record({
  version: shape.oneOf(2),
  kind: shape.oneOf(DOCUMENT_DELETE),
  key: text,
  login: text,
  id: text,
  owner: shape.optional(owner),
  label: text,
  pressedAt: count,
  approval: shape.nullable(shape.either(approval, legacyPermanentApproval)),
  revision: count,
  turn: count,
  phase: shape.oneOf("N", "P", "S", "C", "R", "U", "A", "X"),
  wireRevision: count,
  attempts: count,
  priorPossible: shape.boolean,
  revoked: shape.optional(shape.oneOf("cancel", "stop")),
  outcome: shape.optional(outcome),
  replaces: shape.optional(shape.record({ key: text, revision: count })),
});

export type DurableDeleteRecord = typeof recordShape extends Shape<infer T> ? T : never;

export function isDurableDelete(value: unknown): value is DurableDeleteRecord {
  if (!recordShape(value)) return false;
  const { phase, attempts, approval, priorPossible, revoked, revision, turn, wireRevision } = value;
  return (
    revision > 0 &&
    turn > 0 &&
    turn <= revision &&
    wireRevision <= revision &&
    attempts <= noRouteAttempts &&
    attempts <= wireRevision &&
    (phase !== "N" || (!priorPossible && revoked === undefined && approval !== null)) &&
    (phase !== "P" || (priorPossible && revoked === undefined && approval !== null)) &&
    (phase !== "S" || (attempts > 0 && approval !== null && revoked !== "stop")) &&
    (phase !== "A" || revoked === "cancel") &&
    (phase !== "X" || revoked === "stop")
  );
}

function legacyId(saved: KeptWrite, segment: string | undefined): string | undefined {
  if (segment !== undefined) {
    try {
      return decodeURIComponent(segment);
    } catch {
      return undefined;
    }
  }
  if (saved.kind !== DOCUMENT_DELETE || saved.request !== null) return undefined;
  return shape.record({ id: text })(saved.detail) ? saved.detail.id : undefined;
}

export function migrateDocumentDelete(saved: KeptWrite): DurableDeleteRecord | null | undefined {
  const segment = saved.request === null ? undefined : artifactDeleteSegment(saved.request);
  if (saved.kind !== DOCUMENT_DELETE && segment === undefined) return undefined;
  const id = legacyId(saved, segment);
  if (id === undefined) return null;
  const detail =
    saved.kind === DOCUMENT_DELETE &&
    shape.record({
      id: text,
      owner: shape.optional(owner),
      recoverable: shape.optional(shape.boolean),
    })(saved.detail) &&
    saved.detail.id === id
      ? saved.detail
      : undefined;
  const stopped =
    (saved.state.status === "late" && saved.state.stopping) ||
    (saved.state.status === "refused" && saved.state.refusal.kind === "stopped");
  // The permanent-only flow saved a raw Delete. A count in old detail may come from a check.
  const permanent = saved.kind === "write" || detail?.recoverable === false;
  const earlier = saved.sent;
  const refused = saved.state.status === "refused" ? saved.state.refusal : undefined;
  const message =
    earlier && refused?.kind === "api" && refused.status !== 404
      ? refused.message
      : permanent && !earlier && !stopped
        ? "Delete was not sent."
        : "";
  return {
    version: 2,
    kind: DOCUMENT_DELETE,
    key: saved.key,
    login: saved.login,
    id,
    owner: detail?.owner,
    label: saved.label,
    pressedAt: saved.pressedAt,
    approval: permanent ? { recoverable: false, deleteCount: null } : null,
    revision: 1,
    turn: 1,
    wireRevision: 0,
    attempts: 0,
    phase: stopped && earlier ? "X" : earlier ? "U" : "R",
    priorPossible: earlier,
    revoked: stopped && earlier ? "stop" : undefined,
    outcome: {
      kind:
        permanent && !stopped && refused?.kind !== "confirmation-required"
          ? earlier
            ? "unknown"
            : "check"
          : "confirm",
      message,
    },
    replaces: undefined,
  };
}

export const ROUTE = { kind: "route", message: "" } as const;

export function deleteCanRetry(record: DurableDeleteRecord): boolean {
  return (
    record.approval !== null &&
    (record.phase === "R" || record.phase === "U" || record.phase === "X") &&
    record.outcome?.kind !== "changed" &&
    record.outcome?.kind !== "confirm"
  );
}

export function deleteActive(record: DurableDeleteRecord): boolean {
  return record.phase === "N" || record.phase === "P" || record.phase === "S";
}

function stoppedWithReply(record: DurableDeleteRecord): boolean {
  return record.phase === "X" && record.attempts > 0 && record.outcome === undefined;
}

export function deleteHoldsUnload(record: DurableDeleteRecord): boolean {
  return deleteActive(record) || stoppedWithReply(record);
}

export function deleteIsPrunableCancel(record: DurableDeleteRecord): boolean {
  return record.phase === "A" && record.wireRevision === 0 && !record.priorPossible;
}

export function deleteAbortsReadOnRevoke(record: DurableDeleteRecord): boolean {
  return record.phase !== "S" || record.revoked !== "cancel";
}

function acceptsRestoredProof(record: DurableDeleteRecord): boolean {
  return record.phase === "U" && record.revoked === undefined;
}

function retainsDefiniteRefusal(record: DurableDeleteRecord): boolean {
  return (
    !record.priorPossible &&
    record.wireRevision > 0 &&
    (record.outcome?.kind === "api" || record.outcome?.kind === "route")
  );
}

export function deleteCanVerifyOnRestore(
  original: DurableDeleteRecord,
  restored: DurableDeleteRecord
): boolean {
  return (
    (original.phase !== "U" ||
      original.approval === null ||
      original.approval.deleteCount === null) &&
    acceptsRestoredProof(restored) &&
    deleteMayHaveSent(restored)
  );
}

export function projectDelete(
  record: DurableDeleteRecord,
  activity: {
    readonly enabled: boolean;
    readonly awaitingReply: boolean;
    readonly running: boolean;
    readonly held: boolean;
  }
) {
  const { phase, attempts } = record;
  const live = activity.enabled && deleteActive(record);
  const stopping = activity.awaitingReply && phase === "X";
  const status = stopping
    ? "late"
    : live || (phase === "S" && activity.awaitingReply)
      ? phase === "S" || (activity.running && !activity.held)
        ? "sending"
        : "queued"
      : "refused";
  return {
    status,
    stop: live && (phase === "P" || phase === "S"),
    discard: !stopping && (!live || (!activity.running && phase === "N" && attempts === 0)),
  } as const;
}

export function deleteWasSent(record: DurableDeleteRecord): boolean {
  return record.priorPossible || record.wireRevision > 0;
}

export function deleteMayHaveSent(record: DurableDeleteRecord): boolean {
  return record.priorPossible || record.phase === "S" || stoppedWithReply(record);
}

export type DeleteEvent =
  | { readonly type: "retry"; readonly pressedAt: number }
  | { readonly type: "wire" }
  | { readonly type: "route"; readonly wire: number }
  | {
      readonly type: "reply";
      readonly wire: number;
      readonly verdict: "confirmed" | "refused" | "unknown";
      readonly outcome?: DeleteOutcome;
    }
  | { readonly type: "check"; readonly confirmed?: boolean; readonly outcome?: DeleteOutcome }
  | { readonly type: "revoke"; readonly action: "cancel" | "stop"; readonly awaitingReply: boolean }
  | { readonly type: "restore" }
  | { readonly type: "proof"; readonly wire?: number };

export function transitionDelete(
  record: DurableDeleteRecord,
  event: DeleteEvent
): DurableDeleteRecord | undefined {
  const { phase, priorPossible, revoked } = record;
  const save = (fields: Partial<DurableDeleteRecord>): DurableDeleteRecord => ({
    ...record,
    ...fields,
    revision: record.revision + 1,
  });
  const preWire = phase === "N" || phase === "P";
  const next = priorPossible ? "P" : "N";
  const refusal = priorPossible ? "U" : "R";
  switch (event.type) {
    case "retry":
      if (!deleteCanRetry(record)) return undefined;
      return save({
        phase: deleteMayHaveSent(record) ? "P" : "N",
        priorPossible: deleteMayHaveSent(record),
        turn: record.turn + 1,
        attempts: 0,
        revoked: undefined,
        outcome: phase === "R" && retainsDefiniteRefusal(record) ? record.outcome : undefined,
        pressedAt: event.pressedAt,
      });
    case "wire":
      if (
        !preWire ||
        revoked !== undefined ||
        record.approval === null ||
        record.attempts >= noRouteAttempts
      )
        return undefined;
      return save({
        phase: "S",
        attempts: record.attempts + 1,
        wireRevision: record.wireRevision + 1,
        outcome: undefined,
      });
    case "route":
      if ((phase !== "S" && phase !== "X") || event.wire !== record.wireRevision) return undefined;
      return save({
        phase: revoked !== undefined || record.attempts >= noRouteAttempts ? refusal : next,
        outcome: ROUTE,
      });
    case "reply":
      if ((phase !== "S" && phase !== "X") || event.wire !== record.wireRevision) return undefined;
      if (event.verdict === "confirmed")
        return save({ phase: "C", priorPossible: false, outcome: undefined });
      return save({
        phase: event.verdict === "unknown" ? "U" : refusal,
        priorPossible: priorPossible || event.verdict === "unknown",
        outcome: event.outcome,
      });
    case "check": {
      if (!preWire || revoked !== undefined) return undefined;
      if (event.confirmed) return save({ phase: "C", priorPossible: false, outcome: undefined });
      const routeRefusal =
        record.attempts > 0 && record.outcome?.kind === "route" ? record.outcome : undefined;
      return save({ phase: refusal, outcome: event.outcome ?? routeRefusal });
    }
    case "revoke": {
      if (
        !deleteActive(record) ||
        revoked === "stop" ||
        (revoked === "cancel" && event.action === "cancel") ||
        (event.action === "stop" && phase === "N")
      )
        return undefined;
      if (phase === "S" && (event.action === "cancel" || event.awaitingReply)) {
        return save({ phase: event.action === "stop" ? "X" : "S", revoked: event.action });
      }
      if (record.outcome?.kind === "route" || (preWire && retainsDefiniteRefusal(record))) {
        return save({ phase: refusal, revoked: event.action });
      }
      const earlier = deleteMayHaveSent(record);
      return save({
        phase: event.action === "stop" ? "X" : "A",
        revoked: event.action,
        priorPossible: earlier,
        outcome: earlier ? { kind: "unknown", message: "" } : undefined,
      });
    }
    case "restore":
      if (preWire && (record.outcome?.kind === "route" || retainsDefiniteRefusal(record))) {
        return save({ phase: refusal });
      }
      if (preWire || phase === "S" || (phase === "X" && record.outcome === undefined)) {
        const earlier = deleteMayHaveSent(record);
        const resting = phase === "X" ? "X" : earlier ? "U" : "A";
        return save({
          phase: resting,
          revoked: resting === "A" ? "cancel" : revoked,
          priorPossible: earlier,
          outcome: earlier ? { kind: "unknown", message: "" } : undefined,
        });
      }
      return undefined;
    case "proof":
      if (!deleteMayHaveSent(record)) return undefined;
      if (
        event.wire === undefined
          ? !acceptsRestoredProof(record)
          : phase !== "S" || record.wireRevision !== event.wire
      )
        return undefined;
      return save({ phase: "C", priorPossible: false, outcome: undefined });
  }
}

export interface DeleteIntent {
  readonly id: string;
  readonly owner?: DocumentDeleteOwner;
  readonly approval: ArtifactDeleteMode;
  readonly label: string;
}

export function newDeleteRecord(
  intent: DeleteIntent,
  key: string,
  login: string,
  pressedAt: number,
  replaces: DurableDeleteRecord["replaces"]
): DurableDeleteRecord {
  return {
    ...intent,
    key,
    login,
    owner: intent.owner,
    pressedAt,
    version: 2,
    kind: DOCUMENT_DELETE,
    phase: "N",
    revision: 1,
    turn: 1,
    wireRevision: 0,
    attempts: 0,
    priorPossible: false,
    revoked: undefined,
    outcome: undefined,
    replaces,
  };
}
