import { DIALOG_FRAME_CLASS } from "../components/recipes";

export interface DomDialogFrameOptions {
  role?: "dialog" | "alertdialog";
  modal?: boolean;
  title?: string;
  ariaLabel?: string;
  className?: string;
}

export interface DomDialogFrameParts {
  root: HTMLDivElement;
  title?: HTMLElement;
  body: HTMLDivElement;
  status: HTMLDivElement;
  actions: HTMLDivElement;
}

let nextDialogId = 0;

/** Groups the title, body, status and actions; the host owns focus and dismissal. */
export function createDialogFrame(
  doc: Document,
  options: DomDialogFrameOptions
): DomDialogFrameParts {
  const root = doc.createElement("div");
  const layer = options.modal === false ? "z-popup" : "z-modal";
  const own = `${DIALOG_FRAME_CLASS} ${layer}`;
  root.className = options.className ? `${own} ${options.className}` : own;
  root.setAttribute("role", options.role ?? "dialog");
  root.setAttribute("data-anchored-panel", "");
  if (options.modal !== false) root.setAttribute("aria-modal", "true");
  const title = options.title === undefined ? undefined : doc.createElement("h2");
  if (title) {
    title.id = `design-dialog-${++nextDialogId}-title`;
    title.textContent = options.title ?? "";
    title.className = "type-title text-text";
    root.setAttribute("aria-labelledby", title.id);
    root.append(title);
  } else if (options.ariaLabel !== undefined) {
    root.setAttribute("aria-label", options.ariaLabel);
  }
  const body = doc.createElement("div");
  body.className = "flex min-w-0 flex-col gap-2";
  const status = doc.createElement("div");
  status.className = "type-meta text-text-muted";
  status.setAttribute("role", "status");
  const actions = doc.createElement("div");
  actions.className = "flex flex-wrap items-center justify-end gap-2";
  root.append(body, status, actions);
  return { root, title, body, status, actions };
}

export interface DomModalDialogOptions {
  ariaLabel: string;
  className?: string;
}

/** Creates a native top-layer `<dialog>` element on the modal z-layer for non-React hosts. */
export function createModalDialog(
  doc: Document,
  options: DomModalDialogOptions
): HTMLDialogElement {
  const dialog = doc.createElement("dialog");
  dialog.setAttribute("aria-label", options.ariaLabel);
  dialog.className = options.className ? `z-modal ${options.className}` : "z-modal";
  return dialog;
}
