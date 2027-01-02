/** @stack real the one issue page's Conversation tree holds still when the read of the names its
 *  first posts cite lands late and makes those rows taller: the row j moved to stays where it stood
 *  in the window, and a script's scroll that took that row off the screen stands, with the first row
 *  in the window where it stood */
import { createIssue, createIssueArtifact, createProject, renameArtifact } from "./api";
import { nextFrames } from "./frames";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-store";

const WINDOW = { height: 900, width: 1280 };

const NAMES = [
  "The measurements behind the first requirement, taken on every machine of the fleet, with the notes that go with each of them",
  "The second set of measurements, taken again a week later on the same machines, with the notes on what changed between the two",
  "The plan that follows from both sets of measurements, step by step, with the owner of each step and the date it is due",
];

interface Seeded {
  readonly cited: string;
  readonly citing: readonly string[];
  readonly key: string;
  readonly posts: readonly string[];
}

interface Held {
  readonly asked: () => number;
  readonly release: () => void;
}

interface Place {
  readonly id: string | null;
  readonly top: number;
  readonly bottom: number;
  readonly head: number;
  readonly floor: number;
}

async function seedCitingTree(): Promise<Seeded> {
  await createProject({ key: "GROW", name: "Rows whose names land late" });
  const cited = (await createIssue({ project: "GROW", title: "The measurements" })).key;
  const addresses: string[] = [];
  for (const [at, name] of NAMES.entries()) {
    const { artifact } = await createIssueArtifact(cited, {
      content: `# Notes ${at + 1}\n\nWhat they say.\n`,
      name: `notes-${at + 1}.md`,
    });
    await renameArtifact(artifact.id, { name });
    addresses.push(`dispatch://${cited}/artifact/${artifact.slug}`);
  }
  const key = (
    await createIssue({ project: "GROW", title: "A log whose first posts cite long names" })
  ).key;
  const top = `dispatch://${key}`;
  const citing: string[] = [];
  for (let step = 1; step <= 8; step += 1) {
    const words = `Step ${step} reads ${addresses.join(", then ")}.`;
    citing.push(`comment/${await comment(key, top, words, "alice")}`);
  }
  const posts: string[] = [];
  for (let line = 1; line <= 40; line += 1) {
    posts.push(`comment/${await comment(key, top, `Line ${line} of the log.`, "alice")}`);
  }
  return { cited, citing, key, posts };
}

function rowOf(page: Page, id: string): Locator {
  return page.getByRole("tree", { name: "Conversation tree" }).locator(`[data-tree-row="${id}"]`);
}

function focusedRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.activeElement
        ?.closest('[role="tree"] [data-tree-row]')
        ?.getAttribute("data-tree-row") ?? null
  );
}

async function openHeld(page: Page, seeded: Seeded): Promise<Held> {
  const summary = `/api/v1/issues/${seeded.cited}/summary`;
  const names = Promise.withResolvers<void>();
  let asked = 0;
  await page.route(
    (url) => url.pathname === summary || url.searchParams.getAll("read").includes(summary),
    async (route) => {
      asked += 1;
      await names.promise;
      await route.continue();
    }
  );
  const held = { asked: () => asked, release: () => names.resolve() };
  await page.setViewportSize(WINDOW);
  await page.goto(`/issues/${seeded.key}/conversation?conversation=tree&issue_page=new`);
  await expect(rowOf(page, seeded.posts.at(-1) ?? "")).toBeAttached();
  await expect
    .poll(() => focusedRow(page), { message: "the page opened with the focus on no row" })
    .not.toBeNull();
  await expect
    .poll(held.asked, { message: "the tree asked for no name of the documents its posts cite" })
    .toBeGreaterThan(0);
  await expect(
    rowOf(page, seeded.citing[0] ?? ""),
    "the names landed while their read was held"
  ).not.toContainText(NAMES[0] ?? "");
  await page.keyboard.press("Home");
  await expect
    .poll(() => focusedRow(page), { message: "Home did not move to the first post" })
    .toBe(seeded.citing[0]);
  return held;
}

function placeIn(page: Page, first: boolean): Promise<Place> {
  return page.evaluate((first) => {
    const tree = document.querySelector<HTMLElement>('[role="tree"]');
    if (tree === null) return { bottom: 0, floor: window.innerHeight, head: 0, id: null, top: 0 };
    const width = tree.getBoundingClientRect();
    const tab = tree.closest('[data-testid="tree-tab"]');
    const bars: DOMRect[] = [];
    for (const each of document.querySelectorAll<HTMLElement>("body *")) {
      if (tab?.contains(each) || each.contains(tree)) continue;
      const { position } = getComputedStyle(each);
      if (position !== "sticky" && position !== "fixed") continue;
      const bar = each.getBoundingClientRect();
      if (bar.width === 0 || bar.height === 0 || bar.height > window.innerHeight / 2) continue;
      if (bar.right <= width.left || bar.left >= width.right) continue;
      if (!each.checkVisibility({ visibilityProperty: true })) continue;
      bars.push(bar);
    }
    let head = 0;
    for (const bar of [...bars].sort((one, other) => one.top - other.top)) {
      if (bar.top <= head + 1) head = Math.max(head, bar.bottom);
    }
    const floor = Math.min(
      window.innerHeight,
      ...bars
        .filter((bar) => bar.top > window.innerHeight / 2 && bar.bottom >= window.innerHeight - 1)
        .map((bar) => bar.top)
    );
    const row = first
      ? [...tree.querySelectorAll<HTMLElement>("[data-tree-row]")].find(
          (each) => each.getBoundingClientRect().top >= head - 0.5
        )
      : document.activeElement?.closest<HTMLElement>("[data-tree-row]");
    if (row == null) return { bottom: 0, floor, head, id: null, top: 0 };
    const box = row.getBoundingClientRect();
    return {
      bottom: box.bottom,
      floor,
      head,
      id: row.getAttribute("data-tree-row"),
      top: box.top,
    };
  }, first);
}

