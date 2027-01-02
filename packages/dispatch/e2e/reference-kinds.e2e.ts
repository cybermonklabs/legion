/** @stack real each pick is read back from the stored record, whose text and resolved name the
 *  server writes, and the party rows drive the fake registry and the fake Envoy listener */
import { searchResponse } from "../web/src/__tests__/search-fixture";
import { agentFilter, openAgentFilter } from "./agents";
import {
  baseUrl,
  createComment,
  createProjectDocument,
  putArchitectureSource,
  syncArchitectureSource,
  userHeaders,
} from "./api";
import { recordClipboard } from "./clipboard";
import { blockId } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  commentField,
  documentHit,
  highlightedRow,
  isMeaning,
  openFresh,
  pickerRows,
  refPicker,
  rowKinds,
} from "./ref-picker";
import {
  COMPONENT_ID,
  COMPONENT_MODEL,
  COMPONENT_REFERENCE,
  COMPONENT_REPO,
  COMPONENT_TITLE,
  expectIssueReference,
  type NamedIssue,
  PERSON_LOGIN,
  PERSON_REFERENCE,
  REFERENCE_AGENT_TITLE,
  ROLE_REFERENCE,
  ROLE_TOKEN,
  SESSION_ID,
  SESSION_REFERENCE,
  SESSION_TITLE,
  seedReferenceWorld,
} from "./reference-surfaces";
import { searchable, searchPath } from "./search";
import { settledState } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const TINY_PNG =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVQIHWP4z8DwHwAFgAI/ScL0eAAAAABJRU5ErkJggg==";

const AGENT_FILE = "shot.png";
const AGENT_SLUG = "shot-png";

async function uploadAgentPicture(sessionID: string): Promise<void> {
  const form = new FormData();
  form.append("name", AGENT_FILE);
  form.append("file", new Blob([Buffer.from(TINY_PNG, "base64")], { type: "image/png" }));
  const response = await fetch(
    new URL(`/api/v1/agents/${encodeURIComponent(sessionID)}/artifacts`, baseUrl),
    { body: form, headers: await userHeaders("alice"), method: "POST" }
  );
  if (!response.ok) {
    throw new Error(`agent picture upload: ${response.status} ${await response.text()}`);
  }
}

interface Kind {
  readonly kind: string;
  readonly query: string;
  readonly row: RegExp;
  readonly holder?: { readonly row: RegExp; readonly blocks: string; readonly control?: string };
  readonly writes?: string;
  readonly shape?: RegExp;
  readonly names?: string;
  readonly reads: string;
  readonly issue?: NamedIssue;
  readonly opens: (address: string) => string;
}

function blockOf(address: string): string {
  const id = address.split("#b-")[1];
  if (id === undefined) throw new Error(`${address} names no block`);
  return id;
}

