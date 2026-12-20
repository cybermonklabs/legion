/** The surfaces `e2e/parse-count.e2e.ts` walks, one for each surface of the inventory
 *  (`e2e/stored-text-pages.ts`) and in its order: what each does to put the stored texts
 *  `e2e/stored-text-seed.ts` seeded on the screen, and the words it drew of each. */
import { expect, type Locator, type Page } from "@playwright/test";

import { DECISION_ACT_WORDS } from "../web/src/features/decision-card/decision-card-words";
import { pane } from "./agent-workspace";
import { plannerSession } from "./agents";
import { documentEditor } from "./editor";
import { DONE, selectRow } from "./inbox-pane";
import { modKey } from "./keyboard-palette";
import type { StoredTextSurface } from "./stored-text-pages";
import {
  approvalSpec,
  approvalSummary,
  backfillMessage,
  brassLabel,
  checkWords,
  compassQuestion,
  decidedWords,
  finishedReply,
  gateReason,
  groundReason,
  hangarQuestion,
  keeperSessionID,
  lengthyLead,
  logbookComment,
  marginComment,
  observedWords,
  plain,
  priorityDescription,
  quotedBlock,
  type Seeded,
  searchTerm,
  statements,
  taskWords,
  unkeptArtifactID,
  unknownMachine,
  untitledReference,
  wordingReason,
} from "./stored-text-seed";

/** One page this spec counts the parses of: its name, what it does to put the stored texts the
 *  walk seeded on the screen, and the words it drew of each. */
export interface Surface {
  /** The page's name in the inventory (`storedTextSurfaces`). */
  readonly name: StoredTextSurface;
  readonly show: (page: Page) => Promise<void>;
  /** One entry per seeded stored passage the surface covers, in `seeds`' order: the words, white
   *  space collapsed, of the whole element that holds the passage - the renderer's root, a row's
   *  text, a plain-text projection's element or a named region - never the word `show` waited
   *  for alone. A page that drew a passage from its tree and the same page that parsed its
   *  markdown hold the same words there. */
  readonly words: (page: Page) => Promise<readonly string[]>;
  /** The plain words of each passage's seed, the seed with its marks taken out, which the entry
   *  of `words` in its place holds. */
  readonly seeds: readonly string[];
}

/** The renderer's root, which every body it draws stands in (`markdown-engine.ts`'s
 *  `markdownClassName`), a row's text (`RowText`) included. */
const RENDERED = ".dispatch-markdown";

/** A word a stored text holds in bold: drawn, it is a `strong` of its own, whether the page read
 *  it from a tree or parsed it; undrawn, there is no such element at all. */
function bold(scope: Page | Locator, word: string): Locator {
  return scope
    .locator("strong")
    .filter({ hasText: new RegExp(`^${word}$`) })
    .first();
}

/** `text` with each run of white space one space, as the walks compare the words of a passage. */
function collapsed(text: string): string {
  return text.replace(/\s+/gu, " ").trim();
}

/** The words of `element`, the whole element a passage stands in. */
async function wordsOf(element: Locator): Promise<string> {
  return collapsed(await element.innerText());
}

/** The words of the nearest element around `inner` that `holder` selects: by default the
 *  renderer's root around a bold word of the passage. */
async function wordsAround(inner: Locator, holder = RENDERED): Promise<string> {
  // Every caller reads `words` only after its surface's `show` has awaited the passage drawn, so
  // the element and its holder are already on the page when this probe reads them.
  const text = await inner.evaluate((node, selector) => {
    const held = node.closest(selector);
    // A passage inside a closed disclosure is on the page and not rendered, where `innerText`
    // answers nothing: its text is what it holds.
    if (!(held instanceof HTMLElement)) return null;
    return held.checkVisibility() ? held.innerText : (held.textContent ?? "");
  }, holder);
  if (text === null) throw new Error(`no ${holder} holds the passage`);
  return collapsed(text);
}

/** The words of each passage a walk drew on a view it then left: a click that opens another view
 *  takes them off the page before `words` reads it. */
const leftBehind = new WeakMap<Page, string[]>();

async function keepWords(page: Page, element: Locator): Promise<void> {
  const kept = leftBehind.get(page) ?? [];
  kept.push(await wordsOf(element));
  leftBehind.set(page, kept);
}

function keptWords(page: Page): readonly string[] {
  return leftBehind.get(page) ?? [];
}

