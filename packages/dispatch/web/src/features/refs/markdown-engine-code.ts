import type * as Headless from "@legion/proof-editor/headless";

import type * as Serializer from "./markdown-serializer";

export function loadMarkdownEngineCode(): Promise<[typeof Headless, typeof Serializer]> {
  return Promise.all([import("@legion/proof-editor/headless"), import("./markdown-serializer")]);
}
