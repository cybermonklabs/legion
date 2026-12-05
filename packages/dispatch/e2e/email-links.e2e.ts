/** @stack real asserts in the live editor before the past version */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createProject, editArtifact, getIssueArtifactText } from "./api";
import { connectedDot, documentEditor, openSpec, paste, pickVersion, placeCaret } from "./editor";
import {
  expectSettledReadsBack,
  newestMarkdown,
  newestVersion,
  roundTrip,
  settledVersion,
  startingBlocks,
} from "./settled-version";
import { expectStoredOrder } from "./stored-order";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

// A bare email address in Markdown a document is written from - a spec an issue starts with, or
// a line an agent inserts - is an autolink, and the server stores it as a link to the address
// with the mail scheme: `[a@b.test](mailto:a@b.test)`. This family has no past-version reading
// row of its own: its first browser row reads the stored document in a browser, and what it reads
// is a link's href, which no paragraph reading holds. The editor and a past version's read-only
// view render that link with the same href, and the editor's link opener (proof-sdk's
// markdown-link-click.ts) hands it to `window.open`: on a modifier click in the editable editor,
// on a plain click in the read-only view. The document is the one fixture table's
// `email-autolinks-in-a-spec`, whose `pm_json` pins the two `mailto:` link marks without a
// browser and whose paragraphs `web/src/features/refs/fixture-table-readings.test.ts` reads in a
// DOM.

declare global {
  interface Window {
    __dispatchOpened?: string[];
  }
}

const agentSession = {
  actor: { kind: "session" as const, id: "e2e-email-links" },
  as: "agent" as const,
};

const entry = fixture("email-autolinks-in-a-spec");

/** The entry's blocks: the paragraph the issue starts with, then the two an agent inserts after
 *  it, so the two versions the past-version half of the row needs are the entry's own text. */
const [firstBlock, ...insertedBlocks] = entry.markdown.trimEnd().split("\n\n");

// @pr: The mailto family's one row on the pull-request lane: an address written into a spec is a link in the editor and in a past version.
test("an email address written into a spec is a mailto link in the editor and in a past version @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${firstBlock}\n`,
    title: "Email addresses in specs",
  });

  // An agent writes the second address into the spec, as `dispatch doc-edit` does: a new version,
  // whose number the server assigns. The paragraph after it is what the editor shows once the
  // edit has reached it.
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ after: "end", markdown: insertedBlocks.join("\n\n"), op: "insert" }] },
    agentSession
  );
  await expect.poll(() => newestVersion(issue.primary_artifact_id)).toBeGreaterThan(1);
  const written = await newestVersion(issue.primary_artifact_id);
  if (written === undefined) throw new Error("expected a version after the agent edit");

  const stored = (await getIssueArtifactText(issue.key, "spec")).markdown;
  expect(stored).toContain("[first@b.test](mailto:first@b.test)");
  expect(stored).toContain("[second@b.test](mailto:second@b.test)");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The page's `window.open` records what it was asked to open and opens nothing.
    await page.addInitScript(() => {
      const opened: string[] = [];
      window.__dispatchOpened = opened;
      window.open = (url?: string | URL) => {
        opened.push(String(url));
        return null;
      };
    });
    const opened = () => page.evaluate(() => window.__dispatchOpened ?? []);

    await openSpec(page, issue.key, entry.reading.paragraphs[2].text);
    const editor = documentEditor(page);
    await expect(editor.getByRole("link", { name: "first@b.test" })).toHaveAttribute(
      "href",
      "mailto:first@b.test"
    );
    const second = editor.getByRole("link", { name: "second@b.test" });
    await expect(second).toHaveAttribute("href", "mailto:second@b.test");
    // The editable editor opens a link on a modifier click; a plain click there places the caret.
    await second.click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(opened).toEqual(["mailto:second@b.test"]);

    // The past version renders the same links through the read-only view, which opens one on a
    // plain click.
    await pickVersion(page, written);
    const versionView = page.getByTestId("version-view");
    const first = versionView.getByRole("link", { name: "first@b.test" });
    await expect(first).toHaveAttribute("href", "mailto:first@b.test");
    await expect(versionView.getByRole("link", { name: "second@b.test" })).toHaveAttribute(
      "href",
      "mailto:second@b.test"
    );
    await first.click();
    await expect.poll(opened).toEqual(["mailto:second@b.test", "mailto:first@b.test"]);
  } finally {
    await alice.close();
  }
});

