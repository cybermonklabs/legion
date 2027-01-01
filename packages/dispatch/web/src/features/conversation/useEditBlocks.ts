import type { CommentBodyV2 } from "@legion/contracts/dispatch-api-v2";
import { type RefObject, useEffect, useEffectEvent, useState } from "react";

import { api } from "../../api/client";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

export interface EditSnapshot {
  readonly body: string;
  readonly etag: string;
  readonly id: string;
}

export interface EditRead {
  readonly snapshot: EditSnapshot | undefined;
  readonly reading: boolean;
  readonly failed: { readonly error: unknown } | undefined;
  readonly newerRead: boolean;
  readonly retry: () => void;
}

interface EditBlocksInput {
  readonly changedSave: number | undefined;
  readonly editBody: string | undefined;
  readonly editId: string | undefined;
  readonly followedBlocksRef: RefObject<FollowedBlocks | undefined>;
  readonly newer: (id: string, body: string) => void;
  readonly previousBodyRef: RefObject<string>;
}

interface BodyAnswer {
  readonly answer: CommentBodyV2;
  readonly etag: string;
}

export function useEditBlocks({
  changedSave,
  editBody,
  editId,
  followedBlocksRef,
  newer,
  previousBodyRef,
}: EditBlocksInput): EditRead {
  const [snapshot, setSnapshot] = useState<EditSnapshot>();
  const [retries, setRetries] = useState(0);
  const readsEdit = (id = editId, body = editBody) =>
    id !== undefined && body !== undefined && !(snapshot?.id === id && snapshot.body === body);
  const readsSave = editId !== undefined && !(changedSave === undefined && retries === 0);
  const [outcome, setOutcome] = useState<
    | {
        readonly error?: unknown;
        readonly reading: boolean;
        readonly save: number | undefined;
      }
    | undefined
  >(() => (readsEdit() || readsSave ? { reading: true, save: changedSave } : undefined));
  const [drawn, setDrawn] = useState({ changedSave, editBody, editId, retries });
  const editMoved = drawn.editBody !== editBody || drawn.editId !== editId;
  const saveMoved = drawn.changedSave !== changedSave || drawn.retries !== retries;
  if (editMoved || saveMoved) {
    setDrawn({ changedSave, editBody, editId, retries });
    if ((editMoved && readsEdit()) || (saveMoved && readsSave)) {
      setOutcome({ reading: true, save: changedSave });
    }
  }

  const landed = useEffectEvent(
    (id: string, save: number | undefined, { answer, etag }: BodyAnswer): void => {
      const opened = editBody ?? answer.body;
      const value = textareaValue(answer.body);
      const spans = answer.indexed
        ? spansFromBlocks(answer.body, value, answer.blocks ?? [])
        : undefined;
      const blocks = spans === undefined ? undefined : { etag, spans, value };
      followedBlocksRef.current =
        answer.body === opened
          ? followEdit(blocks, previousBodyRef.current, undefined, undefined)
          : blocks;
      setSnapshot({ body: answer.body, etag, id });
      setOutcome({ reading: false, save });
      if (answer.body !== opened) newer(id, answer.body);
    }
  );

  const read = useEffectEvent((id: string): (() => void) => {
    let current = true;
    const save = changedSave;
    api.getCommentBody(id).then(
      (answered) => {
        if (current) landed(id, save, answered);
      },
      (error: unknown) => {
        if (current) setOutcome({ error, reading: false, save });
      }
    );
    return () => {
      current = false;
    };
  });

  const readEdited = useEffectEvent(() => (editId === undefined ? undefined : read(editId)));

  const alreadyRead = useEffectEvent((id: string, body: string) => !readsEdit(id, body));

  useEffect(() => {
    if (editId === undefined || editBody === undefined || alreadyRead(editId, editBody)) return;
    followedBlocksRef.current = undefined;
    return read(editId);
  }, [editBody, editId, followedBlocksRef]);

  useEffect(() => {
    if (changedSave === undefined && retries === 0) return;
    return readEdited();
  }, [changedSave, retries]);

  const shown = snapshot?.id === editId ? snapshot : undefined;
  const failedNow =
    outcome?.error !== undefined &&
    (changedSave === undefined ? shown === undefined : outcome.save === changedSave);
  return {
    failed: failedNow ? { error: outcome?.error } : undefined,
    newerRead:
      changedSave === undefined ||
      (outcome?.save === changedSave && !outcome.reading && outcome.error === undefined),
    reading: editId !== undefined && shown === undefined && outcome?.error === undefined,
    retry: () => setRetries((count) => count + 1),
    snapshot: shown,
  };
}
