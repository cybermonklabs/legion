/** @stack real opens the spec's live editor and its margin thread */
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getAsk,
} from "./api";
import { openSpec } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { sql } from "./psql";
import {
  ANCHOR,
  conversationTurn,
  expandedComment,
  expectIssueReference,
  openMarginThread,
  PERSON_LOGIN,
  PERSON_REFERENCE,
  questionBlock,
  questionText,
  RENDERED_BODY,
  type ReferenceWorld,
  referenceAgent,
  seedReferenceWorld,
  settledQuestions,
} from "./reference-surfaces";
import { sqlLiteral } from "./seed";
import { settledState } from "./settled";
import { readAnswered } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

test.setTimeout(180_000);

interface Form {
  readonly name: string;
  reference(world: ReferenceWorld): string;
  title(world: ReferenceWorld): string;
  href(world: ReferenceWorld): string;
  readonly missing?: string;
}

const missingIssue = `${baseUrl}/issues/CORE-999999`;

const FORMS: readonly Form[] = [
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a dispatch:// address",
    reference: (world) => world.targets.Issue.address,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a dashboard address",
    reference: (world) => `${baseUrl}/issues/${world.target.key}`,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a bare issue key",
    reference: (world) => world.target.key,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.host.key}/asks/${world.questions.q2?.id}`,
    name: "a #id",
    reference: () => "#q2",
    title: () => questionText("q2", "spec"),
  },
  {
    href: (world) => `/issues/${world.host.key}/comments/${world.items.comment.id}`,
    name: "a dispatch:// address whose id is written short",
    reference: (world) =>
      `dispatch://${world.host.key}/comment/${world.items.comment.id.slice(0, 8)}`,
    title: () => "The rollout waits on the cache.",
  },
  {
    href: () => "/issues/CORE-999999",
    missing: "/api/v1/issues/CORE-999999/summary",
    name: "a dashboard address whose issue is missing",
    reference: () => missingIssue,
    title: () => missingIssue,
  },
];

interface Card {
  readonly title: string;
  readonly href: string;
}

async function expectCards(reply: Locator, cards: readonly Card[]): Promise<void> {
  const links = reply.getByRole("region", { name: "References" }).getByRole("link");
  await expect(links).toHaveCount(cards.length);
  for (const [index, { href, title }] of cards.entries()) {
    await expect(links.nth(index)).toHaveAttribute("href", href);
    await expect(links.nth(index).locator("span").first()).toHaveText(title);
  }
}

interface Replies {
  readonly root: string;
  readonly ask: string;
  readonly comments: readonly string[];
  readonly messages: readonly string[];
  readonly count: number;
}

async function seedReplies(world: ReferenceWorld, bodies: readonly string[]): Promise<Replies> {
  const root = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Where does this land?" },
    referenceAgent
  );
  expect(root.anchor?.quote).toBe(ANCHOR);
  for (const body of bodies) {
    await createComment(world.host.key, { body, reply_to: root.id }, referenceAgent);
  }
  const ask = await createAsk(
    world.host.key,
    { options: [{ label: "Now" }, { label: "Later" }], question: "When should it roll out?" },
    referenceAgent
  );
  for (const body of bodies) {
    await createComment(world.host.key, { ask_id: ask.id, body }, referenceAgent);
  }
  expect(((await getAsk(ask.id)).replies ?? []).map((reply) => reply.body)).toEqual([...bodies]);
  const comments: string[] = [];
  for (const body of bodies) {
    comments.push((await createComment(world.host.key, { body }, referenceAgent)).id);
  }
  const messages: string[] = [];
  for (const body of bodies) {
    messages.push((await createMessage(world.host.key, { body }, referenceAgent)).id);
  }
  return { ask: ask.id, comments, count: bodies.length, messages, root: root.id };
}

async function readReplies(
  page: Page,
  project: string,
  world: ReferenceWorld,
  replies: Replies,
  check: (drawn: readonly Locator[]) => Promise<void>,
  settled: () => Promise<unknown> = async () => {}
): Promise<void> {
  let answered = settled();
  await openSpec(page, world.host.key, ANCHOR);
  const thread = (await openMarginThread(page, project, replies.root)).locator("li[data-reply]");
  await expect(thread).toHaveCount(replies.count);
  await answered;
  await check(Array.from({ length: replies.count }, (_, index) => thread.nth(index)));

  answered = settled();
  await page.goto("/");
  const inbox = page.getByTestId(`ask-${replies.ask}`).getByTestId(`thread-${replies.ask}`);
  const inboxReplies = inbox.locator("li");
  const fold = inbox.getByRole("button", { name: /^Show \d+ earlier repl/u });
  const shown = await settledState("the Inbox's ask thread", [
    ["folded", fold],
    ["whole", inboxReplies.nth(replies.count - 1)],
  ]);
  if (shown === "folded") {
    await fold.click();
  }
  await expect(inboxReplies).toHaveCount(replies.count);
  await answered;
  await check(Array.from({ length: replies.count }, (_, index) => inboxReplies.nth(index)));

  answered = settled();
  await page.goto(`/issues/${world.host.key}/conversation`);
  await answered;
  const comments: Locator[] = [];
  for (const id of replies.comments) {
    comments.push(await expandedComment(page, id));
  }
  await check(comments);
  await check(replies.messages.map((id) => conversationTurn(page, "message", id)));
}

