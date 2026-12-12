import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import type { Artifact } from "../../../api/types";
import { QueryError } from "../../../components/QueryError";
import { borderDefault, inputClasses } from "../../../theme/shell-classes";
import { useDialog } from "../../shell/useDialog";
import { CONTROL_LABELS, DOCUMENTS_WORDS, STATE_LINES } from "../page-words";
import {
  type Folder,
  type FolderOperation,
  folderDeleteSummary,
  folderMoveTargets,
} from "./documents-model";
import { type FolderApi, folderQueryKeys, readFolderCollection } from "./folder-api";

export type FolderDialogState =
  | { readonly kind: "create"; readonly parentId: string | null }
  | { readonly kind: "rename"; readonly folder: Folder }
  | { readonly kind: "move-folder"; readonly folder: Folder }
  | {
      readonly kind: "place-document";
      readonly artifact: Pick<Artifact, "id" | "name" | "ref_key">;
      readonly previousFolderId: string | null;
    }
  | { readonly kind: "delete"; readonly folder: Folder };

/** Name form, move destinations, or delete confirmation. No operation changes a row locally. */
export function FolderDialog({
  api,
  dialog,
  folders,
  issueKey,
  onClose,
  onWrite,
  pending,
}: {
  readonly api: FolderApi;
  readonly dialog: FolderDialogState;
  readonly folders: readonly Folder[];
  readonly issueKey: string;
  readonly onClose: () => void;
  readonly onWrite: (operation: FolderOperation) => Promise<boolean>;
  readonly pending: boolean;
}): ReactNode {
  const [name, setName] = useState(dialog.kind === "rename" ? dialog.folder.name : "");
  const close = () => {
    if (!pending) onClose();
  };
  const { containerRef } = useDialog<HTMLDivElement>({ onClose: close, open: true });
  const deleting = dialog.kind === "delete" ? dialog.folder : undefined;
  const children = useQuery({
    enabled: deleting !== undefined,
    queryFn: ({ signal }) => {
      if (deleting === undefined) throw new Error("Delete counts require a folder.");
      return readFolderCollection((page) => api.listEntries(issueKey, deleting.id, page, signal));
    },
    queryKey: [...folderQueryKeys.siblings(issueKey, deleting?.id ?? null), "delete-summary"],
  });
  const summary =
    deleting === undefined || children.data === undefined
      ? undefined
      : folderDeleteSummary(deleting, children.data, folders);
  const submit = async (operation: FolderOperation) => {
    if (!pending && (await onWrite(operation))) onClose();
  };
  const move = dialog.kind === "move-folder" || dialog.kind === "place-document";
  const title =
    dialog.kind === "create"
      ? DOCUMENTS_WORDS.create_folder
      : dialog.kind === "rename"
        ? `${DOCUMENTS_WORDS.rename} ${dialog.folder.name}`
        : dialog.kind === "delete"
          ? `${DOCUMENTS_WORDS.delete} ${dialog.folder.name}?`
          : dialog.kind === "move-folder"
            ? `${DOCUMENTS_WORDS.move} ${dialog.folder.name}`
            : `${DOCUMENTS_WORDS.place_document} ${dialog.artifact.name}`;
  const targets =
    dialog.kind === "move-folder" ? folderMoveTargets(folders, dialog.folder.id) : folders;
  return (
    <div
      aria-busy={pending || undefined}
      aria-label={title}
      aria-modal="true"
      className={`my-3 space-y-3 rounded-lg border p-4 ${borderDefault}`}
      data-pending={pending || undefined}
      ref={containerRef}
      role="dialog"
    >
      <h3 className="break-words font-semibold">{title}</h3>
      {dialog.kind === "create" || dialog.kind === "rename" ? (
        <form
          aria-label={title}
          className="flex flex-wrap items-end gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            if (name.trim() === "") return;
            void submit(
              dialog.kind === "create"
                ? { kind: "create", name, parentId: dialog.parentId }
                : { folder: dialog.folder, kind: "rename", name }
            );
          }}
        >
          <label className="flex min-w-0 flex-1 flex-col gap-1">
            {DOCUMENTS_WORDS.folder_name}
            <input
              className={`min-h-11 min-w-0 rounded border px-2 ${inputClasses(true)}`}
              onChange={(event) => setName(event.currentTarget.value)}
              readOnly={pending}
              required
              value={name}
            />
          </label>
          <button aria-busy={pending || undefined} disabled={pending} type="submit">
            {dialog.kind === "create" ? DOCUMENTS_WORDS.create : DOCUMENTS_WORDS.save}
          </button>
        </form>
      ) : move ? (
        <div
          aria-label={DOCUMENTS_WORDS.move_to_folder}
          className="flex flex-col items-start gap-2"
          role="menu"
        >
          {[null, ...targets].map((folder) => (
            <button
              disabled={pending}
              key={folder?.id ?? "root"}
              onClick={() => {
                const id = folder?.id ?? null;
                void submit(
                  dialog.kind === "move-folder"
                    ? { folder: dialog.folder, kind: "move-folder", parentId: id }
                    : {
                        artifact: dialog.artifact,
                        folderId: id,
                        kind: "place-document",
                        previousFolderId: dialog.previousFolderId,
                      }
                );
              }}
              role="menuitem"
              type="button"
            >
              {folder?.name ?? DOCUMENTS_WORDS.top_level}
            </button>
          ))}
        </div>
      ) : dialog.kind === "delete" ? (
        <>
          {children.isError ? (
            <QueryError
              error={children.error}
              message={STATE_LINES.canonical_folder_contents_failed}
              onRetry={() => void children.refetch()}
              retrying={children.isFetching}
            />
          ) : summary === undefined ? (
            <p role="status">{STATE_LINES.canonical_folder_counting}</p>
          ) : (
            <p>
              {DOCUMENTS_WORDS.delete_only} “{dialog.folder.name}”. {DOCUMENTS_WORDS.move}{" "}
              {summary.folders} {DOCUMENTS_WORDS.direct_child_folders} {summary.documents}{" "}
              {DOCUMENTS_WORDS.documents_to} {summary.destination}.{" "}
              {STATE_LINES.canonical_delete_resources_kept}{" "}
              {STATE_LINES.canonical_delete_parents_kept}
            </p>
          )}
          <button
            aria-busy={pending || undefined}
            disabled={pending || summary === undefined || children.isError}
            onClick={() => {
              if (summary !== undefined) {
                void submit({ folder: dialog.folder, kind: "delete", summary });
              }
            }}
            type="button"
          >
            {DOCUMENTS_WORDS.confirm_delete}
          </button>
        </>
      ) : null}
      <button disabled={pending} onClick={close} type="button">
        {CONTROL_LABELS.cancel}
      </button>
    </div>
  );
}
