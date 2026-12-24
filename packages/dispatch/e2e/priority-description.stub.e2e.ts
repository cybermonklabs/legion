/** @stack stub
 *  Where the priority page draws its work table while the description's editor is still loading
 *  and draws its references' titles, and after: the page's own layout of one recorded priority
 *  whose description cites an issue, an issue by its key, an ask, a comment and a document, with
 *  the editor's library held in the browser, so it runs against a recording rather than against a
 *  harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  patchIssue,
} from "./api";
import { nextFrames } from "./frames";
import { stubbed } from "./stub/stub-test";

const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

const LISTS = fixture("lists");

const TITLES = 5;

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const named = await createIssue({ project: "CORE", title: "Curl and TLS" });
  const ask = await createAsk(cited.key, { question: "Which item builds the method?" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  const brief = await createIssueArtifact(cited.key, {
    content: "# The brief\n",
    name: "The order of the priorities, with the quotes of each ruling made on it since the first brief.md",
  });
  const description = [
    `Maintainers enroll open-source projects, and the team answers them: sign-ups and inbound requests, the external pull requests, publishing chosen work to the public repository, and the licence and provenance records of what it publishes. This priority is not the method that makes the work; the method is the item "Build a method for the work" (dispatch://${cited.key}/ask/${ask.id}). Placed directly below customer sales, which were deleted on 2026-11-21, so it now follows ${named.key} (dispatch://${cited.key}/comment/${comment.id}).`,
    "",
    `From the brief approved on 2026-11-19, corrected to the rulings of 2026-11-21: dispatch://${cited.key}/artifact/${brief.artifact.slug}@v1.`,
    `The order of 2026-11-17, with its quotes, is dispatch://${cited.key}.`,
    "",
    LISTS.markdown,
  ].join("\n");
  const priority = await createPriority({
    description,
    owner: "alice",
    title: "Description drawn before its editor",
  });
  for (const title of ["First work item", "Second work item", "Third work item"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { advances: [priority.id] });
  }
  return {
    ask: ask.id,
    brief: brief.artifact.slug,
    cited: cited.key,
    comment: comment.id,
    named: named.key,
    priority: priority.id,
  };
});

declare global {
  interface Window {
    firstRowTops?: number[];
    titlesAtFirstRow?: number;
  }
}

test("the priority page's first row stays where it first stood while the description's editor is built and draws its references", async ({
  page,
  scene,
}) => {
  const library = Promise.withResolvers<void>();
  const held: string[] = [];
  await page.route(EDITOR_LIBRARY, async (route) => {
    held.push(new URL(route.request().url()).pathname);
    await library.promise;
    await route.fallback();
  });
  const wholeRead = Promise.withResolvers<void>();
  const wholeHeld: string[] = [];
  await page.route(
    (url) =>
      url.pathname === "/api/v1/issues" &&
      url.searchParams.has("advances") &&
      !url.searchParams.has("limit"),
    async (route) => {
      wholeHeld.push(new URL(route.request().url()).search);
      await wholeRead.promise;
      await route.fallback();
    }
  );
  const cites = [
    `/api/v1/asks/${scene.ask}`,
    `/api/v1/comments/${scene.comment}`,
    `/api/v1/issues/${scene.cited}/summary`,
    `/api/v1/issues/${scene.named}/summary`,
  ];
  const readsOfCited: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    const reads = url.pathname.endsWith("/reference-reads")
      ? url.searchParams.getAll("read")
      : [url.pathname];
    for (const read of reads) {
      if (cites.some((cited) => read.startsWith(cited))) readsOfCited.push(read);
    }
  });
  await page.addInitScript(() => {
    const tops: number[] = [];
    window.firstRowTops = tops;
    const read = () => {
      const top = document
        .querySelector('[aria-label="Work advancing this priority"] [data-issue-row]')
        ?.getBoundingClientRect().top;
      if (top !== undefined && top !== tops.at(-1)) tops.push(top);
      if (top !== undefined && window.titlesAtFirstRow === undefined) {
        window.titlesAtFirstRow = document.querySelectorAll(
          'section[aria-label="Description"] .dispatch-reference'
        ).length;
      }
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  });
  await page.goto(`/priorities/${scene.priority}`);
  const main = page.getByTestId("main-content");
  const firstRow = main
    .getByRole("region", { name: "Work advancing this priority" })
    .locator("[data-issue-row]")
    .first();
  await expect(firstRow).toBeVisible();
  await expect(firstRow).toContainText("work item");
  const description = main.getByRole("region", { exact: true, name: "Description" });
  const editor = description.getByRole("textbox", { exact: true, name: "Description" });
  const editable = description.locator('[contenteditable="true"]');
  await expect(editor).toBeVisible();
  await expect(editor).toContainText("loose two");
  expect(wholeHeld, "the page asked for its work's whole read, and the row holds it").toHaveLength(
    1
  );
  await expect(editable).toHaveCount(0);

  await editor.evaluate((box: HTMLElement) => box.focus({ preventScroll: true }));
  await expect.poll(() => held.length, "the request for the editor's library").toBe(1);
  await expect(editor).toBeFocused();
  await expect(editable).toHaveCount(0);
  wholeRead.resolve();
  await expect(main.getByRole("group", { name: "Issues by status" })).toBeVisible();
  await expect(main.getByRole("link", { name: "Open in CORE" })).toBeVisible();
  library.resolve();
  await expect(editor).toBeVisible();
  await expect(editable).toBeFocused();
  await expect(editor).toContainText("loose two");
  for (const address of [
    `dispatch://${scene.cited}/ask/${scene.ask}`,
    `dispatch://${scene.cited}/comment/${scene.comment}`,
    `dispatch://${scene.cited}/artifact/${scene.brief}@v1`,
    `dispatch://${scene.cited}`,
  ]) {
    await expect(
      editor.locator(`.dispatch-reference[data-dispatch-href="${address}"]`),
      `the editor's title of ${address}`
    ).toHaveCount(1);
  }
  await nextFrames(page);
  expect(
    await page.evaluate(() => window.firstRowTops ?? []),
    "the first row's top in each frame from its first until the editor holds the description with its references' titles"
  ).toHaveLength(1);
  await expect(editor.locator(".dispatch-reference")).toHaveCount(TITLES);
  expect(readsOfCited, "the page's reads of the records the description cites").toEqual([]);
  expect(held, "the page asked for the editor's library once").toHaveLength(1);
  expect(
    await page.evaluate(() => window.titlesAtFirstRow),
    "the references' titles the description drew in the first frame of the first row"
  ).toBe(TITLES);
});
