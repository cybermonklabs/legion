/** @stack real asserts drawn titles inside the live editor */
import {
  answerAsk,
  createAsk,
  createComment,
  editArtifact,
  getArtifact,
  listMyAnswers,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { DONE } from "./inbox-pane";
import { missingIssueAnswered } from "./linked-records";
import {
  ANCHOR,
  answeredQuestionPreview,
  collapsedMarginThread,
  expectIssueReference,
  inboxReplyTurn,
  openInboxReplies,
  openMarginThread,
  type ReferenceWorld,
  referenceAgent,
  seedReferenceWorld,
  TARGET_KINDS,
  type Target,
  type TargetKind,
} from "./reference-surfaces";
import { readAnswered } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

test.setTimeout(180_000);

const KINDS = TARGET_KINDS.filter((kind) => kind !== "Message");

const MISSING_ASK = "00000000-0000-4000-8000-000000000000";

interface Missing {
  readonly label: string;
  readonly address: string;
  answered(page: Page): Promise<unknown>;
}

interface Written {
  readonly thread: string;
  readonly reply: string;
  readonly ask: string;
}

interface Seeded {
  readonly world: ReferenceWorld;
  readonly comment: string;
  readonly missing: readonly Missing[];
  readonly written: ReadonlyMap<string, Written>;
}

function forms(kind: TargetKind, target: Target): readonly string[] {
  return [
    `${kind} bare: ${target.address}`,
    `${kind} linked: [${target.address}](${target.address})`,
    `${kind} worded: [the ${kind.toLowerCase()} in my words](${target.address})`,
  ];
}

async function seedTitles(): Promise<Seeded> {
  const world = await seedReferenceWorld();
  const missing: Missing[] = [
    {
      address: `dispatch://${world.host.project}-999999`,
      label: "Missing issue",
      answered: (page) => missingIssueAnswered(page, `${world.host.project}-999999`),
    },
    {
      address: `dispatch://${world.target.key}/ask/${MISSING_ASK}`,
      label: "Missing question",
      answered: (page) =>
        readAnswered(page, (read) => read.pathname === `/api/v1/asks/${MISSING_ASK}`, 404),
    },
  ];
  const lines = [
    ...KINDS.flatMap((kind) => forms(kind, world.targets[kind])),
    ...missing.map(({ address, label }) => `${label}: ${address}`),
    "",
  ];
  await editArtifact(
    world.host.primary_artifact_id,
    { ops: [{ after: "end", markdown: lines.join("\n\n"), op: "insert" }] },
    referenceAgent
  );
  await editArtifact(
    world.host.primary_artifact_id,
    { ops: [{ after: "end", markdown: "A second version.", op: "insert" }] },
    referenceAgent
  );
  await expect
    .poll(async () => ((await getArtifact(world.host.primary_artifact_id)).versions ?? []).length)
    .toBeGreaterThan(2);

  const body = [
    ...KINDS.flatMap((kind) => {
      const { address } = world.targets[kind];
      return [`${kind} bare: ${address}`, `${kind} linked: [${address}](${address})`];
    }),
    ...missing.map(({ address, label }) => `${label}: ${address}`),
  ].join("\n\n");
  const anchored = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body },
    referenceAgent
  );
  expect(anchored.anchor?.quote).toBe(ANCHOR);

  const written = new Map<string, Written>();
  const texts = [
    ...KINDS.flatMap((kind) => {
      const { address } = world.targets[kind];
      return [address, `[${address}](${address})`];
    }),
    ...missing.map(({ address }) => address),
  ];
  for (const text of texts) {
    const root = await createComment(world.host.key, { body: "Where does this reference lead?" });
    const reply = await createComment(
      world.host.key,
      { body: text, reply_to: root.id },
      referenceAgent
    );
    const ask = await createAsk(
      world.host.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: text },
      referenceAgent
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Yes"] });
    written.set(text, { ask: ask.id, reply: reply.id, thread: root.id });
  }
  const answers = await listMyAnswers({ limit: 50 });
  expect(new Map((answers.items ?? []).map((row) => [row.ask_id, row.question]))).toEqual(
    new Map([...written].map(([text, where]) => [where.ask, text]))
  );
  return { comment: anchored.id, missing, world, written };
}

