/** @stack real a document's decisions and the comments on its words, which the server placed, opened
 *  from the Inbox and from the issue's Threads tab */
import { createComment, createIssue, createIssueArtifact, createProject, getInbox } from "./api";
import { documentEditor } from "./editor";
import { nextFrames } from "./frames";
import { inboxPane } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { asSession, replyRowId } from "./inbox-threads";
import { issuePage } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const DRAFT = "An answer that is not sent yet.";
const DECISIONS = ["Keep the first log?", "Keep the second log?"] as const;
const QUOTES = ["the first quoted words", "the second quoted words"] as const;

interface Opened {
  readonly id: string;
  readonly inboxRow: string;
  readonly lands: RegExp;
  readonly name: string;
  readonly passes: string;
  /** Words of the item in its pane, beside its box. */
  readonly pressed: string;
  readonly words: string;
}

function decision(id: string, question: string): string {
  return `:::ask{#${id} urgency="med" multiple="false"}\n${question}\n\n- Yes\n- No\n:::`;
}

function paragraphs(part: string): string[] {
  return Array.from({ length: 25 }, (_, at) => `The ${part} part, paragraph ${at + 1}.`);
}

async function seedDocument(): Promise<{ issueKey: string; items: Opened[] }> {
  await createProject({ key: "OPN", name: "Opened documents" });
  const { key } = await createIssue({ assignee: "alice", project: "OPN", title: "Two logs" });
  const { artifact } = await createIssueArtifact(key, {
    content: [
      "# The logs",
      ...paragraphs("opening"),
      decision("first", DECISIONS[0]),
      ...paragraphs("middle"),
      decision("second", DECISIONS[1]),
      ...paragraphs("quoted"),
      `A line with ${QUOTES[0]}.`,
      ...paragraphs("later"),
      `A line with ${QUOTES[1]}.`,
      ...paragraphs("closing"),
    ].join("\n\n"),
    name: "logs.md",
  });
  const threads: string[] = [];
  for (const quote of QUOTES) {
    const root = await createComment(key, {
      anchor: { artifact: artifact.slug, quote },
      body: `About ${quote}?`,
    });
    await createComment(key, { body: `An answer on ${quote}.`, reply_to: root.id }, asSession());
    threads.push(root.id);
  }
  let asked: string | undefined;
  await expect
    .poll(async () => {
      asked = (await getInbox()).find((row) => row.question?.includes(DECISIONS[1]))?.id;
      return asked;
    })
    .toBeDefined();
  const path = `/issues/${key}/artifacts/${artifact.slug}`;
  return {
    issueKey: key,
    items: [
      {
        id: asked ?? "",
        inboxRow: asked ?? "",
        lands: new RegExp(`${path}\\b.*#b-second$`),
        name: "the second decision",
        passes: DECISIONS[0],
        pressed: DECISIONS[1],
        words: DECISIONS[1],
      },
      {
        id: threads[1] ?? "",
        inboxRow: replyRowId(threads[1] ?? ""),
        lands: new RegExp(`${path}\\b.*${threads[1]}`),
        name: "the second quoted comment",
        passes: QUOTES[0],
        pressed: `An answer on ${QUOTES[1]}.`,
        words: QUOTES[1],
      },
    ],
  };
}

/** How far each box round the field is scrolled, and the rows drawn as the open one. */
async function placeOf(field: Locator): Promise<{ marked: string[]; scrolled: number[] }> {
  return field.evaluate((element) => {
    const scrolled: number[] = [Math.round(window.scrollY)];
    for (let box = element.parentElement; box !== null; box = box.parentElement) {
      if (box.scrollHeight > box.clientHeight + 1 && box !== document.documentElement) {
        scrolled.push(Math.round(box.scrollTop));
      }
    }
    const marked = [
      ...document.querySelectorAll(
        '[data-inbox-selected="true"], [data-thread-row-selected="true"]'
      ),
    ].map((row) => row.textContent ?? "");
    return { marked, scrolled };
  });
}

async function openAndReturn(page: Page, pane: Locator, item: Opened): Promise<void> {
  const field = pane.locator("textarea:visible").last();
  await field.fill(DRAFT);
  await pane.getByText(item.pressed).filter({ visible: true }).first().click();
  await expect(field).not.toBeFocused();
  await page.mouse.move(0, 0);
  await nextFrames(page);
  const before = await placeOf(field);
  expect(before.marked, `${item.name} has no marked row`).toHaveLength(1);

  await page.keyboard.press("o");
  await expect(page).toHaveURL(item.lands);
  const text = (words: string) => documentEditor(page).getByText(words).first();
  await expect(text(item.words), `${item.name} is out of view`).toBeInViewport();
  await expect(text(item.passes), `the one before ${item.name} is in view`).not.toBeInViewport();

  await page.goBack();
  await expect(field, `${item.name} lost its draft`).toHaveValue(DRAFT);
  await expect.poll(() => placeOf(field), { message: `${item.name}'s place` }).toEqual(before);
}

for (const choice of ["new", "today's"] as const) {
  for (const from of ["the Inbox", "the Threads tab"] as const) {
    // SLOW(>=2s): a long document, two items opened in it, and Back from each.
    test(`with ${choice} issue page, o in ${from} opens the second decision and the second quoted comment in their document with their words in view, and Back keeps the draft, the place and the marked row`, async ({
      browser,
    }) => {
      const { issueKey, items } = await seedDocument();
      const alice = await asUser(browser, "alice");
      try {
        if (choice === "new") await withIssuePage(alice, "alice");
        const page = await alice.newPage();
        await page.setViewportSize({ height: 900, width: 1440 });
        page.on("dialog", (dialog) => void dialog.accept());
        for (const item of items) {
          if (from === "the Inbox") {
            await page.goto(inboxAt(item.inboxRow));
            await openAndReturn(page, inboxPane(page), item);
            continue;
          }
          await page.goto(
            `/issues/${issueKey}/threads/${item.id}${choice === "new" ? "" : "?threads=1"}`
          );
          const panel = page.locator("#issue-threads-panel");
          await openAndReturn(page, panel.getByTestId("inbox-pane"), item);
          await expect(issuePage(page)).toHaveCount(choice === "new" ? 1 : 0);
        }
      } finally {
        await alice.close();
      }
    });
  }
}
