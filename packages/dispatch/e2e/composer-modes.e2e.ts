/** @stack real each composer's post of a typed /btw, /aside or plain body, read back from the
 *  server's stored post and its attempts */
import {
  COMPOSER_MODES,
  type Composer,
  type ComposerModeRow,
} from "../web/src/__tests__/composer-modes";
import type { BroadcastCreated } from "../web/src/api/types";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { agentRow, type FakeSession, openAgents, setLiveSessions } from "./agents";
import {
  createComment,
  createDirectPost,
  createIssue,
  createProject,
  createProjectDocument,
  getComment,
  replyToDirectPost,
} from "./api";
import { barAction, composer, documentEditor, selectEditorText } from "./editor";
import { listTrigger } from "./filters";
import { inboxPane, selectRow } from "./inbox-pane";
import { agentRowId } from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { openedRecord, recordBox, threadsPath } from "./issue-page-threads";
import { messageRouteRequests } from "./message-routes";
import { pickReference } from "./ref-picker";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * c-composer: every composer that writes a post, driven with each body of its rows of the
 * composers' slash table (`COMPOSER_MODES`), one row per composer and mention set. Each body is
 * typed and sent as a reader sends it, and the post Dispatch stored is read back through the
 * API: its body, its mentions, the post it answers and each attempt's mode. A leading `/btw` or
 * `/aside` picks the mode of a post that mentions someone and leaves its body; a plain body
 * steers; a post that mentions nobody is stored as typed and makes no attempt. Every row also
 * fails on a mode control drawn while the composer is open, and on any request the page sends to
 * a message route.
 */

/** The two sessions the table's mentions name (`session:ses_first`, `session:ses_second`), live
 *  and taking every mode, so no composer leaves one out of a send. */
const SESSIONS: readonly FakeSession[] = [
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/kestrel",
    machine_id: "modes-host",
    roles: [],
    session_id: "ses_first",
    title: "Kestrel",
  },
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/osprey",
    machine_id: "modes-host",
    roles: [],
    session_id: "ses_second",
    title: "Osprey",
  },
];

/** The words of the project document the document's margin comments on. */
const DOCUMENT_QUOTE = "The release train leaves at noon.";

/** The seeded session a mention of the table names. */
function sessionOf(target: string | undefined): FakeSession {
  const session = SESSIONS.find((one) => `session:${one.session_id}` === target);
  if (session === undefined) throw new Error(`no session is seeded for the mention ${target}`);
  return session;
}

/** What one composer's row writes on: the issue, the project document and the post a reply
 *  composer answers. */
interface World {
  readonly issue: { readonly key: string; readonly title: string };
  readonly document: { readonly id: string; readonly slug: string } | null;
  readonly root: string | null;
}

/** How one composer is reached and sent from. */
interface Driver {
  /** Adds what the composer answers or writes on to the world, before the page opens: `row` is
   *  the first of its rows, whose mentions name the session it is with. */
  readonly seed?: (world: World, row: ComposerModeRow) => Promise<World>;
  /** Whether a send stores a copy for each recipient, as a broadcast does, rather than one post. */
  readonly copies?: true;
  /** Whether the composer names a party by a link in the body, so the stored body ends with it. */
  readonly linksMention?: true;
  /** Whether its post answers the world's root. */
  readonly answers?: true;
  /** Whether it is on the new issue page, which a reader gets once their `issue.page` is
   *  `outline` (`withIssuePage`). */
  readonly outline?: true;
  /** Writes `row.body` in the composer and sends it, answering the ids of the posts it stored. */
  readonly send: (page: Page, world: World, row: ComposerModeRow) => Promise<readonly string[]>;
}

/** What a post Dispatch stored says about the send that made it. */
interface StoredPost {
  readonly body: string;
  readonly mentions: readonly string[];
  readonly replyTo: string | null;
  readonly attempts: readonly { readonly delivery: string; readonly target: string }[];
}

/** The post `id` as Dispatch holds it now. */
async function storedPost(id: string): Promise<StoredPost> {
  const { comment } = await getComment(id);
  return {
    attempts: (comment.deliveries ?? [])
      .map(({ delivery, target }) => ({ delivery, target }))
      .sort((one, other) => one.target.localeCompare(other.target)),
    body: comment.body,
    mentions: (comment.mentions ?? []).map(({ target }) => target).sort(),
    replyTo: comment.reply_to ?? null,
  };
}

