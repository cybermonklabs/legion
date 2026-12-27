/** @stack real each row reads a text the server stored and resolves - a component's prose that the
 * source sync read from the fake GitHub, a priority's description and an issue's reason for
 * touching no component written through the API, and the comments a person wrote, which their page
 * lists from the authored_by tuples the server wrote - and the server decides what each bare key,
 * address, `#id` and party in it reads as, which a recording would freeze at the state it was
 * recorded in
 */
import {
  createComment,
  createIssue,
  createProject,
  patchIssue,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { filePage, uploadFixture } from "./file-kinds";
import {
  expectReadsReferences,
  firstLineForms,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { COMPONENT_ID, COMPONENT_REPO, COMPONENT_TITLE, RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

async function seedArchitecture(prose: string): Promise<void> {
  await seedFakeGithub({
    [COMPONENT_REPO]: {
      contents: "read",
      files: { [`${COMPONENT_ID}.md`]: `---\ntitle: ${COMPONENT_TITLE}\n---\n${prose}\n` },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: COMPONENT_REPO });
  const source = await syncArchitectureSource("CORE", COMPONENT_REPO);
  expect(source.last_error).toBeNull();
}

// SLOW(>=2s): the reading world, the fake GitHub's model read in by a source sync, and the
test("component-prose: a component's prose draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await seedArchitecture(readingText(world));

  await page.goto(`/projects/CORE/architecture?component=${COMPONENT_ID}`);
  const details = page.getByTestId("component-details");
  await expect(details.getByRole("heading", { level: 2, name: COMPONENT_TITLE })).toBeVisible();
  await expectReadsReferences(details.locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, the fake GitHub's model read in by a source sync, the host
test("not-architectural-reason: a Not architectural row's reason draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await seedArchitecture("The cache service.");
  await patchIssue(world.host.key, { components: { mode: "none", reason: readingText(world) } });

  await page.goto("/projects/CORE/architecture?view=none");
  const row = page
    .getByTestId("not-architectural-list")
    .getByTestId(`attachment-${world.host.key}`);
  await expectReadsReferences(row.locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, the host declared not architectural, and the host's page drawn
test("issue-components-reason: the issue header's Components line draws every form but a question id through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  await patchIssue(world.host.key, { components: { mode: "none", reason: readingText(world) } });

  await page.goto(`/issues/${world.host.key}`);
  const line = page.getByTestId("issue-components");
  await expect(line).toContainText("None —");
  await expectReadsReferences(line.locator(RENDERED_BODY), world, "link");
});

// SLOW(>=2s): the reading world, a comment alice writes for each group of forms a first line
test("person-node-title: a person page's node line draws every form of a stored reference through the renderer", async ({
  page,
}) => {
  const world = await seedReadingWorld();
  const groups = firstLineForms(world);
  const comments: string[] = [];
  for (const forms of groups) {
    const comment = await createComment(
      world.host.key,
      { body: readingText(world, forms) },
      { login: "alice" }
    );
    comments.push(comment.id);
  }

  await page.goto("/people/alice");
  const rows = page.getByRole("list", { name: "Person nodes" }).getByRole("listitem");
  for (const [index, forms] of groups.entries()) {
    const row = rows.filter({
      has: page.locator(`a[href="/issues/${world.host.key}/comments/${comments[index] ?? ""}"]`),
    });
    await expectReadsReferences(row.locator("[data-markdown-preview]"), world, "link", forms);
  }
});

// SLOW(>=2s): uploads a synthetic Markdown file and opens its page.
test("artifact-file-markdown: an uploaded Markdown file draws formatted", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Markdown reading surface" });
  const file = await uploadFixture(issue.key, "notes.md");
  await page.goto(filePage(issue.key, file.slug));
  const view = page.getByRole("region", { name: "notes.md version 1" });
  await expect(
    view.locator(".dispatch-markdown").getByRole("heading", { name: "Notes fixture" })
  ).toBeVisible();
  await expect(view.locator(".dispatch-markdown").getByRole("listitem")).toHaveText(["one", "two"]);
});
