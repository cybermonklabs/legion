/** The names read's answer for every label kind - what the server resolves each seeded address to,
 *  the words of its record, a block's text pinned or not, an image document's kind and latest
 *  version - and the requests each page then sends for its labels, which only the dashboard
 *  against the server shows: a recording answers every request it holds and no other. */
import {
  createArtifactAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProjectDocument,
  dashboardOrigin,
  getAsk,
  getCommentBlocks,
  getMessageBlocks,
  uploadAgentFile,
  uploadIssueFile,
} from "./api";
import { blockId, documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import { replyRowId } from "./inbox-threads";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  ANCHOR,
  COMPONENT_REFERENCE,
  COMPONENT_TITLE,
  PERSON_LOGIN,
  PERSON_REFERENCE,
  RENDERED_BODY,
  ROLE_REFERENCE,
  ROLE_TOKEN,
  referenceAgent,
  SESSION_ID,
  SESSION_REFERENCE,
  SESSION_TITLE,
  seedReferenceWorld,
} from "./reference-surfaces";
import { expect, type Locator, type Page, test } from "./test";
import { type ApiRequests, expectLoadSettled, isNamesRead, watchApiRequests } from "./traffic";
import { asUser } from "./users";

/**
 * INFRA-6706's browser row: a page names every reference label it draws from the one gathered
 * names read (`GET /api/v1/reference-targets?leading_blocks=true`), at most one read for each
 * fifty targets it names (R2), with no read of any label's own record, and each label says what
 * its record's own read said (R3); a card still reads its record whole, at the hover that opens
 * it.
 *
 * The seed is the reference world (`seedReferenceWorld`, whose fake GitHub source sync makes the
 * one component) and, on its target issue and project, one target of every label kind and
 * variant the dashboard's inventory lists (`web/src/features/refs/label-names.test.ts`), twenty
 * asks and twenty comments. A second issue's spec cites each of them inside a sentence - an
 * address alone on a line would unfurl a card, which reads its record whole - and a reply to
 * the reader's comment on it cites ten, so the Inbox lists the thread.
 *
 * Three pages are read, each in a page of its own and so with nothing cached: the Inbox with
 * that thread open (its labels are `RefLink`s in the thread's body), the citing issue's own page
 * and its spec's page (whose labels are the document editor's titles). Each is waited out until
 * nothing is in flight (`expectLoadSettled`), and its requests are then read whole.
 */

/** How many characters a label to an ask, a comment, a message or a block draws of its text
 *  before it cuts it with an ellipsis (`TITLE_HEADLINE_MAX`, `useMarkdownHeadline`). */
const TITLE_MAX = 60;

/** R2's bound: at most one names read for each fifty distinct targets a page names. */
const TARGETS_PER_NAMES_READ = 50;

/** The words a label draws of a text whose plain words are `words`: every run of white space one
 *  space, and past `TITLE_MAX` characters the first `TITLE_MAX` and an ellipsis. */
function cut(words: string): string {
  const characters = Array.from(words.replace(/\s+/g, " ").trim());
  return characters.length > TITLE_MAX
    ? `${characters.slice(0, TITLE_MAX).join("")}…`
    : characters.join("");
}

/** The long ask's question: three blocks, 300 characters and more, whose first two reach the 240
 *  runes the names read's leading blocks stop at, so only the ask's whole read holds the third. */
const LONG_QUESTION = [
  "Should the label cache be warmed before the first page draws, so that every label a page holds is named by one gathered read and never by a read of its own?",
  "The second block says what warming costs: one more read at start-up, sent once for the whole page.",
  "The third block asks for a choice before the release.",
] as const;

/** The formatted comment, and the plain words its label draws of it. */
const FORMATTED_COMMENT = "The **warm** cache halves [start-up](https://example.com/bench).";
const FORMATTED_WORDS = "The warm cache halves start-up.";

/** One label a page draws. */
interface Label {
  /** What the sentence citing it calls it. */
  readonly kind: string;
  /** The address as the text writes it. */
  readonly written: string;
  /** The address the drawn label carries (`data-dispatch-ref` on a link of a rendered body,
   *  `data-dispatch-href` on an editor's title); empty for a person, drawn as words and no
   *  link. */
  readonly drawn: string;
  /** The words its record's own read draws. */
  readonly words: string;
  /** The addresses the label asks the names read for: its own (an issue's tab and spec ask for
   *  the issue's), and for a block of a comment or a message the post's too. None for a party,
   *  which is named from reads the whole page shares. */
  readonly named: readonly string[];
}