// R4 of dispatch://INFRA-4224, written inline rather than taken from the fixture table: a resource
// path that holds a hyphenated service account is text, and the account named alone is one link to
// the whole address. Before the rule both readers, Go's and the editor's engine, linked the path's
// `hosts@…` alone, which names another account.
const account = "agent-hosts@example-project.iam.gserviceaccount.com";
const resourcePath = `projects/example-project/serviceAccounts/${account}`;
const grant = `Grant act-as on ${account}.`;

test("a resource path holding a hyphenated address is text, and the address alone is one mailto link", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${resourcePath}\n\n${grant}\n`,
    title: "A service account in a spec",
  });

  const stored = (await getIssueArtifactText(issue.key, "spec")).markdown;
  expect(stored).toContain(`${resourcePath}\n`);
  expect(stored).toContain(`Grant act-as on [${account}](mailto:${account}).`);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, grant);
    const editor = documentEditor(page);
    const path = editor.locator("p", { hasText: resourcePath });
    await expect(path).toHaveText(resourcePath);
    await expect(path.getByRole("link")).toHaveCount(0);
    const links = editor.getByRole("link");
    await expect(links).toHaveCount(1);
    await expect(links).toHaveText(account);
    await expect(links).toHaveAttribute("href", `mailto:${account}`);
  } finally {
    await alice.close();
  }
});

// R1 of dispatch://INFRA-4848 (R4 of dispatch://INFRA-4224) in a live document. A person pastes,
// as text/plain, two shapes the tester found: each is an email link and then a second address
// after `/`. The editor reads a text/plain paste as the engine reads a document, with Dispatch's
// email rule and no round trip through HTML (`parsePlainText` in packages/proof-editor's
// `src/clipboard-paste.ts`, through the editor's parserCtx), and the rule leaves
// `smith@example.com` unlinked. No Markdown
// reads back as that tree: the renderer writes the earlier link explicit, and after an explicit
// link the rule links `smith@example.com`. So the settlement links `smith@example.com` in the
// document as the base reads it, the editor then shows that link, and the version is stored with
// no refusal and reads back. A later version write, an agent's insert, is stored with both shapes
// as the settlement left them, and reads back too. The server writes each earlier link explicit,
// and the second shape's character reference as the `.` it stands for.
const laterAddress = "smith@example.com";
const laterLink = `[${laterAddress}](mailto:${laterAddress})`;
const pastedShapes = [
  {
    earlier: "b-_www.@example.com",
    markdown: "b-_www.@example.com./bob-smith@example.com",
    stored: `[b-\\_www.@example.com](mailto:b-_www.@example.com)./bob-${laterLink}`,
    text: "b-_www.@example.com./bob-smith@example.com",
  },
  {
    earlier: ".@x_y.com",
    markdown: "`c`&period;.@x_y.com/bob-smith@example.com",
    stored: `\`c\`.[.@x_y.com](mailto:.@x_y.com)/bob-${laterLink}`,
    text: "c..@x_y.com/bob-smith@example.com",
  },
];
const pasteIntro = "The addresses below were pasted.";
const agentParagraph = "An agent wrote this paragraph after the paste.";

/** Each mailto link the editor draws in `scope`, as its words and its target: the links of the
 *  room, which the editor draws as it holds them. */
function drawnMailtoLinks(scope: Locator): Promise<{ href: string; text: string }[]> {
  return scope
    .locator('a[href^="mailto:"]')
    .evaluateAll((links) =>
      links.map((link) => ({ href: link.getAttribute("href") ?? "", text: link.textContent ?? "" }))
    );
}

