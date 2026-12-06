import { type RefObject, useEffect } from "react";

import { api } from "../../api/client";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

// Read the comment's blocks when the edit opens and whenever the comment changes, so Save can
// carry their ids. A failed read or a comment not yet indexed leaves no ids to carry.
export function useEditBlocks(
  editId: string | undefined,
  editBody: string | undefined,
  followedBlocksRef: RefObject<FollowedBlocks | undefined>,
  previousBody: RefObject<string>
): void {
  useEffect(() => {
    followedBlocksRef.current = undefined;
    if (editId === undefined || editBody === undefined) return;
    let current = true;
    api.commentBlocks(editId).then(
      (answer) => {
        if (!current || !answer.indexed || answer.revision === undefined) return;
        const opened = textareaValue(editBody);
        const spans = spansFromBlocks(editBody, opened, answer.blocks ?? []);
        if (spans === undefined) return;
        // What the reader typed while the read was out, measured from the body it answered.
        followedBlocksRef.current = followEdit(
          { revision: answer.revision, spans, value: opened },
          previousBody.current,
          undefined,
          undefined
        );
      },
      () => {}
    );
    return () => {
      current = false;
    };
  }, [editBody, editId, followedBlocksRef, previousBody]);
}
