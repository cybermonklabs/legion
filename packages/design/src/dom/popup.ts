import { POPUP_SURFACE } from "../ui/list-row";

const ROOM = {
  form: "p-4",
  line: "px-3 py-2",
} as const;

export function createPopup<Tag extends "div" | "form">(
  doc: Document,
  options: { readonly tag: Tag; readonly room: keyof typeof ROOM }
): HTMLElementTagNameMap[Tag] {
  const popup = doc.createElement(options.tag);
  popup.className = `${POPUP_SURFACE} ${ROOM[options.room]}`;
  return popup;
}