// SLOW(>=2s): the one reference world - three projects, fifteen issues, the host's question
test("the picker reaches every kind, and each pick reads as its node's name and opens it", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const world = await seedReferenceWorld();
  const glossary = (
    await createProjectDocument("CORE", {
      content: "# Glossary\n\nThe cache glossary.\n",
      name: "glossary.md",
    })
  ).artifact;
  await searchable("glossary", "document", glossary.id);
  await uploadAgentPicture(SESSION_ID);
  const target = world.target.key;
  const agentDocument = `dispatch://agent/${SESSION_ID}/artifact/${AGENT_SLUG}`;

  const kinds: readonly Kind[] = [
    {
      issue: world.target,
      kind: "issue",
      opens: () => `/issues/${target}`,
      query: "[[warm",
      reads: target,
      row: /^Warm the cache/,
      writes: `dispatch://${target}`,
    },
    {
      kind: "document of an issue",
      opens: () => `/issues/${target}/artifacts/notes-md`,
      query: "[[notes",
      reads: "notes.md",
      row: /^notes\.md/,
      writes: `dispatch://${target}/artifact/notes-md`,
    },
    {
      holder: { blocks: "Document blocks", row: /^notes\.md/ },
      kind: "block of a document",
      opens: (address) => `/issues/${target}/artifacts/notes-md#b-${blockOf(address)}`,
      query: "[[notes",
      reads: "The cache notes.",
      row: /^The cache notes\./,
      shape: new RegExp(`^dispatch://${target}/artifact/notes-md#b-[\\w-]+$`),
    },
    {
      kind: "document of a project",
      opens: () => "/projects/CORE/documents/glossary-md",
      query: "[[glossary",
      reads: "glossary.md",
      row: /^glossary\.md/,
      writes: "dispatch://CORE/artifact/glossary-md",
    },
    {
      holder: {
        blocks: "Documents",
        control: "Documents",
        row: new RegExp(`^${SESSION_TITLE}\\b`),
      },
      kind: "document of an agent",
      opens: () => `/agents/${SESSION_ID}/artifacts/${AGENT_SLUG}`,
      query: `[[${SESSION_TITLE}`,
      reads: AGENT_FILE,
      row: /^shot\.png/,
      writes: agentDocument,
    },
    {
      kind: "ask",
      opens: (address) => `/issues/${target}/asks/${address.split("/ask/")[1]}`,
      query: "[[warmed",
      reads: `${target} · question by ${REFERENCE_AGENT_TITLE}`,
      row: /^Should the cache be warmed first/,
      shape: new RegExp(`^dispatch://${target}/ask/[\\w-]+$`),
    },
    {
      holder: { blocks: "Ask parts", row: /^Should the cache be warmed first/ },
      kind: "part of an ask",
      opens: (address) =>
        `/issues/${target}/asks/${address.slice(`dispatch://${target}/ask/`.length).split("#b-")[0]}#b-${blockOf(address)}`,
      query: "[[warmed",
      reads: `${target} · question by ${REFERENCE_AGENT_TITLE}`,
      row: /^Should the cache be warmed first\?/,
      shape: new RegExp(`^dispatch://${target}/ask/[\\w-]+#b-[\\w-]+$`),
    },
    {
      kind: "comment",
      opens: (address) => `/issues/${target}/comments/${address.split("/comment/")[1]}`,
      query: "[[halves",
      reads: `${target} · comment by ${REFERENCE_AGENT_TITLE}`,
      row: /^The warm cache halves start-up time/,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+$`),
    },
    {
      holder: { blocks: "Comment blocks", row: /^The warm cache halves start-up time/ },
      kind: "block of a comment",
      opens: (address) =>
        `/issues/${target}/comments/${address.slice(`dispatch://${target}/comment/`.length).split("#b-")[0]}#b-${blockOf(address)}`,
      query: "[[halves",
      reads: `${target} · block of a comment by ${REFERENCE_AGENT_TITLE}`,
      row: /^The warm cache halves start-up time\./,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+#b-[\\w-]+$`),
    },
    {
      kind: "post written as a message",
      opens: (address) => `/issues/${target}/comments/${address.split("/comment/")[1]}`,
      query: "[[noon",
      reads: `${target} · comment by ${REFERENCE_AGENT_TITLE}`,
      row: /^The rollout finished at noon/,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+$`),
    },
    {
      holder: { blocks: "Comment blocks", row: /^The rollout finished at noon/ },
      kind: "block of a post written as a message",
      opens: (address) =>
        `/issues/${target}/comments/${address.slice(`dispatch://${target}/comment/`.length).split("#b-")[0]}#b-${blockOf(address)}`,
      query: "[[noon",
      reads: `${target} · block of a comment by ${REFERENCE_AGENT_TITLE}`,
      row: /^The rollout finished at noon\./,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+#b-[\\w-]+$`),
    },
    {
      kind: "component",
      opens: () => `/projects/CORE/architecture?component=${COMPONENT_ID}`,
      query: `[[${COMPONENT_TITLE}`,
      reads: COMPONENT_TITLE,
      row: new RegExp(`^${COMPONENT_TITLE}\\b`),
      writes: COMPONENT_REFERENCE,
    },
    {
      kind: "agent session",
      opens: () => `/agents/${SESSION_ID}/live`,
      query: `[[${SESSION_TITLE}`,
      reads: `@${SESSION_TITLE}`,
      row: new RegExp(`^${SESSION_TITLE}\\b`),
      names: SESSION_REFERENCE,
      writes: `[@${SESSION_TITLE}](${SESSION_REFERENCE})`,
    },
    {
      kind: "role",
      opens: () => `/agents?role=${ROLE_TOKEN}`,
      query: `[[${ROLE_TOKEN}`,
      reads: `@${ROLE_TOKEN}`,
      row: new RegExp(`^${ROLE_TOKEN}\\b`),
      names: ROLE_REFERENCE,
      writes: `[@${ROLE_TOKEN}](${ROLE_REFERENCE})`,
    },
    {
      kind: "person",
      opens: () => "",
      query: "[[dana",
      reads: `@${PERSON_LOGIN}`,
      row: new RegExp(`^${PERSON_LOGIN}\\b`),
      names: PERSON_REFERENCE,
      writes: `[@${PERSON_LOGIN}](${PERSON_REFERENCE})`,
    },
  ];

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    const list = refPicker(page);

    const pick = async (kind: Kind): Promise<string> => {
      const before = await field.inputValue();
      await field.press("End");
      await field.pressSequentially(kind.query);
      await expect(list, `${kind.kind}: the picker did not open`).toBeVisible();
      if (kind.holder !== undefined) {
        await list
          .getByRole("option", { name: kind.holder.row })
          .first()
          .getByRole("button", { name: kind.holder.control ?? "Blocks" })
          .click();
      }
      const named = list.getByRole("option", { name: kind.row });
      const rows =
        kind.holder === undefined ? named : rowsOfKind(list, kind.holder.blocks).and(named);
      await rows.first().click();
      await expect(list).toBeHidden();
      await expect(field, `${kind.kind}: the pick wrote nothing`).not.toHaveValue(
        `${before}${kind.query}`
      );
      const written = (await field.inputValue()).slice(before.length);
      await field.press("End");
      await field.press("Enter");
      return written;
    };

    const written = new Map<string, string>();
    for (const kind of kinds) {
      const address = await pick(kind);
      written.set(kind.kind, address);
      if (kind.writes !== undefined) {
        expect(address, `${kind.kind}: what the pick wrote`).toBe(kind.writes);
      } else {
        expect(address, `${kind.kind}: what the pick wrote`).toMatch(kind.shape ?? /^$/u);
      }
    }
    await field.press("End");
    await field.press("Backspace");
    const body = kinds.map((kind) => written.get(kind.kind) ?? "").join("\n");
    await expect(field).toHaveValue(body);
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${world.host.key}/comments`
    );
    await page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("button", { exact: true, name: "Send" })
      .click();
    const answer = await sent;
    expect(answer.status()).toBe(201);
    const stored = (await answer.json()) as { body: string; id: string };
    expect(stored.body, "the stored record is what the picker wrote").toBe(body);

    const card = await expandedComment(page, stored.id);
    for (const kind of kinds) {
      const address = written.get(kind.kind) ?? "";
      const named = kind.names ?? address;
      const link = card.locator(`a[data-dispatch-ref="${named}"]`);
      const path = kind.opens(address);
      if (path === "") {
        await expect(card.getByText(kind.reads), kind.kind).toBeVisible();
        await expect(link, kind.kind).toHaveCount(0);
        continue;
      }
      await expect(link, `${kind.kind}: reads as its node's name`).toHaveText(kind.reads);
      if (kind.issue !== undefined) {
        await expectIssueReference(link, kind.issue);
      }
      await expect(link, `${kind.kind}: opens its node`).toHaveAttribute("href", path);
    }

    await card.locator(`a[data-dispatch-ref="${SESSION_REFERENCE}"]`).click();
    await expect(page).toHaveURL(`/agents/${SESSION_ID}/live`);
    await expect(page.getByRole("heading", { name: SESSION_TITLE }).first()).toBeVisible();

    await page.goto(`/issues/${world.host.key}/conversation`);
    const file = await expandedComment(page, stored.id);
    await file.locator(`a[data-dispatch-ref="${agentDocument}"]`).click();
    await expect(page).toHaveURL(`/agents/${SESSION_ID}/artifacts/${AGENT_SLUG}`);
    await expect(page).toHaveTitle(`${AGENT_FILE} · Dispatch`);

    await page.goto(`/issues/${world.host.key}/conversation`);
    const again = await expandedComment(page, stored.id);
    await again.locator(`a[data-dispatch-ref="${ROLE_REFERENCE}"]`).click();
    await expect(page).toHaveURL(`/agents?role=${ROLE_TOKEN}`);
    await openAgentFilter(page, "role");
    await expect(agentFilter(page, "role")).toHaveText(`Role${ROLE_TOKEN}`);
    await expect(page.getByRole("option", { exact: true, name: ROLE_TOKEN })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    await page.goto(`/issues/${world.host.key}/conversation`);
    const third = await expandedComment(page, stored.id);
    await third.locator(`a[data-dispatch-ref="${COMPONENT_REFERENCE}"]`).click();
    await expect(page).toHaveURL(`/projects/CORE/architecture?component=${COMPONENT_ID}`);
    await expect(page.getByRole("heading", { name: COMPONENT_TITLE }).first()).toBeVisible();

    await page.goto(`/issues/${world.host.key}/activity`);
    await page
      .getByRole("button", { name: `Copy issue key ${world.host.key}` })
      .click({ modifiers: ["ControlOrMeta"] });
    await expect.poll(copied).toEqual([`dispatch://${world.host.key}`]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, then the live conversation's picker opened nine times,
test("the live conversation offers an issue's message, and opens each holder's parts by its control and by ArrowRight", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const world = await seedReferenceWorld();
  const target = world.target.key;
  const holders = [
    {
      blocks: "Document blocks",
      kind: "a document",
      part: /^The cache notes\./,
      query: "[[notes",
      row: /^notes\.md/,
      shape: new RegExp(`^dispatch://${target}/artifact/notes-md#b-[\\w-]+ $`),
    },
    {
      blocks: "Ask parts",
      kind: "an ask",
      part: /^Should the cache be warmed first\?/,
      query: "[[warmed",
      row: /^Should the cache be warmed first/,
      shape: new RegExp(`^dispatch://${target}/ask/[\\w-]+#b-[\\w-]+ $`),
    },
    {
      blocks: "Comment blocks",
      kind: "a comment",
      part: /^The warm cache halves start-up time\./,
      query: "[[halves",
      row: /^The warm cache halves start-up time/,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+#b-[\\w-]+ $`),
    },
    {
      blocks: "Comment blocks",
      kind: "a post written as a message",
      part: /^The rollout finished at noon\./,
      query: "[[noon",
      row: /^The rollout finished at noon/,
      shape: new RegExp(`^dispatch://${target}/comment/[\\w-]+#b-[\\w-]+ $`),
    },
  ] as const;

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/agents/${SESSION_ID}/live`);
    const field = page.getByTestId("agent-composer").locator("textarea");
    await expect(field).toBeVisible();
    const list = refPicker(page);
    const open = async (query: string) => {
      await field.fill("");
      await field.pressSequentially(query);
      await expect(list, `${query}: the picker did not open`).toBeVisible();
    };

    await open("[[noon");
    await rowsOfKind(list, "Comments")
      .and(list.getByRole("option", { name: /^The rollout finished at noon/ }))
      .first()
      .click();
    await expect(field).toHaveValue(new RegExp(`^dispatch://${target}/comment/[\\w-]+ $`));

    for (const holder of holders) {
      for (const way of ["its control", "ArrowRight"] as const) {
        const what = `the parts of ${holder.kind}, opened by ${way}`;
        await open(holder.query);
        const holderRow = list.getByRole("option", { name: holder.row }).first();
        await expect(holderRow, `${what}: the holder is offered`).toBeVisible();
        const part = rowsOfKind(list, holder.blocks)
          .and(list.getByRole("option", { name: holder.part }))
          .first();
        if (way === "its control") {
          await holderRow.getByRole("button", { name: "Blocks" }).click();
          await part.click();
        } else {
          await arrowTo(field, holderRow, `${what}: the holder`);
          await field.press("ArrowRight");
          await expect(part, `${what}: the parts are listed`).toBeVisible();
          await arrowTo(field, part, `${what}: the part`);
          await field.press("Enter");
        }
        await expect(field, `${what}: what the pick wrote`).toHaveValue(holder.shape);
      }
    }
  } finally {
    await alice.close();
  }
});

