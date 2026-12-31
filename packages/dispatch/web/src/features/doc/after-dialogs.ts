import { innermostModal, watchModals } from "@legion/design/ui";

const FRAMES_TO_GIVE_THE_FOCUS_BACK = 2;

export function aDialogIsOpen(): boolean {
  return (
    innermostModal() !== null ||
    document.querySelector("dialog[open]") !== null ||
    document.activeElement?.closest('[aria-modal="true"]') != null
  );
}

export function afterTheLastDialog(then: () => void): () => void {
  let frame = 0;
  const wait = (frames: number): void => {
    frame = requestAnimationFrame(() => (frames === 1 ? then() : wait(frames - 1)));
  };
  const changed = (): void => {
    cancelAnimationFrame(frame);
    if (innermostModal() === null) wait(FRAMES_TO_GIVE_THE_FOCUS_BACK);
  };
  const unwatch = watchModals(changed);
  window.addEventListener("close", changed, true);
  return () => {
    cancelAnimationFrame(frame);
    unwatch();
    window.removeEventListener("close", changed, true);
  };
}
