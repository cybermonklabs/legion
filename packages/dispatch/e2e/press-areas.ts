import { expect, type Locator } from "@playwright/test";

export async function expectClearPresses(controls: Locator, where: string): Promise<void> {
  const read = await readPresses(controls);
  expect(read, `the controls read ${where}`).not.toHaveLength(0);
  for (const { face, faults, name, press } of read) {
    const size = `"${name}", ${face.width}x${face.height} px, ${where}`;
    expect
      .soft(Math.min(press.height, press.width), `the press of ${size}`)
      .toBeGreaterThanOrEqual(44);
    expect.soft(faults, `what the press of ${size} lies over`).toEqual([]);
  }
}

interface Size {
  readonly height: number;
  readonly width: number;
}

type LeastPress = Size & { readonly acceptMinimum?: true };

export interface PressRead {
  readonly face: Size;
  readonly faults: readonly string[];
  readonly name: string;
  readonly press: Size;
}

export interface FreePressRead extends PressRead {
  readonly free: Size;
}

interface AskedOfPresses {
  readonly cover?: string | undefined;
}

export const TOUCH_PRESS = { height: 44, width: 44 } as const;

export function faultsBesideOwnCorners({ faults, name }: PressRead): string[] {
  return faults.filter((fault) => !fault.endsWith(` lands on "${name}"`));
}

