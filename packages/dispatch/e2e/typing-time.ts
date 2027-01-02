import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, type Locator, type Page } from "./test";

export type Variant = "main" | "cause 1" | "cause 2" | "both";

export interface Plan {
  readonly rows: number;
  readonly slow: number;
  readonly runs: number;
  readonly ways: readonly { readonly notice: boolean; readonly variants: readonly Variant[] }[];
}

const PROJECT = "TYPINGTIME";
const PEOPLE = ["alice", "bob", "carol"] as const;
const BODIES = [
  "Short note.",
  "The store keeps every write in the order it was acknowledged, and a reader that comes late reads them in that order too.",
  "Three things to look at:\n- the lease\n- the order, with `some code`\n- the late reader",
  "Thanks, done.",
] as const;
const TYPED = "the quick brown fox";
const OLD_RULES =
  '[data-issue-page] :is([data-node-row][data-editable], .dispatch-edit-cue:has(.dispatch-doc[data-read-only="false"])) :is(button, select, summary, [role="button"]) { --typing-old-rule: 1; } label:has(input[type="checkbox"]) button[role="switch"], label:has(input[type="radio"]) button[role="radio"] { --typing-old-rule: 1; }';
const NOTICE = 'section[aria-label="A new version is available"]';

async function comment(key: string, under: string, body: string, login: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under }),
    headers: { ...(await userHeaders(login)), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

export async function seededTree(count: number): Promise<string> {
  await createProject({ key: PROJECT, name: "Typing time" });
  const key = (await createIssue({ force: true, project: PROJECT, title: `A tree of ${count}` }))
    .key;
  const top = `dispatch://${key}`;
  const ids: string[] = [];
  for (let start = 0; start < count; start += 10) {
    const earlier = [...ids];
    const batch = Array.from({ length: Math.min(10, count - start) }, (_, offset) => {
      const at = start + offset;
      const back = earlier[earlier.length - 1 - (at % Math.max(1, Math.min(7, earlier.length)))];
      const under = at % 3 === 0 || back === undefined ? top : `${top}/comment/${back}`;
      return comment(key, under, BODIES[at % BODIES.length], PEOPLE[at % PEOPLE.length]);
    });
    ids.push(...(await Promise.all(batch)));
  }
  return key;
}

function rowWords(page: Page): Locator {
  return page
    .getByRole("tree", { name: "Conversation tree" })
    .getByRole("textbox", { name: "Row words" });
}

async function nextFrames(page: Page): Promise<void> {
  await page.evaluate(async () => {
    for (const _ of [1, 2]) {
      const { promise, resolve } = Promise.withResolvers<number>();
      requestAnimationFrame(resolve);
      await promise;
    }
  });
}

async function openNotice(page: Page): Promise<void> {
  await page.evaluate(() => window.dispatchEvent(new Event("focus")));
  await expect(page.locator(NOTICE)).toBeVisible();
}

export async function keyTimes(
  page: Page,
  key: string,
  plan: Plan,
  notice: boolean,
  variant: Variant
): Promise<readonly number[]> {
  const shapeOff = variant === "main" || variant === "cause 1";
  const oldRules = variant === "main" || variant === "cause 2";
  await page.evaluate((off) => {
    window.localStorage.setItem("typing-time-shape", off ? "off" : "on");
  }, shapeOff);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(page.locator('[data-tree-row^="comment/"]')).toHaveCount(plan.rows);
  await expect(page.locator("[data-tree-line]")).toHaveCount(0);
  if (notice) await openNotice(page);
  else await expect(page.locator(NOTICE)).toHaveCount(0);
  if (oldRules) await page.addStyleTag({ content: OLD_RULES });
  await page.evaluate(() => document.fonts.ready);
  await nextFrames(page);
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: plan.slow });
  try {
    await page.locator("[data-tree-blank]").tap();
    const field = rowWords(page);
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("");
    await nextFrames(page);
    const times = await field.evaluateHandle((box) => {
      const taken: number[] = [];
      box.addEventListener("keydown", () => {
        const down = performance.now();
        requestAnimationFrame(() => {
          const channel = new MessageChannel();
          channel.port1.onmessage = () => taken.push(performance.now() - down);
          channel.port2.postMessage(0);
        });
      });
      return taken;
    });
    for (const letter of TYPED) {
      await page.keyboard.type(letter);
      await page.waitForTimeout(30);
    }
    await expect(field).toHaveValue(TYPED);
    await expect.poll(() => times.evaluate((taken) => taken.length)).toBe(TYPED.length);
    const taken = await times.jsonValue();
    await page.keyboard.press("ControlOrMeta+a");
    await page.keyboard.press("Delete");
    await expect(field).toHaveValue("");
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-tree-line]")).toHaveCount(0);
    return taken;
  } finally {
    await cdp.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    await cdp.detach();
  }
}

function middle(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.floor(sorted.length / 2)] ?? Number.NaN;
}

function worst(values: readonly number[]): number {
  return Math.max(...values);
}

const round = (value: number) => Math.round(value * 10) / 10;

export async function timeTyping(page: Page, plan: Plan): Promise<string> {
  await page.route("**/api/v2/dashboard-builds", (route) =>
    route.fulfill({
      json: { items: [{ entry: "/assets/index-AAAAAAAA.js" }], limit: 50, offset: 0, total: 1 },
    })
  );
  const key = await seededTree(plan.rows);
  await page.goto("/");
  const rows: string[] = [];
  const raw: Record<string, number[][]> = {};
  for (const way of plan.ways) {
    const taken = new Map<Variant, number[][]>(way.variants.map((variant) => [variant, []]));
    for (let run = 0; run < plan.runs; run += 1) {
      const order = way.variants.map(
        (_, at) => way.variants[(at + run) % way.variants.length] as Variant
      );
      for (const variant of order) {
        taken.get(variant)?.push([...(await keyTimes(page, key, plan, way.notice, variant))]);
      }
    }
    for (const [variant, runs] of taken) {
      const first = runs.map((keys) => keys[0] ?? Number.NaN);
      const all = runs.flat();
      const later = runs.flatMap((keys) => keys.slice(1));
      rows.push(
        JSON.stringify({
          all: { middle: round(middle(all)), worst: round(worst(all)) },
          first: { middle: round(middle(first)), worst: round(worst(first)) },
          later: { middle: round(middle(later)), worst: round(worst(later)) },
          notice: way.notice,
          rows: plan.rows,
          runs: runs.length,
          slow: plan.slow,
          variant,
        })
      );
      raw[`${way.notice ? "notice" : "plain"} ${variant}`] = runs.map((keys) => keys.map(round));
    }
  }
  return `TYPING-TABLE\n${rows.join("\n")}\nTYPING-RAW ${JSON.stringify(raw)}`;
}
