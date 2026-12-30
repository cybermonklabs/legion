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

export async function expectOwnTouchTargets(page: Page, count: number): Promise<void> {
  const { anyCoarse } = await pointers(page);
  expect(anyCoarse, "UNKNOWN: (any-pointer: coarse) does not match").toBe(true);
  const targets = await page.evaluate(() =>
    [...document.querySelectorAll("main button")].map((button) => {
      button.scrollIntoView({ block: "center" });
      const face = button.getBoundingClientRect();
      const before = getComputedStyle(button, "::before");
      let [across, down] = [face.width, face.height];
      if (before.position === "absolute") {
        across = Math.max(across, Number.parseFloat(before.width));
        down = Math.max(down, Number.parseFloat(before.height));
      }
      const x = face.left + face.width / 2;
      const y = face.top + face.height / 2;
      const missed = [-1, 0, 1].flatMap((row) =>
        [-1, 0, 1].flatMap((column) => {
          const hit = document.elementFromPoint(
            x + column * (across / 2 - 1),
            y + row * (down / 2 - 1)
          );
          if (hit !== null && button.contains(hit)) return [];
          const side = [["above", "", "below"][row + 1], ["left", "", "right"][column + 1]];
          return [side.filter((word) => word !== "").join(" ") || "centre"];
        })
      );
      return {
        name: `${button.closest("section")?.ariaLabel} ${button.ariaLabel ?? button.textContent}`,
        missed,
        left: x - across / 2 + window.scrollX,
        right: x + across / 2 + window.scrollX,
        top: y - down / 2 + window.scrollY,
        bottom: y + down / 2 + window.scrollY,
      };
    })
  );
  expect(targets.length).toBe(count);
  expect(
    targets
      .filter(({ left, right, top, bottom }) => right - left < 44 || bottom - top < 44)
      .map(({ name }) => name)
  ).toEqual([]);
  expect(
    targets
      .filter(({ missed }) => missed.length > 0)
      .map(({ missed, name }) => `${name}: a press does not land ${missed.join(", ")}`)
  ).toEqual([]);
  const shared = targets.flatMap((one, index) =>
    targets
      .slice(index + 1)
      .filter(
        (other) =>
          Math.min(one.right, other.right) - Math.max(one.left, other.left) > 0.5 &&
          Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top) > 0.5
      )
      .map((other) => `${one.name} and ${other.name}`)
  );
  expect(shared).toEqual([]);
}

export async function expectHeldEnterPressesOnce(page: Page, control: Locator): Promise<void> {
  await control.focus();
  const presses = await control.evaluateHandle((node) => {
    const seen = { count: 0 };
    node.addEventListener("click", () => {
      seen.count += 1;
    });
    return seen;
  });
  const count = () => presses.evaluate((seen) => seen.count);
  for (const _ of [1, 2, 3]) await page.keyboard.down("Enter");
  await page.keyboard.up("Enter");
  expect(await count()).toBe(1);
  await page.keyboard.press("Enter");
  expect(await count()).toBe(2);
}

export async function forceColours(page: Page): Promise<void> {
  await page.emulateMedia({ colorScheme: "light", forcedColors: "active" });
  const forced = await page.evaluate(() => matchMedia("(forced-colors: active)").matches);
  expect(forced, "UNKNOWN: (forced-colors: active) does not match").toBe(true);
}

const drawnEdge = (control: Locator) =>
  control.evaluate((node) => {
    const { backgroundColor, borderTopColor, borderTopStyle, borderTopWidth } =
      getComputedStyle(node);
    const seen = borderTopStyle !== "none" && borderTopColor !== backgroundColor;
    return seen ? Number.parseFloat(borderTopWidth) : 0;
  });

export async function expectChosenByItsEdge(chosen: Locator, resting: Locator): Promise<void> {
  await expect(chosen).toHaveAttribute("aria-pressed", "true");
  await expect(resting).toHaveAttribute("aria-pressed", "false");
  expect(await drawnEdge(chosen)).toBeGreaterThanOrEqual((await drawnEdge(resting)) + 2);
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
