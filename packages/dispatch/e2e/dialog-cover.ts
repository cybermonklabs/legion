import { expect, type Locator } from "@playwright/test";

export interface DialogCover {
  readonly backdrop: string;
  readonly cutBy: readonly string[];
  readonly over: readonly string[];
  readonly readable: readonly string[];
}

const COVERED: DialogCover = { backdrop: "the window", cutBy: [], over: [], readable: [] };

export function readCover(dialog: Locator): Promise<DialogCover> {
  return dialog.evaluate((popup) => {
    const name = (element: Element) =>
      `${element.tagName.toLowerCase()}${element.id === "" ? "" : `#${element.id}`}.${[
        ...element.classList,
      ]
        .slice(0, 4)
        .join(".")}`;
    const backdrop = [...(popup.parentElement?.children ?? [])].find((element) =>
      [...element.classList].some((part) => part.startsWith("bg-backdrop/"))
    );
    const width = window.innerWidth;
    const height = window.innerHeight;
    const box = backdrop?.getBoundingClientRect();
    const covers =
      box !== undefined &&
      Math.abs(box.left) <= 1 &&
      Math.abs(box.top) <= 1 &&
      Math.abs(box.right - width) <= 1 &&
      Math.abs(box.bottom - height) <= 1;
    const cutBy: string[] = [];
    for (let at = popup.parentElement; at !== null; at = at.parentElement) {
      const style = getComputedStyle(at);
      const cuts = [
        style.transform !== "none" ? `transform ${style.transform}` : null,
        style.filter !== "none" ? `filter ${style.filter}` : null,
        style.backdropFilter !== "none" && style.backdropFilter !== ""
          ? `backdrop-filter ${style.backdropFilter}`
          : null,
        style.perspective !== "none" ? `perspective ${style.perspective}` : null,
        /paint|layout|strict|content/u.test(style.contain) ? `contain ${style.contain}` : null,
        /transform|filter|perspective/u.test(style.willChange)
          ? `will-change ${style.willChange}`
          : null,
      ].filter((cut) => cut !== null);
      if (cuts.length > 0) cutBy.push(`${name(at)}: ${cuts.join(", ")}`);
    }
    const over: string[] = [];
    const steps = 8;
    for (let column = 0; column <= steps; column += 1) {
      for (let row = 0; row <= steps; row += 1) {
        const x = Math.min(width - 2, Math.max(1, (width * column) / steps));
        const y = Math.min(height - 2, Math.max(1, (height * row) / steps));
        const hit = document.elementFromPoint(x, y);
        if (hit === null || hit === backdrop || popup.contains(hit)) continue;
        over.push(`${Math.round(x)},${Math.round(y)}: ${name(hit)}`);
      }
    }
    const control = 'a[href], button, input, select, textarea, [tabindex]:not([tabindex="-1"])';
    const notRead = '[aria-hidden="true"], [inert], [aria-live], [data-base-ui-focus-guard]';
    const readable: string[] = [];
    for (const element of document.body.querySelectorAll("*")) {
      if (popup.contains(element) || element.closest(notRead) !== null) continue;
      const ownText = [...element.childNodes].some(
        (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
      );
      if (ownText || (!element.contains(popup) && element.matches(control))) {
        readable.push(`${name(element)} ${(element.textContent ?? "").trim().slice(0, 40)}`);
      }
    }
    return {
      backdrop: covers ? "the window" : `${JSON.stringify(box)} in ${width}x${height}`,
      cutBy,
      over,
      readable: readable.slice(0, 12),
    };
  });
}

export async function expectCoversWindow(dialog: Locator, where: string): Promise<void> {
  await expect(dialog).toBeVisible();
  expect(await readCover(dialog), `${where}: the dialog's cover`).toEqual(COVERED);
}