/** The first answer of the ask answered twice, as its card on the Conversation tab draws it in
 *  its list of earlier answers, in the commit that draws the option it chose beside it. The
 *  answer's words are what is waited for, since they draw as markup whether the page reads
 *  their tree or parses them, and so does the option it chose. The list is a closed disclosure,
 *  so the answer is on the page and hidden: attached, never visible. */
function earlierAnswer(page: Page): Locator {
  return page.locator("details strong").filter({ hasText: /^nearest$/ });
}

/** The design gate's line under today's issue header, which draws why the spec's reviewer asked
 *  for changes: the header stands over every tab (`IssuePage.tsx` mounts `IssueHeader` outside
 *  the tab panels), so every tab draws it. */
function gateReasonWord(page: Page): Locator {
  return bold(page.locator('[data-approval-step-reason="spec"]'), "rollback");
}

/** A tab of today's issue page that draws no stored text of its own: what it draws is the
 *  header's design-gate reason. */
function headerTab(name: StoredTextSurface, path: string, seeded: Seeded): Surface {
  return {
    name,
    seeds: [plain(gateReason)],
    show: async (page) => {
      await page.goto(`/issues/${seeded.issueKey}/${path}`);
      await expect(gateReasonWord(page)).toBeVisible();
    },
    words: async (page) => [await wordsAround(gateReasonWord(page))],
  };
}

/** A page that draws no stored text, opened at `path` and shown once `landmark` is: its words are
 *  the landmark's own, the one thing the page draws that the walk can name. */
function landmarkPage(
  name: StoredTextSurface,
  path: string,
  landmark: (page: Page) => Locator,
  words: string,
  settled: (page: Page) => Promise<void> = async () => {}
): Surface {
  return {
    name,
    seeds: [words],
    show: async (page) => {
      await page.goto(path);
      await expect(landmark(page)).toBeVisible();
      await settled(page);
    },
    words: async (page) => [await wordsOf(landmark(page))],
  };
}