for (const form of FORMS) {
  // SLOW(>=2s): seeds the shared world, writes two replies to each of four surfaces and reads
  test(`a reply that is only ${form.name} shows its card in the margin, the Inbox thread, a Conversation comment and a Conversation message; one with text beside it shows none`, async ({
    browser,
  }, testInfo) => {
    const world = await seedReferenceWorld();
    const reference = form.reference(world);
    const card = { href: form.href(world), title: form.title(world) };
    const replies = await seedReplies(world, [
      reference,
      `Beside the reference: ${reference} today.`,
    ]);

    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const { missing } = form;
      await readReplies(
        page,
        testInfo.project.name,
        world,
        replies,
        async ([only, beside]) => {
          if (only === undefined || beside === undefined) {
            throw new Error("two replies");
          }
          await expectCards(only, [card]);
          await expect(beside).toContainText("Beside the reference");
          await expect(beside.getByRole("region", { name: "References" })).toHaveCount(0);
        },
        missing === undefined
          ? undefined
          : () => readAnswered(page, (read) => read.pathname === missing, 404)
      );
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): seeds the shared world, writes five replies to each of four surfaces and reads
test("a reply made only of two issues and an ask draws each inline and no card, and a reply of one of them its card, in the margin, the Inbox thread, a Conversation comment and a Conversation message", async ({
  browser,
}, testInfo) => {
  const world = await seedReferenceWorld();
  const question = world.questions.q2;
  if (question === undefined) {
    throw new Error("setup: the host's spec declares no q2");
  }
  const ask = `dispatch://${world.host.key}/ask/${question.id}`;
  const asker = (await getAsk(question.id)).ask.author;
  const citation = `${world.host.key} · question by ${asker.origin?.session_title ?? asker.id}`;
  const other = `dispatch://${world.other.key}`;
  const several = `${world.target.key} ${other} ${ask}`;
  const replies = await seedReplies(world, [
    several,
    `Beside them: ${several} today.`,
    world.target.key,
    other,
    ask,
  ]);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await readReplies(page, testInfo.project.name, world, replies, async (drawn) => {
      const [all, beside, target, otherIssue, asked] = drawn;
      if (
        all === undefined ||
        beside === undefined ||
        target === undefined ||
        otherIssue === undefined ||
        asked === undefined
      ) {
        throw new Error("five replies");
      }
      await expectCards(target, [
        { href: `/issues/${world.target.key}`, title: world.target.title },
      ]);
      await expectCards(otherIssue, [
        { href: `/issues/${world.other.key}`, title: world.other.title },
      ]);
      await expectCards(asked, [
        { href: `/issues/${world.host.key}/asks/${question.id}`, title: question.question },
      ]);
      for (const reply of [all, beside]) {
        await expect(reply.getByRole("region", { name: "References" })).toHaveCount(0);
        const body = reply.locator(RENDERED_BODY).first();
        await expectIssueReference(
          body.locator(`a[data-dispatch-ref="dispatch://${world.target.key}"]`),
          world.target
        );
        await expectIssueReference(body.locator(`a[data-dispatch-ref="${other}"]`), world.other);
        await expect(body.locator(`a[data-dispatch-ref="${ask}"]`)).toHaveText(citation);
      }
    });
  } finally {
    await context.close();
  }
});

const PULL_REQUEST = "https://github.com/acme-labs/widgets/pull/7";

// SLOW(>=2s): seeds the shared world, writes two replies to each of four surfaces and reads
test("a reply that is only a GitHub pull request shows its card, and one that is only a person shows none, in the margin, the Inbox thread, a Conversation comment and a Conversation message", async ({
  browser,
}, testInfo) => {
  const world = await seedReferenceWorld();
  const replies = await seedReplies(world, [PULL_REQUEST, PERSON_REFERENCE]);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await readReplies(page, testInfo.project.name, world, replies, async ([pull, person]) => {
      if (pull === undefined || person === undefined) {
        throw new Error("two replies");
      }
      await expectCards(pull, [{ href: PULL_REQUEST, title: PULL_REQUEST }]);
      await expect(person).toContainText(PERSON_LOGIN);
      await expect(person).not.toContainText(PERSON_REFERENCE);
      await expect(person.getByRole("link", { name: PERSON_LOGIN })).toHaveCount(0);
      await expect(person.getByRole("region", { name: "References" })).toHaveCount(0);
    });
  } finally {
    await context.close();
  }
});

