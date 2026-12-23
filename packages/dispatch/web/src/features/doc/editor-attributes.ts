export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  role: "textbox",
} as const;

export const EDITOR_SELECTOR = `[role="${editorAttributes.role}"][aria-label="${editorAttributes["aria-label"]}"]`;

export const EDITOR_BOXES = {
  root: "proof-editor",
  container: "milkdown",
  view: "editor prose ProseMirror",
} as const;
