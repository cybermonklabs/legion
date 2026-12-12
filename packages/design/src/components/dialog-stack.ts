import { tellPanelsDialogOpens } from "./panel-nesting";

export const openDialogs = new Set<HTMLElement | null>();

function innermostOpenDialog(): HTMLElement | null | undefined {
  let innermost: HTMLElement | null | undefined;
  for (const container of openDialogs) {
    const containerIsAncestorOfInnermost =
      container !== null &&
      innermost !== null &&
      innermost !== undefined &&
      container.contains(innermost);
    if (innermost === undefined || !containerIsAncestorOfInnermost) {
      innermost = container;
    }
  }
  return innermost;
}

/** Whether a dialog is open. */
export function dialogOpen(): boolean {
  return openDialogs.size > 0;
}

/** Records a foundation dialog in the open-dialog stack and notifies open panels. */
export function registerOpenDialog(container: HTMLElement): () => void {
  tellPanelsDialogOpens(container);
  openDialogs.add(container);
  return () => {
    openDialogs.delete(container);
  };
}

/** Page adapters such as selection shortcuts act only in the foremost open dialog. */
export function isInnermostDialog(container: HTMLElement | null): boolean {
  return container !== null && innermostOpenDialog() === container;
}

/** Marks an ancestor element that takes focus when a dialog's original opener unmounts. */
export const DIALOG_RETURN_ATTRIBUTE = "data-dialog-return";

/** Whether an open dialog stands inside one of `layers`. */
export function dialogOpenWithin(layers: Iterable<Element | null>): boolean {
  for (const layer of layers) {
    if (layer === null) continue;
    for (const container of openDialogs) {
      if (container !== null && layer.contains(container)) return true;
    }
  }
  return false;
}
