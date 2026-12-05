import { type RefObject, useEffect, useRef } from "react";

import { api } from "../../api/client";
import { BACKGROUND_READ, INTERACTIVE_READ } from "../../api/read-purpose";
import { type FollowedBlocks, followEdit, spansFromBlocks, textareaValue } from "./block-spans";

// Read the comment's blocks when the edit opens and whenever the comment changes, so Save can
// carry their ids. A failed read or a comment not yet indexed leaves no ids to carry. The read as
// an edit opens is the person's, who pressed Edit; a read again because the comment changed under
// the open edit follows news the page took in on its own, a background read. An edit's effect run
// twice for the same body, as React runs it under StrictMode as it mounts, is the opening both
// times.
export function useEditBlocks(
  editId: string | undefined,
  editBody: string | undefined,
  followedBlocksRef: RefObject<FollowedBlocks | undefined>,
  previousBody: RefObject<string>
): void {
  const blocksReadFor = useRef<{ readonly body: string; readonly id: string }>(undefined);
  useEffect(() => {
    followedBlocksRef.current = undefined;
    if (editId === undefined || editBody === undefined) {
      blocksReadFor.current = undefined;
      return;
    }
    const last = blocksReadFor.current;
    const opening = last?.id !== editId || last.body === editBody;
    blocksReadFor.current = { body: editBody, id: editId };
    let current = true;
    api
      .reading(opening ? INTERACTIVE_READ : BACKGROUND_READ)
      .commentBlocks(editId)
      .then(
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
