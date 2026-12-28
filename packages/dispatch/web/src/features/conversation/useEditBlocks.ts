import { type RefObject, useEffect, useRef, useState } from "react";

import { api } from "../../api/client";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

export interface EditSnapshot {
  readonly body: string;
  readonly etag: string;
  readonly id: string;
}

export interface FailedEditRead {
  readonly error: unknown;
  readonly retrying: boolean;
  /** The read's state at the moment of the call: another person can delete the comment meanwhile. */
  readonly stateNow: () => { readonly kind: "current" | "failed" };
}

export interface EditRead {
  readonly snapshot: EditSnapshot | undefined;
  readonly reading: boolean;
  readonly failed: FailedEditRead | undefined;
  readonly newerRead: boolean;
  readonly retry: () => void;
}

interface EditBlocksInput {
  readonly changedSave: number | undefined;
  readonly editBody: string | undefined;
  readonly editId: string | undefined;
  readonly followedBlocks: RefObject<FollowedBlocks | undefined>;
  readonly newer: (id: string, body: string) => void;
  readonly previousBody: RefObject<string>;
}

export function useEditBlocks({
  changedSave,
  editBody,
  editId,
  followedBlocks,
  newer,
  previousBody,
}: EditBlocksInput): EditRead {
  const [snapshot, setSnapshot] = useState<EditSnapshot>();
  const held = useRef<EditSnapshot | undefined>(undefined);
  const [outcome, setOutcome] = useState<{
    readonly error?: unknown;
    readonly reading: boolean;
    readonly save: number | undefined;
  }>();
  const [retries, setRetries] = useState(0);
  const answered = useRef(false);
  const latest = useRef({ changedSave, editBody, newer });
  latest.current = { changedSave, editBody, newer };

  const read = (id: string): (() => void) => {
    let current = true;
    const save = latest.current.changedSave;
    answered.current = false;
    setOutcome((before) => ({
      ...(before?.save === save ? { error: before?.error } : {}),
      reading: true,
      save,
    }));
    api.getCommentBody(id).then(
      ({ answer, etag }) => {
        if (!current) return;
        answered.current = true;
        const opened = latest.current.editBody ?? answer.body;
        const value = textareaValue(answer.body);
        const spans = answer.indexed
          ? spansFromBlocks(answer.body, value, answer.blocks ?? [])
          : undefined;
        const blocks = spans === undefined ? undefined : { etag, spans, value };
        followedBlocks.current =
          answer.body === opened
            ? followEdit(blocks, previousBody.current, undefined, undefined)
            : blocks;
        held.current = { body: answer.body, etag, id };
        setSnapshot(held.current);
        setOutcome({ reading: false, save });
        if (answer.body !== opened) latest.current.newer(id, answer.body);
      },
      (error: unknown) => {
        if (current) setOutcome({ error, reading: false, save });
      }
    );
    return () => {
      current = false;
    };
  };

  // biome-ignore lint/correctness/useExhaustiveDependencies: the edited comment and the body it opened on are the triggers; the reads and the field are read as they stand
  useEffect(() => {
    if (editId === undefined || editBody === undefined) return;
    if (held.current?.id === editId && held.current.body === editBody) return;
    followedBlocks.current = undefined;
    return read(editId);
  }, [editBody, editId]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a save that waits beside the comment and a Retry are the triggers; the comment is read as it stands
  useEffect(() => {
    if (editId === undefined || (changedSave === undefined && retries === 0)) return;
    return read(editId);
  }, [changedSave, retries]);

  const shown = snapshot?.id === editId ? snapshot : undefined;
  const failedNow =
    outcome?.error !== undefined &&
    (changedSave === undefined ? shown === undefined : outcome.save === changedSave);
  return {
    failed: failedNow
      ? {
          error: outcome?.error,
          retrying: outcome.reading,
          stateNow: () => ({ kind: answered.current ? "current" : "failed" }),
        }
      : undefined,
    newerRead:
      changedSave === undefined ||
      (outcome?.save === changedSave && !outcome.reading && outcome.error === undefined),
    reading:
      editId !== undefined &&
      shown === undefined &&
      (outcome?.error === undefined || outcome.reading),
    retry: () => setRetries((count) => count + 1),
    snapshot: shown,
  };
}
