/** Every reader of a requirement, a check, a plan task and a reading keeps a list and the other
 *  blocks a store holds inside one: the routes give every word in order, or their documented bound
 *  with the late word past it, search finds a late nested word and names its block, and each
 *  page that mounts the text draws the block typed with every word and writes nothing as the
 *  person leaves it.
 *
 *  @stack real one Dispatch process over one Postgres, whose store creates the list-bearing shape
 *  only while the test seeds it, and every route and page that reads the seeded blocks */
import {
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createPriority,
  createProject,
  createProjectDocument,
  getArtifact,
  getArtifactText,
  getArtifactVersionBlocks,
  getIssue,
  getIssueCoverage,
  getIssueResults,
  getReferencesFrom,
  getReferencesTo,
  getSpecForm,
  listPriorities,
  search,
} from "./api";
import {
  builtSchemaVersion,
  makeContentCapabilityCreatable,
  restoreContentCapability,
  servedContentCapability,
} from "./block-schema";
import { answerAndAddReadings, corpusMarkdown, withoutAskReadings } from "./content-shapes-corpus";
import { documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import { gotoIssue } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, test } from "./test";

/** The shapes the content-versions corpus holds of each type. */
const SHAPES = ["paragraph-then-list", "list-only", "nested-list", "heading-quote-code"] as const;

/** The open ask the spec holds, at which the Inbox opens the spec: the ask the reading stands in
 *  is answered before the reading is written, so the row opens the document at this one. */
const INBOX_ASK = "q-inbox";

/** The excerpt of a block that a mention and a graph name show: its first 480 runes
 *  (`refs.BlockExcerpt`). */
const EXCERPT_RUNES = 480;

/** One typed block of a corpus file: its type, its id, the line of text each of its paragraphs,
 *  items, headings and quoted lines reads as, in order, and the late words it holds. Code is left
 *  out: no reader of words reads it. */
interface CorpusBlock {
  readonly type: string;
  readonly id: string;
  readonly lines: readonly string[];
  readonly late: readonly string[];
}

/** The typed blocks of the four types in `markdown`, a corpus file, in document order. */
function corpusBlocks(markdown: string): CorpusBlock[] {
  const blocks: CorpusBlock[] = [];
  let open: { type: string; id: string; lines: string[] } | undefined;
  let code = false;
  for (const line of markdown.split("\n")) {
    const opening = /^:::(requirement|check|plan_task|reading)\{#([^\s}]+)/.exec(line);
    if (opening !== null) {
      open = { id: opening[2] ?? "", lines: [], type: opening[1] ?? "" };
      continue;
    }
    if (open === undefined) continue;
    if (line === ":::") {
      const words = open.lines.join(" ");
      blocks.push({ ...open, late: words.match(/late-[a-z_]+-\d+/g) ?? [] });
      open = undefined;
      continue;
    }
    if (line.startsWith("```")) {
      code = !code;
      continue;
    }
    const text = line
      .replace(/^(?:>\s?)+/, "")
      .replace(/^\s*(?:[-*]|\d+\.)\s+(?:\[[ xX]\]\s+)?/, "")
      .replace(/^#+\s+/, "")
      .trim();
    if (!code && text !== "") open.lines.push(text);
  }
  return blocks;
}

/** What of `lines` `text` lacks, read in order: the first line it does not hold after the line
 *  before it, or undefined where it holds every one. */
function missingInOrder(text: string, lines: readonly string[]): string | undefined {
  let at = 0;
  for (const line of lines) {
    const found = text.indexOf(line, at);
    if (found < 0) return line;
    at = found + line.length;
  }
  return undefined;
}

/** Requires `text`, what `where` reads, to hold every line of each of `blocks` in order. */
function expectEveryLine(text: string, blocks: readonly CorpusBlock[], where: string): void {
  for (const block of blocks) {
    expect(
      missingInOrder(text, block.lines),
      `${where}: ${block.id}'s words in order`
    ).toBeUndefined();
  }
}

/** Every string a JSON answer holds, at any depth. */
function stringsOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsOf);
  if (value !== null && typeof value === "object") return Object.values(value).flatMap(stringsOf);
  return [];
}

/** Requires the text `locator` draws to hold every line of `block`, in order, its block drawn
 *  typed: `locator` is the block's own element. */
async function expectDrawn(locator: Locator, block: CorpusBlock, where: string): Promise<void> {
  await expect(locator, `${where}: ${block.id} drawn typed`).toBeVisible();
  await expect
    .poll(async () => missingInOrder(await locator.innerText(), block.lines), {
      message: `${where}: ${block.id} draws every word in order`,
    })
    .toBeUndefined();
}

/** The element of `scope` that draws typed block `block`. */
function typedBlock(scope: Locator, block: CorpusBlock): Locator {
  return scope.locator(`[data-proof-block-type="${block.type}"][data-block-id="${block.id}"]`);
}

