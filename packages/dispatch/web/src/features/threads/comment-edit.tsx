import { Button } from "@legion/design/ui";
import { type MutationKey, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext, useRef, useState } from "react";

import { readAfterOwnEdit } from "../../api/corrected-post";
import { whoAmIQuery } from "../../api/queries";
import type { Actor } from "../../api/types";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useHeldSend } from "../conversation/held-sends";
import { MentionComposer } from "../conversation/MentionComposer";
import type { SaveCommentEdit } from "../conversation/send-request";
import { isViewer } from "../refs/actor";
import type { PostDeletion } from "../refs/post-marks";
import { EVENT_FRESH } from "../refs/reference-target";

export const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

type ComposerProps = Parameters<typeof MentionComposer>[0];

export function CommentEditor({
  box,
  comment,
  onClose,
  onSent,
  owner,
  saveEdit,
}: {
  readonly box: "margin-comment-edit" | "threads-comment-edit";
  readonly comment: { readonly body: string; readonly id: string };
  readonly onClose: ComposerProps["onClose"];
  readonly onSent: () => void;
  readonly owner: ComposerProps["owner"];
  readonly saveEdit?: SaveCommentEdit;
}): ReactNode {
  return (
    <MentionComposer
      box={box}
      edit={{ body: comment.body, id: comment.id }}
      kind="comment"
      mutationKey={[...COMMENT_EDIT_SEND_KEY, comment.id]}
      onClose={onClose}
      onSent={onSent}
      owner={owner}
      saveEdit={saveEdit}
    />
  );
}

export interface CommentEditPlace {
  readonly closed: boolean;
  readonly issueKey: string;
  readonly reads: readonly QueryKey[];
}

export const CommentEditPlace = createContext<CommentEditPlace | undefined>(undefined);

export function useOwnCommentEdit(comment: {
  readonly author: Actor | undefined;
  readonly body: string;
  readonly deleted: PostDeletion | null;
  readonly id: string;
}): { readonly control: ReactNode; readonly editor: ReactNode } {
  const place = useContext(CommentEditPlace);
  const queryClient = useQueryClient();
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH, enabled: place !== undefined }).data
    ?.login;
  const [editing, setEditing] = useState(false);
  const held = useHeldSend([...COMMENT_EDIT_SEND_KEY, comment.id]);
  const closedByReader = useRef(false);
  const editorLeft = useFocusHandOff(
    () => document.querySelector<HTMLElement>(`[data-comment-edit="${CSS.escape(comment.id)}"]`),
    closedByReader
  );
  const own =
    place !== undefined &&
    !place.closed &&
    comment.deleted === null &&
    comment.author !== undefined &&
    isViewer(comment.author, viewer);
  if (!own) return { control: null, editor: null };
  const open = editing || held !== undefined;
  return {
    control: open ? null : (
      <Button data-comment-edit={comment.id} onClick={() => setEditing(true)} variant="link">
        Edit
      </Button>
    ),
    editor: open ? (
      <div className="contents" data-comment-editor={comment.id} ref={editorLeft}>
        <CommentEditor
          box="threads-comment-edit"
          comment={comment}
          onClose={(byReader) => {
            closedByReader.current = byReader;
            setEditing(false);
          }}
          onSent={() => setEditing(false)}
          owner={{ issueKey: place.issueKey, kind: "issue" }}
          saveEdit={async (id, save) => {
            const saved = await save();
            await Promise.all(
              place.reads.map((queryKey) => readAfterOwnEdit(queryClient, queryKey, id))
            );
            return saved;
          }}
        />
      </div>
    ) : null,
  };
}
