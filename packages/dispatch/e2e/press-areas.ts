import type { Page } from "@playwright/test";

export interface PressRead {
  readonly face: { readonly height: number; readonly width: number };
  readonly faults: readonly string[];
  readonly name: string;
  readonly press: { readonly height: number; readonly width: number };
}

export function readPresses(page: Page, selector: string): Promise<PressRead[]> {
  return page.evaluate((selector) => {
    interface Area {
      readonly bottom: number;
      readonly left: number;
      readonly right: number;
      readonly top: number;
    }
    const shown = (area: Area, from: Element | null): Area => {
      let { bottom, left, right, top } = area;
      for (let at = from; at !== null && at !== document.body; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.overflowX === "visible" && style.overflowY === "visible") continue;
        const box = at.getBoundingClientRect();
        bottom = Math.min(bottom, box.bottom);
        left = Math.max(left, box.left);
        right = Math.min(right, box.right);
        top = Math.max(top, box.top);
      }
      return { bottom, left, right, top };
    };
    const pressOf = (control: Element): Area => {
      const face = control.getBoundingClientRect();
      let { bottom, left, right, top } = face;
      for (const side of ["::before", "::after"]) {
        const drawn = getComputedStyle(control, side);
        if (drawn.position !== "absolute" || drawn.content === "none") continue;
        const across = Number.parseFloat(drawn.width);
        const down = Number.parseFloat(drawn.height);
        if (Number.isNaN(across) || Number.isNaN(down)) continue;
        const x = face.left + face.width / 2;
        const y = face.top + face.height / 2;
        left = Math.min(left, x - across / 2);
        right = Math.max(right, x + across / 2);
        top = Math.min(top, y - down / 2);
        bottom = Math.max(bottom, y + down / 2);
      }
      return shown({ bottom, left, right, top }, control);
    };
    const over = (one: Area, other: Area): string | null => {
      const onlyRead = other.right - other.left <= 1 || other.bottom - other.top <= 1;
      if (onlyRead) return null;
      const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
      const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
      return across > 0.5 && down > 0.5 ? `${across.toFixed(1)}x${down.toFixed(1)} px` : null;
    };
    const barOf = (element: Element): Element | null => {
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        if (["fixed", "sticky"].includes(getComputedStyle(at).position)) return at;
      }
      return null;
    };
    const covers = (bar: Element | null, element: Element): boolean => {
      if (bar === null || bar.contains(element)) return false;
      const box = element.getBoundingClientRect();
      const held = bar.getBoundingClientRect();
      const [x, y] = [box.left + box.width / 2, box.top + box.height / 2];
      return x > held.left && x < held.right && y > held.top && y < held.bottom;
    };
    const drawn = (element: Element) =>
      element.getClientRects().length > 0 && getComputedStyle(element).visibility === "visible";
    const nameOf = (element: Element) =>
      (element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 40);

    return [...document.querySelectorAll(selector)].filter(drawn).map((control) => {
      control.scrollIntoView({ behavior: "instant", block: "center", inline: "center" });
      const area = pressOf(control);
      const bar = barOf(control);
      const scrollsUnderABar = (other: Element) =>
        covers(bar, other) || covers(barOf(other), control);
      const faults = new Set<string>();
      for (const other of document.querySelectorAll(
        "button, a[href], input, textarea, select, label"
      )) {
        if (control.contains(other) || other.contains(control)) continue;
        if (!drawn(other) || scrollsUnderABar(other)) continue;
        const meets = over(area, pressOf(other));
        if (meets !== null) faults.add(`meets the press area of "${nameOf(other)}" by ${meets}`);
      }
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const parent = node.parentElement;
        const text = (node.textContent ?? "").trim();
        if (parent === null || text === "" || control.contains(parent)) continue;
        if (parent.closest("script, style, svg") !== null || !drawn(parent)) continue;
        if (scrollsUnderABar(parent)) continue;
        range.selectNodeContents(node);
        for (const box of range.getClientRects()) {
          const covered = over(area, shown(box, parent));
          if (covered !== null) {
            faults.add(`covers the words "${text.slice(0, 24)}" by ${covered}`);
          }
        }
      }
      const face = control.getBoundingClientRect();
      return {
        face: { height: Math.round(face.height), width: Math.round(face.width) },
        faults: [...faults],
        name: nameOf(control),
        press: {
          height: Math.round(area.bottom - area.top),
          width: Math.round(area.right - area.left),
        },
      };
    });
  }, selector);
}
