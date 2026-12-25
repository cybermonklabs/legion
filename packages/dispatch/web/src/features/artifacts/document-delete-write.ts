import {
  ApiError,
  type ArtifactDeleteMode,
  type ArtifactDeleteWireReceipt,
  api,
  apiErrorMessage,
  isArtifactDeleted,
  isDocumentRemoved,
  NetworkError,
  notOfferedYetError,
  type WriteBounds,
  WriteRetryCheckError,
} from "../../api/client";
import {
  SendInterruptedError,
  WriteConfirmationRequiredError,
  WriteUnconfirmedError,
} from "../writes/keyed-write";
import {
  type DeleteEvent,
  type DeleteOutcome,
  type DocumentDeleteOwner,
  type DurableDeleteRecord,
  deleteCanRetry,
  deleteMayHaveSent,
} from "./document-delete-kind";

export const DELETE_MODE_UNAVAILABLE = "Could not check whether the document can be deleted.";
export const DELETE_NOT_KEPT = "Could not keep the Delete in this tab.";

export class DocumentDeleteUnconfirmed extends WriteUnconfirmedError {
  constructor(message: string, cause?: unknown) {
    super(message);
    this.name = "DocumentDeleteUnconfirmed";
    if (cause !== undefined) this.cause = cause;
  }
}

export class DeleteModeRefused extends WriteConfirmationRequiredError {
  constructor(
    readonly problem: string,
    // This is the fresh comparison that refused the turn, not the approval it replaced.
    readonly observed: ArtifactDeleteMode
  ) {
    super(`${problem} Open the document and confirm Delete again.`);
    this.name = "DeleteModeRefused";
  }
}

function whereToCheck(owner: DocumentDeleteOwner | undefined): string {
  if (owner === undefined)
    return "Check the issue's Artifacts tab or the project's Documents list.";
  return owner.kind === "issue"
    ? `Check the Artifacts tab on ${owner.key}.`
    : `Check the Documents list for ${owner.key}.`;
}

export function deleteRefusal(record: DurableDeleteRecord, storageProblem?: string): Error {
  const { outcome } = record;
  const uncertain = deleteMayHaveSent(record) || record.phase === "U";
  const detail = outcome?.kind === "route" ? notOfferedYetError().message : outcome?.message;
  const guidance = uncertain
    ? `Could not confirm the document was deleted. The first request may have reached Dispatch. ${whereToCheck(record.owner)}`
    : "";
  const message = [storageProblem, detail, guidance].filter(Boolean).join(" ");
  if (storageProblem !== undefined) {
    return new WriteConfirmationRequiredError(message);
  }
  if (outcome?.kind === "changed") return new DeleteModeRefused(message, outcome.observed);
  if (record.approval === null || record.phase === "A" || outcome?.kind === "confirm") {
    const reason =
      record.phase === "A" && !uncertain ? "Delete was canceled before sending." : message;
    return new WriteConfirmationRequiredError(
      `${reason}${reason ? " " : ""}Open the document and confirm Delete again.`
    );
  }
  const cause =
    outcome?.kind === "api"
      ? new ApiError(outcome.status, {
          code: outcome.code ?? undefined,
          error: outcome.message,
        })
      : undefined;
  if (uncertain) return new DocumentDeleteUnconfirmed(message, cause);
  if (cause !== undefined) return cause;
  return new Error(
    message || (deleteCanRetry(record) ? DELETE_MODE_UNAVAILABLE : "Delete was not sent.")
  );
}

function apiOutcome(error: ApiError): DeleteOutcome {
  return {
    kind: "api",
    status: error.status,
    code: error.code?.trim() ? error.code : null,
    message: error.message.trim() ? error.message : "Dispatch refused the Delete.",
  };
}

function definiteDeleteRefusal(error: ApiError): boolean {
  const { status, code } = error;
  return (
    status === 401 ||
    status === 429 ||
    (status === 503 && code === "TRANSACTION_TIMEOUT") ||
    (status >= 400 &&
      status < 500 &&
      status !== 404 &&
      status !== 408 &&
      code !== undefined &&
      code !== "")
  );
}

interface Evidence {
  readonly mode?: ArtifactDeleteMode;
  readonly proved?: boolean;
  readonly error?: unknown;
  readonly refusal?: string;
}

