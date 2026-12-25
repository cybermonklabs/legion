import {
  api,
  apiErrorMessage,
  isArtifactDeleted,
  isArtifactNotFound,
  isDocumentRemoved,
  removedEvenIfGone,
  type WriteBounds,
  WriteRetryCheckError,
} from "../../api/client";
import { SendInterruptedError, SendStoppedError, stoppedErrorFor } from "../writes/keyed-write";
import { shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

export const DELETE_MODE_UNAVAILABLE = "Could not check whether the document can be deleted.";

export interface DocumentDeleteDecision {
  readonly id: string;
  readonly recoverable: boolean;
}

export interface DocumentDeleteAttempt {
  attempted: boolean;
  readonly cancelled?: AbortSignal;
}

class DocumentAlreadyGone extends Error {}

export class DeleteModeRefused extends SendStoppedError {
  constructor(
    problem: string,
    readonly recoverable?: boolean
  ) {
    super(problem);
    this.name = "DeleteModeRefused";
  }
}

export async function deleteConfirmedDocument(
  { id, recoverable }: DocumentDeleteDecision,
  bounds: WriteBounds,
  attempt: DocumentDeleteAttempt,
  beforeSend?: () => void
): Promise<void> {
  const { cancelled } = attempt;
  const stop = bounds.stopSignal;
  const presendSignal =
    cancelled === undefined || stop === undefined
      ? (cancelled ?? stop)
      : AbortSignal.any([cancelled, stop]);
  const ensureStillTrying = () => {
    if (stop?.aborted === true) {
      throw attempt.attempted ? stoppedErrorFor("DELETE") : new SendInterruptedError();
    }
  };
  const checkMode = async (deadline?: AbortSignal) => {
    const signal =
      presendSignal === undefined || deadline === undefined
        ? (presendSignal ?? deadline)
        : AbortSignal.any([presendSignal, deadline]);
    let mode: boolean | undefined;
    try {
      ensureStillTrying();
      mode = await api.getArtifactDeleteMode(id, signal);
      signal?.throwIfAborted();
    } catch (error) {
      ensureStillTrying();
      if (
        attempt.attempted &&
        signal?.aborted !== true &&
        (isArtifactDeleted(error) || isDocumentRemoved(error))
      ) {
        return false;
      }
      throw new DeleteModeRefused(apiErrorMessage(error, DELETE_MODE_UNAVAILABLE));
    }
    if (mode === undefined) throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
    if (mode !== recoverable) throw new DeleteModeRefused("The delete setting changed.", mode);
    return true;
  };

  if (!(await checkMode())) return;
  ensureStillTrying();
  attempt.attempted = true;
  beforeSend?.();
  try {
    await removedEvenIfGone(
      api.deleteArtifact(id, {
        ...bounds,
        beforeRetry: async (signal) => {
          if (!(await checkMode(signal))) throw new DocumentAlreadyGone();
          ensureStillTrying();
        },
      }),
      isArtifactNotFound
    );
  } catch (error) {
    if (error instanceof WriteRetryCheckError) {
      if (error.cause instanceof DocumentAlreadyGone) return;
      if (error.cause instanceof SendStoppedError) throw error.cause;
      throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
    }
    throw error;
  }
}

export const documentDeleteWrite = defineWriteKind<DocumentDeleteDecision>({
  name: "document-delete",
  kept: shape.record({ id: shape.string, recoverable: shape.boolean }),
  resume: (decision, request) => {
    if (request?.method !== "DELETE") return undefined;
    const attempt = { attempted: true };
    return (bounds) => deleteConfirmedDocument(decision, bounds, attempt);
  },
});
