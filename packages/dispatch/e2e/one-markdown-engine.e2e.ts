/** The browser must observe the built chunks: a unit test's warm engine cannot prove when a
 * cold page downloads its parser.
 * @stack real the server's display trees, the built page's chunks and their resource timing */
import { createIssue, createMessage, createProject } from "./api";
import { expect, type Page, test } from "./test";

/** The headless assembly's entry chunk and the parse worker, as Vite names them after their
 *  source modules. The row requires at least one such request after the first edit, so a build
 *  that renamed them fails here instead of checking an empty set. */
const PARSER_ENTRY = String.raw`/(?:lib-headless|markdown-parse\.worker)-[^/]+\.js(?:\?|$)`;
const FIRST_SCREEN = "one-engine-server-first-screen";
const SERVER_WORDS = "ServerTreeFirstScreen";

/** The parser requests the page made, each with when it started, on the page's own clock. */
function parserRequests(page: Page) {
  return page.evaluate(
    (pattern) =>
      performance
        .getEntriesByType("resource")
        .filter((entry) => new RegExp(pattern).test(entry.name))
        .map(({ name, startTime }) => ({ name, startTime })),
    PARSER_ENTRY
  );
}

test("server-tree first screen precedes parser requests and the first edit loads the parser", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "One Markdown engine", spec: "Spec." });
  // A stored message arrives with the server's display tree: its first screen needs no parser.
  await createMessage(issue.key, { body: `Server **${SERVER_WORDS}** words.` });

  // Before the page loads: keep every resource entry, and mark the first screen two frames after
  // the server tree's strong words are drawn with a size.
  await page.addInitScript(
    ({ mark, words }) => {
      performance.setResourceTimingBufferSize(100_000);
      let scheduled = false;
      const observer = new MutationObserver(() => {
        if (scheduled) return;
        const strong = [...document.querySelectorAll("strong")].find(
          (element) => element.textContent === words && element.getBoundingClientRect().height > 0
        );
        if (strong === undefined) return;
        scheduled = true;
        observer.disconnect();
        requestAnimationFrame(() => requestAnimationFrame(() => performance.mark(mark)));
      });
      observer.observe(document, { childList: true, subtree: true });
    },
    { mark: FIRST_SCREEN, words: SERVER_WORDS }
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect
    .poll(() => page.evaluate((mark) => performance.getEntriesByName(mark).length, FIRST_SCREEN))
    .toBe(1);

  // The first edit loads the parser if the page's idle warm has not yet.
  const field = page.getByRole("form", { name: "Comment composer" }).getByLabel("Comment");
  await field.focus();
  await expect.poll(async () => (await parserRequests(page)).length).toBeGreaterThan(0);

  const firstScreen = await page.evaluate(
    (mark) => performance.getEntriesByName(mark)[0]?.startTime,
    FIRST_SCREEN
  );
  expect(firstScreen, "the server tree's first screen was never marked").toBeDefined();
  for (const request of await parserRequests(page)) {
    expect(
      request.startTime,
      `${request.name} started before the first screen`
    ).toBeGreaterThanOrEqual(firstScreen as number);
  }

  // The parser that loaded serves the edit: Tab nests the second item under the first.
  await field.fill("- one\n- two");
  await expect
    .poll(async () => {
      await field.press("End");
      await field.press("Tab");
      return field.inputValue();
    })
    .toBe("- one\n  - two");
});