/** The reads of a target's own record a label made before INFRA-6706, and which none makes now:
 *  each by its whole path, and the graph read of a block, by the reference it is asked `to`. */
interface RecordReads {
  readonly paths: ReadonlySet<string>;
  readonly graphTo: ReadonlySet<string>;
}

interface LabelWorld {
  /** The citing issue. */
  readonly host: string;
  /** The first words of its spec, which the editor shows once the document is loaded. */
  readonly opening: string;
  /** The reader's comment on it, the Inbox row's thread, and the reply citing ten targets. */
  readonly thread: string;
  readonly reply: string;
  /** What the spec cites, and what the reply cites. */
  readonly spec: readonly Label[];
  readonly inbox: readonly Label[];
  readonly records: RecordReads;
  /** The summary read of the issue whose spec block a label pins to a version: that label's link
   *  opens the version under the spec's own slug, which only the issue's summary names, so it is
   *  read once for the link and never for the name ("Departures from the spec" of INFRA-6706's
   *  plan). */
  readonly pinnedSlugRead: string;
  /** The long ask, which the row hovers. */
  readonly longAsk: { readonly id: string; readonly address: string };
  /** The image document, and the bytes its label's thumbnail is drawn from. */
  readonly image: { readonly address: string; readonly src: string };
}

/** The sentence that cites `label`: the address with words before and after it, never alone on
 *  a line, and with a space after it, so no punctuation runs into an id. */
function sentence(label: Label): string {
  return `The ${label.kind} label names ${label.written} inside this sentence.`;
}

/** The block of a comment or a message its id names, once the server has indexed the post. */
async function postBlock(
  read: () => Promise<{
    indexed?: boolean;
    blocks?: readonly { readonly id: string; readonly text: string }[] | null;
  }>,
  text: string
): Promise<string> {
  let id: string | undefined;
  await expect
    .poll(
      async () => {
        const answer = await read();
        id = (answer.blocks ?? []).find((block) => block.text === text)?.id;
        return answer.indexed === true && id !== undefined;
      },
      { message: `the post's block "${text}" was never indexed`, timeout: 30_000 }
    )
    .toBe(true);
  return id ?? "";
}

