import { type RefObject, useEffect } from "react";

import { api } from "../../api/client";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

// The edited comment's revision and blocks, read when the edit opens and again whenever the
// comment changes. A revision is taken only from the read of the whole body with its revision
// (`commentRevision`), and only where that body is the one the field opened on: a blocks read
// matches each block's text, not the whitespace between blocks, and one not indexed matches
// nothing. Until then the revision read before stands, which a save made over a newer body
// carries and Dispatch refuses; another comment's never does. The blocks (`commentBlocks`) are
// followed only where they are that body's at that same revision, and then through every edit
// of the field, so Save carries each block's id. With no revision read, a save reads the
// comment's revision itself before it sends anything (`sendAttempt`).
export function useEditBlocks(
  editId: string | undefined,
  editBody: string | undefined,
  followedBlocksRef: RefObject<FollowedBlocks | undefined>,
  previousBody: RefObject<string>,
  readRevisionRef: RefObject<{ readonly id: string; readonly revision: number } | undefined>
): void {
  useEffect(() => {
    followedBlocksRef.current = undefined;
    if (readRevisionRef.current?.id !== editId) readRevisionRef.current = undefined;
    if (editId === undefined || editBody === undefined) return;
    let current = true;
    void Promise.allSettled([api.commentRevision(editId), api.commentBlocks(editId)]).then(
      ([whole, blocks]) => {
        if (!current || whole.status !== "fulfilled") return;
        const { body, revision } = whole.value;
        if (body !== editBody || revision === undefined) return;
        readRevisionRef.current = { id: editId, revision };
        if (
          blocks.status !== "fulfilled" ||
          !blocks.value.indexed ||
          blocks.value.revision !== revision
        ) {
          return;
        }
        const opened = textareaValue(editBody);
        const spans = spansFromBlocks(editBody, opened, blocks.value.blocks ?? []);
        if (spans === undefined) return;
        // What the reader typed while the reads were out, measured from the body they answered.
        followedBlocksRef.current = followEdit(
          { revision, spans, value: opened },
          previousBody.current,
          undefined,
          undefined
        );
      }
    );
    return () => {
      current = false;
    };
  }, [editBody, editId, followedBlocksRef, previousBody, readRevisionRef]);
}
