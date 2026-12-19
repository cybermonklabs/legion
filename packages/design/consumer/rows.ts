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