async function seedLabelWorld(): Promise<LabelWorld> {
  const world = await seedReferenceWorld();
  const key = world.target.key;
  const title = world.target.title;
  const issue = `dispatch://${key}`;
  const label = (
    kind: string,
    written: string,
    words: string,
    drawn = written,
    named: readonly string[] = [drawn]
  ): Label => ({ drawn, kind, named, words, written });

  // The twenty asks: eighteen short, one with options whose part a block address names, and one
  // of three blocks. The short ones are made together, and listed in the order of their numbers.
  const asks: Label[] = [];
  const askIds: string[] = [];
  const shortAsks = await Promise.all(
    Array.from({ length: 18 }, async (_, at) => {
      const question = `Label ask ${at + 1}: is the page's cache warm?`;
      return { ask: await createAsk(key, { question }, referenceAgent), question };
    })
  );
  for (const [at, { ask, question }] of shortAsks.entries()) {
    askIds.push(ask.id);
    asks.push(label(`ask ${at + 1}`, `${issue}/ask/${ask.id}`, cut(question)));
  }
  const partQuestion = "Label ask 19: which day does the cache warm?";
  const partAsk = await createAsk(
    key,
    {
      options: [
        { description: "Warm it at the start of the week.", label: "Monday" },
        { description: "Warm it once the review lands.", label: "Tuesday" },
      ],
      question: partQuestion,
    },
    referenceAgent
  );
  askIds.push(partAsk.id);
  asks.push(label("ask 19", `${issue}/ask/${partAsk.id}`, cut(partQuestion)));
  // A write's own answer carries no part id: the ask's read names the part each option is.
  const part = ((await getAsk(partAsk.id)).ask.options ?? [])[1]?.id;
  expect(part, "the ask's read names the part its second option is stored as").toBeDefined();
  const longAsk = await createAsk(key, { question: LONG_QUESTION.join("\n\n") }, referenceAgent);
  askIds.push(longAsk.id);
  const longLabel = label("ask 20", `${issue}/ask/${longAsk.id}`, cut(LONG_QUESTION.join(" ")));
  asks.push(longLabel);
  expect(Array.from(LONG_QUESTION.join("\n\n")).length).toBeGreaterThan(300);

  // The twenty comments: eighteen short, one formatted, and one of two paragraphs whose second a
  // block address names. The short ones are made together, and listed in the order of their
  // numbers.
  const comments: Label[] = [];
  const commentIds: string[] = [];
  const shortComments = await Promise.all(
    Array.from({ length: 18 }, async (_, at) => {
      const body = `Label comment ${at + 1} says the cache is warm.`;
      return { body, comment: await createComment(key, { body }, referenceAgent) };
    })
  );
  for (const [at, { body, comment }] of shortComments.entries()) {
    commentIds.push(comment.id);
    comments.push(label(`comment ${at + 1}`, `${issue}/comment/${comment.id}`, cut(body)));
  }
  const formatted = await createComment(key, { body: FORMATTED_COMMENT }, referenceAgent);
  commentIds.push(formatted.id);
  const formattedLabel = label(
    "comment 19",
    `${issue}/comment/${formatted.id}`,
    cut(FORMATTED_WORDS)
  );
  comments.push(formattedLabel);
  const twoBlocks = ["Label comment 20 opens the thread.", "Its second paragraph is cited."];
  const blocked = await createComment(key, { body: twoBlocks.join("\n\n") }, referenceAgent);
  commentIds.push(blocked.id);
  const blockedAddress = `${issue}/comment/${blocked.id}`;
  comments.push(label("comment 20", blockedAddress, cut(twoBlocks.join(" "))));
  const commentBlock = await postBlock(() => getCommentBlocks(blocked.id), twoBlocks[1]);

  // The message is the reference world's; a second one, of two blocks, holds the block a block
  // address names, so that label names its post as a target of its own.
  const worldMessage = world.targets.Message;
  const messageBlocks = ["The label rollout ended.", "Its second block is cited."];
  const message = await createMessage(key, { body: messageBlocks.join("\n\n") }, referenceAgent);
  const messageAddress = `${issue}/message/${message.id}`;
  const messageBlock = await postBlock(() => getMessageBlocks(message.id), messageBlocks[1]);

  // The issue's documents: a document whose first paragraph a block address names, an image,
  // and the decisions document the Decisions tab's address names.
  const notesParagraph = "The label notes' first paragraph.";
  const notes = await createIssueArtifact(
    key,
    { content: `# Label notes\n\n${notesParagraph}\n`, name: "label-notes.md" },
    referenceAgent
  );
  const notesAddress = `${issue}/artifact/${notes.artifact.slug}`;
  const notesBlock = await blockId(notes.artifact.id, notesParagraph);
  const picture = await uploadIssueFile(key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "diagram.png",
  });
  const imageAddress = `${issue}/artifact/${picture.artifact.slug}`;
  const decisions = await createIssueArtifact(
    key,
    { content: "# Decisions\n\nThe cache warms first.\n", name: "decisions.md" },
    referenceAgent
  );
  expect(decisions.artifact.slug).toBe("decisions-md");

  // The project's document, a paragraph of it, and the ask and the comment on it.
  const guideParagraph = "The guide's first paragraph names the label kinds.";
  const guide = await createProjectDocument("CORE", {
    content: `# Guide\n\n${guideParagraph}\n\nThe guide's second paragraph.\n`,
    name: "guide.md",
  });
  const guideAddress = `dispatch://CORE/artifact/${guide.artifact.slug}`;
  const guideBlock = await blockId(guide.artifact.id, guideParagraph);
  const guideQuestion = "Does the guide name every label kind?";
  const guideAsk = await createArtifactAsk(
    guide.artifact.id,
    { question: guideQuestion },
    referenceAgent
  );
  const guideWords = "The guide reads right.";
  const guideComment = await createArtifactComment(
    guide.artifact.id,
    { body: guideWords },
    referenceAgent
  );

  // A document of the live session's conversation.
  const agentFile = await uploadAgentFile(SESSION_ID, {
    bytes: new Uint8Array(Buffer.from("The agent's label notes.\n")),
    contentType: "text/plain",
    name: "label-notes.txt",
  });
  const agentAddress = `dispatch://agent/${SESSION_ID}/artifact/${agentFile.artifact.slug}`;

  const labels = {
    agentDocument: label("agent document", agentAddress, "label-notes.txt"),
    askBlock: label(
      "ask part",
      `${issue}/ask/${partAsk.id}#b-${part}`,
      "Tuesday — Warm it once the review lands."
    ),
    commentBlock: label(
      "comment block",
      `${blockedAddress}#b-${commentBlock}`,
      twoBlocks[1],
      `${blockedAddress}#b-${commentBlock}`,
      [`${blockedAddress}#b-${commentBlock}`, blockedAddress]
    ),
    component: label("component", COMPONENT_REFERENCE, COMPONENT_TITLE),
    decisions: label(
      "Decisions tab",
      `${dashboardOrigin}/issues/${key}/decisions`,
      "decisions.md",
      `${issue}/artifact/decisions-md`
    ),
    document: label("issue document", notesAddress, "label-notes.md"),
    documentBlock: label("issue document block", `${notesAddress}#b-${notesBlock}`, notesParagraph),
    documentPinned: label("pinned issue document", `${notesAddress}@v1`, "label-notes.md"),
    guide: label("project document", guideAddress, "guide.md"),
    guideAsk: label("project document ask", `${guideAddress}/ask/${guideAsk.id}`, guideQuestion),
    guideBlock: label("project document block", `${guideAddress}#b-${guideBlock}`, guideParagraph),
    guideComment: label(
      "project document comment",
      `${guideAddress}/comment/${guideComment.id}`,
      guideWords
    ),
    guidePinned: label("pinned project document", `${guideAddress}@v1`, "guide.md"),
    image: label("image document", imageAddress, "diagram.png"),
    issue: label("issue", issue, `${key} ${title}`),
    message: label("message", worldMessage.address, cut(worldMessage.title)),
    messageBlock: label(
      "message block",
      `${messageAddress}#b-${messageBlock}`,
      messageBlocks[1],
      `${messageAddress}#b-${messageBlock}`,
      [`${messageAddress}#b-${messageBlock}`, messageAddress]
    ),
    person: label("person", PERSON_REFERENCE, PERSON_LOGIN, "", []),
    role: label("role", ROLE_REFERENCE, ROLE_TOKEN, ROLE_REFERENCE, []),
    session: label("session", SESSION_REFERENCE, SESSION_TITLE, SESSION_REFERENCE, []),
    spec: label("spec", `${issue}/spec`, title, `${issue}/spec`, [issue]),
    // A block of the reference world's host spec, live and pinned to its first version.
    specBlock: label("spec block", world.items.block.reference, ANCHOR),
    specBlockPinned: label("pinned spec block", `${world.items.block.reference}@v1`, ANCHOR),
  };
  // Each of the issue's tabs is the issue, named by its title alone, and is written as the page's
  // own address, which is how a reader copies one.
  const tabs = [
    "verification",
    "plan",
    "steps",
    "activity",
    "children",
    "artifacts",
    "collaborators",
    "conversation",
  ].map((tab) =>
    label(`${tab} tab`, `${dashboardOrigin}/issues/${key}/${tab}`, title, issue, [issue])
  );
  const spec = [...Object.values(labels), ...tabs, ...asks, ...comments];
  const inbox = [
    longLabel,
    formattedLabel,
    labels.image,
    labels.issue,
    labels.commentBlock,
    labels.message,
    labels.guideAsk,
    labels.component,
    labels.documentPinned,
    labels.decisions,
  ];

  const opening = "Every label kind this row draws, one sentence each.";
  const host = await createIssue({
    project: "CORE",
    spec: `${[opening, ...spec.map(sentence)].join("\n\n")}\n`,
    title: "Every label kind, one sentence each",
  });
  const root = await createComment(host.key, { body: "Which targets does the label row name?" });
  const reply = await createComment(
    host.key,
    { body: inbox.map(sentence).join(" "), reply_to: root.id },
    referenceAgent
  );

  const paths = new Set<string>([
    ...[...askIds, guideAsk.id].map((id) => `/api/v1/asks/${id}`),
    ...[...commentIds, guideComment.id].map((id) => `/api/v1/comments/${id}`),
    ...[worldMessage.address.split("/message/")[1], message.id].map(
      (id) => `/api/v1/issues/${key}/messages/${id}`
    ),
    `/api/v1/issues/${key}/summary`,
    `/api/v1/projects/CORE/artifacts/${guide.artifact.slug}/summary`,
    `/api/v1/agents/${SESSION_ID}/artifacts/${agentFile.artifact.slug}`,
    "/api/v1/projects/CORE/architecture",
  ]);
  const graphTo = new Set(
    spec.flatMap(({ drawn, named, written }) => [drawn, written, ...named]).filter(Boolean)
  );
  return {
    host: host.key,
    image: {
      address: imageAddress,
      src: `/api/v1/issues/${key}/artifacts/${picture.artifact.slug}/versions/1`,
    },
    inbox,
    longAsk: { address: longLabel.drawn, id: longAsk.id },
    opening,
    pinnedSlugRead: `/api/v1/issues/${world.host.key}/summary`,
    records: { graphTo, paths },
    reply: reply.id,
    spec,
    thread: root.id,
  };
}