const SLASHED_PULL_REQUEST = "https://github.com/o/r/pull/7/";
const SLASHED_PULL_TITLE = "Read the address past its last slash";
const SLASHED_PULL_BODY = "The card reads the pull request through the issues read.";

// SLOW(>=2s): A load of the Conversation, and the card's GitHub read through Dispatch's proxy.
test("a Conversation message that is only a GitHub pull request's address ending in a slash shows that pull request's card, as GitHub answers it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Slashed pull request" });
  await seedFakeGithub({
    "o/r": {
      contents: "read",
      installation_id: 707,
      pulls: {
        "7": {
          body: SLASHED_PULL_BODY,
          head_sha: "7".repeat(40),
          state: "open",
          title: SLASHED_PULL_TITLE,
        },
      },
    },
  });
  const message = await createMessage(issue.key, { body: SLASHED_PULL_REQUEST }, referenceAgent);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = conversationTurn(page, "message", message.id);
    await expectCards(turn, [{ href: SLASHED_PULL_REQUEST, title: SLASHED_PULL_TITLE }]);
    const card = turn.getByRole("region", { name: "References" }).getByRole("link");
    await expect(card).toContainText(SLASHED_PULL_BODY);
  } finally {
    await context.close();
  }
});

test("a reference to a message reads as its citation inline, and as its text on its card", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const { address, name, title } = world.targets.Message;
  const comment = await createComment(
    world.host.key,
    { body: `Status: ${address} as planned.` },
    referenceAgent
  );
  const only = await createMessage(world.host.key, { body: address }, referenceAgent);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const inline = conversationTurn(page, "comment", comment.id).locator(
      `a[data-dispatch-ref="${address}"]`
    );
    await expect(inline).toHaveText(name);

    const card = conversationTurn(page, "message", only.id)
      .getByRole("region", { name: "References" })
      .getByRole("link");
    await expect(card).toHaveCount(1);
    await expect(card.locator("span").first()).toHaveText(title);
  } finally {
    await context.close();
  }
});

test("a reply that is only a #id of a document reserved for its author links that document's question for the author, and is plain text for another reader, whose spec holds the same id", async ({
  browser,
}) => {
  const author = { login: "alice" };
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: `${questionBlock("q2", "spec")}\n`, title: "Reserved notes" },
    author
  );
  await settledQuestions(issue.key, "spec", ["q2"]);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `${ANCHOR}\n\n${questionBlock("q2", "notes")}\n`, name: "notes.md" },
    author
  );
  const { q2 } = await settledQuestions(issue.key, artifact.slug, ["q2"]);
  if (q2 === undefined) {
    throw new Error("setup: the notes declare no q2");
  }
  const root = await createComment(
    issue.key,
    { anchor: { artifact: artifact.slug, quote: ANCHOR }, body: "Read the notes." },
    author
  );
  const reply = await createComment(issue.key, { body: "#q2", reply_to: root.id }, author);
  const reserved = await sql(`
    with reserved as (
      insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
      select 'artifact', ref_key, 'artifact', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0
      from artifacts where id = ${sqlLiteral(artifact.id)}::uuid
      on conflict (kind, id) do update set visibility = excluded.visibility, made_by = excluded.made_by
      returning visibility
    ) select visibility from reserved`);
  expect(reserved).toBe("author");

  for (const { cards, login } of [
    {
      cards: [{ href: `/issues/${issue.key}/asks/${q2.id}`, title: questionText("q2", "notes") }],
      login: "alice",
    },
    { cards: [], login: "bob" },
  ]) {
    await test.step(login, async () => {
      const context = await asUser(browser, login);
      try {
        const page = await context.newPage();
        const traffic = await watchLoad(page);
        await page.goto(`/issues/${issue.key}/conversation`);
        const drawn = (await expandedComment(page, root.id)).locator(
          `li[data-reply][data-issue-comment-result="${reply.id}"]`
        );
        await expectNothingLater(page, traffic, () => expect(drawn).toBeVisible());
        await expectCards(drawn, cards);
        if (cards.length === 0) {
          await expect(drawn.locator(RENDERED_BODY)).toHaveText("#q2", { useInnerText: true });
          await expect(drawn.locator(RENDERED_BODY).getByRole("link")).toHaveCount(0);
        }
      } finally {
        await context.close();
      }
    });
  }
});
