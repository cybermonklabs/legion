import { backdrop80 } from "../../theme/classes";

const lightboxClassName = `fixed inset-0 m-0 h-full max-h-none w-full max-w-none cursor-zoom-out border-0 p-4 ${backdrop80}`;
const lightboxFrameClassName = "flex h-full w-full items-center justify-center";
const lightboxPictureClassName = "max-h-full max-w-full object-contain";

export function isPlainClick(event: MouseEvent): boolean {
  return event.button === 0 && !event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey;
}

export function opensInThisTab(anchor: HTMLAnchorElement): boolean {
  return (anchor.target === "" || anchor.target === "_self") && !anchor.hasAttribute("download");
}

export function openPictureLightbox(
  document: Document,
  src: string,
  caption: string
): HTMLDialogElement | undefined {
  if (document.querySelector('dialog[data-testid="picture-lightbox"]') !== null) {
    return undefined;
  }
  // biome-ignore lint/plugin/native-control: the picture viewer is the browser's own dialog, in the top layer above every other window; the editor opens it from plain DOM code, where no React tree can draw the shared Dialog
  const dialog = document.createElement("dialog");
  dialog.className = lightboxClassName;
  dialog.setAttribute("aria-label", caption === "" ? "Picture" : caption);
  dialog.dataset.testid = "picture-lightbox";
  const frame = document.createElement("div");
  frame.className = lightboxFrameClassName;
  const picture = document.createElement("img");
  picture.className = lightboxPictureClassName;
  picture.setAttribute("alt", caption);
  picture.setAttribute("src", src);
  frame.append(picture);
  dialog.append(frame);
  dialog.addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => dialog.remove());
  document.body.append(dialog);
  dialog.showModal();
  return dialog;
}
