/** @stack real A live editor indexes the document block and the native controls write the clipboard. */
import { createIssue, createIssueArtifact, createProject, getAsk, patchIssue } from "./api";
import { recordClipboard } from "./clipboard";
import { indexedBlockAsk } from "./editor";
import { expect, test } from "./test";

test.use({ screenshot: "off" });

// SLOW(>=2s): a live document load and four clipboard writes at each of three widths.
test("triage 26: a native document block copies the asking session @phone", async ({ page }) => {
  await createProject({ key: "DETAIL", name: "Card head detail" });
  const issue = await createIssue({
    project: "DETAIL",
    title: "Test machines boot from one image",
  });
  await patchIssue(issue.key, { priority: 1, status: "backlog" });
  const blockId = "boot-image";
  const session = {
    id: "detail-block-session",
    title: "Release planner for the boot image",
    tmux: "dev:4.7",
  };
  const origin = { session_title: session.title, tmux: session.tmux };
  const document = await createIssueArtifact(
    issue.key,
    {
      name: "boot-test-envs.md",
      content: `# Boot test environments\n\n:::ask{#${blockId} urgency="med" multiple="false" state="open"}\nWhich image do the test machines boot from?\n\n- Shared image: Rebuilt each night.\n- Own image: Each machine keeps its image.\n:::\n`,
    },
    { actor: { id: session.id, kind: "session", origin }, as: "agent" }
  );
  const ask = await indexedBlockAsk(issue.key, blockId);
  await expect
    .poll(async () => (await getAsk(ask.id)).ask.author, {
      message: "the indexed block ask keeps the writing session's copy handles",
    })
    .toMatchObject({ id: session.id, kind: "session", origin });
  const reference = `dispatch://${issue.key}/ask/${ask.id}`;
  const copied = await recordClipboard(page);
  for (const width of [1440, 1024, 390]) {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`/issues/${issue.key}/artifacts/${document.artifact.slug}`);
    const block = page.locator(`[data-dispatch-ask-block="${blockId}"]`);
    await expect(block).toHaveCount(1);
    await expect(block).toBeVisible();
    const header = block.locator(":scope > [data-dispatch-ask-header]");
    const more = header.getByRole("button", { name: /^More for / });
    await expect(more).toHaveCount(1);
    await more.click();
    const menu = header.getByRole("menu");
    const copyReference = menu.getByRole("menuitem", {
      exact: true,
      name: `Copy reference ${reference}`,
    });
    await expect(copyReference).toHaveCount(1);
    await expect(copyReference).toBeVisible();
    await copyReference.click();
    await expect.poll(copied, { message: `Copy reference at ${width}` }).toEqual([reference]);

    const handlesToCopy = [
      ["session ID", session.id],
      ["session title", session.title],
      ["tmux target", session.tmux],
    ] as const;
    const expected = [reference];
    await expect(
      menu.getByRole("menuitem", { name: /^Copy (session ID|session title|tmux target) / })
    ).toHaveCount(3);
    for (const [what, value] of handlesToCopy) {
      await menu.getByRole("menuitem", { name: `Copy ${what} ${value}`, exact: true }).click();
      expected.push(value);
      await expect
        .poll(copied, { message: `More copies the ${what} at ${width}` })
        .toEqual(expected);
    }
    await more.click();
    const footer = block.locator(":scope > [data-dispatch-ask-footer]");
    const byline = header.locator(
      ":scope > header[data-ask-header] > [data-ask-block-byline] > [data-ask-byline]"
    );
    await expect(byline).toHaveCount(1);
    await expect(footer.getByRole("radio", { name: /Shared image/ })).toBeVisible();
    const asker = byline.getByRole("button", { exact: true, name: session.title });
    await expect(asker).toHaveCount(1);
    await expect(asker).toBeVisible();
    await asker.click();
    const dialog = page.getByRole("dialog", {
      name: new RegExp(`^${session.title}(?: · ${session.id})?$`),
    });
    await expect(dialog).toHaveCount(1);
    await expect(dialog).toBeVisible();
    const handles = dialog.getByRole("button", {
      name: /^Copy (session ID|session title|tmux target) /,
    });
    await expect(handles).toHaveCount(3);
    for (const [what, value] of handlesToCopy) {
      const copyHandle = dialog.getByRole("button", { exact: true, name: `Copy ${what} ${value}` });
      await expect(copyHandle).toHaveCount(1);
      await expect(copyHandle).toBeVisible();
      await copyHandle.click();
      expected.push(value);
      await expect
        .poll(copied, { message: `Copy ${what} writes its own value at ${width}` })
        .toEqual(expected);
    }
  }
});