async function readEvidence(
  record: DurableDeleteRecord,
  signal: AbortSignal,
  mayProve: boolean
): Promise<Evidence> {
  const { id, owner, approval } = record;
  signal.throwIfAborted();
  try {
    const mode = await api.getArtifactDeleteMode(id, signal);
    signal.throwIfAborted();
    return mode === undefined
      ? {}
      : {
          mode,
          proved:
            mayProve &&
            approval !== null &&
            approval.deleteCount !== null &&
            mode.deleteCount > approval.deleteCount,
        };
  } catch (error) {
    signal.throwIfAborted();
    if (!mayProve) return { error };
    if (isArtifactDeleted(error)) return { proved: true };
    if (owner === undefined || !isDocumentRemoved(error)) return { error };
    // The text route also hides documents. Only the accessible, complete list proves absence.
    const options = { signal, cache: "no-store", trees: false } as const;
    let rows: unknown;
    try {
      rows =
        owner.kind === "issue"
          ? await api.get(
              "/api/v1/issues/{key}/artifacts",
              { key: owner.key },
              { include_deleted: true },
              options
            )
          : await api.get(
              "/api/v1/projects/{key}/artifacts",
              { key: owner.key },
              { include_deleted: true, unlinked: true },
              options
            );
    } catch (failure) {
      signal.throwIfAborted();
      const refusal = failure instanceof ApiError ? failure.body.error : undefined;
      return {
        error,
        ...(typeof refusal === "string" && refusal.trim() !== "" ? { refusal } : {}),
      };
    }
    signal.throwIfAborted();
    return {
      proved:
        Array.isArray(rows) &&
        rows.every(
          (row: unknown) =>
            typeof row === "object" &&
            row !== null &&
            "id" in row &&
            typeof row.id === "string" &&
            row.id.trim() !== "" &&
            row.id !== id
        ),
      error,
    };
  }
}

export async function verifySavedDelete(
  record: DurableDeleteRecord,
  signal: AbortSignal
): Promise<boolean> {
  const result = await readEvidence(record, signal, true);
  return result.proved === true;
}

export interface DeleteCheck {
  readonly record: DurableDeleteRecord;
  readonly signal: AbortSignal;
}

export interface DeleteTurn {
  ready(signal: AbortSignal | undefined): Promise<DeleteCheck>;
  checked(check: DeleteCheck): boolean;
  commit(check: DeleteCheck): {
    readonly wire: number;
    readonly receipt: ArtifactDeleteWireReceipt;
  };
  readingBack(wire: number): DeleteCheck | undefined;
  finish(event: DeleteEvent): void;
}

export async function driveDocumentDelete(
  id: string,
  bounds: WriteBounds & { readonly stopSignal: AbortSignal },
  turn: DeleteTurn
): Promise<void> {
  let lastWire: number | undefined;
  let endedWhileChecking = false;
  try {
    await api.deleteArtifact(id, bounds, {
      prepare: async (_reason, deadline) => {
        for (;;) {
          const check = await turn.ready(deadline);
          const { record, signal } = check;
          const approved = record.approval;
          if (approved === null) throw new WriteRetryCheckError(new SendInterruptedError());
          const result = await readEvidence(record, signal, record.priorPossible).catch(
            (error: unknown) => ({ error }) as Evidence
          );
          if (!turn.checked(check)) continue;
          let event: DeleteEvent | undefined;
          if (result.proved) event = { type: "check", confirmed: true };
          else if (result.mode !== undefined) {
            const { mode } = result;
            const problem =
              approved.deleteCount !== null && mode.deleteCount !== approved.deleteCount
                ? "The document's delete count changed."
                : mode.recoverable !== approved.recoverable
                  ? "The delete setting changed."
                  : undefined;
            if (problem !== undefined)
              event = {
                type: "check",
                outcome: { kind: "changed", message: problem, observed: mode },
              };
          } else if (result.error instanceof ApiError && result.error.status === 401) {
            event = { type: "check", outcome: apiOutcome(result.error) };
          } else {
            // A text 404 does not establish that this Delete removed the document.
            const readError = result.error;
            const message =
              result.refusal ??
              (readError instanceof ApiError && readError.status !== 404
                ? apiErrorMessage(readError, DELETE_MODE_UNAVAILABLE)
                : DELETE_MODE_UNAVAILABLE);
            event = { type: "check", outcome: { kind: "check", message } };
          }
          if (event !== undefined) {
            endedWhileChecking = true;
            turn.finish(event);
            throw new WriteRetryCheckError(new SendInterruptedError());
          }
          return () => {
            const { wire, receipt } = turn.commit(check);
            lastWire = wire;
            return {
              started: receipt.started,
              routeNotOffered: (error) => {
                receipt.routeNotOffered(error);
                lastWire = undefined;
              },
            };
          };
        }
      },
    });
    if (lastWire !== undefined)
      turn.finish({ type: "reply", wire: lastWire, verdict: "confirmed" });
  } catch (error) {
    if (endedWhileChecking) return;
    const wire = lastWire;
    if (wire === undefined) {
      turn.finish({ type: "check" });
      return;
    }
    if (error instanceof ApiError && definiteDeleteRefusal(error)) {
      turn.finish({ type: "reply", wire, verdict: "refused", outcome: apiOutcome(error) });
      return;
    }
    const source = turn.readingBack(wire);
    let refusal = "";
    if (
      source !== undefined &&
      (error instanceof NetworkError || (error instanceof ApiError && error.status === 404))
    ) {
      const signal = AbortSignal.any([
        source.signal,
        AbortSignal.timeout(bounds.deadlineMs ?? 15_000),
      ]);
      const evidence = await readEvidence(source.record, signal, true).catch(() => undefined);
      if (bounds.stopSignal.aborted) return;
      if (evidence?.proved && !source.signal.aborted) {
        turn.finish({ type: "proof", wire });
        return;
      }
      refusal = evidence?.refusal ?? "";
    }
    turn.finish({
      type: "reply",
      wire,
      verdict: "unknown",
      outcome: { kind: "unknown", message: refusal },
    });
  }
}
