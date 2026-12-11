import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useReducer, useRef, useState } from "react";

import { liveSocketFor } from "../../../api/live-socket";
import type { AuthenticatedUser } from "../../../api/types";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import { STATE_LINES } from "../page-words";
import {
  documentsEventAffectsIssue,
  type FolderOperation,
  folderWriteReducer,
} from "./documents-model";
import { type FolderApi, folderQueryKeys, writeFolderOperation } from "./folder-api";

/** A host can share its existing raw event subscription; the default uses the page's live socket. */
export type DocumentsEventSource = (
  onEvent: (event: unknown) => void,
  onGap: () => void
) => () => void;

export function useDocumentsFolders({
  api,
  issueKey,
  writable,
  subscribe,
}: {
  readonly api: FolderApi;
  readonly issueKey: string;
  readonly writable: boolean;
  readonly subscribe?: DocumentsEventSource;
}) {
  const client = useQueryClient();
  const [state, dispatch] = useReducer(folderWriteReducer, { phase: "idle" });
  const [readNotice, setReadNotice] = useState<string>();
  const [live, setLive] = useState(false);
  const sending = useRef(false);
  const mounted = useRef(true);
  const mutation = useKeyedWrite<void, FolderOperation>({
    inline: true,
    issue: issueKey,
    label: (operation) =>
      operation.kind === "create"
        ? `Create folder ${operation.name}`
        : operation.kind === "place-document"
          ? `Place document ${operation.artifact.name}`
          : `Folder ${operation.folder.name}`,
    method: (operation) =>
      operation.kind === "create"
        ? "POST"
        : operation.kind === "rename"
          ? "PATCH"
          : operation.kind === "delete"
            ? "DELETE"
            : "PUT",
    write: (operation, bounds) => writeFolderOperation(api, issueKey, operation, bounds),
  });
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const reread = useCallback(
    () =>
      Promise.all([
        client.invalidateQueries(
          { queryKey: folderQueryKeys.folders(issueKey) },
          { throwOnError: true }
        ),
        client.invalidateQueries(
          { queryKey: folderQueryKeys.entries(issueKey) },
          { throwOnError: true }
        ),
        client.invalidateQueries({ queryKey: ["artifacts", issueKey] }, { throwOnError: true }),
      ]),
    [client, issueKey]
  );

  useEffect(() => {
    const gap = () => {
      if (!sending.current) {
        void reread().catch(() =>
          setReadNotice(STATE_LINES.canonical_collection_refresh_failed)
        );
      }
    };
    const changed = (event: unknown) => {
      if (!documentsEventAffectsIssue(event, issueKey)) return;
      setLive(true);
      // Pending rows retain their previous names and placements until the write answers.
      gap();
    };
    if (subscribe !== undefined) return subscribe(changed, gap);
    let cursor = client.getQueryData<AuthenticatedUser>(["whoami"])?.event_head ?? null;
    return liveSocketFor(client).subscribeEvents({
      onEvent: (id, event) => {
        cursor = id;
        changed(event);
      },
      onStart: (since, afterGap, replayComplete) => {
        cursor ??= since;
        if (afterGap && !replayComplete) gap();
      },
      since: () => cursor,
    });
  }, [client, issueKey, reread, subscribe]);

  const write = async (operation: FolderOperation): Promise<boolean> => {
    if (!writable || sending.current) return false;
    sending.current = true;
    setReadNotice(undefined);
    dispatch({ operation, type: "begin", writable });
    try {
      await mutation.mutateAsync(operation);
    } catch (error) {
      if (mounted.current) {
        dispatch({
          reason: error instanceof Error ? error.message : String(error),
          type: "refused",
        });
      }
      sending.current = false;
      return false;
    }
    try {
      await reread();
    } catch (error) {
      if (mounted.current) {
        setReadNotice(
          `The folder change was saved, but Documents could not be re-read: ${
            error instanceof Error ? error.message : String(error)
          }`
        );
      }
    }
    if (mounted.current) dispatch({ type: "success" });
    sending.current = false;
    return true;
  };

  return { live, pending: state.phase === "write-pending", readNotice, state, write };
}