/** The posts `row`'s send through `driver` stores: one post, or a copy for each recipient. */
function expectedPosts(driver: Driver, world: World, row: ComposerModeRow): StoredPost[] {
  const attempts = (targets: readonly string[]) =>
    row.mode === "none" ? [] : targets.map((target) => ({ delivery: row.mode, target }));
  const mentions = [...row.mentions].sort();
  const replyTo = driver.answers === true ? world.root : null;
  if (driver.copies === true) {
    return mentions.map((target) => ({
      attempts: attempts([target]),
      body: row.storedBody,
      mentions: [target],
      replyTo,
    }));
  }
  const links = driver.linksMention === true ? row.mentions.map((one) => sessionOf(one)) : [];
  return [
    {
      attempts: attempts(mentions),
      body: [
        row.storedBody,
        ...links.map((session) => `[@${session.title}](dispatch://agent/${session.session_id})`),
      ].join(" "),
      mentions,
      replyTo,
    },
  ];
}

/** Writes `row.body` into `field`, with a pick of each party it mentions where the composer
 *  names a party in its words: the conversation composer's `@` door. */
async function write(field: Locator, row: ComposerModeRow, linksMention: boolean): Promise<void> {
  if (!linksMention || row.mentions.length === 0) {
    await field.fill(row.body);
    return;
  }
  const session = sessionOf(row.mentions[0]);
  await pickReference(field, `${row.body} @${session.title}`, new RegExp(`^${session.title}`));
}

/** Presses `press`, the composer's Send, once no mode control is drawn, and answers the ids of
 *  the posts Dispatch's answer to the `POST` to `path` names. */
async function posted(
  page: Page,
  path: string,
  press: () => Promise<void>
): Promise<readonly string[]> {
  await expect(
    listTrigger(page, "Delivery mode"),
    "a mode control beside the composer"
  ).toHaveCount(0);
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname === path &&
      response.ok()
  );
  await press();
  const response = await answered;
  if (path === "/api/v1/broadcasts") {
    const created: BroadcastCreated = await response.json();
    return (created.recipients ?? []).map((copy) => copy.message.id);
  }
  const answer: unknown = await response.json();
  if (
    typeof answer !== "object" ||
    answer === null ||
    !("id" in answer) ||
    typeof answer.id !== "string"
  ) {
    throw new Error(`POST ${path} answered no post: ${JSON.stringify(answer)}`);
  }
  return [answer.id];
}

/** The world's value `value`, which `what` names, where the composer's seed must have set it. */
function seeded<T>(value: T | null, what: string): T {
  if (value === null) throw new Error(`the composer's seed set no ${what}`);
  return value;
}

/** A person's direct post to the session `row` mentions, and the session's answer to it. */
async function directConversation(world: World, row: ComposerModeRow): Promise<World> {
  const session = sessionOf(row.mentions[0]);
  const root = await createDirectPost(session.session_id, {
    body: "Is the release branch cut?",
    delivery: "steer",
  });
  await replyToDirectPost(
    root.id,
    { attempt: 1, body: "Cut at noon." },
    { id: session.session_id, kind: "session" }
  );
  return { ...world, root: root.id };
}

/** Opens `session`'s row on the Agents page, and answers its card and its message box. */
async function openAgentRow(
  page: Page,
  session: FakeSession
): Promise<{ readonly card: Locator; readonly field: Locator }> {
  await openAgents(page);
  const card = agentRow(page, session.session_id);
  await card.getByRole("button", { exact: true, name: session.title }).click();
  const field = card.getByRole("textbox", { name: "Comment" });
  await expect(field).toBeVisible();
  return { card, field };
}

/** The Inbox's compose dialog, with each session `targets` names picked, and the issue too
 *  where one is given. */
