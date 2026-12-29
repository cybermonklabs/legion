import AxeBuilder from "@axe-core/playwright";
import { expect, type Locator, type Page } from "@playwright/test";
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

export const button = (page: Page, name: string) => page.getByRole("button", { name, exact: true });

export const choiceLabel = (page: Page, name: string) =>
  page.locator("main label").filter({ hasText: name });

export const CONTROL_ROWS = [
  "actions",
  "decision",
  "held",
  "icons",
  "icons-more",
  "icons-solid",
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

interface Bounds {
  readonly left: number;
  readonly top: number;
  readonly right: number;
  readonly bottom: number;
}

function overlaps(targets: readonly (Bounds & { readonly name: string })[]): string[] {
  return targets.flatMap((one, index) =>
    targets.slice(index + 1).flatMap((other) => {
      const across = Math.min(one.right, other.right) - Math.max(one.left, other.left);
      const down = Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top);
      return across > 0.5 && down > 0.5 ? [`${one.name} and ${other.name}`] : [];
    })
  );
}

interface ControlTarget extends Bounds {
  readonly reached: Readonly<Record<keyof Bounds, boolean>>;
}

export function controlTarget(control: Locator): Promise<ControlTarget> {
  return control.evaluate((node) => {
    node.scrollIntoView({ block: "center" });
    const face = node.getBoundingClientRect();
    const before = getComputedStyle(node, "::before");
    const x = face.left + face.width / 2;
    const y = face.top + face.height / 2;
    let [left, top, right, bottom] = [face.left, face.top, face.right, face.bottom];
    if (before.position === "absolute") {
      const width = Number.parseFloat(before.width);
      const height = Number.parseFloat(before.height);
      left = Math.min(left, x - width / 2);
      right = Math.max(right, x + width / 2);
      top = Math.min(top, y - height / 2);
      bottom = Math.max(bottom, y + height / 2);
    }
    const takes = (atX: number, atY: number) => node.contains(document.elementFromPoint(atX, atY));
    return {
      left: left + window.scrollX,
      top: top + window.scrollY,
      right: right + window.scrollX,
      bottom: bottom + window.scrollY,
      reached: {
        left: takes(left + 1, y),
        top: takes(x, top + 1),
        right: takes(right - 1, y),
        bottom: takes(x, bottom - 1),
      },
    };
  });
}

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
          return { ...read(control, control), input: false };
        })
    );
    const inputs = [...document.querySelectorAll<HTMLInputElement>("main input")]
      .filter((input) => !input.hidden && !["checkbox", "radio", "hidden"].includes(input.type))
      .map((input) => ({
        ...read(input, input.parentElement ?? input),
        name: input.labels?.[0]?.textContent ?? "",
        input: true,
      }));
    return [...controls, ...inputs];
  }, CONTROL_ROWS);
  expect(targets.length).toBeGreaterThan(20);
  expect(
    targets.filter(({ face }) => face !== 28).map(({ name, face }) => `${name}: ${face}`)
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
  expect(overlaps(targets)).toEqual([]);
}

export async function measureOwnLookTargets(page: Page): Promise<void> {
  const targets: (ControlTarget & { readonly name: string })[] = [];
  for (const [name, control] of [
    ["Undo", button(page, "Undo")],
    ["Erase", button(page, "Erase")],
    ["Past changes", button(page, "Past changes")],
    ["Live", choiceLabel(page, "Live")],
    ["Digest", choiceLabel(page, "Digest")],
  ] as const) {
    const target = await controlTarget(control);
    expect(target.right - target.left, `${name} target width`).toBeGreaterThanOrEqual(44);
    expect(target.bottom - target.top, `${name} target height`).toBeGreaterThanOrEqual(44);
    expect(target.reached, `${name} receives input at each edge of its target`).toEqual({
      left: true,
      top: true,
      right: true,
      bottom: true,
    });
    targets.push({ name, ...target });
  }
  expect(overlaps(targets)).toEqual([]);
}