export function surfaces(seeded: Seeded): Surface[] {
  const key = seeded.issueKey;
  return [
    {
      name: "the issue page",
      seeds: [plain("The **spec** of the issue page."), plain(gateReason)],
      show: async (page) => {
        await page.goto(`/issues/${key}`);
        await expect(bold(page, "spec")).toBeVisible();
        await expect(gateReasonWord(page)).toBeVisible();
        // The margin offers Change on the agent's decision once it has its anchor's quote, which
        // with no tree served is the stored-text reader's own read: so the counts are read after
        // that reader's chunk was asked for and ran, however late the Decisions read answers.
        await expect(
          page
            .getByRole("region", { name: "Decisions" })
            .getByRole("button", { exact: true, name: DECISION_ACT_WORDS.change })
        ).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(documentEditor(page)),
        await wordsAround(gateReasonWord(page)),
      ],
    },
    {
      name: "the decisions panel",
      seeds: [plain(decidedWords)],
      show: async (page) => {
        await page.goto(`/issues/${key}/decisions`);
        // The panel lays a decision out block by block, so what it draws is the decision's own
        // tree cut into its top-level blocks: a page that split the markdown instead would
        // parse once per block, and the counter would see every one of them.
        await expect(bold(page, "decided")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "decided"))],
    },
    {
      name: "the Inbox",
      seeds: [plain("An **open** question?")],
      show: async (page) => {
        await page.goto("/");
        // The row is selected by this spec rather than left to the pane's own first choice: the
        // list is fed by two reads (the asks and the reply threads), and whichever lands first
        // decides what the pane opens, so waiting on the ask's question alone is a race this
        // spec would lose about half the time. Selecting it draws the same body deterministically.
        const row = page.locator(`[data-inbox-row="${seeded.openAskID}"]`);
        await expect(row).toBeVisible();
        await row.click();
        await expect(bold(page, "open")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "open"))],
    },
    {
      name: "the activity feed",
      seeds: ["Which instrument takes the altitude?"],
      show: async (page) => {
        await page.goto(`/issues/${key}/activity`);
        // The feed draws each event as a line of its own rather than as a body: the line of
        // alice's reply quotes the question it replies to, from the event's trees.
        await expect(activityLine(page)).toBeVisible();
      },
      // The line's description, without who and when beside it: the time moves between walks.
      words: async (page) => [await wordsOf(activityLine(page).locator(":scope > span").nth(1))],
    },
    {
      name: "a past version",
      seeds: [
        `Instruments The ${searchTerm} measures altitude.`,
        "The readings are in",
        "Each entry cites",
      ],
      show: async (page) => {
        await page.goto(`/projects/CORE/documents/${seeded.documentSlug}?version=1`);
        // The version's own section, not the document around it: the view that draws a past
        // version is what this row counts.
        await expect(versionBody(page, 1).getByText("Instruments")).toBeVisible();
        // The Referenced by panel under the version is a read of its own, which can land after
        // the version's text: the walk waits for both excerpts, the comment's and the logbook
        // block's, so the count is read once they are drawn.
        await expect(
          referencedBy(page)
            .locator("strong")
            .filter({ hasText: /^(readings|entry)$/ })
        ).toHaveCount(2);
      },
      words: async (page) => [
        await wordsOf(versionBody(page, 1)),
        await wordsAround(bold(referencedBy(page), "readings")),
        await wordsAround(bold(referencedBy(page), "entry")),
      ],
    },
    {
      name: "the search palette",
      seeds: [searchTerm],
      show: async (page) => {
        // The key waits for the Inbox's heading: pressed as the page loads, before the shell
        // has registered its keys, it can open nothing.
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press(`${await modKey(page)}+k`);
        const search = page.getByRole("combobox", { name: "Search" });
        await search.fill(searchTerm);
        await expect(firstHit(page)).toBeVisible();
      },
      // The hit's snippet: an ask's hit also says when it was answered, which moves.
      words: async (page) => [await wordsOf(firstHit(page).locator(RENDERED).first())],
    },
    {
      name: "a reference preview",
      seeds: [
        "A comment body, beside",
        "The twin of that comment.",
        "A comment body, beside",
        plain("Whichever is **nearest**, for now."),
        plain("The **target** issue, which a reference previews."),
      ],
      show: async (page) => {
        // The reader comes by an address that writes a comment's id short, which names two
        // comments: the page lists each by its first line, and the reader opens the one beside
        // the target, which the Conversation tab then draws. Both pages are one page load, so
        // the count is of both, and the list's lines are kept before the click takes them away.
        const short = seeded.commentID.slice(0, 8);
        await page.goto(`/issues/${key}/comments/${short}`);
        await expect(
          page.getByRole("heading", { name: "Several items match that link" })
        ).toBeVisible();
        await expect(page.getByRole("link", { name: "The twin of that comment." })).toBeVisible();
        const candidate = (id: string) => page.locator(`a[href="/issues/${key}/comments/${id}"]`);
        await keepWords(page, candidate(seeded.commentID));
        await keepWords(page, candidate(seeded.twinID));
        await candidate(seeded.commentID).click();
        await expect(page).toHaveURL(`/issues/${key}/comments/${seeded.commentID}`);
        // The ask cards are a read of their own, which can land after the comment hovered
        // below: the walk waits for the earlier answer one of them keeps, so the count is read
        // once it is drawn.
        await expect(earlierAnswer(page)).toBeAttached();
        await page.getByRole("link", { name: "Reference target" }).first().hover();
        await expect(page.getByRole("tooltip")).toContainText(seeded.targetKey);
        await expect(bold(page.getByRole("tooltip"), "target")).toBeVisible();
      },
      words: async (page) => [
        ...keptWords(page),
        await wordsAround(bold(page, "comment")),
        await wordsAround(earlierAnswer(page)),
        await wordsAround(bold(page.getByRole("tooltip"), "target")),
      ],
    },
    {
      name: "a block reference's card",
      seeds: [plain(lengthyLead), plain(quotedBlock)],
      show: async (page) => {
        await page.goto(`/issues/${key}/conversation`);
        // The ask cards' read, as the row above waits for it.
        await expect(earlierAnswer(page)).toBeAttached();
        // The comment longer than the parse worker's threshold, drawn: served no tree, the page
        // has posted it to the worker by then.
        await expect(bold(page, "lengthy")).toBeVisible();
        // A reference to a block of a comment is the surface `GET /api/v1/references` draws: the
        // card under the link is the text that read's node carries. The link reads as the
        // comment's citation, not the block's words, so it is found by the address it carries.
        await page.locator(`a[data-dispatch-ref="${seeded.quotedReference}"]`).first().hover();
        await expect(bold(page.getByRole("tooltip"), "quoted")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "lengthy")),
        await wordsAround(bold(page.getByRole("tooltip"), "quoted")),
      ],
    },
    {
      name: "Done",
      seeds: [plain("An **answer** of mine.")],
      show: async (page) => {
        await page.goto(DONE);
        // The answer is drawn in the record of the ask its row opens, chosen here rather than
        // left to the column's own first pick, which is the ask answered last.
        await selectRow(page, seeded.answeredAskID);
        await expect(bold(page, "answer")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "answer"))],
    },
    {
      name: "the Replies page",
      seeds: [plain("A **reply** of the planner's."), untitledReference],
      show: async (page) => {
        await page.goto("/replies");
        await expect(bold(page, "reply")).toBeVisible();
        // The card under the reply that is nothing but a reference to an untitled role, which
        // shows the reference as the body wrote it.
        await expect(
          page.getByRole("region", { name: "References" }).getByText(untitledReference)
        ).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "reply")),
        await wordsOf(page.getByRole("region", { name: "References" })),
      ],
    },
    {
      name: "the Agents page",
      seeds: [plain("A **direct** message.")],
      show: async (page) => {
        await page.goto("/agents");
        // A session's row opens its conversation with Dispatch; the direct message sits behind
        // the broadcast that followed it.
        await page.getByRole("button", { exact: true, name: plannerSession.title }).click();
        await page.getByRole("button", { name: /^Show \d+ older$/ }).click();
        await expect(bold(page, "direct")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "direct"))],
    },
    {
      name: "the Broadcasts page",
      seeds: [plain("A **broadcast** body.")],
      show: async (page) => {
        await page.goto("/agents/broadcasts");
        await expect(bold(page, "broadcast")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "broadcast"))],
    },
    {
      name: "a component's page",
      seeds: [plain("The **SPA** every reader opens.")],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture?component=web");
        await expect(bold(page, "SPA")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "SPA"))],
    },
    {
      name: "the architecture page, into a component",
      seeds: [plain("The **SPA** every reader opens.")],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture");
        // The tree read carries every component's `prose_tree`, and `ComponentDetails` is its
        // one reader, so the row walks the tree into a component the way a person does: the
        // rows themselves draw titles and bars, and the page's stored text is the prose below
        // them. The row above reaches the same component by its URL instead.
        await page
          .getByRole("list", { name: "Components" })
          .getByRole("link", { exact: true, name: "Web" })
          .click();
        await expect(bold(page, "SPA")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "SPA"))],
    },
    {
      name: "the new issue page's tree rows",
      seeds: [
        "The sighting question is",
        "The sighting question is",
        plain("A **thread** alice opened."),
      ],
      show: async (page) => {
        await page.goto(`/issues/${key}/conversation?issue_page=new`);
        // A row's words (`RowText`), the Contents entry of that row (`lineWordsRaw`) and a
        // thread's folded one line (`useNodeLine`): the tree's three readers of a stored text.
        await expect(bold(page, "sighting")).toBeVisible();
        await expect(contentsLine(page, "The sighting question is")).toBeVisible();
        await expect(foldedLine(page, plain("A **thread** alice opened."))).toBeVisible();
        // Until the batched read of the page's references answers, the row draws the ask's
        // address; then it cites the ask (`<KEY> · question by <author>`, `post-citation.ts`), so
        // both walks read its words once it does. The Contents line is cut before the reference
        // either way (`ContentsList`).
        const citedAsk = `${key} · question by ${plannerSession.title}`;
        await expect.poll(() => wordsAround(bold(page, "sighting"))).toContain(citedAsk);
      },
      words: async (page) => [
        await wordsAround(bold(page, "sighting")),
        await wordsOf(contentsLine(page, "The sighting question is")),
        await wordsOf(foldedLine(page, plain("A **thread** alice opened."))),
      ],
    },
    {
      name: "a target's name, on the new issue page's Dashboard",
      seeds: [plain(compassQuestion), plain("An **open** question?"), plain(statements.r1)],
      show: async (page) => {
        // The bare address opens Dashboard (`issue-address.ts`). The questions tile lists what
        // it counts once pressed, each by the name the page's references read answers: an ask's
        // plain words, from its `name_tree`.
        await page.goto(`/issues/${key}?issue_page=new`);
        await page.getByRole("button", { name: /^Questions waiting on others/ }).click();
        await expect(compassLink(page)).toBeVisible();
        await expect(bold(waitingQuestion(page, seeded), "open")).toBeVisible();
        await expect(shapedStatement(page)).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(compassLink(page)),
        await wordsAround(bold(waitingQuestion(page, seeded), "open")),
        await wordsOf(shapedStatement(page)),
      ],
    },
    {
      name: "the spec filter",
      seeds: [
        plain(statements.r1),
        plain(decidedWords),
        plain("An **answer** of mine."),
        brassLabel,
      ],
      show: async (page) => {
        // The statement's words are plain in both walks: served no tree, the row reads the
        // coverage read's plain words of the block (`tree-drafts.ts`), so no `strong` is awaited.
        await page.goto(`/issues/${key}/spec?issue_page=new`);
        await expect(specStatement(page)).toBeVisible();
        await expect(agentQuote(page)).toBeVisible();
        await expect(specQuote(page, plain("An **answer** of mine."))).toBeVisible();
        await expect(specQuote(page, brassLabel)).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(specStatement(page)),
        await wordsOf(agentQuote(page)),
        await wordsOf(specQuote(page, plain("An **answer** of mine."))),
        await wordsOf(specQuote(page, brassLabel)),
      ],
    },
    {
      name: "a decision's Change",
      seeds: [plain(decidedWords)],
      show: async (page) => {
        // The agent's decision waits for a review, since it shapes a statement: its row offers a
        // Change, whose form quotes the words of the decision's first block that is no heading
        // as plain words.
        await page.goto(`/issues/${key}/decisions?issue_page=new`);
        await page.locator('button[data-row-action="change"]').first().click();
        await expect(page.getByTestId("decision-quote")).toContainText(plain(decidedWords));
      },
      words: async (page) => [await wordsOf(page.getByTestId("decision-quote"))],
    },
    {
      name: "the new issue page's Verification filter",
      seeds: [plain(checkWords), plain(observedWords)],
      show: async (page) => {
        // The check's words are plain in both walks, as the Spec view's statement is: served no
        // tree, the row reads the results read's plain words of the block. What its result
        // observed is markdown either way.
        await page.goto(`/issues/${key}/verification?issue_page=new`);
        await expect(checkRow(page)).toBeVisible();
        await expect(bold(page.locator("[data-verification-result]"), "square")).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(checkRow(page)),
        await wordsAround(bold(page.locator("[data-verification-result]"), "square")),
      ],
    },
    {
      name: "the new issue page's Plan filter",
      seeds: [plain(taskWords), plain(taskWords)],
      show: async (page) => {
        // The chart names the task by its one line; Steps draws its row's words.
        await page.goto(`/issues/${key}/plan?issue_page=new`);
        const line = page.locator("[data-plan-bar-row] [data-node-words]").filter({
          hasText: plain(taskWords),
        });
        await expect(line).toBeVisible();
        await keepWords(page, line);
        await page.locator('button[data-plan-view="steps"]').click();
        await expect(bold(page, "theodolite")).toBeVisible();
      },
      words: async (page) => [...keptWords(page), await wordsAround(bold(page, "theodolite"))],
    },
    {
      name: "the new issue page's threads, into a record",
      seeds: [plain("A **thread** alice opened."), plain("A **thread** alice opened.")],
      show: async (page) => {
        // The list names the thread by its first line; its record draws each entry's words.
        await page.goto(`/issues/${key}/threads?issue_page=new`);
        const line = page
          .locator("[data-thread-first-line]")
          .filter({ hasText: plain("A **thread** alice opened.") });
        await expect(line).toBeVisible();
        await keepWords(page, line);
        await line.click();
        await expect(bold(page.locator("[data-thread-entry]"), "thread")).toBeVisible();
      },
      words: async (page) => [
        ...keptWords(page),
        await wordsAround(bold(page.locator("[data-thread-entry]"), "thread")),
      ],
    },
    {
      name: "the new issue page's History",
      seeds: ["A comment body, beside"],
      show: async (page) => {
        await page.goto(`/issues/${key}/activity?issue_page=new`);
        await expect(bold(page.locator("[data-history-item]"), "comment")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.locator("[data-history-item]"), "comment")),
      ],
    },
    {
      name: "a broadcast's page",
      seeds: [plain("A **broadcast** body.")],
      show: async (page) => {
        await page.goto(`/agents/broadcasts/${seeded.broadcastID}`);
        await expect(bold(page, "broadcast")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "broadcast"))],
    },
    {
      name: "the priorities page",
      seeds: [plain(priorityDescription)],
      show: async (page) => {
        // A closed row draws its description's plain projection, in at most two lines.
        await page.goto("/priorities");
        await expect(priorityExcerpt(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(priorityExcerpt(page))],
    },
    {
      name: "an approval in the Inbox",
      seeds: [plain(approvalSummary), plain(approvalSpec)],
      show: async (page) => {
        // The request opened by its address, among every ask: its question above the version of
        // the document it asks about.
        await page.goto(`/?item=${seeded.approvalAskID}&assignee=everyone`);
        await expect(bold(page.getByTestId("pane-approval-question"), "trim")).toBeVisible();
        await expect(bold(versionBody(page, 1), "ballast")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByTestId("pane-approval-question"), "trim")),
        await wordsOf(versionBody(page, 1)),
      ],
    },
    {
      name: "the architecture page's issues outside the model",
      seeds: [plain(groundReason)],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture?view=none");
        await expect(bold(page.getByTestId("not-architectural-list"), "ground")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByTestId("not-architectural-list"), "ground")),
      ],
    },
    {
      name: "the issue header's Components line and Referenced by",
      seeds: [plain(groundReason), "The rota is in"],
      show: async (page) => {
        // The issue's Details draw why it is no component's, its Components row, and list what
        // cites it behind the count's own toggle.
        await page.goto(`/issues/${seeded.groundKey}`);
        await page.getByRole("button", { exact: true, name: "Details" }).click();
        await expect(bold(page, "ground")).toBeVisible();
        await page.getByRole("button", { name: /^Referenced by: \d+$/ }).click();
        await expect(bold(referencedBy(page), "rota")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "ground")),
        await wordsAround(bold(referencedBy(page), "rota")),
      ],
    },
    {
      name: "today's Dashboard tab",
      seeds: [plain("An **open** question?"), plain(statements.r1)],
      show: async (page) => {
        await page.goto(`/issues/${key}/dashboard`);
        await expect(bold(waitingQuestion(page, seeded), "open")).toBeVisible();
        await expect(shapedStatement(page)).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(waitingQuestion(page, seeded), "open")),
        await wordsOf(shapedStatement(page)),
      ],
    },
    {
      name: "today's Plan tab",
      seeds: [plain(taskWords)],
      show: async (page) => {
        // The task is a link labelled by its block's words, from the references read's tree.
        await page.goto(`/issues/${key}/plan`);
        await expect(planTaskLink(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(planTaskLink(page))],
    },
    {
      name: "today's Verification tab",
      seeds: ["The gauge reading is in"],
      show: async (page) => {
        // The check's own words are drawn as they are written; what cites the check is the
        // stored text, behind its Referenced by.
        await page.goto(`/issues/${key}/verification`);
        await page.getByRole("button", { exact: true, name: "Referenced by" }).click();
        await expect(bold(referencedBy(page), "gauge")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "gauge"))],
    },
    {
      name: "today's Artifacts tab",
      seeds: [hangarQuestion],
      show: async (page) => {
        // What the issue's comments cite, behind its disclosure: the ask of another issue is
        // named by its question, from the references read's `name_tree`.
        await page.goto(`/issues/${key}/artifacts`);
        await page
          .locator("summary")
          .filter({ hasText: /^References \(\d+\)$/ })
          .click();
        await expect(hangarReference(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(hangarReference(page))],
    },
    {
      name: "an issue artifact's page",
      seeds: ["The schedule is in"],
      show: async (page) => {
        await page.goto(`/issues/${key}/artifacts/${seeded.planSlug}`);
        await expect(bold(referencedBy(page), "schedule")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "schedule"))],
    },
    {
      name: "a document's current version",
      seeds: ["The readings are in", "Each entry cites", plain(marginComment)],
      show: async (page) => {
        await page.goto(`/projects/CORE/documents/${seeded.documentSlug}`);
        await expect(
          referencedBy(page)
            .locator("strong")
            .filter({ hasText: /^(readings|entry)$/ })
        ).toHaveCount(2);
        await expect(bold(page, "margin")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(referencedBy(page), "readings")),
        await wordsAround(bold(referencedBy(page), "entry")),
        await wordsAround(bold(page, "margin")),
      ],
    },
    {
      name: "an agent's artifact page",
      seeds: ["The survey shot is"],
      show: async (page) => {
        await page.goto(`/agents/${plannerSession.session_id}/artifacts/${seeded.shotSlug}`);
        await expect(bold(referencedBy(page), "survey")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "survey"))],
    },
    {
      name: "the live agent page (stored messages and replies)",
      seeds: [plain(backfillMessage), plain(finishedReply)],
      show: async (page) => {
        // The session streams nothing, so the view holds the turns Dispatch keeps for it.
        await page.goto(`/agents/${keeperSessionID}/live`);
        await expect(bold(page, "backfill")).toBeVisible();
        await expect(bold(page.getByTestId("agent-dispatch-reply"), "finished")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "backfill")),
        await wordsAround(bold(page.getByTestId("agent-dispatch-reply"), "finished")),
      ],
    },
    headerTab("today's Steps tab", "steps", seeded),
    headerTab("today's Children tab", "children", seeded),
    headerTab("today's Collaborators tab", "collaborators", seeded),
    {
      name: "a project's documents list, into a document's reviews",
      seeds: [plain(wordingReason)],
      show: async (page) => {
        // The logbook's approval chip opens the reviews of it on the list's own page.
        await page.goto("/projects/CORE/documents");
        await page
          .getByRole("listitem", { exact: true, name: "logbook.md" })
          .locator('button[aria-haspopup="dialog"]')
          .click();
        await expect(bold(page.getByRole("dialog", { name: "Reviews" }), "wording")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByRole("dialog", { name: "Reviews" }), "wording")),
      ],
    },
    {
      name: "a project's issues board, into an issue preview",
      seeds: [plain("The **target** issue, which a reference previews.")],
      show: async (page) => {
        // The board's card links its issue, and a hover on the link previews the issue's spec.
        await page.goto("/projects/CORE/issues");
        await page.getByRole("button", { exact: true, name: "Board" }).click();
        await page.locator(`a[data-issue-link][href="/issues/${seeded.targetKey}"]`).hover();
        await expect(bold(page.getByRole("tooltip"), "target")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page.getByRole("tooltip"), "target"))],
    },
    {
      name: "a person's page",
      seeds: [plain(logbookComment)],
      show: async (page) => {
        await page.goto("/people/alice");
        await expect(bold(personLine(page), "logbook")).toBeVisible();
      },
      words: async (page) => [await wordsOf(personLine(page))],
    },
    {
      name: "the agent workspace",
      seeds: [plain(backfillMessage)],
      show: async (page) => {
        // The workspace draws the sessions this tab opened, so the stored session is opened
        // first; the workspace's own address then brings it back in its pane.
        await page.goto(`/agents/${keeperSessionID}/live`);
        await expect(bold(page, "backfill")).toBeVisible();
        await page.goto("/agents/workspace");
        await expect(bold(pane(page, "left"), "backfill")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(pane(page, "left"), "backfill"))],
    },
    landmarkPage(
      "the Machines page",
      "/machines",
      (page) => page.getByTestId("machines-page").getByRole("heading", { level: 1 }),
      "Machines"
    ),
    landmarkPage(
      "a machine's page",
      `/machines/${unknownMachine}`,
      (page) => page.getByRole("heading", { level: 1, name: unknownMachine }),
      unknownMachine,
      // The page's state for a machine no session reports, drawn once the registry answered.
      async (page) => {
        await expect(page.getByTestId("machine-unknown")).toBeVisible();
      }
    ),
    landmarkPage(
      "a project's page",
      "/projects/CORE",
      // The project has an architecture source, so its bare address opens its Architecture.
      (page) => page.getByRole("heading", { level: 1, name: "Core" }),
      "Core",
      async (page) => {
        await expect(page).toHaveURL("/projects/CORE/architecture");
      }
    ),
    landmarkPage(
      "the machine login page",
      "/credentials/machine",
      (page) => page.getByRole("heading", { level: 1, name: "Enter machine login code" }),
      "Enter machine login code",
      async (page) => {
        await expect(page.getByLabel("Code shown on the machine")).toBeVisible();
      }
    ),
    landmarkPage(
      "the Settings page",
      "/settings",
      (page) => page.getByRole("heading", { level: 1, name: "Settings" }),
      "Settings",
      // Drawn once `GET /api/v1/whoami` has answered (`e2e/review-routes.ts`).
      async (page) => {
        await expect(page.getByRole("checkbox", { name: "Set P0 (new token)" })).toBeVisible();
      }
    ),
    landmarkPage(
      "the Delivery timeline",
      "/delivery",
      (page) => page.getByRole("heading", { level: 1, name: "Delivery timeline" }),
      "Delivery timeline",
      async (page) => {
        await expect(page.getByText("Loading delivery timeline…")).toHaveCount(0);
      }
    ),
    landmarkPage(
      "the Pipeline page",
      "/pipeline",
      (page) => page.getByRole("heading", { level: 1, name: "Pipeline" }),
      "Pipeline",
      async (page) => {
        await expect(page.getByText("Loading pipeline…")).toHaveCount(0);
      }
    ),
    landmarkPage(
      "the unsent edits page",
      "/unsent-edits",
      (page) =>
        page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" }),
      "Unsent edits that could not be sent"
    ),
    // A document this browser keeps no row of: its panel draws nothing under the page's heading
    // and its link back to the list (`KeptEditsPanel`).
    landmarkPage(
      "an unsent document's edits",
      `/unsent-edits/${unkeptArtifactID}`,
      (page) =>
        page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" }),
      "Unsent edits that could not be sent",
      async (page) => {
        await expect(page.getByRole("link", { name: "All unsent edits" })).toBeVisible();
      }
    ),
    landmarkPage(
      "the not-found page",
      "/no-such-page",
      (page) => page.getByRole("heading", { name: "Page not found" }),
      "Page not found"
    ),
  ];
}

