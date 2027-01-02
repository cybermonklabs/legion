/** @stack real The server stores and resolves an issue's reason for touching no component and a person's authored comments. */
import { createComment, patchIssue } from "./api";
import {
  expectReadsReferences,
  firstLineForms,
  readingText,
  seedReadingWorld,
} from "./reading-rows";
import { RENDERED_BODY } from "./reference-surfaces";
import { expect, test } from "./test";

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
