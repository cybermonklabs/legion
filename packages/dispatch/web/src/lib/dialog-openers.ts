import { PANEL_ATTRIBUTE } from "../components/panel-attribute";

const dialogOpeners = new WeakMap<Element, () => Element | null>();

export function registerDialogOpener(dialog: Element, read: () => Element | null): void {
  dialogOpeners.set(dialog, read);
}

export function forgetDialogOpener(dialog: Element): void {
  dialogOpeners.delete(dialog);
}

function dialogOpenerAround(element: Element): Element | null {
  for (let around: Element | null = element; around !== null; around = around.parentElement) {
    const read = dialogOpeners.get(around);
    if (read !== undefined) return read();
  }
  return null;
}

function panelTriggerOf(control: Element | null): Element | null {
  const panel = control?.closest(`[${PANEL_ATTRIBUTE}]`);
  if (panel == null || panel.id === "") return control;
  return document.querySelector(`[aria-controls~="${CSS.escape(panel.id)}"]`) ?? control;
}

export function dialogOpenersOf(element: Element): Element[] {
  const openers: Element[] = [];
  let opener = panelTriggerOf(dialogOpenerAround(element));
  while (opener !== null && !openers.includes(opener)) {
    openers.push(opener);
    opener = panelTriggerOf(dialogOpenerAround(opener));
  }
  return openers;
}

export function controlBehind(root: Element | null, element: Element | null): Element | null {
  if (root === null || element === null || root.contains(element)) return element;
  return dialogOpenersOf(element).find((opener) => root.contains(opener)) ?? element;
}

export function focusedControlFor(root: Element): Element | null {
  return controlBehind(root, panelTriggerOf(document.activeElement));
}