/** The activity feed's line for alice's reply to the instrument ask. */
function activityLine(page: Page): Locator {
  return page
    .getByRole("list", { name: "Issue activity" })
    .getByRole("listitem")
    .filter({ hasText: "replied to “Which instrument takes the altitude?”" });
}

/** The body of version `version` of a document, as its read-only editor draws it. */
function versionBody(page: Page, version: number): Locator {
  return page
    .getByRole("region", { name: `Document version ${version}` })
    .getByRole("article", { name: "Document" });
}

function referencedBy(page: Page): Locator {
  return page.getByRole("region", { name: "Referenced by" });
}

function firstHit(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" }).getByRole("option").first();
}

/** The Contents entry whose one line holds `words`. */
function contentsLine(page: Page, words: string): Locator {
  return page.locator("[data-contents-entry] [data-contents-line]").filter({ hasText: words });
}

/** A folded row's one line that holds `words`. */
function foldedLine(page: Page, words: string): Locator {
  return page.locator("[data-node-first-line]").filter({ hasText: words });
}

/** The compass ask's link in the list the questions tile opens. */
function compassLink(page: Page): Locator {
  return page
    .getByRole("list", { name: "Questions waiting on others" })
    .getByRole("listitem")
    .filter({ hasText: plain(compassQuestion) });
}