/** The two links the editor draws for a pasted shape once the settlement has linked its later
 *  address as the base reads it. */
function shapeLinks(earlier: string): { href: string; text: string }[] {
  return [
    { href: `mailto:${earlier}`, text: earlier },
    { href: `mailto:${laterAddress}`, text: laterAddress },
  ];
}

// SLOW(>=2s): a paste into a live document, the settlement that repairs it, an agent's write after
// it, and the stored-order check over the row's database.
test("an address pasted after an email link takes the base's link when stored, in the editor too, and a later write keeps it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${pasteIntro}\n`,
    title: "Pasted email addresses",
  });
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  const settled = [pasteIntro, ...pastedShapes.map(({ stored }) => stored)];

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, pasteIntro);
    // The paste goes into a paragraph of its own: pasted at the end of the intro, the first
    // shape would join the intro's text.
    await placeCaret(page, "after", pasteIntro);
    await page.keyboard.press("Enter");
    await paste(page, {
      html: "",
      text: pastedShapes.map(({ markdown }) => markdown).join("\n\n"),
    });

    await expectSettledReadsBack(
      await settledVersion(artifactId, `${settled.join("\n\n")}\n`),
      started
    );
    expect((await getIssueArtifactText(issue.key, "spec")).markdown).toBe(
      `${settled.join("\n\n")}\n`
    );
    const editor = documentEditor(page);
    for (const { earlier, text } of pastedShapes) {
      await expect
        .poll(() => drawnMailtoLinks(editor.locator("p", { hasText: text })))
        .toEqual(shapeLinks(earlier));
    }

    await editArtifact(
      artifactId,
      { ops: [{ after: "end", markdown: agentParagraph, op: "insert" }] },
      agentSession
    );
    const later = `${[...settled, agentParagraph].join("\n\n")}\n`;
    await expect.poll(() => newestMarkdown(artifactId)).toBe(later);
    expect(await roundTrip(later), "the later write's version, read back by Dispatch").toBe(later);
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// R1 of dispatch://INFRA-4848, the browser rows of `c-email-whole-address`: the first tester shape
// pasted on an empty line after a heading, and after an ordered list item, each in a document of
// its own. The editor sets a heading's `id` and an ordered item's label and list type, which no
// rendering writes, so the room's tree reads back otherwise there before any settlement; the live
// repair judges what its tree changes (`pmdoc.NewMisread`), so that block stops no repair, and the
// settlement links `smith@example.com` as the base reads it and versions the room so that it reads
// back. At the pre-split commit 3a2b339b neither paste was repaired (the planner's probe).
const besideBlocks = [
  // Enter at the end of a heading opens a paragraph after it.
  { block: "Hello world", enters: 1, spec: "# Hello world\n" },
  // Enter at the end of a list item opens the next item, and Enter on that empty item lifts it
  // out of the list as a paragraph after it.
  { block: "a", enters: 2, spec: "1. a\n" },
];

// SLOW(>=2s): two documents, each opened in the editor, pasted into and settled, and the
// stored-order check over both.
test("an address pasted after a heading or an ordered list item is repaired and versioned so that it reads back", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const [shape] = pastedShapes;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const { block, enters, spec } of besideBlocks) {
      const issue = await createIssue({ project: "CORE", spec, title: "A paste after a block" });
      const artifactId = issue.primary_artifact_id;
      const started = await startingBlocks(artifactId);
      await openSpec(page, issue.key, block);
      await placeCaret(page, "after", block);
      for (let enter = 0; enter < enters; enter += 1) await page.keyboard.press("Enter");
      await paste(page, { html: "", text: shape.markdown });

      await expectSettledReadsBack(
        await settledVersion(artifactId, `${spec}\n${shape.stored}\n`),
        started
      );
      await expect
        .poll(() => drawnMailtoLinks(documentEditor(page).locator("p", { hasText: shape.text })))
        .toEqual(shapeLinks(shape.earlier));
    }
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// R1 of dispatch://INFRA-4848, `c-typed-address-settles-whole`: a person's typing reaches no
// markdown reading, so the editor links an address itself, in the person's own transaction, once
// a space or a line end ends it (`src/typed-email-links.ts` in packages/proof-editor). Before the
// space the address ends the document and is plain; the space links the whole address; the
// settlement repairs nothing and versions that one link. The document is typed key by key from
// empty, beside a heading and two lists whose attributes the editor sets and no rendering writes.
const typedAddress = "alice@example.com";
const typedAddressLink = { href: `mailto:${typedAddress}`, text: typedAddress };