async function paragraph(scope: Locator, label: string): Promise<Locator> {
  const found = scope.locator("p").filter({ hasText: `${label}:` });
  await expect(found).toHaveCount(1);
  return found;
}

async function expectReadAs(
  references: Locator,
  count: number,
  world: ReferenceWorld,
  kind: TargetKind
): Promise<void> {
  await expect(references).toHaveCount(count);
  for (const reference of await references.all()) {
    if (kind === "Issue") {
      await expectIssueReference(reference, world.target);
    } else {
      await expect(reference).toHaveText(world.targets[kind].name);
    }
  }
}

async function expectDrawnTitles(
  scope: Locator,
  world: ReferenceWorld,
  kind: TargetKind
): Promise<void> {
  for (const form of ["bare", "linked"]) {
    const line = await paragraph(scope, `${kind} ${form}`);
    const title = line.locator(form === "bare" ? "a.dispatch-reference" : "a .dispatch-reference");
    await expectReadAs(title, 1, world, kind);
    await expect(title).toHaveAttribute("data-dispatch-href", world.targets[kind].address);
    await expect(title).toBeVisible();
    await expect(line.locator(".dispatch-reference-text")).toHaveCount(1);
    await expect(line.locator(".dispatch-reference-text")).toBeHidden();
  }
}

function missingAnswered(page: Page, seeded: Seeded): Promise<unknown> {
  return Promise.all(seeded.missing.map(({ answered }) => answered(page)));
}

for (const kind of KINDS) {
  const reads =
    kind === "Issue"
      ? "its status mark and its key"
      : kind === "Document"
        ? "its title"
        : "its name";
  // SLOW(>=2s): the seeded world, a second version, an anchored comment, ten threads and ten
  test(`a bare address and a link whose text is its own address to the ${kind.toLowerCase()} read as ${reads} in the live editor, a past version, a comment, its reply on the Inbox and a one-line preview`, async ({
    browser,
  }, testInfo) => {
    const seeded = await seedTitles();
    const { world } = seeded;
    const target = world.targets[kind];
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openSpec(page, world.host.key, ANCHOR);
      await expectDrawnTitles(documentEditor(page), world, kind);

      const collapsed = await collapsedMarginThread(page, testInfo.project.name, seeded.comment);
      await expectReadAs(
        collapsed.locator(`[data-dispatch-ref="${target.address}"]`),
        2,
        world,
        kind
      );
      const card = await openMarginThread(page, testInfo.project.name, seeded.comment);
      await expectReadAs(card.locator(`a[data-dispatch-ref="${target.address}"]`), 2, world, kind);

      await page.goto(`/issues/${world.host.key}/artifacts/spec?v=2`);
      const past = page.getByTestId("version-view");
      await expect(past.getByRole("textbox", { name: "Document editor" })).toHaveAttribute(
        "contenteditable",
        "false"
      );
      await expect(past).not.toContainText("A second version.");
      await expectDrawnTitles(past, world, kind);

      await openInboxReplies(page);
      for (const text of [target.address, `[${target.address}](${target.address})`]) {
        const where = seeded.written.get(text);
        const turn = inboxReplyTurn(page, where?.thread ?? "", where?.reply ?? "");
        await expectReadAs(
          turn.locator(`a[data-dispatch-ref="${target.address}"]`),
          1,
          world,
          kind
        );
      }

      await page.goto(DONE);
      for (const text of [target.address, `[${target.address}](${target.address})`]) {
        const preview = answeredQuestionPreview(page, seeded.written.get(text)?.ask ?? "");
        const link = preview.locator(`a[data-dispatch-ref="${target.address}"]`);
        await expectReadAs(link, 1, world, kind);
        await expect(link).toHaveAttribute("href", /^\//u);
      }
    } finally {
      await context.close();
    }
  });
}

