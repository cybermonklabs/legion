/** @stack real each row reads an issue that the server seeded with a requirement in its conversation
 *  tree or in its written spec, and measures the one issue page at the widths it names */
import { createIssue, createProject, editArtifact } from "./api";
import { setDefaultFont } from "./default-font";
import { documentEditor } from "./editor";
import { readAnswered } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { comment, operate } from "./tree-store";
import { assertPageFits } from "./unclipped";

const UNBROKEN_PATH =
  "packages/dispatch/web/src/features/issue/useIssueHeaderWrites.ts/and/one/more/segment/to/pass/one/hundred.ts";

const GONE_COMMENT = "5f0c2a9e-7d41-4b8a-9c3e-2e6d1b7a4c90";

const CITED = `:is(a[href*="${GONE_COMMENT}"], [data-dispatch-href*="${GONE_COMMENT}"], [data-dispatch-ref*="${GONE_COMMENT}"], [data-dispatch-missing*="${GONE_COMMENT}"])`;

function sizeAt(width: number): { height: number; width: number } {
  return { height: width < 1024 ? 844 : 900, width };
}

async function open(page: Page, key: string, tab: string): Promise<void> {
  await page.goto(`/issues/${key}/${tab}?conversation=tree&issue_page=new`);
  await expect(
    page.locator("[data-issue-page]"),
    `${key}/${tab} is not the one issue page`
  ).toHaveCount(1);
  await expect(page.getByTestId("issue-tabs"), `${key}/${tab} drew no row of tabs`).toBeVisible();
}

interface TreeRequirement {
  readonly id: string;
  readonly key: string;
}

