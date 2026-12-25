import {
  ApiError,
  type ArtifactDeleteMode,
  api,
  apiErrorMessage,
  isArtifactDeleted,
  isArtifactNotFound,
  isDocumentRemoved,
  removedEvenIfGone,
  type WriteBounds,
  type WriteRequest,
  WriteRetryCheckError,
} from "../../api/client";
import { SendInterruptedError, SendStoppedError, stoppedErrorFor } from "../writes/keyed-write";

export const DELETE_MODE_UNAVAILABLE = "Could not check whether the document can be deleted.";
export const DOCUMENT_DELETE_KIND = "document-delete";

export interface DocumentDeleteDecision {
  readonly id: string;
  readonly recoverable: boolean;
  deleteCount?: number | undefined;
}

export interface DocumentDeleteAttempt {
  attempted: boolean;
  readonly cancelled?: AbortSignal;
}

class DeleteAlreadyFinished extends Error {}

export class DeleteModeRefused extends SendStoppedError {
  constructor(
    problem: string,
    readonly recoverable?: boolean
  ) {
    super(problem);
    this.name = "DeleteModeRefused";
  }
}

export function documentDeleteId(
  request: Pick<WriteRequest, "method" | "path">
): string | undefined {
  const encoded =
    request.method === "DELETE"
      ? /^\/api\/v1\/artifacts\/([^/?#]+)$/u.exec(request.path)?.[1]
      : undefined;
  if (encoded === undefined) return undefined;
  try {
    return decodeURIComponent(encoded);
  } catch {
    return undefined;
  }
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
  const ensureStillTrying = () => {
    if (stop?.aborted === true) {
      throw attempt.attempted ? stoppedErrorFor("DELETE") : new SendInterruptedError();
    }
  };
  const finishedByRead = (error: unknown, signal: AbortSignal | undefined) =>
    attempt.attempted &&
    signal?.aborted !== true &&
    (isArtifactDeleted(error) || isDocumentRemoved(error));
  const checkMode = async (deadline?: AbortSignal) => {
    const signal =
      presendSignal === undefined || deadline === undefined
        ? (presendSignal ?? deadline)
        : AbortSignal.any([presendSignal, deadline]);
    let mode: ArtifactDeleteMode | undefined;
    try {
      ensureStillTrying();
      mode = await api.getArtifactDeleteMode(id, signal);
      signal?.throwIfAborted();
    } catch (error) {
      ensureStillTrying();
      if (finishedByRead(error, signal)) return false;
      throw new DeleteModeRefused(apiErrorMessage(error, DELETE_MODE_UNAVAILABLE));
    }
    if (mode === undefined) throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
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

  if (!(await checkMode())) return;
  ensureStillTrying();
  attempt.attempted = true;
  beforeSend?.();
  try {
    await removedEvenIfGone(
      api.deleteArtifact(id, {
        ...bounds,
        beforeRetry: async (signal) => {
          if (!(await checkMode(signal))) throw new DeleteAlreadyFinished();
          ensureStillTrying();
        },
      }),
      isArtifactNotFound
    );
  } catch (error) {
    if (error instanceof WriteRetryCheckError) {
      if (error.cause instanceof DeleteAlreadyFinished) return;
      if (error.cause instanceof SendStoppedError) throw error.cause;
      throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
    }
    if (error instanceof ApiError && error.status === 404) {
      ensureStillTrying();
      try {
        await api.getArtifactDeleteMode(id, presendSignal);
      } catch (readError) {
        ensureStillTrying();
        if (finishedByRead(readError, presendSignal)) return;
      }
      ensureStillTrying();
    }
    throw error;
  }
}
