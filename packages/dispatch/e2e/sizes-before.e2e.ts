/** @stack real scratch: sizes for the text of F1, by touch and with a mouse */
import { createAsk, createIssue, createPriority, createProject, patchIssue } from "./api";
import { openIssueDetails } from "./issue-details";
import { test } from "./test";
import { asUser } from "./users";

test("scratch: sizes before", async ({ browser }) => {
  test.setTimeout(400_000);
  const lines: string[] = [];
  const say = (line: string) => lines.push(line);
  await createProject({ key: "CORE", name: "Core" });
  const full = await createIssue({ project: "CORE", title: "Twelve pull requests" });
  await patchIssue(full.key, {
    external_links: Array.from({ length: 12 }, (_u, index) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/w/pull/${index + 1}`,
    })),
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
  console.log("SEED ok");
  for (const hasTouch of [false, true]) {
    for (const width of [1440, 1280, 390]) {
      const context = await asUser(browser, "alice", {
        hasTouch,
        viewport: { height: 900, width },
      });
      const page = await context.newPage();
      const by = `${hasTouch ? "touch" : "mouse"} ${width}`;
      const heights = (selector: string) =>
        page.locator(selector).evaluateAll((all) =>
          all.map((one) => {
            const box = one.getBoundingClientRect();
            return `${Math.round(box.width)}x${Math.round(box.height)}`;
          })
        );
      await page.goto("/projects/CORE/issues?group=status&nofilter=1");
      await page.locator("[data-issue-row]").first().waitFor();
      say(`READ ${by} list headings: ${(await heights("tr[data-hand-off-container]")).join(", ")}`);
      await page.goto("/?assignee=everyone&group=project");
      await page.locator("[data-inbox-row]").first().waitFor();
      say(`READ ${by} inbox bands: ${(await heights('[data-testid="inbox-list"] li:has(> h2)')).join(", ")}`);
      const first = await page
        .locator("[data-inbox-row]")
        .first()
        .evaluate((row) => Math.round(row.getBoundingClientRect().top));
      say(`READ ${by} first inbox row starts at ${first} px`);
      await page.goto(`/issues/${full.key}/children`);
      await page.locator('[data-layout-group="child-links"]').waitFor();
      say(`READ ${by} child links: ${(await heights('[data-layout-group="child-links"]')).join(", ")}`);
      await page.goto(`/issues/${full.key}`);
      await openIssueDetails(page);
      say(`READ ${by} pull requests: ${(await heights('[data-layout-group="pull-requests"]')).join(", ")}`);
      say(`READ ${by} advances: ${(await heights('[data-testid="issue-advances"]')).join(", ")}`);
      await context.close();
    }
  }
  throw new Error(`SIZES\n${lines.join("\n")}`);
});
