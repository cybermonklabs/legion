import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useEffectEvent, useMemo, useState } from "react";

import type { FollowedBlocks } from "./block-spans";
import { type ComposerOwner, commentListKey } from "./composer-model";
import { CONFLICT_READ_FAILED, EDIT_READ_FAILED } from "./composer-words";
import type { HeldSend } from "./held-sends";
import { KeptEditNotHeldError, waitsBesideComment } from "./send-request";
import { useEditBlocks } from "./useEditBlocks";

interface OpenedEdit {
  readonly body: string;
  readonly id: string;
}

export function useOpenedEdit(hostEdit: OpenedEdit | undefined) {
  const [read, setRead] = useState<OpenedEdit & { readonly against: string }>();
  const edit = useMemo(
    () =>
      hostEdit === undefined || read?.id !== hostEdit.id || read.against !== hostEdit.body
        ? hostEdit
        : { ...hostEdit, body: read.body },
    [hostEdit, read]
  );
  const takeRead = (id: string, body: string) => {
    if (hostEdit?.id === id) setRead({ against: hostEdit.body, body, id });
  };
  return { edit, takeRead };
}

function keptEditOf(held: HeldSend | undefined): "notHeld" | "unchecked" | undefined {
  if (held?.request.edit?.olderBuild !== true) return undefined;
  return held.status === "refused" && held.refusal instanceof KeptEditNotHeldError
    ? "notHeld"
    : "unchecked";
}

export function useEditedComment({
  edit,
  followedBlocks,
  held,
  owner,
  previousBody,
  takeRead,
}: {
  readonly edit: OpenedEdit | undefined;
  readonly followedBlocks: RefObject<FollowedBlocks | undefined>;
  readonly held: HeldSend | undefined;
  readonly owner: ComposerOwner;
  readonly previousBody: RefObject<string>;
  readonly takeRead: (id: string, body: string) => void;
}) {
  const queryClient = useQueryClient();
  const changedSave =
    edit !== undefined && held?.status === "refused" && waitsBesideComment(held.refusal)
      ? held.id
      : undefined;
  const rereadCommentList = useEffectEvent(() => {
    if (owner.kind === "session") return;
    void queryClient.invalidateQueries({ queryKey: commentListKey(owner) });
  });
  useEffect(() => {
    if (changedSave !== undefined) rereadCommentList();
  }, [changedSave]);
  const { failed, newerRead, reading, retry, snapshot } = useEditBlocks({
    changedSave,
    editBody: edit?.body,
    editId: edit?.id,
    followedBlocks,
    newer: takeRead,
    previousBody,
  });
  const heldEdit = held?.request.edit;
  const saveSnapshot =
    snapshot ??
    (edit === undefined || heldEdit?.ifMatch === undefined || heldEdit.id !== edit.id
      ? undefined
      : { body: heldEdit.base ?? edit.body, etag: heldEdit.ifMatch, id: heldEdit.id });
  const unread = edit !== undefined && saveSnapshot === undefined;
  return {
    changedSave,
    keptEdit: edit === undefined ? undefined : keptEditOf(held),
    newerRead,
    readFailure:
      failed === undefined
        ? undefined
        : {
            error: failed.error,
            words: changedSave === undefined ? EDIT_READ_FAILED : CONFLICT_READ_FAILED,
          },
    reading: unread && reading,
    retry,
    saveSnapshot,
    unread,
  };
}