/** The open ask, as Dashboard's waiting list draws it. */
function waitingQuestion(page: Page, seeded: Seeded): Locator {
  return page.getByTestId(`dashboard-item-question-${seeded.openAskID}`);
}

/** The waiting decision's link to the statement it shaped, by the statement's words. */
function shapedStatement(page: Page): Locator {
  return page
    .locator("[data-decision-statements] a")
    .filter({ hasText: plain(statements.r1) })
    .first();
}

/** The Spec view's row of `r1`, its words as the renderer draws them. */
function specStatement(page: Page): Locator {
  return page
    .locator(`[data-spec-statement] ${RENDERED}`)
    .filter({ hasText: plain(statements.r1) });
}

/** The Spec view's quote of the agent's decision. */
function agentQuote(page: Page): Locator {
  return page.locator('[data-spec-cell][data-said="agent"] [data-spec-quote]').filter({
    hasText: plain(decidedWords),
  });
}

/** The Spec view's quote that holds `words`. */
function specQuote(page: Page, words: string): Locator {
  return page.locator("[data-spec-quote]").filter({ hasText: words });
}

/** The check's words in the Verification view's row of it. */
function checkRow(page: Page): Locator {
  return page
    .locator(`[data-verification-check-words] ${RENDERED}`)
    .filter({ hasText: plain(checkWords) });
}

function priorityExcerpt(page: Page): Locator {
  return page.locator("p[title]").filter({ hasText: plain(priorityDescription) });
}

function planTaskLink(page: Page): Locator {
  return page.getByTestId("plan-task").getByRole("link", { name: plain(taskWords) });
}

/** The References list's row naming the other issue's ask the issue cites. */
function hangarReference(page: Page): Locator {
  return page
    .getByRole("region", { name: "References" })
    .getByRole("link", { exact: true, name: hangarQuestion });
}

/** Alice's comment in her page's list, the line its node is drawn by. */
function personLine(page: Page): Locator {
  return page
    .getByRole("list", { name: "Person nodes" })
    .locator(RENDERED)
    .filter({ hasText: plain(logbookComment) });
}
