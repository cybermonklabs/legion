import type { Actor } from "@legion/contracts";
import type { DispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import { Button } from "@legion/design/ui";
import { type MutationKey, type QueryClient, useQueryClient } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { onRemoveReaderReads } from "../../api/query-client";
import { ownStopOf } from "../../components/focus-place";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { dangerText, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import type { PostDeletion } from "../refs/post-marks";
import type { ComposerOwner } from "./composer-model";
import { composerNameOf } from "./composer-names";
import { useHeldSend, useHeldSends, useHeldSendsUnder } from "./held-sends";
import { MentionComposer } from "./MentionComposer";
import type { SaveCommentEdit } from "./send-request";
import { useUnsentDrafts } from "./unsent-drafts";

const COMMENT_EDIT_SEND_KEY: MutationKey = ["comment-edit"];

export function commentEditKey(id: string): MutationKey {
  return [...COMMENT_EDIT_SEND_KEY, id];
}

interface EditedPost {
  readonly author: Actor | undefined;
  readonly deleted: PostDeletion | null;
  readonly id: string;
}

export interface EditRule {
  readonly closed: boolean;
  readonly saving: string | undefined;
  readonly viewer: string | undefined;
}

export function offersEdit(post: EditedPost, { closed, saving, viewer }: EditRule): boolean {
  return (
    saving === undefined &&
    !closed &&
    post.deleted === null &&
    post.author?.kind === "user" &&
    post.author.id === viewer
  );
}

export function useEditing(
  editingId: string | undefined
): (post: Pick<EditedPost, "deleted" | "id">) => boolean {
  const held = useHeldSendsUnder(COMMENT_EDIT_SEND_KEY);
  return useCallback(
    (post) =>
      post.deleted === null &&
      (editingId === post.id || held.some((send) => send.request.edit?.id === post.id)),
    [editingId, held]
  );
}

export function useCommentEditSave(editComment: SaveCommentEdit) {
  const [savingCommentEditId, setSavingCommentEditId] = useState<string>();
  const onEdit = useCallback<SaveCommentEdit>(
    async (id, save) => {
      setSavingCommentEditId(id);
      try {
        return await editComment(id, save);
      } finally {
        setSavingCommentEditId(undefined);
      }
    },
    [editComment]
  );
  return { onEdit, savingCommentEditId };
}

interface OpenEditors {
  readonly heard: Set<() => void>;
  readonly open: Map<string, string>;
}

const openEditorsOf = new WeakMap<QueryClient, OpenEditors>();

onRemoveReaderReads((client) => openEditorsOf.delete(client));

function editorsOf(client: QueryClient): OpenEditors {
  let editors = openEditorsOf.get(client);
  if (editors === undefined) {
    editors = { heard: new Set(), open: new Map() };
    openEditorsOf.set(client, editors);
  }
  return editors;
}

export function useOpenEditor(
  scope: string
): readonly [string | undefined, (id: string | undefined) => void] {
  const editors = editorsOf(useQueryClient());
  const listen = useCallback(
    (heard: () => void) => {
      editors.heard.add(heard);
      return () => {
        editors.heard.delete(heard);
      };
    },
    [editors]
  );
  const open = useSyncExternalStore(listen, () => editors.open.get(scope));
  const setOpen = useCallback(
    (id: string | undefined) => {
      if (id === undefined) editors.open.delete(scope);
      else editors.open.set(scope, id);
      for (const heard of editors.heard) heard();
    },
    [editors, scope]
  );
  return [open, setOpen];
}

export function EditButton({
  handOff,
  id,
  onPress,
}: {
  handOff: EditorHandOff;
  id: string;
  onPress: () => void;
}): ReactNode {
  return (
    <Button
      data-comment-edit={id}
      onClick={() => {
        handOff.opened.current = true;
        onPress();
      }}
      variant="link"
    >
      Edit
    </Button>
  );
}

export interface EditorHandOff {
  readonly closed: RefObject<boolean>;
  readonly left: RefCallback<HTMLElement>;
  readonly opened: RefObject<boolean>;
}

export function useEditorHandOff(place: () => HTMLElement | null): EditorHandOff {
  const closed = useRef(false);
  const opened = useRef(false);
  const left = useFocusHandOff((editor) => {
    const returned = place();
    if (returned === null) return undefined;
    return (
      returned.querySelector<HTMLElement>(
        `[data-comment-edit="${editor.dataset.commentEditor}"]`
      ) ?? ownStopOf(returned)
    );
  }, closed);
  return { closed, left, opened };
}

function takeOpened(handOff: EditorHandOff): boolean {
  const pressed = handOff.opened.current;
  handOff.opened.current = false;
  return pressed;
}

export function CommentEditor({
  body,
  box,
  handOff,
  id,
  onLeave,
  owner,
  palette,
  saveEdit,
}: {
  readonly body: string;
  readonly box: DispatchWritingBox;
  readonly handOff?: EditorHandOff;
  readonly id: string;
  readonly onLeave: (byReader: boolean) => void;
  readonly owner: ComposerOwner;
  readonly palette?: ComponentProps<typeof MentionComposer>["palette"];
  readonly saveEdit: SaveCommentEdit;
}): ReactNode {
  const composer = (
    <MentionComposer
      autoFocus={handOff !== undefined}
      box={box}
      edit={{ body, id }}
      kind="comment"
      mutationKey={commentEditKey(id)}
      onClose={(byReader) => {
        if (handOff !== undefined) handOff.closed.current = byReader;
        onLeave(byReader);
      }}
      onSent={() => {
        if (handOff !== undefined) handOff.closed.current = true;
        onLeave(false);
      }}
      owner={owner}
      palette={palette}
      saveEdit={saveEdit}
      takeAutoFocus={handOff === undefined ? undefined : () => takeOpened(handOff)}
    />
  );
  if (handOff === undefined) return composer;
  return (
    <div className="contents" data-comment-editor={id} ref={handOff.left}>
      {composer}
    </div>
  );
}

export function DeletedCommentEdit({ commentId }: { commentId: string }): ReactNode {
  const mutationKey = commentEditKey(commentId);
  const store = useHeldSends();
  const held = useHeldSend(mutationKey);
  const unsent = useUnsentDrafts();
  const { copy, status } = useCopyFeedback();
  const name = composerNameOf(mutationKey);
  const kept = unsent
    .useAway(name)
    .find((away) => away.replyTo === null && away.anchor === undefined);
  const refused = held?.status === "refused" ? held : undefined;
  const draft = refused?.draft.draft ?? (held === undefined ? kept?.draft : undefined);
  if (draft === undefined) return null;
  return (
    <div className="mt-2 space-y-2">
      <div className={`space-y-1 text-sm ${textMutedOnSurfaceMuted}`} role="status">
        <p>
          This comment was deleted, and Dispatch saves no edit of a deleted comment. Your unsaved
          edit is kept in this browser.
        </p>
        {status === "copied" ? <p>Your edit is copied.</p> : null}
        {typeof status === "object" ? (
          <p className={dangerText}>
            Your edit was not copied: this browser refused the clipboard. It is still kept here.
          </p>
        ) : null}
      </div>
      <div className="flex flex-wrap gap-3 xl:any-pointer-coarse:gap-y-6 xl:any-pointer-coarse:pb-3">
        <Button onClick={() => copy(draft.body)} variant="link">
          Copy my edit
        </Button>
        <Button
          onClick={() => {
            if (refused !== undefined) store.discard(mutationKey);
            else unsent.forgetAway(name, { anchor: undefined, replyTo: null });
          }}
          variant="link-danger"
        >
          Discard my edit
        </Button>
      </div>
    </div>
  );
}
