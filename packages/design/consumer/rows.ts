import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";
import { EXPECTED_COLOURS } from "./expected-colours";

export const SCHEMES = ["light", "dark"] as const;
export type Scheme = (typeof SCHEMES)[number];

export async function expectedRoles(page: Page, scheme: Scheme): Promise<Record<string, string>> {
  const index = scheme === "light" ? 0 : 1;
  const values = Object.fromEntries(
    Object.entries(EXPECTED_COLOURS).map(([role, pair]) => [role, pair[index]])
  );
  return page.evaluate((colours) => {
    const probe = document.createElement("span");
    document.body.append(probe);
    const result = Object.fromEntries(
      Object.entries(colours).map(([role, colour]) => {
        probe.style.color = colour;
        return [role, getComputedStyle(probe).color];
      })
    );
    probe.remove();
    return result;
  }, values);
}

export async function openPage(
  page: Page,
  {
    hash,
    heading,
    height = 900,
    scheme,
    width,
  }: { hash: string; heading: string; height?: number; scheme: Scheme; width?: number }
): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  if (width !== undefined) await page.setViewportSize({ width, height });
  await page.goto(`/#${hash}`);
  await expect(page.getByRole("heading", { name: heading })).toBeVisible();
}

export async function windowOfThePage(page: Page, width: number): Promise<void> {
  const height = await page.evaluate(() => document.documentElement.scrollHeight);
  if (height > 900) await page.setViewportSize({ width, height });
}

export async function expectInsideTheWindow(
  page: Page,
  { x, y }: { x: number; y: number },
  what: string
): Promise<void> {
  const window = await page.evaluate(() => ({
    height: globalThis.innerHeight,
    width: globalThis.innerWidth,
  }));
  expect(
    x >= 0 && y >= 0 && x < window.width && y < window.height,
    `the press on ${what} at ${Math.round(x)},${Math.round(y)} lies inside the ${window.width} by ${window.height} window`
  ).toBe(true);
}

