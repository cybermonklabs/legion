/** @stack real: capture the synthetic uploaded video on its file page. */
import { createIssue, createProject } from "./api";
import { filePage, uploadFixture } from "./file-kinds";
import { expect, test } from "./test";
import { withAlice } from "./users";

test("the uploaded synthetic video appears on its page", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic media render" });
  const file = await uploadFixture(issue.key, "clip.webm");
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const video = page.getByRole("region", { name: "clip.webm version 1" }).locator("video");
    await expect(video).toHaveAttribute("data-file-view-drawn", "");
    await video.evaluate(async (element: HTMLVideoElement) => {
      element.muted = true;
      await element.play();
    });
    await expect.poll(() => video.evaluate((element: HTMLVideoElement) => element.currentTime)).toBeGreaterThan(0.2);
    await video.hover();
    await page.screenshot({ path: "/work/screens/media.png", animations: "disabled" });
  });
});