export function readPresses(
  controls: Locator,
  asked: AskedOfPresses & { readonly least: LeastPress }
): Promise<FreePressRead[]>;
export function readPresses(controls: Locator, asked?: AskedOfPresses): Promise<PressRead[]>;
export function readPresses(
  controls: Locator,
  asked: AskedOfPresses & { readonly least?: LeastPress } = {}
): Promise<(PressRead & Partial<FreePressRead>)[]> {
  return controls.evaluateAll((all, { cover, least }) => {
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
    const wholePress = (control: Element): Area => {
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
      return { bottom, left, right, top };
    };
    const pressOf = (control: Element) => shown(wholePress(control), control);
    const over = (one: Area, other: Area): Area | null => {
      const onlyRead = other.right - other.left <= 1 || other.bottom - other.top <= 1;
      const both = {
        bottom: Math.min(one.bottom, other.bottom),
        left: Math.max(one.left, other.left),
        right: Math.min(one.right, other.right),
        top: Math.max(one.top, other.top),
      };
      const lies = both.right - both.left > 0.5 && both.bottom - both.top > 0.5;
      return lies && !onlyRead ? both : null;
    };
    const sizeOf = ({ bottom, left, right, top }: Area) =>
      `${(right - left).toFixed(1)}x${(bottom - top).toFixed(1)} px`;
    const known = (element: Element | null) =>
      cover !== undefined && (element?.closest(cover) ?? null) !== null;
    const paints = (element: Element) =>
      !/^rgba\(|\//.test(getComputedStyle(element).backgroundColor);
    const seenAt = (where: Area, control: Element, other: Element): boolean => {
      const [x, y] = [(where.left + where.right) / 2, (where.top + where.bottom) / 2];
      for (const at of document.elementsFromPoint(x, y)) {
        if (control.contains(at)) continue;
        if (other.contains(at)) return true;
        if (!at.contains(other) && paints(at)) return false;
      }
      return true;
    };
    const drawn = (element: Element) =>
      element.getClientRects().length > 0 && element.checkVisibility({ visibilityProperty: true });
    const freeOf = (control: Element, area: Area, room: LeastPress) => {
      const fits = ({ height, width }: Size) =>
        Math.min(1, height / room.height, width / room.width);
      const [left, top] = [Math.floor(area.left) - 1, Math.floor(area.top) - 1];
      const across = Math.ceil(area.right) + 1 - left;
      const down = Math.floor(area.bottom) - top + 1;
      const hitsControl = (x: number, y: number): boolean => {
        const hit = document.elementFromPoint(left + x, top + y);
        return hit !== null && control.contains(hit);
      };
      const largest = (across: number, down: number, hits: (x: number, y: number) => boolean) => {
        const above = Array.from({ length: across }, () => 0);
        let free = { height: 0, width: 0 };
        for (let y = 0; y < down; y += 1) {
          for (let x = 0; x < across; x += 1) {
            above[x] = hits(x, y) ? (above[x] ?? 0) + 1 : 0;
          }
          const open: { from: number; height: number }[] = [];
          for (let to = 0; to <= across; to += 1) {
            const height = above[to] ?? 0;
            let from = to;
            for (let at = open.at(-1); at !== undefined && at.height >= height; at = open.at(-1)) {
              const here = { height: at.height, width: to - at.from };
              const better = fits(here) - fits(free);
              if (
                better > 0 ||
                (better === 0 && here.height * here.width > free.height * free.width)
              ) {
                free = here;
              }
              from = at.from;
              open.pop();
            }
            open.push({ from, height });
          }
        }
        return free;
      };
      if (room.acceptMinimum) {
        const width = Math.ceil(room.width);
        const height = Math.ceil(room.height);
        if (width > 0 && height > 0 && width <= across && height <= down) {
          const firstX = Math.floor((across - width) / 2);
          const firstY = Math.floor((down - height) / 2);
          const samples = new Uint8Array(width * height);
          let clear = true;
          for (let y = 0; y < height && clear; y += 1) {
            for (let x = 0; x < width; x += 1) {
              if (!hitsControl(firstX + x, firstY + y)) {
                clear = false;
                break;
              }
              samples[y * width + x] = 1;
            }
          }
          // The exact scan of these sampled points treats the rest as covered. A rectangle
          // that fits here also fits the full pixel grid. A miss still needs the full scan.
          const checked = largest(width, height, (x, y) => samples[y * width + x] === 1);
          if (clear !== (fits(checked) === 1)) {
            throw new Error("the centered press rectangle disagrees with the exact scan");
          }
          if (clear) {
            const exact = largest(across, down, hitsControl);
            if (fits(checked) !== fits(exact)) {
              throw new Error("the centered press rectangle disagrees with the full exact scan");
            }
            console.info("press minimum oracle centered", location.pathname + location.search);
            return checked;
          }
        }
      }
      if (room.acceptMinimum) console.info("press minimum oracle fallback", location.pathname + location.search);
      return largest(across, down, hitsControl);
    };
    const nameOf = (element: Element) =>
      (element.getAttribute("aria-label") ?? element.textContent ?? "").trim().slice(0, 40);

    return all.filter(drawn).map((control) => {
      const beside = control.getBoundingClientRect().left - wholePress(control).left;
      control.style.scrollMarginInline = `${beside + 2}px`;
      control.scrollIntoView({ behavior: "instant", block: "center", inline: "end" });
      control.style.scrollMarginInline = "";
      const area = pressOf(control);
      const faults = new Set<string>();
      const [across, down] = [control.clientLeft + 1, control.clientTop + 1];
      for (const x of [area.left + across, (area.left + area.right) / 2, area.right - across]) {
        for (const y of [area.top + down, (area.top + area.bottom) / 2, area.bottom - down]) {
          const hit = document.elementFromPoint(x, y);
          if (hit !== null && control.contains(hit)) continue;
          if (known(hit)) continue;
          const at = `${Math.round(x - area.left)}, ${Math.round(y - area.top)}`;
          const on = hit === null ? "nothing" : `"${nameOf(hit) || hit.tagName}"`;
          faults.add(`a press at ${at} of ${sizeOf(area)} lands on ${on}`);
        }
      }
      for (const other of document.querySelectorAll(
        "button, a[href], input, textarea, select, label"
      )) {
        if (control.contains(other) || other.contains(control) || !drawn(other)) continue;
        if (known(other)) continue;
        const meets = over(area, pressOf(other));
        if (meets !== null && seenAt(meets, control, other)) {
          faults.add(`meets the press area of "${nameOf(other)}" by ${sizeOf(meets)}`);
        }
      }
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const parent = node.parentElement;
        const text = (node.textContent ?? "").trim();
        if (parent === null || text === "" || control.contains(parent)) continue;
        if (parent.closest("script, style, svg") !== null || !drawn(parent)) continue;
        if (known(parent)) continue;
        range.selectNodeContents(node);
        for (const box of range.getClientRects()) {
          const covered = over(area, shown(box, parent));
          if (covered !== null && seenAt(covered, control, parent)) {
            faults.add(`covers the words "${text.slice(0, 24)}" by ${sizeOf(covered)}`);
          }
        }
      }
      const face = control.getBoundingClientRect();
      return {
        face: { height: Math.round(face.height), width: Math.round(face.width) },
        faults: [...faults],
        ...(least === undefined ? {} : { free: freeOf(control, area, least) }),
        name: nameOf(control),
        press: {
          height: Math.round(area.bottom - area.top),
          width: Math.round(area.right - area.left),
        },
      };
    });
  }, asked);
}