/** Each label `selector` finds in `scope`, as the address it carries (`attribute`) and the words
 *  it shows, sorted, so a missing, an extra and a misnamed label each show in a failure. */
function drawnLabels(scope: Locator, selector: string, attribute: string): Promise<string[]> {
  return scope
    .locator(selector)
    .evaluateAll(
      (elements, name) =>
        elements
          .map(
            (element) =>
              `${element.getAttribute(name) ?? ""} → ${(element.textContent ?? "").replace(/\s+/g, " ").trim()}`
          )
          .sort(),
      attribute
    );
}

/** Waits until `scope` draws exactly `labels`, each with the words its record's read draws. */
async function expectLabels(
  where: string,
  scope: Locator,
  selector: string,
  attribute: string,
  labels: readonly Label[]
): Promise<void> {
  await expect
    .poll(() => drawnLabels(scope, selector, attribute), {
      message: `${where}: the labels drawn, each by its address and words`,
      timeout: 20_000,
    })
    .toEqual(labels.map(({ drawn, words }) => `${drawn} → ${words}`).sort());
}

/** The names reads a page sent: each `GET /api/v1/reference-targets` with `leading_blocks=true`,
 *  as the addresses it asked. */
function namesReads(traffic: ApiRequests): string[][] {
  return traffic.requests
    .filter(({ method }) => method === "GET")
    .map(({ path }) => new URL(path, dashboardOrigin))
    .filter(isNamesRead)
    .map((url) => url.searchParams.getAll("ref"));
}