// SLOW(>=2s): a heading, two lists and a paragraph typed key by key into a live document, its
// settlement, and the stored-order check.
test("an address typed beside a heading and two lists is one whole link once the space after it is typed", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An address typed beside lists" });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(connectedDot(page)).toHaveText("connected");
    const editor = documentEditor(page);
    await editor.click();
    // Each line is typed and ended with Enter; Enter on an empty list item lifts it out of its
    // list, so the empty lines end the two lists.
    for (const line of ["# Hello world", "- one", "two", "", "1. first", "second", ""]) {
      await page.keyboard.type(line);
      await page.keyboard.press("Enter");
    }
    await page.keyboard.type(`Write to ${typedAddress}`);
    const paragraph = editor.locator("p", { hasText: "Write to" });
    await expect(paragraph).toHaveText(`Write to ${typedAddress}`);
    expect(await drawnMailtoLinks(editor), "the address before the space that ends it").toEqual([]);
    await page.keyboard.type(" ");
    await expect.poll(() => drawnMailtoLinks(editor)).toEqual([typedAddressLink]);
    await page.keyboard.type("today");

    const settled = await settledVersion(
      artifactId,
      `# Hello world\n\n- one\n- two\n\n1. first\n2. second\n\nWrite to [${typedAddress}](mailto:${typedAddress}) today\n`
    );
    await expectSettledReadsBack(settled, []);
    await expect.poll(() => drawnMailtoLinks(editor)).toEqual([typedAddressLink]);
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// R1 of dispatch://INFRA-4848, `c-typed-address-settles-whole`: a mailto link whose text was its
// target's whole address follows a person's edit of that address. The editor's link mark keeps a
// character typed at its end or inside it under its old target, so without the rule ` and Bob`
// joined the first link, and `om` and the fixed typo left `alice@example.com` linked to
// `mailto:alice@example.c` and `mailto:alice@exmple.com`. A link whose text was not its target's
// whole address stays as it is, through an edit of another block and of its own text.
const storedLinks = [
  "[alice@example.com](mailto:alice@example.com)",
  "[alice@example.c](mailto:alice@example.c)",
  "[alice@exmple.com](mailto:alice@exmple.com)",
  "[write to us](mailto:a@b.co)",
  "[x@y.co](mailto:z@y.co)",
  "Other words.",
];

/** The text of each paragraph the editor draws in `scope`, with the mailto links it draws. */
function drawnParagraphs(scope: Locator) {
  return scope.locator("p").evaluateAll((paragraphs) =>
    paragraphs.map((paragraph) => ({
      links: [...paragraph.querySelectorAll('a[href^="mailto:"]')].map((link) => ({
        href: link.getAttribute("href") ?? "",
        text: link.textContent ?? "",
      })),
      text: paragraph.textContent ?? "",
    }))
  );
}

// SLOW(>=2s): six edits typed into stored links of a live document, read in the editor after each
// step, then the settlement and the stored-order check.
test("edits of stored mailto links keep each link on its whole address", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${storedLinks.join("\n\n")}\n`,
    title: "Stored mailto links",
  });
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  expect(started.map(({ markdown }) => markdown)).toEqual(storedLinks);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, "Other words.");
    const editor = documentEditor(page);
    const paragraphs = editor.locator("p");
    await expect(paragraphs).toHaveCount(storedLinks.length);
    const typeAt = async (index: number, edge: "before" | "after", quote: string, text: string) => {
      await placeCaret(page, edge, quote, paragraphs.nth(index));
      await page.keyboard.type(text);
    };
    await typeAt(0, "after", typedAddress, " and Bob");
    await typeAt(1, "after", "alice@example.c", "om");
    await typeAt(2, "after", "alice@ex", "a");
    await typeAt(5, "after", "Other words", " typed");
    const writersLinks = [
      { links: [{ href: "mailto:a@b.co", text: "write to us" }], text: "write to us" },
      { links: [{ href: "mailto:z@y.co", text: "x@y.co" }], text: "x@y.co" },
    ];
    await expect
      .poll(() => drawnParagraphs(editor), { message: "the links after an edit of another block" })
      .toEqual([
        { links: [typedAddressLink], text: `${typedAddress} and Bob` },
        { links: [typedAddressLink], text: typedAddress },
        { links: [typedAddressLink], text: typedAddress },
        ...writersLinks,
        { links: [], text: "Other words typed." },
      ]);
    await typeAt(3, "after", "write", "s");
    await typeAt(4, "before", "@y.co", "x");
    await expect
      .poll(() => drawnParagraphs(editor), { message: "the links after an edit of their text" })
      .toEqual([
        { links: [typedAddressLink], text: `${typedAddress} and Bob` },
        { links: [typedAddressLink], text: typedAddress },
        { links: [typedAddressLink], text: typedAddress },
        { links: [{ href: "mailto:a@b.co", text: "writes to us" }], text: "writes to us" },
        { links: [{ href: "mailto:z@y.co", text: "xx@y.co" }], text: "xx@y.co" },
        { links: [], text: "Other words typed." },
      ]);

    const link = `[${typedAddress}](mailto:${typedAddress})`;
    const edited = [
      `${link} and Bob`,
      link,
      link,
      "[writes to us](mailto:a@b.co)",
      "[xx@y.co](mailto:z@y.co)",
      "Other words typed.",
    ];
    const settled = await settledVersion(artifactId, `${edited.join("\n\n")}\n`);
    await expectSettledReadsBack(settled, []);
    // Every block is one the person edited, so each keeps its id and holds its edited text.
    expect(settled.blocks).toEqual(
      started.map(({ id }, index) => ({ id, markdown: edited[index] }))
    );
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});

// R1 of dispatch://INFRA-4848: the one difference between a live document and its version that
// remains. An address that no space or line end has ended, here the last text of the document, is
// plain in the room, since the editor links an address only once the person ends it, and the
// live repair adds no link on a run the rule links whole; its version is the room's rendering,
// which reads it as one whole link, as at main.
const typedIntro = "Addresses are typed below.";

// SLOW(>=2s): an address typed at the end of a live document, its settlement, and the
// stored-order check.
test("an address typed at the end of the document is plain in the room and one whole link in the version", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${typedIntro}\n`,
    title: "An address at the end",
  });
  const artifactId = issue.primary_artifact_id;
  const started = await startingBlocks(artifactId);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await openSpec(page, issue.key, typedIntro);
    await placeCaret(page, "after", typedIntro);
    await page.keyboard.press("Enter");
    await page.keyboard.type(`Write to ${typedAddress}`);
    const editor = documentEditor(page);
    await expect(editor.locator("p", { hasText: "Write to" })).toHaveText(
      `Write to ${typedAddress}`
    );

    const plain = `${typedIntro}\n\nWrite to ${typedAddress}\n`;
    const settled = await settledVersion(artifactId, plain);
    expect(await roundTrip(plain), "the version, read back by Dispatch").toBe(
      `${typedIntro}\n\nWrite to [${typedAddress}](mailto:${typedAddress})\n`
    );
    expect(settled.blocks).toEqual([
      ...started,
      { id: expect.any(String), markdown: `Write to ${typedAddress}` },
    ]);
    expect(await drawnMailtoLinks(editor), "the room's address after the settlement").toEqual([]);
    await expectStoredOrder();
  } finally {
    await alice.close();
  }
});
