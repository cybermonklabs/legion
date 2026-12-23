/** Every reader of a requirement, a check, a plan task and a reading keeps a list and the other
 *  blocks a store holds inside one: the routes give every word in order, or their documented bound
 *  with the late word past it, search finds a late nested word and names its block, and each
 *  page that mounts the text draws the block typed with every word and writes nothing as the
 *  person leaves it.
 *
 *  @stack real one Dispatch process over one Postgres, whose store creates the list-bearing shape
 *  as this build ships it, and every route and page that reads the seeded blocks */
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
  latestVersion,
  listPriorities,
  search,
} from "./api";
import { builtSchemaVersion, servedContentCapability } from "./block-schema";
import { answerAndAddReadings, corpusMarkdown, withoutAskReadings } from "./content-shapes-corpus";
import { documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import { gotoIssue } from "./issue-page";
import { blockNode, expectOpeningLanded, focusRow, rowWords } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, test } from "./test";

/** The shapes the content-versions corpus holds of each type. */
const SHAPES = [
  "paragraph-then-list",
  "list-only",
  "nested-list",
  "heading-quote-code",
  "table",
  "nested-typed-block",
] as const;

/** The open ask the spec holds, at which the Inbox opens the spec: the ask the reading stands in
 *  is answered before the reading is written, so the row opens the document at this one. */
const INBOX_ASK = "q-inbox";

/** The word each nested block of the spec ends with, which search finds it by, in place of its
 *  corpus file's late word: a late word such as late-requirement-3 shares its stems with words
 *  before it in the block, so a keyword reader that lost the nested part would still find the spec
 *  by it, where no other word of the spec holds the stem of one of these
 *  (`TestSearchFindsALateWordOfANestedListInATypedBlock`). */
const NESTED_WORDS: Readonly<Record<string, string>> = {
  "r-nested-list": "zymurgyalpha",
  "r-nested-typed-block": "zymurgybravo",
  "rd-nested-list-decision": "zymurgydelta",
  "rd-nested-list-ask": "zymurgyecho",
  "rd-nested-typed-block-decision": "zymurgykilo",
  "rd-nested-typed-block-ask": "zymurgytango",
};

/** The excerpt of a block that a mention and a graph name show: its first 480 runes
 *  (`refs.BlockExcerpt`). */
const EXCERPT_RUNES = 480;

/** One typed block of a corpus file: its type, its id, the line of text each of its paragraphs,
 *  items, headings, quoted lines and table cells reads as, in order, and the late words it holds.
 *  Code is left out: no reader of words reads it. So is a typed block of another type inside it,
 *  whose words the block's own text does not hold. */
interface CorpusBlock {
  readonly type: string;
  readonly id: string;
  readonly lines: readonly string[];
  readonly late: readonly string[];
}

