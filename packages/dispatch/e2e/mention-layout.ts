import { expect, type Locator } from "@playwright/test";
import { highlightedRow } from "./ref-picker";

interface LayoutReads {
  optionLayouts: number;
  heightWrites: number;
  autoWrites: number;
  scrollReads: number;
  resetReads: number;
}

interface MentionLayoutProbe {
  read: () => LayoutReads;
  reset: () => void;
  restore: () => void;
}

declare global {
  interface Window {
    __dispatchMentionLayout?: MentionLayoutProbe;
  }
}

/** Counts placement attempts at their first geometry read: an active option's `getClientRects`
 *  in any list with this field's controlled id, including a list shown again, whichever box
 *  inside it holds its options. Every native read and write reaches the browser unchanged. The
 *  probe neither supplies geometry nor scrolls a row. */
export async function measureMentionLayout(field: Locator) {
  await field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Comment is not a textarea");
    const list = document.getElementById(element.getAttribute("aria-controls") ?? "");
    if (list?.getAttribute("role") !== "listbox") throw new Error("Comment controls no picker");
    const listId = list.id;
    if (window.__dispatchMentionLayout !== undefined)
      throw new Error("Layout probe already exists");
    const scrollHeight = Object.getOwnPropertyDescriptor(Element.prototype, "scrollHeight")?.get;
    if (scrollHeight === undefined) throw new Error("The browser has no scrollHeight getter");
    const originalScroll = Object.getOwnPropertyDescriptor(element, "scrollHeight");
    const clientRects = Element.prototype.getClientRects;
    const counts: LayoutReads = {
      autoWrites: 0,
      heightWrites: 0,
      optionLayouts: 0,
      resetReads: 0,
      scrollReads: 0,
    };
    Element.prototype.getClientRects = function () {
      if (
        this.getAttribute("role") === "option" &&
        this.getAttribute("aria-selected") === "true" &&
        this.closest('[role="listbox"]')?.id === listId
      ) {
        counts.optionLayouts++;
      }
      return clientRects.call(this);
    };
    Object.defineProperty(element, "scrollHeight", {
      configurable: true,
      get: () => {
        counts.scrollReads++;
        if (element.style.height === "auto") counts.resetReads++;
        return scrollHeight.call(element);
      },
    });
    const heightOf = (style: string | null) =>
      style?.match(/(?:^|;)\s*height:\s*([^;]+)/u)?.[1]?.trim() ?? "";
    const recordWrites = (records: MutationRecord[]) => {
      for (let index = 0; index < records.length; index++) {
        const before = heightOf(records[index]?.oldValue ?? null);
        const after = heightOf(
          index + 1 < records.length
            ? (records[index + 1]?.oldValue ?? null)
            : element.getAttribute("style")
        );
        if (before === after) continue;
        counts.heightWrites++;
        if (after === "auto") counts.autoWrites++;
      }
    };
    const writes = new MutationObserver(recordWrites);
    writes.observe(element, { attributeFilter: ["style"], attributeOldValue: true });
    window.__dispatchMentionLayout = {
      read: () => {
        recordWrites(writes.takeRecords());
        return { ...counts };
      },
      reset: () => {
        recordWrites(writes.takeRecords());
        counts.autoWrites = 0;
        counts.heightWrites = 0;
        counts.optionLayouts = 0;
        counts.resetReads = 0;
        counts.scrollReads = 0;
      },
      restore: () => {
        writes.disconnect();
        Element.prototype.getClientRects = clientRects;
        if (originalScroll === undefined) Reflect.deleteProperty(element, "scrollHeight");
        else Object.defineProperty(element, "scrollHeight", originalScroll);
        delete window.__dispatchMentionLayout;
      },
    };
  });
  const page = field.page();
  return {
    read: () =>
      page.evaluate(() => {
        const value = window.__dispatchMentionLayout;
        if (value === undefined) throw new Error("The mention layout probe is not installed");
        return value.read();
      }),
    reset: () =>
      page.evaluate(() => {
        const value = window.__dispatchMentionLayout;
        if (value === undefined) throw new Error("The mention layout probe is not installed");
        value.reset();
      }),
    restore: () => page.evaluate(() => window.__dispatchMentionLayout?.restore()),
  };
}

/** The actual selected option, including its id, order and position inside its own scrollport.
 *  Geometry reads here bypass no runtime behavior and never move the option into view. */
export function selectedPickerGeometry(list: Locator) {
  return list.evaluate((element) => {
    const options = [...element.querySelectorAll<HTMLElement>('[role="option"]')];
    const selected = options.filter((option) => option.getAttribute("aria-selected") === "true");
    if (selected.length !== 1 || selected[0] === undefined) {
      throw new Error(`Expected one selected option, found ${selected.length}`);
    }
    const row = selected[0];
    const box = element.getBoundingClientRect();
    const active = row.getBoundingClientRect();
    const top = box.top + element.clientTop;
    const bottom = top + element.clientHeight;
    return {
      bottom: active.bottom,
      height: active.height,
      id: row.id,
      index: options.indexOf(row),
      portHeight: element.clientHeight,
      prefixHeight: active.top - top + element.scrollTop,
      scrollTop: element.scrollTop,
      top: active.top,
      visible: active.top >= top - 1 && active.bottom <= bottom + 1,
    };
  });
}

/** A real fitted textarea, including its natural overflow and the CSS height cap. */
export function mentionFieldGeometry(field: Locator) {
  return field.evaluate((element) => {
    if (!(element instanceof HTMLTextAreaElement)) throw new Error("Comment is not a textarea");
    return {
      clientHeight: element.clientHeight,
      height: element.getBoundingClientRect().height,
      inlineHeight: element.style.height,
      maxHeight: Number.parseFloat(getComputedStyle(element).maxHeight),
      scrollHeight: element.scrollHeight,
      width: element.clientWidth,
    };
  });
}

/** Checks both the field's control and the list's real selection, without scrolling either. */
export async function expectPickerSelection(
  field: Locator,
  list: Locator,
  id: string,
  index: number
) {
  await expect(field).toHaveAttribute("aria-activedescendant", id);
  await expect.poll(() => selectedPickerGeometry(list)).toMatchObject({ id, index, visible: true });
  await expect(highlightedRow(list)).toBeInViewport({ ratio: 1 });
}
