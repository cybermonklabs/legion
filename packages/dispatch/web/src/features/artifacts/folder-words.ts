export const FOLDER_WORDS = {
  cancel: "Cancel",
  chooserSearch: "Find a folder",
  choose: "Choose where to move it.",
  clear: "Clear",
  create: "Create",
  creating: "Creating…",
  delete: "Delete",
  deleting: "Deleting…",
  drop: "Drop here to move to the top of the list.",
  empty: "This folder is empty.",
  folderGone: "That folder is gone.",
  folderName: "Folder name",
  foldersNotLoaded: "Could not load folders.",
  more: "More actions",
  move: "Move",
  moving: "Moving…",
  newFolder: "New folder",
  noFolder: "No folder has that name.",
  rename: "Rename",
  save: "Save",
  saving: "Saving…",
  selection: "Selected documents and folders",
  top: "Top of the list",
  where: "Move to",
} as const;

function some(count: number, one: string): string {
  return `${count} ${one}${count === 1 ? "" : "s"}`;
}

export function itemWords({ documents, folders }: { documents: number; folders: number }): string {
  if (documents === 0 && folders === 0) return "Empty";
  if (folders === 0) return some(documents, "document");
  if (documents === 0) return some(folders, "folder");
  return `${some(folders, "folder")} and ${some(documents, "document")}`;
}

export const moveTitle = (items: { documents: number; folders: number }) =>
  `Move ${itemWords(items)}`;

export const pathWords = (path: readonly string[]) =>
  path.length === 0 ? FOLDER_WORDS.top : path.join(" / ");

export const inPath = (path: readonly string[]) =>
  path.length === 0 ? "At the top of the list" : `In ${pathWords(path)}`;

export const selectWords = (name: string) => `Select ${name}`;

export const dragWords = (name: string) => `Drag ${name} into a folder`;
