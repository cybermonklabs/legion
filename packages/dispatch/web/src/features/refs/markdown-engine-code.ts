import type * as Headless from "@legion/proof-editor/headless";

import type * as Serializer from "./markdown-serializer";
import type * as TablePart from "./markdown-table-post-host";

let loadingTablePart: Promise<typeof TablePart | undefined> | undefined;
let readyTablePart: typeof TablePart | undefined;

export function loadTablePart(): Promise<typeof TablePart | undefined> {
  loadingTablePart ??= import("./markdown-table-post-host").then(
    (part) => {
      readyTablePart = part;
      return part;
    },
    (error: unknown) => {
      loadingTablePart = undefined;
      console.error("Rendering Markdown without table frames", error);
      return undefined;
    }
  );
  return loadingTablePart;
}

export function loadedTablePart(): typeof TablePart | undefined {
  return readyTablePart;
}

export function loadMarkdownEngineCode(): Promise<[typeof Headless, typeof Serializer]> {
  void loadTablePart();
  return Promise.all([import("@legion/proof-editor/headless"), import("./markdown-serializer")]);
}
