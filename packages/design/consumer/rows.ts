import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

// What the consumer page's browser rows (*.e2e.ts) share: the sheet's colour roles, the way a row
// opens a page of the consumer, and axe's serious and critical findings.

/** The sheet's colour roles, light / dark (dispatch://INFRA-8370/artifact/design-sheet-md@v4). */
export const ROLES = {
  bg: ["#ffffff", "#020618"],
  surface: ["#fafaf9", "#0f172b"],
  "surface-hover": ["#efedea", "#1d293d"],
  border: ["#eceae7", "#1d293d"],
  "border-strong": ["#78716c", "#62748e"],
  text: ["#1c1917", "#f1f5f9"],
  "text-muted": ["#57534e", "#90a1b9"],
  accent: ["#1d4ed8", "#51a2ff"],
  primary: ["#155dfc", "#155dfc"],
  "on-primary": ["#ffffff", "#ffffff"],
  attention: ["#c2410c", "#ffb86a"],
  "attention-tint": ["#fff7ed", "#441306"],
  danger: ["#b91c1c", "#ff6467"],
  success: ["#166534", "#05df72"],
  progress: ["#806800", "#ffb900"],
  merged: ["#7c3aed", "#a684ff"],
} as const satisfies Readonly<Record<string, readonly [string, string]>>;

export type Role = keyof typeof ROLES;

export const SCHEMES = ["light", "dark"] as const;
export type Scheme = (typeof SCHEMES)[number];

/** `#rrggbb` as a browser's computed colour, `rgb(r, g, b)`. */
function rgb(hex: string): string {
  const [r, g, b] = [1, 3, 5].map((at) => Number.parseInt(hex.slice(at, at + 2), 16));
  return `rgb(${r}, ${g}, ${b})`;
}

/** A role's sheet value in `scheme`, as a computed colour. */
export function roleColour(role: Role, scheme: Scheme): string {
  return rgb(ROLES[role][scheme === "light" ? 0 : 1]);
}

/** Opens the consumer's page `hash` in `scheme`, at `width` where one is given, and waits for the
 *  page's heading. */
export async function openPage(
  page: Page,
  {
    hash,
    heading,
    scheme,
    width,
  }: { hash: string; heading: string; scheme: Scheme; width?: number }
): Promise<void> {
  await page.emulateMedia({ colorScheme: scheme });
  if (width !== undefined) await page.setViewportSize({ width, height: 900 });
  await page.goto(`/#${hash}`);
  await expect(page.getByRole("heading", { name: heading })).toBeVisible();
}

/** Axe's serious and critical findings on the page, each as its rule and the nodes it names. */
export async function seriousAxeFindings(page: Page): Promise<string[]> {
  const { violations } = await new AxeBuilder({ page }).analyze();
  return violations
    .filter(({ impact }) => impact === "serious" || impact === "critical")
    .map(({ id, nodes }) => `${id}: ${nodes.map(({ target }) => target.join(" ")).join(", ")}`);
}

/** The rows of controls of the controls page, whose faces the control size holds. */
export const CONTROL_ROWS = [
  "actions",
  "held",
  "icons",
  "choices",
  "radios",
  "disclosure",
  "tooltips-on",
  "tooltips-off",
] as const;

/** Opens the controls page at `width`. */
export const openControls = (page: Page, width: number, scheme: Scheme = "light") =>
  openPage(page, { hash: "controls", heading: "Controls", scheme, width });

/** Whether the page reads a fine primary pointer and any coarse one. */
export const pointers = (page: Page) =>
  page.evaluate(() => ({
    anyCoarse: matchMedia("(any-pointer: coarse)").matches,
    fine: matchMedia("(pointer: fine)").matches,
  }));

/** On the open controls page at 1440 px, each control's face is 28 px, its target at least
 *  44 × 44 px, and no two targets overlap. The target is the face grown by its holder's
 *  `::before`. A press at the target's top edge reaches the holder, and a press at an input's
 *  centre reaches the input itself, not its frame. */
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