async function openCompose(
  page: Page,
  targets: readonly string[],
  issue?: World["issue"]
): Promise<Locator> {
  await page.goto("/");
  await page.getByRole("button", { exact: true, name: "New message" }).click();
  const dialog = page.getByRole("dialog", { name: "New message" });
  await listTrigger(dialog, "Recipients").click();
  const list = page.getByRole("listbox", { name: "Recipients options" });
  for (const target of targets) {
    const option = list.getByRole("option", { exact: true, name: sessionOf(target).title });
    // Dispatch's copy of the listener's list is up to 5 s old.
    await expect(option).toBeVisible({ timeout: 30_000 });
    await option.click();
  }
  await page.keyboard.press("Escape");
  await expect(list).toHaveCount(0);
  if (issue !== undefined) {
    await dialog.getByRole("button", { name: /^Choose issue/ }).click();
    await page
      .getByRole("listbox", { name: "Issue options" })
      .getByRole("option", { exact: true, name: `${issue.key} · ${issue.title}` })
      .click();
  }
  return dialog;
}

const DRIVERS: Record<Composer, Driver> = {
  "Agents page": {
    send: async (page, _world, row) => {
      const session = sessionOf(row.mentions[0]);
      const { field } = await openAgentRow(page, session);
      await field.fill(row.body);
      return posted(page, `/api/v1/agents/${session.session_id}/comments`, () =>
        field.press("Control+Enter")
      );
    },
  },
  "Agents page reply": {
    answers: true,
    seed: directConversation,
    send: async (page, _world, row) => {
      const session = sessionOf(row.mentions[0]);
      const { card, field } = await openAgentRow(page, session);
      await card.getByRole("button", { name: "Reply" }).first().click();
      await expect(card.getByRole("button", { name: "Cancel reply" })).toBeVisible();
      await field.fill(row.body);
      return posted(page, `/api/v1/agents/${session.session_id}/comments`, () =>
        field.press("Control+Enter")
      );
    },
  },
  broadcast: {
    copies: true,
    send: async (page, _world, row) => {
      await openAgents(page);
      for (const target of row.mentions) {
        await page
          .getByRole("checkbox", { name: `Select ${sessionOf(target).title} for broadcast` })
          .check();
      }
      const region = page.getByRole("region", { name: "Broadcast" });
      await region.getByRole("textbox", { name: "Broadcast message" }).fill(row.body);
      return posted(page, "/api/v1/broadcasts", () =>
        region.getByRole("button", { name: `Send to ${row.mentions.length}` }).click()
      );
    },
  },
  "conversation on a document": {
    linksMention: true,
    seed: async (world) => {
      const { artifact } = await createProjectDocument("CORE", {
        content: `# Modes\n\n${DOCUMENT_QUOTE}\n`,
        name: "modes.md",
      });
      return { ...world, document: { id: artifact.id, slug: artifact.slug } };
    },
    send: async (page, world, row) => {
      const document = seeded(world.document, "document");
      await page.goto(`/projects/CORE/documents/${document.slug}`);
      await expect(documentEditor(page)).toContainText(DOCUMENT_QUOTE);
      await selectEditorText(page, DOCUMENT_QUOTE);
      await barAction(page, "Comment");
      const form = composer(page);
      await write(form.getByRole("textbox", { exact: true, name: "Comment" }), row, true);
      return posted(page, `/api/v1/artifacts/${document.id}/comments`, () =>
        form.getByRole("button", { exact: true, name: "Send" }).click()
      );
    },
  },
  "conversation on an issue": {
    linksMention: true,
    send: async (page, world, row) => {
      await page.goto(`/issues/${world.issue.key}/conversation`);
      const form = composer(page);
      await write(form.getByLabel("Comment"), row, true);
      return posted(page, `/api/v1/issues/${world.issue.key}/comments`, () =>
        form.getByRole("button", { exact: true, name: "Send" }).click()
      );
    },
  },
  "Inbox agent thread reply": {
    answers: true,
    seed: directConversation,
    send: async (page, world, row) => {
      const session = sessionOf(row.mentions[0]);
      await page.goto("/");
      await selectRow(page, agentRowId(seeded(world.root, "direct post")));
      const pane = inboxPane(page);
      await pane.getByRole("textbox", { name: "Comment" }).fill(row.body);
      return posted(page, `/api/v1/agents/${session.session_id}/comments`, () =>
        pane.getByRole("button", { exact: true, name: "Send" }).click()
      );
    },
  },
  "Inbox compose, one recipient": {
    send: async (page, _world, row) => {
      const session = sessionOf(row.mentions[0]);
      const dialog = await openCompose(page, row.mentions);
      await dialog.getByRole("textbox", { name: "Comment" }).fill(row.body);
      return posted(page, `/api/v1/agents/${session.session_id}/comments`, () =>
        dialog.getByRole("button", { exact: true, name: "Send" }).click()
      );
    },
  },
  "Inbox compose, two recipients and an issue": {
    send: async (page, world, row) => {
      const dialog = await openCompose(page, row.mentions, world.issue);
      await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(row.body);
      return posted(page, `/api/v1/issues/${world.issue.key}/comments`, () =>
        dialog.getByRole("button", { name: `Send to ${row.mentions.length}` }).click()
      );
    },
  },
  "Inbox compose, two recipients and no issue": {
    copies: true,
    send: async (page, _world, row) => {
      const dialog = await openCompose(page, row.mentions);
      await dialog.getByRole("textbox", { name: "Broadcast message" }).fill(row.body);
      return posted(page, "/api/v1/broadcasts", () =>
        dialog.getByRole("button", { name: `Send to ${row.mentions.length}` }).click()
      );
    },
  },
  "Threads view reply in an agent thread": {
    answers: true,
    outline: true,
    // An agent thread: a root of the reader's that mentions one session.
    seed: async (world, row) => {
      const root = await createComment(world.issue.key, {
        body: "Can this ship today?",
        delivery: "steer",
        mentions: row.mentions.map((target) => ({ target })),
      });
      return { ...world, root: root.id };
    },
    send: async (page, world, row) => {
      const root = seeded(world.root, "thread root");
      await page.goto(threadsPath(world.issue.key, root));
      await expect(openedRecord(page)).toHaveAttribute("data-thread-record", root);
      const box = recordBox(page, "foot");
      await box.getByRole("textbox", { exact: true, name: CONTROL_LABELS.reply }).fill(row.body);
      return posted(page, `/api/v1/issues/${world.issue.key}/comments`, () =>
        box.getByRole("button", { exact: true, name: CONTROL_LABELS.send }).click()
      );
    },
  },
};