async function expectWordsAndAddresses(scope: Locator, seeded: Seeded): Promise<void> {
  for (const kind of KINDS) {
    const bare = await paragraph(scope, `${kind} bare`);
    await expectReadAs(bare.locator("a.dispatch-reference"), 1, seeded.world, kind);
    const worded = await paragraph(scope, `${kind} worded`);
    const words = worded.getByRole("link", {
      exact: true,
      name: `the ${kind.toLowerCase()} in my words`,
    });
    await expect(words).toBeVisible();
    await expect(words.locator("svg[data-status-glyph]")).toHaveCount(0);
    await expect(worded.locator(".dispatch-reference")).toHaveCount(0);
  }
  for (const { address, label } of seeded.missing) {
    const line = await paragraph(scope, label);
    await expect(line.getByText(address)).toBeVisible();
    await expect(line.locator(".dispatch-reference")).toHaveCount(0);
  }
}

// SLOW(>=2s): the seeded world, a second version, an anchored comment, ten threads and ten
test("a link its author worded keeps its words in the document, and an address whose target is missing reads as written", async ({
  browser,
}, testInfo) => {
  const seeded = await seedTitles();
  const { world } = seeded;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const answered = missingAnswered(page, seeded);
    await openSpec(page, world.host.key, ANCHOR);
    await answered;
    await expectWordsAndAddresses(documentEditor(page), seeded);

    const present = world.targets.Issue;
    const collapsed = await collapsedMarginThread(page, testInfo.project.name, seeded.comment);
    await expectReadAs(
      collapsed.locator(`[data-dispatch-ref="${present.address}"]`),
      2,
      world,
      "Issue"
    );
    for (const { address } of seeded.missing) {
      await expectWordsWithNoLink(collapsed, address);
    }
    const card = await openMarginThread(page, testInfo.project.name, seeded.comment);
    await expectReadAs(
      card.locator(`a[data-dispatch-ref="${present.address}"]`),
      2,
      world,
      "Issue"
    );
    for (const { address } of seeded.missing) {
      await expectWordsWithNoLink(card, address);
    }

    await openInboxReplies(page);
    const presentReply = seeded.written.get(present.address);
    await expectReadAs(
      inboxReplyTurn(page, presentReply?.thread ?? "", presentReply?.reply ?? "").locator(
        `a[data-dispatch-ref="${present.address}"]`
      ),
      1,
      world,
      "Issue"
    );
    for (const { address } of seeded.missing) {
      const where = seeded.written.get(address);
      await expectWordsWithNoLink(
        inboxReplyTurn(page, where?.thread ?? "", where?.reply ?? ""),
        address
      );
    }

    const pastAnswered = missingAnswered(page, seeded);
    await page.goto(`/issues/${world.host.key}/artifacts/spec?v=2`);
    await pastAnswered;
    await expectWordsAndAddresses(page.getByTestId("version-view"), seeded);

    const doneAnswered = missingAnswered(page, seeded);
    await page.goto(DONE);
    await doneAnswered;
    for (const { address } of seeded.missing) {
      const preview = answeredQuestionPreview(page, seeded.written.get(address)?.ask ?? "");
      await expectWordsWithNoLink(preview, address);
    }
  } finally {
    await context.close();
  }
});

async function expectWordsWithNoLink(scope: Locator, address: string): Promise<void> {
  const words = scope.locator(`[data-dispatch-missing="${address}"]`);
  await expect(words.first()).toHaveText(address);
  const exactly = new RegExp(`^\\s*${address.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*$`);
  await expect(words.filter({ hasNotText: exactly })).toHaveCount(0);
  await expect(scope.locator(`[data-dispatch-missing="${address}"][href]`)).toHaveCount(0);
  await expect(scope.locator(`[data-dispatch-ref="${address}"]`)).toHaveCount(0);
}
