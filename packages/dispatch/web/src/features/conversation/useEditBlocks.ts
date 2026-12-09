import { type RefObject, useEffect, useRef, useState } from "react";

import { api } from "../../api/client";
import { BACKGROUND_READ, INTERACTIVE_READ } from "../../api/read-purpose";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

/** The read of a comment's body a save of its edit is held to: the comment, the ETag Dispatch
 *  answered the read under, which the save sends as `If-Match`, and the body that ETag names. */
export interface EditSnapshot {
  readonly body: string;
  readonly etag: string;
  readonly id: string;
}

/** What `useEditBlocks` answers: the read a save is held to, and how the read the editor waits on
 *  stands. */
export interface EditRead {
  /** The last read of the edited comment's body, its block ids followed into the field from that
   *  same read (`FollowedBlocks.etag`): what Save holds the edit to. Undefined until one is in. */
  readonly snapshot: EditSnapshot | undefined;
  /** Whether a read is out while none holds the edit yet, so Save waits for it. */
  readonly reading: boolean;
  /** What failed the read the editor waits on - the first, while none holds the edit, or the one
   *  after a save that waits beside the comment (`changedSave`) - for a Retry that reads again. */
  readonly failed: { readonly error: unknown } | undefined;
  /** Whether the read after the save that waits beside the comment (`changedSave`) is in, so the
   *  field holds the body the comment holds now: always, where no save waits. */
  readonly newerRead: boolean;
  /** Reads the comment again: Retry of a read that failed. It saves nothing. */
  readonly retry: () => void;
}

interface EditBlocksInput {
  /** The held send of an edit that waits beside the comment as it reads now, which the editor
   *  reads again for: Dispatch refused its save `409 PRECONDITION_FAILED`, or an older build's
   *  kept edit is not held (`waitsBesideComment`). */
  readonly changedSave: number | undefined;
  /** The body the field opened on and shows, as the host or the editor's own read gives it. */
  readonly editBody: string | undefined;
  readonly editId: string | undefined;
  readonly followedBlocks: RefObject<FollowedBlocks | undefined>;
  /** Told the body a read found where it is not `editBody`, which the editor shows from then on
   *  (`MentionComposer`'s `readComment`): the read is the newer. */
  readonly newer: (id: string, body: string) => void;
  /** The field's value as the reader left it, which blocks read as the field opened are followed
   *  into. */
  readonly previousBody: RefObject<string>;
}

/**
 * The edited comment's body, read in one snapshot with each block's place in it and the ETag it was
 * read under (`GET /api/v2/comments/{id}/body`): as the edit opens, whenever the body the field
 * opened on changes and no read holds it yet, after a save that waits beside the comment, and on
 * Retry. The snapshot keeps the body, the block ids and the ETag together: blocks are followed
 * into the field only from the read whose ETag a save is held to (`FollowedBlocks.etag`), so a
 * save never names ids of one revision under another's ETag. A read of the body the field opened
 * on follows its blocks through what the reader typed while it was out; a read of another body is
 * the newer, which the field takes in place of the one it opened on (`newer`), its blocks followed
 * from there, so Use my edit and every edit after it carry those ids. Until a read is in, Save
 * waits (`reading`), and a read that fails says so with a Retry that only reads (`failed`); the
 * reader's text stays in the field meanwhile, and nothing is saved. A read after one is in, which
 * fails, leaves that one standing, and a save held to it Dispatch refuses where the comment moved
 * since.
 */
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
  // What a read reads against as it answers, not as it went out: the host or the editor's own read
  // can move the body the field opened on meanwhile.
  const latest = useRef({ changedSave, editBody, newer });
  latest.current = { changedSave, editBody, newer };

  const blocksReadFor = useRef<{ readonly body: string; readonly id: string }>(undefined);
  const read = (id: string, interactive: boolean): (() => void) => {
    let current = true;
    const save = latest.current.changedSave;
    setOutcome({ reading: true, save });
    api
      .reading(interactive ? INTERACTIVE_READ : BACKGROUND_READ)
      .getCommentBody(id)
      .then(
        ({ answer, etag }) => {
          if (!current) return;
          const opened = latest.current.editBody ?? answer.body;
          const value = textareaValue(answer.body);
          const spans = answer.indexed
            ? spansFromBlocks(answer.body, value, answer.blocks ?? [])
            : undefined;
          const blocks = spans === undefined ? undefined : { etag, spans, value };
          // The body the field opened on: what the reader typed while the read was out moves its
          // blocks. Another body is the newer, which the field takes as it stands.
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
    if (editId === undefined || editBody === undefined) {
      blocksReadFor.current = undefined;
      return;
    }
    // StrictMode's second effect for the same opening remains the person's read.
    const last = blocksReadFor.current;
    const opening = last?.id !== editId || last.body === editBody;
    blocksReadFor.current = { body: editBody, id: editId };
    // A read already holds this body - the one that gave it to the field - and the blocks followed
    // from it stand.
    if (held.current?.id === editId && held.current.body === editBody) return;
    followedBlocks.current = undefined;
    // Save waits on a read while none holds this comment, so that read is the person's and waits
    // for no budget of background starts, the read of a newer body the host gives meanwhile
    // included. Once one holds it, a read of a body that changed under the open edit is a
    // background read.
    return read(editId, opening || held.current?.id !== editId);
  }, [editBody, editId]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: a save that waits beside the comment and a Retry are the triggers; the comment is read as it stands
  useEffect(() => {
    if (editId === undefined || (changedSave === undefined && retries === 0)) return;
    return read(editId, true);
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
    // From the first render of an edit on, until a read holds it or one fails: the read starts in
    // an effect, after that render, and Save never names itself before it.
    reading: editId !== undefined && shown === undefined && outcome?.error === undefined,
    retry: () => setRetries((count) => count + 1),
    snapshot: shown,
  };
}