/** The reads `traffic` holds of any target's own record (`RecordReads`), each as sent. */
function recordReads(traffic: ApiRequests, records: RecordReads): string[] {
  return traffic.requests
    .filter(({ method }) => method === "GET")
    .filter(({ path }) => {
      const url = new URL(path, dashboardOrigin);
      return (
        records.paths.has(url.pathname) ||
        (url.pathname === "/api/v1/references" &&
          records.graphTo.has(url.searchParams.get("to") ?? ""))
      );
    })
    .map(({ path }) => path);
}

/** How many times `traffic` read `pathname`. */
function readsOf(traffic: ApiRequests, pathname: string): number {
  return traffic.requests.filter(
    ({ method, path }) => method === "GET" && new URL(path, dashboardOrigin).pathname === pathname
  ).length;
}

/**
 * Checks what a settled page sent for its labels: no read of any label's own record; names
 * reads that named every address its labels ask for; and at most one names read for each fifty
 * distinct targets they named. The checks are soft, so a run where labels read their own records
 * (the change undone) reports each page's reads, not only the first page's.
 */
function expectNamedByTheNamesRead(
  where: string,
  traffic: ApiRequests,
  world: LabelWorld,
  labels: readonly Label[]
): void {
  const reads = namesReads(traffic);
  const named = new Set(reads.flat());
  const wanted = [...new Set(labels.flatMap((label) => label.named))].sort();
  const records = recordReads(traffic, world.records);
  test.info().annotations.push({
    description: `${reads.length} names read(s) naming ${named.size} targets (${wanted.length} cited); ${records.length} record reads`,
    type: `names reads: ${where}`,
  });
  expect.soft(records, `${where}: reads of a label's own record`).toEqual([]);
  expect
    .soft(
      wanted.filter((address) => !named.has(address)),
      `${where}: the addresses its labels ask for that no names read named`
    )
    .toEqual([]);
  expect
    .soft(reads.length, `${where}: names reads for ${named.size} targets`)
    .toBeLessThanOrEqual(Math.ceil(named.size / TARGETS_PER_NAMES_READ));
}

/** Checks that the image document's label draws its thumbnail: the latest version's bytes,
 *  loaded. */
async function expectThumbnail(picture: Locator, src: string): Promise<void> {
  await expect(picture).toHaveAttribute("src", src);
  await picture.scrollIntoViewIfNeeded();
  await expect(picture).toBeVisible();
  await expect
    .poll(() => picture.evaluate((image: HTMLImageElement) => image.naturalWidth), {
      message: "the image document's thumbnail never loaded",
    })
    .toBeGreaterThan(0);
}

/** Opens `path` in a page of its own, with its API requests watched from before the navigation,
 *  and waits until `drawn` is visible and nothing has been in flight for the quiet window. */
