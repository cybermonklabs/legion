import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { api, apiErrorMessage } from "../../api/client";
import { foldersQuery } from "../../api/queries";
import type { BarActionProps, BarActionRefusal } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import type { Move } from "./folder-tree";
import { FOLDER_WORDS } from "./folder-words";

function useFolderRead(issueKey: string) {
  const queryClient = useQueryClient();
  return () => queryClient.invalidateQueries({ queryKey: foldersQuery(issueKey).queryKey });
}

export interface NameForm {
  readonly onCancel: () => void;
  readonly onSubmit: (name: string) => void;
  readonly open: boolean;
  readonly pending: boolean;
  readonly problem: string | undefined;
  readonly refusal: string | null;
  readonly refusalShownBy: string | undefined;
}

export function useNewFolder({
  issueKey,
  refusal,
}: {
  readonly issueKey: string;
  readonly refusal: BarActionRefusal | undefined;
}): { readonly action: BarActionProps; readonly form: NameForm } {
  const [open, setOpen] = useState(false);
  const submitGuard = useSubmitGuard();
  const readFolders = useFolderRead(issueKey);
  const create = useKeyedWrite({
    inline: true,
    label: (name: string) => `${FOLDER_WORDS.newFolder} ${name}`,
    method: "POST",
    write: (name: string, bounds) =>
      api.createFolder({ issue: issueKey, name, parent_id: null }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: () => {
      setOpen(false);
      return readFolders();
    },
    onError: (error) => {
      if (endedWithoutVerdict(error)) void readFolders();
    },
  });
  const close = () => {
    if (create.isPending) return;
    setOpen(false);
    create.reset();
  };
  return {
    action: {
      icon: PLUS_GLYPH,
      label: FOLDER_WORDS.newFolder,
      onPress: () => (open ? close() : setOpen(true)),
      pending: create.isPending,
      refusal,
    },
    form: {
      onCancel: close,
      onSubmit: (name) => {
        if (name === "" || refusal !== undefined) return;
        submitGuard.guard(() => create.mutate(name));
      },
      open,
      pending: create.isPending,
      problem: create.isError
        ? apiErrorMessage(create.error, "Could not make the folder.")
        : undefined,
      refusal: refusal?.words ?? null,
      refusalShownBy: refusal?.id,
    },
  };
}

export function useRenameFolder(issueKey: string, folder: FolderV2) {
  const [draft, setDraft] = useState<string | undefined>(undefined);
  const submitGuard = useSubmitGuard();
  const readFolders = useFolderRead(issueKey);
  const rename = useKeyedWrite({
    inline: true,
    label: ({ from, name }: { from: FolderV2; name: string }) =>
      `${FOLDER_WORDS.rename} ${from.name} to ${name}`,
    method: "PATCH",
    write: ({ from, name }, bounds) => api.changeFolder(from.id, { name }, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: () => {
      setDraft(undefined);
      return readFolders();
    },
    onError: (error) => {
      if (endedWithoutVerdict(error)) void readFolders();
    },
  });
  return {
    draft,
    open: () => setDraft(folder.name),
    close: () => {
      if (rename.isPending) return;
      setDraft(undefined);
      rename.reset();
    },
    pending: rename.isPending,
    problem: rename.isError
      ? apiErrorMessage(rename.error, "Could not rename the folder.")
      : undefined,
    setDraft,
    submit: () => {
      const name = (draft ?? "").trim();
      if (name === "" || name === folder.name) {
        setDraft(undefined);
        return;
      }
      submitGuard.guard(() => rename.mutate({ from: folder, name }));
    },
  };
}

export function useDeleteFolder(issueKey: string, onDeleted: (folder: FolderV2) => void) {
  const submitGuard = useSubmitGuard();
  const readFolders = useFolderRead(issueKey);
  const remove = useKeyedWrite({
    inline: true,
    label: ({ name }: FolderV2) => `${FOLDER_WORDS.delete} ${name}`,
    method: "DELETE",
    write: ({ id }, bounds) => api.deleteFolder(id, bounds),
    onSettled: () => submitGuard.release(),
    onSuccess: (_answer, folder) => {
      onDeleted(folder);
      return readFolders();
    },
    onError: (error) => {
      if (endedWithoutVerdict(error)) void readFolders();
    },
  });
  return {
    pending: remove.isPending,
    problem: remove.isError
      ? apiErrorMessage(remove.error, "Could not delete the folder.")
      : undefined,
    remove: (folder: FolderV2) => submitGuard.guard(() => remove.mutate(folder)),
  };
}

interface Placement {
  readonly folder: string | null;
  readonly id: string;
  readonly name: string;
}

export function useMoveItems(issueKey: string) {
  const [pending, setPending] = useState(false);
  const [problem, setProblem] = useState<string | undefined>(undefined);
  const readFolders = useFolderRead(issueKey);
  const place = useKeyedWrite({
    inline: true,
    label: ({ name }: Placement) => `${FOLDER_WORDS.move} ${name}`,
    method: "PUT",
    write: ({ folder, id }: Placement, bounds) => api.placeArtifact(id, folder, bounds),
  });
  const nest = useKeyedWrite({
    inline: true,
    label: ({ name }: Placement) => `${FOLDER_WORDS.move} ${name}`,
    method: "PATCH",
    write: ({ folder, id }: Placement, bounds) =>
      api.changeFolder(id, { parent_id: folder }, bounds),
  });
  const move = async (
    plan: Move,
    destination: string | null,
    nameOf: (id: string) => string
  ): Promise<boolean> => {
    if (pending) return false;
    setPending(true);
    setProblem(undefined);
    const sent = await Promise.allSettled([
      ...plan.folders.map((id) => nest.mutateAsync({ folder: destination, id, name: nameOf(id) })),
      ...plan.documents.map((id) =>
        place.mutateAsync({ folder: destination, id, name: nameOf(id) })
      ),
    ]);
    const refused = sent.find((each) => each.status === "rejected");
    try {
      await readFolders();
    } finally {
      setPending(false);
    }
    if (refused === undefined) return true;
    setProblem(apiErrorMessage(refused.reason, "Could not move what you chose."));
    return false;
  };
  return { clearProblem: () => setProblem(undefined), move, pending, problem };
}
