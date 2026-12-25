import {
  api,
  apiErrorMessage,
  isArtifactNotFound,
  removedEvenIfGone,
  type WriteBounds,
  WriteRetryCheckError,
} from "../../api/client";
import { SendStoppedError } from "../writes/keyed-write";
import { shape } from "../writes/tab-storage";
import { defineWriteKind } from "../writes/write-store";

export const DELETE_MODE_UNAVAILABLE = "Could not check whether the document can be deleted.";

export interface DocumentDeleteDecision {
  readonly id: string;
  readonly recoverable: boolean;
}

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
  cancelled?: AbortSignal,
  beforeSend?: () => void
): Promise<void> {
  const checkMode = async (deadline?: AbortSignal) => {
    const signal =
      cancelled === undefined || deadline === undefined
        ? (cancelled ?? deadline)
        : AbortSignal.any([cancelled, deadline]);
    let mode: boolean | undefined;
    try {
      mode = await api.getArtifactDeleteMode(id, signal);
      signal?.throwIfAborted();
    } catch (error) {
      throw new DeleteModeRefused(apiErrorMessage(error, DELETE_MODE_UNAVAILABLE));
    }
    if (mode === undefined) throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
    if (mode !== recoverable) throw new DeleteModeRefused("The delete setting changed.", mode);
  };

  // The keyed write waits between attempts, and the client also waits on a missing route.
  // Neither wait may carry an old answer into the next DELETE.
  await checkMode();
  beforeSend?.();
  try {
    await removedEvenIfGone(
      api.deleteArtifact(id, { ...bounds, beforeRetry: checkMode }),
      isArtifactNotFound
    );
  } catch (error) {
    if (error instanceof WriteRetryCheckError) {
      if (error.cause instanceof DeleteModeRefused) throw error.cause;
      throw new DeleteModeRefused(DELETE_MODE_UNAVAILABLE);
    }
    throw error;
  }
}

export const documentDeleteWrite = defineWriteKind<DocumentDeleteDecision>({
  name: "document-delete",
  kept: shape.record({ id: shape.string, recoverable: shape.boolean }),
  resume: (decision, request) =>
    request?.method === "DELETE"
      ? (bounds) => deleteConfirmedDocument(decision, bounds)
      : undefined,
});
