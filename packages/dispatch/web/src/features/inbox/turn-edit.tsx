import type { Actor } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useMemo,
} from "react";
import { readAfterOwnEdit } from "../../api/corrected-post";
import { whoAmIQuery } from "../../api/queries";
import {
  CommentEditor,
  EditButton,
  type EditorHandOff,
  offersEdit,
  useCommentEditSave,
  useEditing,
  useEditorHandOff,
  useOpenEditor,
} from "../conversation/CommentEdit";
import type { ComposerOwner } from "../conversation/composer-model";
import type { SaveCommentEdit } from "../conversation/send-request";
import type { PostDeletion } from "../refs/post-marks";
import { commentQuery } from "../refs/reference-target";

interface EditedTurn {
  readonly author: Actor;
  readonly body: string;
  readonly deleted: PostDeletion | null;
  readonly id: string;
}

interface TurnEdits {
  readonly closed: boolean;
  readonly editing: (turn: EditedTurn) => boolean;
  readonly editingId: string | undefined;
  readonly open: (id: string | undefined) => void;
  readonly owner: ComposerOwner;
  readonly saveEdit: SaveCommentEdit;
  readonly saving: string | undefined;
  readonly viewer: string | undefined;
}

export const TurnEditsContext = createContext<TurnEdits | undefined>(undefined);

export function useTurnEdits(
  threadId: string,
  owner: ComposerOwner | undefined,
  closed: boolean
): TurnEdits | undefined {
  const queryClient = useQueryClient();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const [editingId, open] = useOpenEditor(threadId);
  const editing = useEditing(editingId);
  const saveEdit = useCallback<SaveCommentEdit>(
    async (id, save) => {
      const saved = await save();
      await readAfterOwnEdit(queryClient, commentQuery(threadId).queryKey, id);
      return saved;
    },
    [queryClient, threadId]
  );
  const { onEdit, savingCommentEditId } = useCommentEditSave(saveEdit);
  return useMemo(
    () =>
      owner === undefined
        ? undefined
        : {
            closed,
            editing,
            editingId,
            open,
            owner,
            saveEdit: onEdit,
            saving: savingCommentEditId,
            viewer,
          },
    [closed, editing, editingId, onEdit, open, owner, savingCommentEditId, viewer]
  );
}

export interface TurnEdit {
  readonly handOff: EditorHandOff;
  readonly shown: "act" | "editor" | "kept" | undefined;
}

export function useTurnEdit(
  turn: EditedTurn | undefined,
  place: RefObject<HTMLElement | null>
): TurnEdit {
  const edits = useContext(TurnEditsContext);
  const handOff = useEditorHandOff(() => place.current);
  if (edits === undefined || turn === undefined) return { handOff, shown: undefined };
  if (edits.editing(turn)) return { handOff, shown: "editor" };
  if (offersEdit(turn, edits)) return { handOff, shown: "act" };
  return { handOff, shown: turn.deleted === null ? undefined : "kept" };
}

export function TurnEditAct({
  handOff,
  id,
}: {
  readonly handOff: EditorHandOff;
  readonly id: string;
}): ReactNode {
  const edits = useContext(TurnEditsContext);
  if (edits === undefined) return null;
  return <EditButton handOff={handOff} id={id} onPress={() => edits.open(id)} />;
}

export function TurnEditor({
  handOff,
  turn,
}: {
  readonly handOff: EditorHandOff;
  readonly turn: EditedTurn;
}): ReactNode {
  const edits = useContext(TurnEditsContext);
  if (edits === undefined) return null;
  return (
    <CommentEditor
      body={turn.body}
      box="threads-comment-edit"
      handOff={handOff}
      id={turn.id}
      onLeave={() => edits.open(undefined)}
      owner={edits.owner}
      saveEdit={edits.saveEdit}
    />
  );
}