/** The table's rows by composer and mention set: one browser row each. */
function groups(): ComposerModeRow[][] {
  const byGroup = new Map<string, ComposerModeRow[]>();
  for (const row of COMPOSER_MODES) {
    const name = `${row.composer} ${row.mentions.join(" ")}`;
    byGroup.set(name, [...(byGroup.get(name) ?? []), row]);
  }
  return [...byGroup.values()];
}

for (const rows of groups()) {
  const [first] = rows;
  if (first === undefined) continue;
  const driver = DRIVERS[first.composer];
  const named =
    first.mentions.length === 0 ? `${first.composer}, mentioning nobody` : first.composer;
  // SLOW(>=2s): three posts, each typed into the composer, sent and read back from the server.
  test(`${named}: ${rows.map((row) => JSON.stringify(row.body)).join(", ")} are stored as the slash table says`, async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await setLiveSessions([...SESSIONS]);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Composer modes" });
    const bare: World = {
      document: null,
      issue: { key: issue.key, title: issue.title },
      root: null,
    };
    const world = (await driver.seed?.(bare, first)) ?? bare;
    const alice = await asUser(browser, "alice");
    try {
      if (driver.outline === true) await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      // Wide enough for the Inbox's reading pane beside its list.
      await page.setViewportSize({ height: 900, width: 1440 });
      const messageRoutes = messageRouteRequests(page);
      for (const row of rows) {
        const ids = await driver.send(page, world, row);
        await expect
          .poll(
            async () => {
              const posts = await Promise.all(ids.map(storedPost));
              return posts.sort((one, other) =>
                (one.mentions[0] ?? "").localeCompare(other.mentions[0] ?? "")
              );
            },
            { message: `${named} sending ${JSON.stringify(row.body)}: the posts Dispatch stored` }
          )
          .toEqual(expectedPosts(driver, world, row));
      }
      expect(messageRoutes, "the requests the page sent to a message route").toEqual([]);
    } finally {
      await alice.close();
    }
  });
}
