/** @stack real scratch: every size and contrast that the text of F1 names, with F1 and without */
import type { Locator, Page } from "@playwright/test";

import { createAsk, createIssue, createPriority, createProject, patchIssue } from "./api";
import { openIssueDetails } from "./issue-details";
import { test } from "./test";
import { asUser } from "./users";

const CONTRAST = (all: Element[]) => {
  const canvas = document.createElement("canvas");
  canvas.width = 1;
  canvas.height = 1;
  const pen = canvas.getContext("2d");
  if (pen === null) throw new Error("no 2d canvas");
  const painted = (value: string): number[] => {
    pen.clearRect(0, 0, 1, 1);
    pen.fillStyle = value;
    pen.fillRect(0, 0, 1, 1);
    const [red = 0, green = 0, blue = 0, alpha = 0] = pen.getImageData(0, 0, 1, 1).data;
    return [red, green, blue, alpha / 255];
  };
  const over = (colour: number[], under: number[]) =>
    [0, 1, 2].map((part) =>
      Math.round((colour[part] ?? 0) * (colour[3] ?? 1) + (under[part] ?? 255) * (1 - (colour[3] ?? 1)))
    );
  const behind = (node: Element | null): number[] => {
    if (node === null) return [255, 255, 255];
    const paper = painted(getComputedStyle(node).backgroundColor);
    return paper[3] === 1 ? paper.slice(0, 3) : over(paper, behind(node.parentElement));
  };
  const light = (colour: readonly number[]) => {
    const [red = 0, green = 0, blue = 0] = colour.map((value) => {
      const part = value / 255;
      return part <= 0.03928 ? part / 12.92 : ((part + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
  };
  return all.map((one) => {
    const paper = behind(one.parentElement);
    const [bright = 0, dim = 0] = [light(over(painted(getComputedStyle(one).color), paper)), light(paper)].sort(
      (a, b) => b - a
    );
    return Math.round(((bright + 0.05) / (dim + 0.05)) * 10) / 10;
  });
};

async function sizes(control: Locator): Promise<string> {
  const all = await control.evaluateAll((nodes) =>
    nodes.map((node) => {
      const box = node.getBoundingClientRect();
      const drawn = (value: string) => (value.endsWith("px") ? Number.parseFloat(value) : 0);
      const marks = ["::before", "::after"].map((mark) => getComputedStyle(node, mark));
      const wide = Math.max(box.width, ...marks.map((mark) => drawn(mark.width)));
      const tall = Math.max(box.height, ...marks.map((mark) => drawn(mark.height)));
      const press = node.matches("button") ? ` press ${Math.round(wide)}x${Math.round(tall)}` : "";
      const style = getComputedStyle(node);
      const words = node.matches("button")
        ? ` ${style.fontSize}/${style.fontWeight} "${(node.textContent ?? "").slice(0, 24)}"`
        : "";
      return `${Math.round(box.width)}x${Math.round(box.height)}${press}${words}`;
    })
  );
  return all.length === 0 ? "NONE FOUND" : all.join(", ");
}

test("scratch: every size of F1's text", async ({ browser }) => {
  test.setTimeout(500_000);
  await createProject({ key: "CORE", name: "Core" });
  const full = await createIssue({ project: "CORE", title: "Twelve pull requests" });
  await patchIssue(full.key, {
    external_links: Array.from({ length: 12 }, (_u, index) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/w/pull/${index + 1}`,
    })),
    labels: Array.from({ length: 13 }, (_u, index) => `label-${index}`),
  });
  const advances: string[] = [];
  for (let index = 0; index < 4; index += 1) {
    advances.push((await createPriority({ owner: "alice", title: `P ${index}` })).id);
    await patchIssue(full.key, { advances });
  }
  const child = await createIssue({ parent: full.key, project: "CORE", title: "A child" });
  await patchIssue(child.key, {
    external_links: Array.from({ length: 12 }, (_u, index) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/w/pull/${index + 40}`,
    })),
  });
  for (const title of ["One", "Two", "Three"]) {
    const queued = await createIssue({ project: "CORE", title });
    await patchIssue(queued.key, { labels: ["legion"], status: "todo" });
  }
  await createProject({ key: "OPS", name: "Operations" });
  const other = await createIssue({ project: "OPS", title: "Other" });
  await createAsk(child.key, { question: "First?" });
  await createAsk(other.key, { question: "Second?" });
  const contrast = async (page: Page, where: string, marks: Locator) => {
    for (const colorScheme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme });
      await page.waitForTimeout(1_500);
      await page.evaluate(() => Promise.all(document.getAnimations().map((one) => one.finished.catch(() => undefined))));
      const all = await marks.evaluateAll(CONTRAST);
      console.log(`READ ${where} mark ${colorScheme}: ${all.join(", ") || "NONE FOUND"}`);
    }
    await page.emulateMedia({ colorScheme: "light" });
  };
  for (const hasTouch of [false, true]) {
    for (const width of [1440, 1280, 390]) {
      const context = await asUser(browser, "alice", { hasTouch, viewport: { height: 900, width } });
      const page = await context.newPage();
      const by = `${hasTouch ? "touch" : "mouse"} ${width}`;
      const read = async (what: string, control: Locator) =>
        console.log(`READ ${by} ${what}: ${await sizes(control)}`);
      await page.goto("/projects/CORE/issues?group=status&nofilter=1");
      await page.locator("[data-issue-row]").first().waitFor();
      await read("list headings", page.locator("tr[data-hand-off-container]"));
      await read("list toggles", page.locator("tr [data-list-group-toggle]"));
      if (width === 1440) await contrast(page, `${by} list`, page.locator("tr [data-list-group-toggle] svg"));
      const row = page
        .locator("[data-issue-row]")
        .filter({ has: page.getByRole("button", { exact: true, name: "Start next" }) })
        .first();
      await row.hover();
      await read("Start next", row.getByRole("button", { exact: true, name: "Start next" }));
      await page.goto("/?assignee=everyone&group=project");
      await page.locator("[data-inbox-row]").first().waitFor();
      await read("inbox bands", page.locator('[data-testid="inbox-list"] li:has(> h2)'));
      if (width === 1440)
        await contrast(page, `${by} inbox`, page.locator('[data-testid="inbox-list"] li > h2 svg'));
      await page.goto(`/issues/${full.key}/children`);
      await page.locator('[data-layout-group="child-links"]').waitFor();
      await read("child links", page.locator('[data-layout-group="child-links"]'));
      await page.goto(`/issues/${full.key}`);
      await openIssueDetails(page);
      await read("pull requests", page.locator('[data-layout-group="pull-requests"]'));
      await read("advances", page.locator('[data-testid="issue-advances"]'));
      await read("+N", page.getByRole("button", { name: /^\+\d+, show all/ }));
      await context.close();
    }
  }
});