async function openSettled(
  page: Page,
  path: string,
  drawn: (page: Page) => Promise<void>
): Promise<ApiRequests> {
  const traffic = watchApiRequests(page);
  await page.goto(path);
  await drawn(page);
  await expectLoadSettled(traffic);
  return traffic;
}

/** The spec's editor titles: every cited target, a person as words with no link. */
async function expectSpecTitles(where: string, page: Page, world: LabelWorld): Promise<void> {
  await expectLabels(
    where,
    documentEditor(page),
    ".dispatch-reference",
    "data-dispatch-href",
    world.spec
  );
}

// SLOW(>=2s): the reference world with its source sync and question blocks, then sixty targets of
// every kind and a citing issue seeded through the API; three pages, each waited out until nothing
// has been in flight for 1.5 s, and a hover card.
test("the labels of sixty targets of every kind on the Inbox, an issue page and a document page come from at most two names reads and no read of their own records, and a hover card reads its record whole @phone", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  const world = await seedLabelWorld();
  // What decides the scope of every count below: sixty distinct targets cited in the spec, and
  // ten in the reply, each named by the names read.
  const specTargets = new Set(world.spec.flatMap((label) => label.named));
  expect(specTargets.size, "the distinct targets the spec's labels name").toBe(60);
  expect(world.inbox).toHaveLength(10);

  const context = await asUser(browser, "alice");
  try {
    // The Inbox, with the reply's thread open: beside the list from 1280 px, in place of it
    // below, its body drawn whole.
    const inbox = await context.newPage();
    const turn = inboxPane(inbox).locator(`[data-inbox-thread-turn="${world.reply}"]`);
    const inboxTraffic = await openSettled(
      inbox,
      `/?item=${encodeURIComponent(replyRowId(world.thread))}`,
      async () => {
        await expect(turn, "the Inbox shows the reply's thread").toBeVisible();
      }
    );
    const body = turn.locator(RENDERED_BODY);
    await expectLabels("the Inbox", body, "a[data-dispatch-ref]", "data-dispatch-ref", world.inbox);
    expectNamedByTheNamesRead("the Inbox", inboxTraffic, world, world.inbox);
    await expectThumbnail(
      body.locator(`a[data-dispatch-ref="${world.image.address}"] img`),
      world.image.src
    );
    await inbox.close();

    // The citing issue's own page, which opens on its spec.
    const issuePage = await context.newPage();
    const issueTraffic = await openSettled(issuePage, `/issues/${world.host}`, async (page) => {
      await expect(documentEditor(page)).toContainText(world.opening);
    });
    await expectSpecTitles("the issue page", issuePage, world);
    expectNamedByTheNamesRead("the issue page", issueTraffic, world, world.spec);
    expect
      .soft(readsOf(issueTraffic, world.pinnedSlugRead), "the issue page: the pinned block's slug")
      .toBeLessThanOrEqual(1);
    await issuePage.close();

    // The spec's own page, and then a hover on the long ask's title: its card reads the ask
    // whole, once, and shows the whole question, whose third block no label's read holds.
    const documentPage = await context.newPage();
    const documentTraffic = await openSettled(
      documentPage,
      `/issues/${world.host}/spec`,
      async (page) => {
        await expect(documentEditor(page)).toContainText(world.opening);
      }
    );
    await expectSpecTitles("the document page", documentPage, world);
    expectNamedByTheNamesRead("the document page", documentTraffic, world, world.spec);
    expect
      .soft(
        readsOf(documentTraffic, world.pinnedSlugRead),
        "the document page: the pinned block's slug"
      )
      .toBeLessThanOrEqual(1);
    const askRead = `/api/v1/asks/${world.longAsk.id}`;
    expect.soft(readsOf(documentTraffic, askRead), "the long ask read before the hover").toBe(0);
    const title = documentEditor(documentPage).locator(
      `a.dispatch-reference[data-dispatch-href="${world.longAsk.address}"]`
    );
    await expect(title).toHaveText(cut(LONG_QUESTION.join(" ")));
    await title.hover();
    const card = documentPage.getByRole("tooltip");
    await expect(card, "the hover opened no card").toBeVisible();
    for (const block of LONG_QUESTION) {
      await expect(card, "the card shows the whole question").toContainText(block);
    }
    await expectLoadSettled(documentTraffic);
    expect(readsOf(documentTraffic, askRead), "the card's reads of the ask it names").toBe(1);
    await documentPage.close();
  } finally {
    await context.close();
  }
});