async function treeRequirement(
  project: string,
  words: (key: string) => string
): Promise<TreeRequirement> {
  await createProject({ key: project, name: "A requirement in the tree" });
  const { key } = await createIssue({ project, title: "A requirement of this issue is long" });
  const post = await comment(key, `dispatch://${key}`, "What does the page read at load?", "alice");
  const written = await operate(key, {
    kind: "requirement",
    op: "create",
    text: words(key),
    under: `dispatch://${key}/comment/${post}`,
  });
  return { id: written.address.replace(/^dispatch:\/\//, ""), key };
}

async function writtenRequirement(
  project: string,
  words: (key: string) => string
): Promise<string> {
  await createProject({ key: project, name: "A requirement in the written spec" });
  const issue = await createIssue({
    force: true,
    project,
    spec: ":::requirement{#r-first}\nThe page draws its first screen at load.\n:::\n",
    title: "A requirement of this issue's spec is long",
  });
  const spec = issue.primary_artifact_id ?? "";
  expect(spec, "the seeded issue holds no spec").not.toBe("");
  await editArtifact(spec, {
    ops: [
      {
        after: "block:r-first",
        markdown: `:::requirement{#r-words}\n${words(issue.key)}\n:::`,
        op: "insert",
      },
    ],
  });
  return issue.key;
}

function linesOutside(target: Locator): Promise<string[]> {
  return target.evaluate((element) => {
    const right = document.documentElement.clientWidth;
    const found: string[] = [];
    const own = element.getBoundingClientRect();
    if (own.left < -0.5 || own.right > right + 0.5) {
      found.push(`the box stands from ${own.left} to ${own.right} px`);
    }
    const words = document.createRange();
    words.selectNodeContents(element);
    for (const line of words.getClientRects()) {
      if (line.width === 0) continue;
      if (line.left < -0.5 || line.right > right + 0.5) {
        found.push(`a line stands from ${line.left} to ${line.right} px`);
      }
    }
    return found;
  });
}

// SLOW(>=2s): a requirement node seeded, then eight cold loads, Conversation and Spec at four widths
test("a requirement node whose words hold an unbroken run keeps the page inside its viewport in Conversation and in Spec @phone", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const { id, key } = await treeRequirement(
    "FITTREE",
    () => `The page reads ${UNBROKEN_PATH} at load.`
  );
  const homes = [
    { drawn: page.locator(`[data-tree-row="${id}"] [data-tree-words]`), tab: "conversation" },
    {
      drawn: page.locator(`[data-tree-view="spec"] [data-view-requirement="${id}"]`),
      tab: "spec",
    },
  ];
  for (const width of [320, 390, 1440, 1920]) {
    await page.setViewportSize(sizeAt(width));
    for (const { drawn, tab } of homes) {
      await open(page, key, tab);
      await expect(drawn, `${tab} draws no row of the requirement at ${width} px`).toBeVisible();
      await expect(
        drawn,
        `${tab} draws none of the requirement's words at ${width} px`
      ).toContainText(UNBROKEN_PATH);
      await assertPageFits(page);
      expect(
        await linesOutside(drawn),
        `${tab}: the requirement stands past the viewport at ${width} px`
      ).toEqual([]);
    }
  }
});

// SLOW(>=2s): a written spec seeded, then four cold loads of Spec, one at each width
test("a requirement of the written spec whose words hold an unbroken run keeps the page inside its viewport @phone", async ({
  page,
}) => {
  const key = await writtenRequirement("FITDOC", () => `The page reads ${UNBROKEN_PATH} at load.`);
  for (const width of [320, 390, 1440, 1920]) {
    await page.setViewportSize(sizeAt(width));
    await open(page, key, "spec");
    const words = documentEditor(page).getByText(UNBROKEN_PATH, { exact: false }).first();
    await expect(words, `Spec draws none of the requirement's words at ${width} px`).toBeVisible();
    await expect(page.locator('[data-tree-view="spec"]')).toHaveCount(0);
    await assertPageFits(page);
    expect(
      await linesOutside(words),
      `the requirement stands past the viewport at ${width} px`
    ).toEqual([]);
  }
});

// SLOW(>=2s): two issues seeded, four cold loads of Spec at 390 and 320 px, and two more at a 32 px default font
test("a requirement that cites a gone post keeps the page inside its viewport at 390 and 320 px, and its words keep their leading at a default font of 32 px", async ({
  page,
}) => {
  test.setTimeout(120_000);
  const cites = (key: string) =>
    `Answer dispatch://${key}/comment/${GONE_COMMENT} at once, then read the rest.`;
  const written = await writtenRequirement("GONEDOC", cites);
  const tree = await treeRequirement("GONETREE", cites);
  const inTree = page
    .locator(`[data-tree-view="spec"] [data-view-requirement="${tree.id}"]`)
    .locator(CITED)
    .first();
  const writtenBlock = documentEditor(page).locator('[data-block-id="r-words"]');
  const homes = [
    {
      cited: undefined,
      drawn: writtenBlock.locator("p", { hasText: GONE_COMMENT }),
      key: written,
      what: "the written spec",
    },
    { cited: inTree, drawn: inTree, key: tree.key, what: "the tree's Spec view" },
  ];
  const openSpec = async (key: string, reads: boolean) => {
    const answered = reads
      ? readAnswered(page, (read) => read.pathname === `/api/v1/comments/${GONE_COMMENT}`, 404)
      : undefined;
    await open(page, key, "spec");
    await answered;
  };
  for (const { cited, drawn, key, what } of homes) {
    for (const width of [390, 320]) {
      await page.setViewportSize(sizeAt(width));
      await openSpec(key, cited === undefined);
      await expect(
        drawn,
        `${what} draws none of the words that cite the gone post at ${width} px`
      ).toBeVisible();
      if (cited === undefined) {
        await expect(
          writtenBlock.getByText(`dispatch://${key}/comment/${GONE_COMMENT}`),
          `${what} does not write the gone post's address as it stands at ${width} px`
        ).toBeVisible();
        await expect(
          writtenBlock.locator("a[href], .dispatch-reference"),
          `${what} draws a link for the gone post after its read answered at ${width} px`
        ).toHaveCount(0);
      } else {
        await expect
          .soft(
            cited,
            `${what} draws no link for the gone post the requirement cites at ${width} px`
          )
          .toBeVisible();
      }
      await assertPageFits(page);
    }
  }
  for (const { cited, drawn, key, what } of homes) {
    await openSpec(key, cited === undefined);
    await setDefaultFont(page, 32);
    await expect(drawn).toBeVisible();
    const leading = await drawn.evaluate((words) => {
      const lines = words.closest("p") ?? words.parentElement ?? words;
      const { fontSize, lineHeight } = getComputedStyle(lines);
      return Number.parseFloat(lineHeight) / Number.parseFloat(fontSize);
    });
    expect(
      leading,
      `with a default font of 32 px the lines of the requirement stand on each other in ${what}`
    ).toBeGreaterThan(1.5);
  }
});