async function settledHeight(page: Page): Promise<number> {
  let before = "";
  let now = "";
  await expect
    .poll(
      async () => {
        before = now;
        await nextFrames(page);
        now = await page.evaluate(() =>
          JSON.stringify([document.documentElement.scrollHeight, window.scrollY])
        );
        return now === before;
      },
      { message: "the page's height and scroll did not settle" }
    )
    .toBe(true);
  return page.evaluate(() => document.documentElement.scrollHeight);
}

function offScreen(page: Page, id: string): Promise<boolean> {
  return rowOf(page, id).evaluate((row) => {
    const box = row.getBoundingClientRect();
    return box.bottom <= 0 || box.top >= window.innerHeight;
  });
}

// SLOW(>=2s): three documents and forty-eight posts seeded, a load with the names read held, and a walk by j.
test("a read of names that lands after j and makes the rows above taller leaves the focused row where it stood in the window", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedCitingTree();
  const held = await openHeld(page, seeded);
  try {
    let before = await placeIn(page, false);
    for (let step = 0; step < seeded.citing.length + seeded.posts.length; step += 1) {
      if (seeded.posts.includes(before.id ?? "") && before.top > 0.55 * WINDOW.height) break;
      await page.keyboard.press("j");
      await nextFrames(page);
      before = await placeIn(page, false);
    }
    const moved = before.id ?? "";
    expect(seeded.posts, "j reached no post low in the window under the posts that cite").toContain(
      moved
    );
    expect(before.top, "j left the focused row under the sticky head").toBeGreaterThanOrEqual(
      before.head - 1
    );
    expect(before.bottom, "j left the focused row past the window's foot").toBeLessThanOrEqual(
      before.floor + 1
    );
    const floor = await page.evaluate(() => window.scrollY + window.innerHeight);

    held.release();
    await expect(rowOf(page, seeded.citing[0] ?? ""), "the names did not land").toContainText(
      NAMES[0] ?? ""
    );
    await expect
      .poll(
        () =>
          rowOf(page, moved).evaluate((row) => row.getBoundingClientRect().bottom + window.scrollY),
        { message: "the read grew the rows above too little to push the focused row off screen" }
      )
      .toBeGreaterThan(floor);
    await settledHeight(page);
    const after = await placeIn(page, false);
    expect(after.id, "the read moved the focus").toBe(moved);
    expect(
      Math.abs(after.top - before.top),
      `the read moved the focused row in the window from ${before.top} to ${after.top}`
    ).toBeLessThanOrEqual(1);
    expect(
      after.bottom,
      "the read left the focused row past the window's foot"
    ).toBeLessThanOrEqual(after.floor + 1);
  } finally {
    held.release();
  }
});

// SLOW(>=2s): three documents and forty-eight posts seeded, a load with the names read held, j and a script's scroll.
test("a script's scroll that takes the row j moved to off the screen stands when a late read of names makes the rows above taller", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedCitingTree();
  const held = await openHeld(page, seeded);
  try {
    const moved = seeded.posts[1] ?? "";
    const steps = seeded.citing.length + 1;
    for (let step = 0; step < steps; step += 1) await page.keyboard.press("j");
    await expect
      .poll(() => focusedRow(page), { message: `${steps} moves with j did not reach the post` })
      .toBe(moved);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const height = await settledHeight(page);
    expect(await offScreen(page, moved), "the script left the row j moved to on the screen").toBe(
      true
    );
    const first = await placeIn(page, true);
    expect(first.id, "no row stands in the window under the sticky head").not.toBeNull();

    held.release();
    await expect(rowOf(page, seeded.citing[0] ?? ""), "the names did not land").toContainText(
      NAMES[0] ?? ""
    );
    await expect
      .poll(() => page.evaluate(() => document.documentElement.scrollHeight), {
        message: "the read grew no row",
      })
      .toBeGreaterThan(height);
    await settledHeight(page);
    const now = await rowOf(page, first.id ?? "").evaluate(
      (row) => row.getBoundingClientRect().top
    );
    expect(
      Math.abs(now - first.top),
      `the read moved the first row in the window from ${first.top} to ${now}`
    ).toBeLessThanOrEqual(1);
    expect(
      await offScreen(page, moved),
      "the read brought the row j moved to back onto the screen"
    ).toBe(true);
    expect(await focusedRow(page), "the read moved the focus").toBe(moved);
  } finally {
    held.release();
  }
});