/** Puts the four types' list-bearing shape back to never created, as the store ships it, and
 *  waits until the server serves it so. The row has the store create the shape while it seeds
 *  (`makeContentCapabilityCreatable`), and the reset keeps the schema's own nodes (e2e/reset.ts),
 *  so every row does this before and after as well: a row that failed before its end must not
 *  leave the next one on a store that creates the shape. */
async function shipContentCapability(): Promise<void> {
  await restoreContentCapability();
  await expect.poll(() => servedContentCapability()).toBeNull();
}

test.beforeEach(shipContentCapability);
test.afterEach(shipContentCapability);

// SLOW(>=2s): one process and a seeded schema change, then every route and page that reads it
test("every reader keeps a list-bearing requirement, check, plan task and reading", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const spec = [
    ...SHAPES.map((shape) => corpusMarkdown("requirement", shape)),
    ...SHAPES.map((shape) => corpusMarkdown("reading", shape)),
    `:::ask{#${INBOX_ASK} urgency="med" multiple="false"}\nWhich block does the Inbox open the spec at?\n:::\n`,
  ].join("\n");
  const plan = SHAPES.map((shape) => corpusMarkdown("plan_task", shape)).join("\n");
  const verification = SHAPES.map((shape) => corpusMarkdown("check", shape)).join("\n");
  const description = corpusMarkdown("requirement", "paragraph-then-list");
  const specBlocks = corpusBlocks(spec);
  const requirements = specBlocks.filter((block) => block.type === "requirement");
  const readings = specBlocks.filter((block) => block.type === "reading");
  const tasks = corpusBlocks(plan);
  const checks = corpusBlocks(verification);
  const widened = requirements.find((block) => block.id === "r-paragraph-then-list");
  const askReading = readings.find((block) => block.id === "rd-paragraph-then-list-ask");
  expect(widened, "the corpus holds r-paragraph-then-list").toBeDefined();
  expect(askReading, "the corpus holds rd-paragraph-then-list-ask").toBeDefined();
  if (widened === undefined || askReading === undefined) return;

  await createProject({ key: "READ", name: "Readers of typed block lists" });
  await makeContentCapabilityCreatable();
  await expect.poll(() => servedContentCapability()).toBe(builtSchemaVersion);
  const unread = withoutAskReadings(spec);
  const issue = await createIssue({
    project: "READ",
    spec: unread.markdown,
    title: "Readers of lists",
  });
  await answerAndAddReadings(issue.key, issue.primary_artifact_id, unread.readings);
  await createIssueArtifact(issue.key, { content: plan, name: "plan.md" });
  await createIssueArtifact(issue.key, { content: verification, name: "verification.md" });
  const priority = await createPriority({ description, owner: "alice", title: "A held list" });
  await shipContentCapability();
  const specId = issue.primary_artifact_id;
  const specText = (await getArtifactText(specId)).markdown;

  await test.step("the routes read every word in order", async () => {
    // spec-form answers findings, each with its text's first 160 runes, not the text: a statement
    // of more than two sentences is a "sentences" finding, which each list-bearing requirement is
    // only when its items are read as its sentences.
    const findings = (await getSpecForm(specId)).findings ?? [];
    for (const block of requirements) {
      const sentences = findings.find(
        (finding) => finding.node === block.id && finding.rule === "sentences"
      );
      expect(sentences, `spec-form judges ${block.id} with its items as sentences`).toBeDefined();
      expect(sentences?.excerpt, `spec-form: ${block.id}'s excerpt opens with its words`).toContain(
        (block.lines[0] ?? "").slice(0, 60)
      );
    }
    expectEveryLine(JSON.stringify(await getIssueCoverage(issue.key)), requirements, "coverage");
    expectEveryLine(JSON.stringify(await getIssueResults(issue.key)), checks, "results");
    const named = await createNamedVersion(specId, "The spec with its lists");
    expectEveryLine(
      JSON.stringify(await getArtifactVersionBlocks(specId, named.number)),
      specBlocks,
      "the spec's version blocks"
    );
    const planId = (await getIssue(issue.key)).plan_artifact_id ?? "";
    expect(planId, "the issue names its plan").not.toBe("");
    const planVersion = await createNamedVersion(planId, "The plan with its lists");
    expectEveryLine(
      JSON.stringify(await getArtifactVersionBlocks(planId, planVersion.number)),
      tasks,
      "the plan's version blocks"
    );
    const address = `dispatch://${issue.key}/spec#b-${widened.id}`;
    expect(
      stringsOf(await getReferencesTo(address)).some(
        (text) => missingInOrder(text, widened.lines) === undefined
      ),
      "the references block read holds the block's whole text"
    ).toBe(true);
    const citing = await createProjectDocument("READ", {
      content: `The list stands in ${address} and nowhere else.\n`,
      name: "Citing",
    });
    let excerpt: string | undefined;
    await expect
      .poll(
        async () => {
          const { edges } = await getReferencesFrom(
            `dispatch://READ/artifact/${citing.artifact.slug}`
          );
          excerpt = (edges ?? []).find(
            (edge) => edge.kind === "mentions" && edge.node.block_id === widened.id
          )?.excerpt?.text;
          return excerpt;
        },
        { message: "the citing document's mention of the block carries the block's excerpt" }
      )
      .toBeDefined();
    const cut = excerpt ?? "";
    expect(
      missingInOrder(cut, widened.lines.slice(0, 2)),
      "the excerpt reads from the block's opening line into its list"
    ).toBeUndefined();
    expect(cut, "the excerpt stops before the block's late word").not.toContain(
      widened.late[0] ?? ""
    );
    expect([...cut].length, "the excerpt keeps the 480-rune bound").toBeLessThanOrEqual(
      EXCERPT_RUNES
    );
  });

  // The stack runs no embedder, so the meaning hit that names the block is the api row's
  // (TestSearchFindsALateWordOfANestedListInATypedBlock); the keyword hit names the spec and marks
  // the word, which only a read of the whole nested list finds.
  await test.step("search finds a late nested word in the spec", async () => {
    for (const block of [...requirements, ...readings].filter((one) => one.id.includes("nested"))) {
      const late = block.late.at(-1) ?? "";
      await expect
        .poll(
          async () =>
            ((await search(late)).results ?? []).some(
              (hit) =>
                hit.kind === "document" &&
                hit.id === specId &&
                (hit.snippet ?? "").includes("<mark>") &&
                (hit.snippet ?? "").replace(/<\/?mark>/g, "").includes(late)
            ),
          { message: `search for ${late} marks it in the spec`, timeout: 60_000 }
        )
        .toBe(true);
    }
  });

  await test.step("the document page draws each block typed", async () => {
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(widened.lines[0] ?? "");
    for (const block of specBlocks) {
      await typedBlock(documentEditor(page), block).scrollIntoViewIfNeeded();
      await expectDrawn(typedBlock(documentEditor(page), block), block, "the document page");
    }
  });

  await test.step("a version page draws the widened block typed", async () => {
    await page.goto(`/issues/${issue.key}/artifacts/spec?v=1`);
    const version = page.getByRole("region", { name: "Document version 1" });
    await expectDrawn(typedBlock(version, widened), widened, "the version page");
  });

  await test.step("the Inbox pane's document draws the reading under the answered ask", async () => {
    let ask: string | undefined;
    await expect
      .poll(
        async () => {
          ask = ((await getIssue(issue.key)).open_asks ?? []).find(
            (row) => row.block_id === INBOX_ASK
          )?.id;
          return ask;
        },
        { message: "the spec's open ask is indexed" }
      )
      .toBeDefined();
    await page.goto(`/?item=${encodeURIComponent(ask ?? "")}`);
    const pane = inboxPane(page).getByRole("article", { exact: true, name: "Document" });
    await typedBlock(pane, askReading).scrollIntoViewIfNeeded();
    await expectDrawn(typedBlock(pane, askReading), askReading, "the Inbox pane");
  });

  await test.step("the issue page's rows and the row editor", async () => {
    const { slug } = await getArtifact(specId);
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectOpeningLanded(page);
    // A focused row draws its block's words whole, from the server's reading of the block
    // (`NodeRow.tsx`'s `RowText`): each paragraph, item and nested item on a line of its own.
    for (const block of requirements) {
      const words = rowWords(await focusRow(page, blockNode(slug, block.id)));
      await expect
        .poll(async () => missingInOrder(await words.innerText(), block.lines), {
          message: `the issue page's focused row of ${block.id} draws every line in order, to its late word ${block.late.at(-1)}`,
        })
        .toBeUndefined();
    }
    const row = await focusRow(page, blockNode(slug, widened.id));
    await page.keyboard.press("Enter");
    const editor = row.getByRole("textbox", { name: "Document editor" });
    await expect(editor).toBeFocused();
    await expectDrawn(typedBlock(editor, widened), widened, "the row editor");
    await page.keyboard.press("Escape");
    await page.keyboard.press("Escape");
    await expect(editor).toHaveCount(0);
    expect((await getArtifactText(specId)).markdown, "leaving the row editor writes nothing").toBe(
      specText
    );
  });

  await test.step("a priority description holding the block, opened by a writer", async () => {
    const stored = async () =>
      JSON.stringify(
        ((await listPriorities()).priorities ?? []).find((one) => one.id === priority.id)
      );
    const before = await stored();
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    for (const line of widened.lines) await expect(editor).toContainText(line);
    await expect(editor).toHaveAttribute("aria-readonly", "true");
    await expect(
      page.getByText(
        "This version of Dispatch can show this description but not edit it, because it holds content that this version cannot create."
      )
    ).toBeVisible();
    await expect(page.getByText(/^This description could not be drawn/)).toHaveCount(0);
    await page.goto(`/issues/${issue.key}`);
    expect(await stored(), "leaving the description writes nothing").toBe(before);
  });
});