/** The typed blocks of the four types in `markdown`, a corpus file, in document order. */
function corpusBlocks(markdown: string): CorpusBlock[] {
  const blocks: CorpusBlock[] = [];
  let open: { type: string; id: string; fence: string; lines: string[] } | undefined;
  let inner: string | undefined;
  let code = false;
  for (const line of markdown.split("\n")) {
    const opening = /^(:{3,})(requirement|check|plan_task|reading)\{#([^\s}]+)/.exec(line);
    if (opening !== null) {
      open = { fence: opening[1] ?? "", id: opening[3] ?? "", lines: [], type: opening[2] ?? "" };
      continue;
    }
    if (open === undefined) continue;
    if (inner !== undefined) {
      if (line === inner) inner = undefined;
      continue;
    }
    if (line === open.fence) {
      const words = open.lines.join(" ");
      blocks.push({
        id: open.id,
        late: words.match(/late-[a-z_]+-\d+/g) ?? [],
        lines: open.lines,
        type: open.type,
      });
      open = undefined;
      continue;
    }
    if (line.startsWith("```")) {
      code = !code;
      continue;
    }
    if (code) continue;
    const nested = /^(:{3,})[a-z_]+\{/.exec(line);
    if (nested !== null) {
      inner = nested[1];
      continue;
    }
    if (/^\|[\s:|-]+\|$/.test(line)) continue;
    for (const cell of line.startsWith("|") ? line.slice(1, -1).split("|") : [line]) {
      const text = cell
        .replace(/^(?:>\s?)+/, "")
        .replace(/^\s*(?:[-*]|\d+\.)\s+(?:\[[ xX]\]\s+)?/, "")
        .replace(/^#+\s+/, "")
        .trim();
      if (text !== "") open.lines.push(text);
    }
  }
  return blocks;
}

/** `markdown`, corpus files, with the last late word of each block `NESTED_WORDS` names replaced by
 *  the block's own word. */
function withNestedWords(markdown: string): string {
  const blocks = corpusBlocks(markdown);
  let replaced = markdown;
  for (const [id, word] of Object.entries(NESTED_WORDS)) {
    const late = blocks.find((block) => block.id === id)?.late.at(-1);
    if (late !== undefined) replaced = replaced.replace(late, word);
  }
  return replaced;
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

/** Each mount's drawing is its own soft failure, so a build that draws blocks short in several
 *  mounts names each one. */
const softly = expect.configure({ soft: true });

/** Requires `scope`, the mount `where` names, to draw each of `blocks` typed and shown, with every
 *  line of each in order as a reader sees it (`innerText`). A block that is not shown fails, since
 *  `innerText` gives a hidden element's words as its source holds them. The blocks it draws short
 *  are one failure, which names each with the first line it lacks. */
async function expectDrawn(
  scope: Locator,
  blocks: readonly CorpusBlock[],
  where: string
): Promise<void> {
  await softly
    .poll(
      async () => {
        const short: string[] = [];
        for (const block of blocks) {
          const drawn = typedBlock(scope, block);
          if (!(await drawn.isVisible())) {
            short.push(`${block.id} is not shown`);
            continue;
          }
          const missing = missingInOrder(await drawn.innerText(), block.lines);
          if (missing !== undefined) short.push(`${block.id} lacks: ${missing}`);
        }
        return short;
      },
      { message: `${where}: each block drawn typed, with every line in order` }
    )
    .toEqual([]);
}

/** The element of `scope` that draws typed block `block`. */
function typedBlock(scope: Locator, block: CorpusBlock): Locator {
  return scope.locator(`[data-proof-block-type="${block.type}"][data-block-id="${block.id}"]`);
}

// SLOW(>=2s): one process and a seeded corpus, then every route and page that reads it
test("every reader keeps a list-bearing requirement, check, plan task and reading", async ({
  page,
}) => {
  test.setTimeout(300_000);
  const written = [
    ...SHAPES.map((shape) => corpusMarkdown("requirement", shape)),
    ...SHAPES.map((shape) => corpusMarkdown("reading", shape)),
    `:::ask{#${INBOX_ASK} urgency="med" multiple="false"}\nWhich block does the Inbox open the spec at?\n:::\n`,
  ].join("\n");
  const spec = withNestedWords(written);
  const plan = SHAPES.map((shape) => corpusMarkdown("plan_task", shape)).join("\n");
  const verification = SHAPES.map((shape) => corpusMarkdown("check", shape)).join("\n");
  const description = withNestedWords(
    SHAPES.map((shape) => corpusMarkdown("requirement", shape)).join("\n")
  );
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
  expect(
    await servedContentCapability(),
    "the server creates the four types' list-bearing shape from this build's version"
  ).toBe(builtSchemaVersion);
  const unread = withoutAskReadings(spec);
  const issue = await createIssue({
    project: "READ",
    spec: unread.markdown,
    title: "Readers of lists",
  });
  await answerAndAddReadings(issue.key, issue.primary_artifact_id, unread.readings);
  const { artifact: planDocument } = await createIssueArtifact(issue.key, {
    content: plan,
    name: "plan.md",
  });
  const { artifact: checksDocument } = await createIssueArtifact(issue.key, {
    content: verification,
    name: "verification.md",
  });
  const priority = await createPriority({
    description,
    owner: "alice",
    title: "A description holding a list",
  });
  const specId = issue.primary_artifact_id;
  const specSlug = (await getArtifact(specId)).slug;
  const documents = [
    {
      blocks: specBlocks,
      id: specId,
      name: "the spec",
      path: `/issues/${issue.key}/spec`,
      slug: specSlug,
    },
    {
      blocks: tasks,
      id: planDocument.id,
      name: "the plan",
      path: `/issues/${issue.key}/artifacts/${planDocument.slug}`,
      slug: planDocument.slug,
    },
    {
      blocks: checks,
      id: checksDocument.id,
      name: "the verification document",
      path: `/issues/${issue.key}/artifacts/${checksDocument.slug}`,
      slug: checksDocument.slug,
    },
  ];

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
    for (const [id, word] of Object.entries(NESTED_WORDS)) {
      expect(
        specBlocks.find((block) => block.id === id)?.lines.at(-1),
        `the spec's ${id} ends with ${word}`
      ).toContain(word);
      await expect
        .poll(
          async () =>
            ((await search(word)).results ?? []).some(
              (hit) =>
                hit.kind === "document" &&
                hit.id === specId &&
                (hit.snippet ?? "").includes("<mark>") &&
                (hit.snippet ?? "").replace(/<\/?mark>/g, "").includes(word)
            ),
          { message: `search for ${word} marks it in the spec`, timeout: 60_000 }
        )
        .toBe(true);
    }
  });

  await test.step("the document page draws each block typed", async () => {
    for (const document of documents) {
      await page.goto(document.path);
      await expectDrawn(documentEditor(page), document.blocks, `${document.name}'s document page`);
    }
  });

  await test.step("a version page draws each block typed", async () => {
    for (const document of documents) {
      const number = await latestVersion(document.id);
      await page.goto(`/issues/${issue.key}/artifacts/${document.slug}?v=${number}`);
      await expectDrawn(
        page.getByRole("region", { name: `Document version ${number}` }),
        document.blocks,
        `${document.name}'s version page`
      );
    }
  });

  await test.step("the Inbox pane's document draws each block of the spec", async () => {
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
    await expectDrawn(pane, specBlocks, "the Inbox pane");
  });

  await test.step("the issue page's rows and the row editor", async () => {
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectOpeningLanded(page);
    // A focused row draws its block's words whole, from the server's reading of the block
    // (`NodeRow.tsx`'s `RowText`): each paragraph, item and nested item on a line of its own. The
    // outline draws a row of each requirement, plan task and check of the spec, the plan and the
    // verification document (`useIssueTree.ts`'s `treeDocumentIds`).
    const outline = [
      { blocks: requirements, id: specId, slug: specSlug },
      { blocks: tasks, id: planDocument.id, slug: planDocument.slug },
      { blocks: checks, id: checksDocument.id, slug: checksDocument.slug },
    ];
    for (const { blocks, slug } of outline) {
      for (const block of blocks) {
        const words = rowWords(await focusRow(page, blockNode(slug, block.id)));
        await softly
          .poll(async () => missingInOrder(await words.innerText(), block.lines), {
            message: `the issue page's focused row of ${block.id} draws every line in order`,
          })
          .toBeUndefined();
      }
    }
    const before = await Promise.all(
      outline.map(async ({ id }) => (await getArtifactText(id)).markdown)
    );
    for (const { blocks, slug } of outline) {
      for (const block of blocks) {
        const row = await focusRow(page, blockNode(slug, block.id));
        await page.keyboard.press("Enter");
        const editor = row.getByRole("textbox", { name: "Document editor" });
        await expect(editor, `the row editor of ${block.id} takes the caret`).toBeFocused();
        await expectDrawn(editor, [block], "the row editor");
        await page.keyboard.press("Escape");
        await page.keyboard.press("Escape");
        await expect(editor).toHaveCount(0);
      }
    }
    for (const [index, { id }] of outline.entries()) {
      expect(
        (await getArtifactText(id)).markdown,
        `leaving the row editor writes nothing to ${id}`
      ).toBe(before[index]);
    }
  });

  await test.step("a priority description holding every shape, opened by a writer", async () => {
    const stored = async () =>
      JSON.stringify(
        ((await listPriorities()).priorities ?? []).find((one) => one.id === priority.id)
      );
    const before = await stored();
    await page.goto(`/priorities/${priority.id}`);
    const editor = page.getByRole("textbox", { exact: true, name: "Description" });
    await expectDrawn(editor, requirements, "the priority description");
    await expect(editor, "the writer edits the description").toHaveAttribute(
      "contenteditable",
      "true"
    );
    await expect(editor).not.toHaveAttribute("aria-readonly", "true");
    await expect(page.getByText(/^This description could not be drawn/)).toHaveCount(0);
    await page.goto(`/issues/${issue.key}`);
    expect(await stored(), "leaving the description writes nothing").toBe(before);
  });
});