const CROSS_REPO = "legion/reference-arch-cross";

// SLOW(>=2s): the one reference world, a document, an architecture and a person of another
test("`[[` lists a block from its holder's ArrowRight and from a whole search that names it, another project's issue and document, people off the issue after its own, and no other project's component", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const world = await seedReferenceWorld();
  const ledger = (
    await createProjectDocument("XCORE", {
      content: "# Ledger\n\nThe ledger of crossings.\n",
      name: "ledger.md",
    })
  ).artifact;
  await seedFakeGithub({
    [COMPONENT_REPO]: { contents: "read", files: COMPONENT_MODEL, installation_id: 101 },
    [CROSS_REPO]: {
      contents: "read",
      files: { "gateway.md": "---\ntitle: Web Gateway\n---\nThe gateway.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("XCORE", { branch: "main", repo: CROSS_REPO });
  expect((await syncArchitectureSource("XCORE", CROSS_REPO)).last_error).toBeNull();
  const outsider = "dan@example.test";
  await createComment(world.other.key, { body: "Crossing logged." }, { login: outsider });
  const failover = (
    await createProjectDocument("CORE", {
      content: "# Failover\n\nThe failover runbook step.\n",
      name: "failover.md",
    })
  ).artifact;
  const paragraph = await blockId(failover.id, "The failover runbook step.");
  const documentAddress = `dispatch://CORE/artifact/${failover.slug}`;
  await searchable("failover", "document", failover.id);
  await searchable("ledger", "document", ledger.id);
  const named = Promise.withResolvers<void>();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.route(searchPath, async (route) => {
      if (!isMeaning(route.request().url(), "failover")) {
        await route.continue().catch(() => undefined);
        return;
      }
      await named.promise;
      const hit = {
        ...documentHit(failover),
        block_id: paragraph,
        href: `/projects/CORE/documents/${failover.slug}#b-${paragraph}`,
        snippet: "The failover runbook step.",
      };
      await route.fulfill({ json: searchResponse([hit]) }).catch(() => undefined);
    });
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    const list = refPicker(page);
    const paragraphRow = list.getByRole("option", { name: /^The failover runbook step\./ });

    await openFresh(field, "[[failover");
    await expect.poll(() => pickerRows(list)).toEqual(["Documents: failover.md"]);
    await expect(highlightedRow(list)).toContainText("failover.md");
    await field.press("ArrowRight");
    await expect(rowsOfKind(list, "Document blocks").and(paragraphRow)).toBeVisible();
    await expect(paragraphRow).toContainText("failover.md");
    await arrowTo(field, paragraphRow, "the paragraph ArrowRight listed");
    await field.press("Enter");
    await expect(field).toHaveValue(`${documentAddress}#b-${paragraph}`);

    named.resolve();
    const wholeAnswer = page.waitForResponse((response) => isMeaning(response.url(), "failover"));
    await openFresh(field, "[[failover");
    await wholeAnswer;
    await expect
      .poll(() => pickerRows(list))
      .toEqual(["Documents: failover.md", "Document blocks: The failover runbook step."]);
    await expect(paragraphRow).toContainText(`CORE/${failover.slug}`);
    await expect(paragraphRow).toContainText("failover.md");
    await paragraphRow.click();
    await expect(field).toHaveValue(`${documentAddress}#b-${paragraph}`);
    await openFresh(field, "[[failover");
    await expect
      .poll(() => pickerRows(list))
      .toEqual(["Documents: failover.md", "Document blocks: The failover runbook step."]);
    await list.getByRole("option", { name: /^failover\.md/ }).click();
    await expect(field).toHaveValue(documentAddress);

    await openFresh(field, "[[ledger");
    await list.getByRole("option", { name: /^ledger\.md/ }).click();
    await expect(field).toHaveValue(`dispatch://XCORE/artifact/${ledger.slug}`);
    await openFresh(field, "[[Cross-project");
    await list.getByRole("option", { name: /^Cross-project target/ }).click();
    await expect(field).toHaveValue(`dispatch://${world.other.key}`);

    await openFresh(field, "[[dan");
    await expect
      .poll(async () => (await pickerRows(list)).filter((row) => row.startsWith("People: ")))
      .toEqual([`People: ${PERSON_LOGIN}`, `People: ${outsider}`]);

    await openFresh(field, "[[Web");
    await expect.poll(() => pickerRows(list)).toContain(`Components: ${COMPONENT_TITLE}`);
    expect(await pickerRows(list)).not.toContain("Components: Web Gateway");
    await page.goto(`/issues/${world.other.key}/conversation`);
    await openFresh(field, "[[Web");
    await expect.poll(() => pickerRows(list)).toContain("Components: Web Gateway");
    expect(await pickerRows(list)).not.toContain(`Components: ${COMPONENT_TITLE}`);
  } finally {
    named.resolve();
    await alice.close();
  }
});

async function expandedComment(page: Page, id: string): Promise<Locator> {
  const card = page.locator(`[data-turn="comment:${id}"]`);
  const collapse = card.getByRole("button", { name: "Collapse thread" });
  const expand = card.getByRole("button", { name: "Expand thread" });
  const state = await settledState("the comment's card", [
    ["open", collapse],
    ["shut", expand],
  ]);
  if (state === "shut") await expand.click();
  await expect(collapse).toBeVisible();
  return card;
}

function rowsOfKind(list: Locator, name: string): Locator {
  const kind = Object.entries(rowKinds).find(([, label]) => label === name)?.[0];
  if (kind === undefined) throw new Error(`Unknown picker kind: ${name}`);
  return list.locator(`[data-ref-kind="${kind}"]`);
}

async function arrowTo(field: Locator, row: Locator, what: string): Promise<void> {
  const highlighted = highlightedRow(refPicker(field.page())).and(row);
  await expect
    .poll(
      async () => {
        if ((await highlighted.count()) > 0) return true;
        await field.press("ArrowDown");
        return false;
      },
      { intervals: [150], message: `${what}: the arrows never reached it`, timeout: 15_000 }
    )
    .toBe(true);
}
