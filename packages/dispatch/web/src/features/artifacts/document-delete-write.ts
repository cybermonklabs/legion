import {
  ApiError,
  type ArtifactDeleteMode,
  api,
  apiErrorMessage,
  isArtifactDeleted,
  isDocumentRemoved,
  type WriteBounds,
  WriteRetryCheckError,
} from "../../api/client";
import {
  SendInterruptedError,
  SendStoppedError,
  stoppedErrorFor,
  WriteConfirmationRequiredError,
  WriteUnconfirmedError,
} from "../writes/keyed-write";

export const DELETE_MODE_UNAVAILABLE = "Could not check whether the document can be deleted.";

type DocumentDeleteOwner = { readonly kind: "issue" | "project"; readonly key: string };

export interface DocumentDeleteDecision {
  readonly id: string;
  readonly recoverable: boolean;
  readonly owner?: DocumentDeleteOwner | undefined;
  deleteCount?: number | undefined;
}

export interface DocumentDeleteAttempt {
  attempted: boolean;
  readonly cancelled?: AbortSignal;
}

class DeleteAlreadyFinished extends Error {}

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
    readonly recoverable: boolean
  ) {
    super(`${problem} Open the document and confirm Delete again.`);
    this.name = "DeleteModeRefused";
  }
}

function listOmitsArtifact(rows: unknown, id: string): boolean {
  return (
    Array.isArray(rows) &&
    rows.every(
      (row: unknown) =>
        typeof row === "object" &&
        row !== null &&
        "id" in row &&
        typeof row.id === "string" &&
        row.id.trim() !== "" &&
        row.id !== id
    )
  );
}

function whereToCheck(owner: DocumentDeleteOwner | undefined): string {
  if (owner === undefined) {
    return "Check the issue's Artifacts tab or the project's Documents list.";
  }
  return owner.kind === "issue"
    ? `Check the Artifacts tab on ${owner.key}.`
    : `Check the Documents list for ${owner.key}.`;
}

function refusalMessage(error: unknown): string | undefined {
  const message = error instanceof ApiError ? error.body.error : undefined;
  return typeof message === "string" && message.trim() !== "" ? message : undefined;
}

export async function deleteConfirmedDocument(
  decision: DocumentDeleteDecision,
  bounds: WriteBounds,
  attempt: DocumentDeleteAttempt,
  beforeSend?: () => void
): Promise<void> {
  const { cancelled } = attempt;
  const { id, recoverable } = decision;
  const stop = bounds.stopSignal;
  const presendSignal =
    cancelled === undefined || stop === undefined
      ? (cancelled ?? stop)
      : AbortSignal.any([cancelled, stop]);
  const ensureStillTrying = (signal?: AbortSignal) => {
    if (stop?.aborted === true) {
      throw attempt.attempted ? stoppedErrorFor("DELETE") : new SendInterruptedError();
    }
    if (cancelled?.aborted === true || signal?.aborted === true) {
      throw new DocumentDeleteUnconfirmed(DELETE_MODE_UNAVAILABLE);
    }
  };
  const finishedByRead = async (
    error: unknown,
    signal: AbortSignal | undefined,
    deleteError?: ApiError
  ): Promise<boolean> => {
    ensureStillTrying(signal);
    if (!attempt.attempted) return false;
    if (isArtifactDeleted(error)) return true;
    if (!isDocumentRemoved(error)) return false;

    // The text route also returns 404 when it hides a document.
    const owner = decision.owner?.key.trim() ? decision.owner : undefined;
    let listError: unknown;
    if (owner !== undefined) {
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
        listError = failure;
      }
      ensureStillTrying(signal);
      if (listOmitsArtifact(rows, id)) return true;
    }
    const refusal =
      refusalMessage(deleteError) ?? refusalMessage(listError) ?? refusalMessage(error);
    const detail = refusal === undefined ? "" : ` ${refusal}`;
    throw new DocumentDeleteUnconfirmed(
      `Could not confirm the document was deleted.${detail} ${whereToCheck(owner)}`,
      deleteError ?? error
    );
  };
  const checkMode = async (deadline?: AbortSignal) => {
    const signal =
      presendSignal === undefined || deadline === undefined
        ? (presendSignal ?? deadline)
        : AbortSignal.any([presendSignal, deadline]);
    let mode: ArtifactDeleteMode | undefined;
    ensureStillTrying(signal);
    try {
      mode = await api.getArtifactDeleteMode(id, signal);
    } catch (error) {
      if (await finishedByRead(error, signal)) return false;
      ensureStillTrying(signal);
      throw new DocumentDeleteUnconfirmed(apiErrorMessage(error, DELETE_MODE_UNAVAILABLE));
    }
    ensureStillTrying(signal);
    if (mode === undefined) throw new DocumentDeleteUnconfirmed(DELETE_MODE_UNAVAILABLE);
    if (decision.deleteCount !== undefined && mode.deleteCount !== decision.deleteCount) {
      if (attempt.attempted && mode.deleteCount > decision.deleteCount) return false;
      throw new DeleteModeRefused("The document's delete count changed.", mode.recoverable);
    }
    if (mode.recoverable !== recoverable) {
      throw new DeleteModeRefused("The delete setting changed.", mode.recoverable);
    }
    if (decision.deleteCount === undefined && attempt.attempted && mode.deleteCount > 0) {
      throw new DeleteModeRefused("The document may have been deleted before.", mode.recoverable);
    }
    decision.deleteCount = mode.deleteCount;
    return true;
  };

  const send = await checkMode();
  ensureStillTrying();
  if (!send) return;
  attempt.attempted = true;
  beforeSend?.();
  try {
    await api.deleteArtifact(id, {
      ...bounds,
      beforeRetry: async (signal) => {
        const retry = await checkMode(signal);
        ensureStillTrying(signal);
        if (!retry) throw new DeleteAlreadyFinished();
      },
    });
  } catch (error) {
    if (error instanceof WriteRetryCheckError) {
      if (error.cause instanceof DeleteAlreadyFinished) {
        ensureStillTrying();
        return;
      }
      if (error.cause instanceof SendStoppedError || error.cause instanceof DeleteModeRefused) {
        throw error.cause;
      }
      throw new DocumentDeleteUnconfirmed(DELETE_MODE_UNAVAILABLE);
    }
    if (error instanceof ApiError && error.status === 404) {
      ensureStillTrying();
      try {
        await api.getArtifactDeleteMode(id, presendSignal);
      } catch (readError) {
        const finished = await finishedByRead(readError, presendSignal, error);
        ensureStillTrying();
        if (finished) return;
      }
      ensureStillTrying();
      throw new DocumentDeleteUnconfirmed(
        apiErrorMessage(error, "Could not confirm the document was deleted."),
        error
      );
    }
    throw error;
  }
}