export async function seriousAxeFindings(page: Page): Promise<string[]> {
  const { violations } = await new AxeBuilder({ page })
    .exclude("[data-base-ui-focus-guard]")
    .analyze();
  return violations
    .filter(({ impact }) => impact === "serious" || impact === "critical")
    .map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target.join(" ")).join(", ")}`);
}

export const CONTROL_ROWS = [
  "actions",
  "decision",
  "held",
  "icons",
  "icons-more",
  "icons-solid",
  "icons-bar",
  "choices",
  "radios",
  "disclosure",
  "tooltips-on",
  "tooltips-off",
] as const;

export const openControls = (page: Page, width: number, scheme: Scheme = "light") =>
  openPage(page, { hash: "controls", heading: "Controls", scheme, width });

export const pointers = (page: Page) =>
  page.evaluate(() => ({
    anyCoarse: matchMedia("(any-pointer: coarse)").matches,
    fine: matchMedia("(pointer: fine)").matches,
  }));

export async function measureTargets(page: Page): Promise<void> {
  const targets = await page.evaluate((rows) => {
    const read = (face: Element, holder: Element) => {
      holder.scrollIntoView({ block: "center" });
      const box = face.getBoundingClientRect();
      const own = holder.getBoundingClientRect();
      const before = getComputedStyle(holder, "::before");
      let [left, top, right, bottom] = [box.left, box.top, box.right, box.bottom];
      if (before.position === "absolute") {
        const width = Number.parseFloat(before.width);
        const height = Number.parseFloat(before.height);
        const x = own.left + own.width / 2;
        const y = own.top + own.height / 2;
        left = Math.min(left, x - width / 2);
        right = Math.max(right, x + width / 2);
        top = Math.min(top, y - height / 2);
        bottom = Math.max(bottom, y + height / 2);
      }
      const hit = document.elementFromPoint(box.left + box.width / 2, top + 1);
      const centre = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
      return {
        name: face.getAttribute("aria-label") ?? (face.textContent ?? "").trim(),
        face: box.height,
        left: left + window.scrollX,
        top: top + window.scrollY,
        right: right + window.scrollX,
        bottom: bottom + window.scrollY,
        hits: hit !== null && holder.contains(hit),
        centred: centre === face,
      };
    };
    const controls = rows.flatMap((row) =>
      [...(document.querySelector(`[data-row="${row}"]`)?.children ?? [])]
        .filter((child) => getComputedStyle(child).position !== "absolute")
        .map((child) => {
          const control = child.matches("button, label")
            ? child
            : (child.querySelector("button") ?? child);
          return { ...read(control, control), choice: control.matches("label"), input: false };
        })
    );
    const inputs = [...document.querySelectorAll<HTMLInputElement>("main input")]
      .filter((input) => !input.hidden && !["checkbox", "radio", "hidden"].includes(input.type))
      .map((input) => ({
        ...read(input, input.parentElement ?? input),
        name: input.labels?.[0]?.textContent ?? "",
        choice: false,
        input: true,
      }));
    return [...controls, ...inputs];
  }, CONTROL_ROWS);
  expect(targets.length).toBeGreaterThan(20);
  expect(targets.filter(({ choice }) => choice).length, "choices read").toBeGreaterThan(3);
  expect(
    targets
      .filter(({ choice, face }) => face !== (choice ? 44 : 28))
      .map(({ name, face }) => `${name}: ${face}`)
  ).toEqual([]);
  expect(
    targets
      .filter(({ left, top, right, bottom }) => right - left < 44 || bottom - top < 44)
      .map(({ name, left, top, right, bottom }) => `${name}: ${right - left} × ${bottom - top}`)
  ).toEqual([]);
  expect(targets.filter(({ hits }) => !hits).map(({ name }) => name)).toEqual([]);
  expect(
    targets
      .filter(({ input, centred }) => input && !centred)
      .map(({ name }) => `${name}: a press on its face lands on its frame`)
  ).toEqual([]);
  const overlaps: string[] = [];
  for (const [index, one] of targets.entries()) {
    for (const other of targets.slice(index + 1)) {
      const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
      const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
      if (across > 0.5 && down > 0.5) overlaps.push(`${one.name} and ${other.name}`);
    }
  }
  expect(overlaps).toEqual([]);
}

export async function targetsKeepOff(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const area = (control: Element) => {
      const face = control.getBoundingClientRect();
      let [left, top, right, bottom] = [face.left, face.top, face.right, face.bottom];
      const grow = (element: Element) => {
        const box = element.getBoundingClientRect();
        for (const side of ["::before", "::after"] as const) {
          const drawn = getComputedStyle(element, side);
          if (drawn.position !== "absolute" || drawn.content === "none") continue;
          const across = Number.parseFloat(drawn.width);
          const down = Number.parseFloat(drawn.height);
          if (Number.isNaN(across) || Number.isNaN(down)) continue;
          const x = box.left + box.width / 2;
          const y = box.top + box.height / 2;
          left = Math.min(left, x - across / 2);
          right = Math.max(right, x + across / 2);
          top = Math.min(top, y - down / 2);
          bottom = Math.max(bottom, y + down / 2);
        }
      };
      grow(control);
      const frame = control.parentElement;
      if (frame !== null && frame.childElementCount === 1) grow(frame);
      return { bottom, left, right, top };
    };
    const over = (one: DOMRect | ReturnType<typeof area>, other: DOMRect) =>
      Math.min(one.right, other.right) - Math.max(one.left, other.left) > 0.5 &&
      Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top) > 0.5;
    const nameOf = (control: Element) => {
      const words =
        control.getAttribute("aria-label") ??
        (control as HTMLInputElement).labels?.[0]?.textContent ??
        (control.textContent ?? "").trim().slice(0, 24);
      const mark = `<${control.tagName.toLowerCase()}${control.className === "" ? "" : `.${String(control.className).split(" ")[0]}`}>`;
      return words.trim() === "" ? mark : words;
    };
    const clipped = (element: Element | null) => {
      for (let at = element; at !== null; at = at.parentElement) {
        const box = at.getBoundingClientRect();
        if (box.width <= 1 && box.height <= 1 && getComputedStyle(at).overflow !== "visible") {
          return true;
        }
      }
      return false;
    };
    const shown = (line: DOMRect, holder: Element) => {
      let [left, top, right, bottom] = [line.left, line.top, line.right, line.bottom];
      for (let at: Element | null = holder; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.overflowX === "visible" && style.overflowY === "visible") continue;
        const box = at.getBoundingClientRect();
        [left, right] = [Math.max(left, box.left), Math.min(right, box.right)];
        [top, bottom] = [Math.max(top, box.top), Math.min(bottom, box.bottom)];
      }
      return new DOMRect(left, top, Math.max(0, right - left), Math.max(0, bottom - top));
    };
    const drawn = (element: Element) =>
      element.getClientRects().length > 0 &&
      getComputedStyle(element).visibility === "visible" &&
      !clipped(element);
    const main = document.querySelector("main");
    if (main === null) return ["UNKNOWN: the page draws no main"];
    const controls = [
      ...main.querySelectorAll("button, a[href], input, textarea, select, label"),
    ].filter((control) => drawn(control) && !(control as HTMLInputElement).hidden);
    if (controls.length < 20) return [`UNKNOWN: only ${controls.length} controls read`];
    const ownWords = (control: Element) => {
      const named =
        control instanceof HTMLLabelElement && control.control !== null ? control.control : control;
      const group = named.closest("[role='radiogroup'], [role='group']");
      return [
        ...(named.getAttribute("aria-describedby") ?? "").split(" "),
        ...(group?.getAttribute("aria-labelledby") ?? "").split(" "),
      ]
        .filter((id) => id !== "")
        .map((id) => document.getElementById(id))
        .filter((element) => element !== null);
    };
    const areas = controls.map((control) => ({
      control,
      face: control.getBoundingClientRect(),
      name: nameOf(control),
      own: ownWords(control),
      ...area(control),
    }));
    const scrollBoxes = [...main.querySelectorAll("*")].filter((element) => {
      const { overflowX, overflowY } = getComputedStyle(element);
      return drawn(element) && /auto|scroll/.test(`${overflowX} ${overflowY}`);
    });
    const oneTarget = (one: Element, other: Element) =>
      one.contains(other) ||
      other.contains(one) ||
      (one as HTMLLabelElement).control === other ||
      (other as HTMLLabelElement).control === one;
    const found: string[] = [];
    for (const [index, one] of areas.entries()) {
      for (const other of areas.slice(index + 1)) {
        if (oneTarget(one.control, other.control)) continue;
        if (over(one, other as unknown as DOMRect)) {
          found.push(`${one.name} and ${other.name}: their press areas lie over each other`);
        }
      }
      for (const box of scrollBoxes) {
        if (oneTarget(one.control, box)) continue;
        if (over(one, box.getBoundingClientRect())) {
          found.push(`${one.name}: its press area lies over a scroll box beside it`);
        }
      }
      for (let at: Element | null = one.control.parentElement; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.overflowX === "visible" && style.overflowY === "visible") continue;
        const box = at.getBoundingClientRect();
        if (
          one.left < box.left - 0.5 ||
          one.right > box.right + 0.5 ||
          one.top < box.top - 0.5 ||
          one.bottom > box.bottom + 0.5
        ) {
          found.push(`${one.name}: its press area reaches past the side of a scroll box`);
        }
        break;
      }
    }
    const ALLOWED_REACH = 8;
    const walker = document.createTreeWalker(main, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const words = node.textContent ?? "";
      const said = words.trim().slice(0, 24);
      const parent = node.parentElement;
      if (words.trim() === "" || parent === null) continue;
      if (parent.closest("button, a[href], label, svg, option") !== null) continue;
      if (!drawn(parent)) continue;
      range.selectNodeContents(node);
      for (const line of range.getClientRects()) {
        const rect = shown(line, parent);
        if (rect.width <= 0 || rect.height <= 0) continue;
        for (const one of areas) {
          if (one.control.contains(node)) continue;
          if (!over(one, rect)) continue;
          if (over(one.face, rect)) {
            found.push(`${one.name}: it lies over the words "${said}"`);
            continue;
          }
          if (!one.own.some((element) => element.contains(node))) {
            found.push(`${one.name}: its press area lies over the words "${said}"`);
            continue;
          }
          const reaches =
            Math.max(one.left, rect.left) < one.face.left - ALLOWED_REACH - 0.5 ||
            Math.min(one.right, rect.right) > one.face.right + ALLOWED_REACH + 0.5 ||
            Math.max(one.top, rect.top) < one.face.top - ALLOWED_REACH - 0.5 ||
            Math.min(one.bottom, rect.bottom) > one.face.bottom + ALLOWED_REACH + 0.5;
          if (reaches) {
            found.push(
              `${one.name}: its press area reaches more than ${ALLOWED_REACH} px past its face over the words "${said}"`
            );
          }
        }
      }
    }
    return [...new Set(found)];
  });
}
