/** @stack real a write that the page kept is put back to the address where an earlier page sent it,
 *  the server holds that first try or not, that address still answers or has ended, and the one
 *  effect is read back from the server */
import { randomUUID } from "node:crypto";
import type { WriteMethod } from "../web/src/api/client";
import type { KeptWrite } from "../web/src/features/writes/write-storage";
import { agentRow, boxSession, setLiveSessions } from "./agents";
import {
  createAgentMessage,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  getComment,
  getCommentHistory,
  listAgentComments,
  listArtifactComments,
  listComments,
  resolveComment,
} from "./api";
import { barAction, composer, documentEditor, selectEditorText } from "./editor";
import { changeItems } from "./hand-written-rows";
import { keptAgentSend, plantKept } from "./kept-sends";
import { keptWrites } from "./keyed-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const WORDS = "Is the rollout green?";
const OLD_WORDS = "Who reads the log last?";
const MAY_BE_THERE = /it may have been (?:delivered|posted|saved|sent)\b/i;
const AGENT = boxSession("kept-kestrel", "Kestrel", { capabilities: ["aside", "btw", "steer"] });
const AGENT_TARGET = `session:${AGENT.session_id}`;

interface Sent {
  readonly method: WriteMethod;
  readonly path: string;
}

interface Earlier extends Partial<Sent> {
  readonly body?: unknown;
}

type LineMark = "revision" | "typed" | "typedAt";

interface Pressed {
  readonly at: string;
  readonly earlier: Earlier;
  readonly held: () => Promise<unknown>;
  readonly lacks?: readonly LineMark[];
  readonly now: Sent;
  readonly once: unknown;
  readonly press: (page: Page) => Promise<void>;
  readonly goesAnew?: boolean;
  readonly says?: (page: Page) => Promise<void>;
  readonly settledByItsRead?: true;
}

async function issueWith(title: string, spec?: string): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", spec, title })).key;
}

const bodiesOf = (posts: readonly { readonly body: string }[]) =>
  posts.map(({ body }) => body).filter((body) => body === WORDS);

async function send(form: Locator): Promise<void> {
  await form.getByRole("button", { exact: true, name: "Send" }).click();
}

async function composerSays(page: Page): Promise<void> {
  const form = composer(page);
  await expect(form.getByText(MAY_BE_THERE)).toBeVisible();
  await expect(form.getByRole("textbox", { exact: true, name: "Comment" })).toHaveValue(WORDS);
}

async function issueComment(): Promise<Pressed> {
  const key = await issueWith("A kept comment");
  return {
    at: `/issues/${key}/conversation`,
    earlier: { path: `/api/v1/issues/${key}/comments` },
    held: async () => bodiesOf(await listComments(key)),
    now: { method: "POST", path: `/api/v2/issues/${key}/comments` },
    once: [WORDS],
    press: async (page) => {
      await composer(page).getByLabel("Comment").fill(WORDS);
      await send(composer(page));
    },
    says: composerSays,
  };
}

async function documentComment(): Promise<Pressed> {
  const quote = "The release train leaves at noon.";
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content: `# Kept\n\n${quote}\n`,
    name: "kept.md",
  });
  return {
    at: `/projects/CORE/documents/${artifact.slug}`,
    earlier: { path: `/api/v1/artifacts/${artifact.id}/comments` },
    held: async () => bodiesOf(await listArtifactComments(artifact.id)),
    now: { method: "POST", path: `/api/v2/artifacts/${artifact.id}/comments` },
    once: [WORDS],
    press: async (page) => {
      await expect(documentEditor(page)).toContainText(quote);
      await selectEditorText(page, quote);
      await barAction(page, "Comment");
      await composer(page).getByRole("textbox", { exact: true, name: "Comment" }).fill(WORDS);
      await send(composer(page));
    },
    says: composerSays,
  };
}

const ACTS = {
  "Accept suggestion": { act: "accept", state: "accepted" },
  "Reject suggestion": { act: "reject", state: "rejected" },
  Reopen: { act: "reopen", state: "open" },
  Resolve: { act: "resolve", state: "resolved" },
} as const;

async function threadAct(name: keyof typeof ACTS): Promise<Pressed> {
  const { act, state } = ACTS[name];
  const decides = act === "accept" || act === "reject";
  const key = await issueWith("A kept act", "The mirror replays a quick window.");
  const { id } = await createComment(key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "On the window.",
    ...(decides ? { suggestion: { replace_with: "short" } } : {}),
  });
  if (act === "reopen") await resolveComment(id);
  return {
    at: `/issues/${key}/threads/${id}?threads=1&section=all`,
    earlier: {
      body: act === "reopen" ? undefined : {},
      method: "POST",
      path: `/api/v1/comments/${id}/${act}`,
    },
    held: async () => {
      const { resolved, suggestion } = (await getComment(id)).comment;
      return decides ? suggestion?.accepted : resolved;
    },
    now: { method: "PUT", path: `/api/v2/comments/${id}/state` },
    once: state === "accepted" || state === "resolved",
    press: (page) =>
      page
        .locator("#issue-threads-panel [data-testid='inbox-pane']")
        .getByRole("button", { exact: true, name })
        .click(),
  };
}

async function secondTry(post: "comment" | "message"): Promise<Pressed> {
  await setLiveSessions([AGENT]);
  const key = await issueWith("A kept second try");
  const { id } =
    post === "comment"
      ? await createComment(key, { body: WORDS, mentions: [{ target: AGENT_TARGET }] })
      : await createMessage(key, { body: WORDS, delivery: "steer", target: AGENT_TARGET });
  const deliveries = async () => (await getComment(id)).comment.deliveries ?? [];
  await expect
    .poll(async () => (await deliveries()).map(({ state }) => state), {
      message: "the first try has not ended",
    })
    .toEqual(["sent"]);
  await sql(
    `UPDATE comment_deliveries SET state = 'failed', error = 'the session is stopped' WHERE comment_id = ${sqlLiteral(id)}`
  );
  return {
    at: `/issues/${key}/conversation`,
    earlier: {
      ...(post === "message" ? { body: { delivery: "steer" } } : {}),
      path: `/api/v1/${post}s/${id}/deliveries`,
    },
    held: async () => (await deliveries()).map(({ attempt }) => attempt),
    now: { method: "POST", path: `/api/v2/comments/${id}/deliveries` },
    once: [1, 2],
    press: (page) => page.getByRole("button", { exact: true, name: "Retry" }).first().click(),
    says: async (page) => {
      await expect(page.getByRole("region", { name: "Pending changes" })).toContainText(
        MAY_BE_THERE
      );
    },
  };
}

async function wordsAndEdits(id: string): Promise<unknown> {
  const { entries } = await getCommentHistory(id);
  return [(await getComment(id)).comment.body, entries?.length ?? 0];
}

async function editWords(page: Page, id: string): Promise<Locator> {
  await page.locator(`[data-tree-row="comment/${id}"] [data-tree-words]`).click();
  await page.keyboard.press("e");
  return page.locator(`[data-tree-editor="comment/${id}"]`);
}

async function outlineLine(what: "edit" | "new", lacks: readonly LineMark[]): Promise<Pressed> {
  const key = await issueWith("A kept line");
  const { id } = await createComment(key, {
    body: OLD_WORDS,
    under: `dispatch://${key}`,
  });
  const edit = what === "edit";
  return {
    at: `/issues/${key}/conversation?conversation=tree`,
    earlier: {
      ...(edit && lacks.includes("revision") ? { body: { body: WORDS } } : {}),
      path: edit ? `/api/v1/comments/${id}` : `/api/v1/issues/${key}/comments`,
    },
    lacks,
    held: edit ? () => wordsAndEdits(id) : async () => bodiesOf(await listComments(key)),
    now: edit
      ? { method: "PATCH", path: `/api/v2/comments/${id}` }
      : { method: "POST", path: `/api/v2/issues/${key}/comments` },
    once: edit ? [WORDS, 1] : [WORDS],
    press: async (page) => {
      if (edit) await (await editWords(page, id)).fill(WORDS);
      else {
        await page.locator(`[data-tree-row="comment/${id}"]`).focus();
        await page.keyboard.press("Enter");
        await page.locator("[data-tree-line] textarea").fill(WORDS);
      }
      await page.keyboard.press("Escape");
    },
    goesAnew: edit && lacks.includes("revision"),
    ...(edit
      ? { settledByItsRead: true }
      : {
          says: async (page) => {
            const line = page.locator("[data-tree-line]").filter({ hasText: /Not confirmed/ });
            await expect(line).toContainText("this may be saved as another row already");
            await expect(line).toContainText(WORDS);
          },
        }),
  };
}

const NEW_LINE_FORMS: Readonly<Record<string, readonly LineMark[]>> = {
  "": [],
  ", with no name of its tab,": ["typed"],
  ", with no time of the typing,": ["typed", "typedAt"],
};

const EDIT_FORMS: Readonly<Record<string, readonly LineMark[]>> = {
  "": [],
  ", with no name of its tab,": ["typed"],
  ", with no revision,": ["revision", "typed"],
  ", with no revision and no time of the typing,": ["revision", "typed", "typedAt"],
};

const LINES: Readonly<Record<string, () => Promise<Pressed>>> = Object.fromEntries([
  ...Object.entries(NEW_LINE_FORMS).map(([form, lacks]) => [
    `a new line of the outline${form}`,
    () => outlineLine("new", lacks),
  ]),
  ...Object.entries(EDIT_FORMS).map(([form, lacks]) => [
    `new words in the outline${form}`,
    () => outlineLine("edit", lacks),
  ]),
]);

const PRESSED: Readonly<Record<string, () => Promise<Pressed>>> = {
  "a comment on a document": documentComment,
  "a comment on an issue": issueComment,
  "a second try of a comment's delivery": () => secondTry("comment"),
  "a second try of a message's delivery": () => secondTry("message"),
  "an accepted suggestion": () => threadAct("Accept suggestion"),
  "a rejected suggestion": () => threadAct("Reject suggestion"),
  "a reopened thread": () => threadAct("Reopen"),
  "a resolved thread": () => threadAct("Resolve"),
  ...LINES,
};

async function putBack(
  page: Page,
  key: string,
  now: Sent,
  earlier: Sent & Earlier,
  lacks: readonly string[]
): Promise<void> {
  await page.addInitScript(
    ({ earlier, key, lacks, now }) => {
      type Kept = {
        carried?: unknown;
        key?: string;
        request?: { method: string; path: string } | null;
      };
      interface Line {
        create?: Kept;
        edit?: Kept;
      }
      const back = <K extends Kept | undefined>(kept: K): K =>
        kept?.request?.method === now.method && kept.request.path === now.path
          ? { ...kept, carried: earlier.method, key, request: { ...kept.request, ...earlier } }
          : kept;
      for (const storage of [window.sessionStorage, window.localStorage]) {
        for (const [name, value] of Object.entries(storage)) {
          if (name.startsWith("dispatch.write:")) {
            storage.setItem(name, JSON.stringify(back(JSON.parse(value))));
          } else if (/^dispatch\.tree-lines\.v\d+:.*-\d+$/u.test(name)) {
            const kept: Line[] = JSON.parse(value, (mark, held) =>
              lacks.includes(mark) ? undefined : held
            );
            const lines = kept.map((line) => ({
              ...line,
              create: back(line.create),
              edit: back(line.edit),
            }));
            storage.setItem(name, JSON.stringify(lines));
          }
        }
      }
    },
    { earlier, key, lacks, now }
  );
}

interface Answered extends Sent {
  readonly key: string | undefined;
  readonly status: number;
}

function writeTo(request: Request, paths: readonly string[]): Sent | undefined {
  const { pathname: path } = new URL(request.url());
  const method = request.method();
  return method === "GET" || !paths.includes(path)
    ? undefined
    : { method: method as WriteMethod, path };
}

function answersAt(page: Page, paths: readonly string[]): Answered[] {
  const answers: Answered[] = [];
  page.on("response", (response) => {
    const request = response.request();
    const write = writeTo(request, paths);
    if (write === undefined) return;
    answers.push({
      ...write,
      key: request.headers()["idempotency-key"],
      status: response.status(),
    });
  });
  return answers;
}

function writesTo(page: Page, paths: readonly string[]): Sent[] {
  const sent: Sent[] = [];
  page.on("request", (request) => {
    const write = writeTo(request, paths);
    if (write !== undefined) sent.push(write);
  });
  return sent;
}

const ADDRESSES = { alive: "still answers", ended: "has ended" } as const;

type Address = keyof typeof ADDRESSES;

const CASES = (["alive", "ended"] as const).flatMap((address) => [
  { address, arrived: false },
  { address, arrived: true },
]);

const standing = (address: Address, arrived: boolean) =>
  `where its first try ${arrived ? "was stored and its answer lost" : "never arrived"}, and the address of that try ${ADDRESSES[address]}`;

async function endAddress(page: Page, path: string): Promise<void> {
  await page.route(
    (url) => url.pathname === path,
    (route) =>
      route.request().method() === "GET"
        ? route.fallback()
        : route.fulfill({
            json: {
              code: "API_V1_ENDED",
              error: `${route.request().method()} ${path} has ended`,
              hint: "GET /api/v2",
            },
            status: 410,
          })
  );
}

function unsavedLines(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    Object.keys(window.localStorage).filter((name) =>
      /^dispatch\.tree-lines\.v\d+:.*-\d+$/u.test(name)
    )
  );
}

async function keptByEarlierPage(
  page: Page,
  { at, earlier, held, lacks, now, once, press }: Pressed,
  arrived: boolean
): Promise<Sent & { readonly key: string }> {
  await page.setViewportSize({ height: 900, width: 1440 });
  page.on("dialog", (dialog) => void dialog.accept());
  const out = Promise.withResolvers<Request>();
  let pressed = false;
  await page.route(
    (url) => url.pathname === now.path,
    (route) => {
      if (pressed || route.request().method() !== now.method) return route.fallback();
      pressed = true;
      out.resolve(route.request());
    }
  );
  await page.goto(at);
  await press(page);
  const first = await out.promise;
  const key = lacks === undefined ? (first.headers()["idempotency-key"] ?? "") : randomUUID();
  const request = { body: first.postDataJSON() as unknown, ...now, ...earlier };
  expect(await held(), "the write reached the server before the reload").not.toEqual(once);
  if (arrived) {
    const stored = await page.request.fetch(request.path, {
      ...(request.body === undefined ? {} : { data: request.body }),
      headers: { "Idempotency-Key": key, Origin: dashboardOrigin },
      method: request.method,
    });
    expect(stored.ok(), `${request.path} answered ${await stored.text()}`).toBe(true);
    expect(await held(), "the first try's one effect").toEqual(once);
  }
  await putBack(page, key, now, request, lacks ?? []);
  return { key, method: request.method, path: request.path };
}

for (const [what, seed] of Object.entries(PRESSED)) {
  for (const { address, arrived } of CASES) {
    // SLOW(>=2s): a seeded issue, a press whose answer the page waits for, and a reload of it.
    test(`${what} that an earlier page kept is made once, ${standing(address, arrived)}`, async ({
      browser,
    }) => {
      const pressed = await seed();
      const { goesAnew = false, held, now, once, says, settledByItsRead } = pressed;
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        const toEarlier = await keptByEarlierPage(page, pressed, arrived);
        const { key, path } = toEarlier;
        if (address === "ended") await endAddress(page, path);
        const answers = answersAt(page, [now.path, path]);
        const sent = writesTo(page, [now.path, path]);
        await page.reload();

        const expected =
          arrived && settledByItsRead === true
            ? []
            : goesAnew
              ? [{ key: expect.not.stringContaining(key), ...now, status: 200 }]
              : address === "alive"
                ? [{ ...toEarlier, status: expect.any(Number) }]
                : [
                    { ...toEarlier, status: 410 },
                    { key, ...now, status: arrived ? 422 : expect.any(Number) },
                  ];
        await expect
          .poll(() => answers.length, { message: "the page sent too little" })
          .toBeGreaterThanOrEqual(expected.length);
        expect(await held(), "what the server holds once the page has its answer").toEqual(once);
        const inDoubt = address === "ended" && arrived && says !== undefined;
        if (inDoubt) await says(page);
        else {
          await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
          await expect.poll(() => unsavedLines(page), { message: "a line is unsaved" }).toEqual([]);
        }
        expect(answers, "the answers after the reload").toEqual(expected);
        expect(sent, "what the page sent after the reload").toHaveLength(expected.length);
        expect(await held(), "what the server holds").toEqual(once);
        if (!inDoubt) await expect(page.getByText(MAY_BE_THERE)).toHaveCount(0);
      } finally {
        await alice.close();
      }
    });
  }
}

async function aDayLater(key: string): Promise<void> {
  await changeItems(
    `UPDATE comments SET created_at = now() - interval '25 hours', edited_at = edited_at WHERE body = ${sqlLiteral(WORDS)}`
  );
  await sql(`DELETE FROM request_keys WHERE idempotency_key = ${sqlLiteral(key)}`);
}

function turnIntoQuestion(page: Page): Promise<unknown> {
  return page.addInitScript(() => {
    for (const [name, value] of Object.entries(window.localStorage)) {
      if (!/^dispatch\.tree-lines\.v\d+:.*-\d+$/u.test(name)) continue;
      const lines = (JSON.parse(value) as { create?: unknown }[]).map((line) =>
        line.create === undefined ? line : { ...line, kind: "question" }
      );
      window.localStorage.setItem(name, JSON.stringify(lines));
    }
  });
}

for (const turned of [false, true]) {
  // SLOW(>=2s): a seeded issue, a press whose answer the page waits for, and a reload of it.
  test(`a new line of the outline that an earlier page kept for a day after its answer was lost${turned ? ", and that the person made a question since," : ""} is not sent again: its key tells no age, and the row with its words does`, async ({
    browser,
  }) => {
    const pressed = await outlineLine("new", ["typed", "typedAt"]);
    const { held, now, once } = pressed;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const { key, path } = await keptByEarlierPage(page, pressed, true);
      await aDayLater(key);
      if (turned) await turnIntoQuestion(page);
      const asked = now.path.replace(/comments$/u, "asks");
      const sent = writesTo(page, [now.path, path, asked]);
      await page.reload();
      const line = page.locator("[data-tree-line]").filter({ hasText: /Not confirmed/ });
      await expect(line).toContainText(
        `${turned ? "your first words" : "this"} may be saved as another row already`
      );
      await expect(line).toContainText(WORDS);
      expect(sent, "what the page sent after the reload").toEqual([]);
      expect(await held(), "what the server holds").toEqual(once);
    } finally {
      await alice.close();
    }
  });
}

// SLOW(>=2s): a seeded issue, a press whose answer the page waits for, and a reload of it.
test("new words in the outline that an earlier page kept for a day, and whose old words somebody put back since, go out at a press of Save it alone", async ({
  browser,
}) => {
  const pressed = await outlineLine("edit", ["revision", "typed", "typedAt"]);
  const { held, now } = pressed;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { key, path } = await keptByEarlierPage(page, pressed, true);
    const putBackWords = await page.request.patch(now.path, {
      data: { body: OLD_WORDS },
      headers: { Origin: dashboardOrigin },
    });
    expect(putBackWords.ok(), await putBackWords.text()).toBe(true);
    await aDayLater(key);
    const answers = answersAt(page, [now.path, path]);
    const sent = writesTo(page, [now.path, path]);
    await page.reload();
    const row = page.locator("[data-tree-row]").filter({ hasText: WORDS });
    await expect(row).toContainText("this change may have been saved before");
    expect(sent, "what the page sent before the press").toEqual([]);
    expect(await held(), "what the server holds before the press").toEqual([OLD_WORDS, 2]);

    await row.getByRole("button", { exact: true, name: "Save it" }).click();
    await expect.poll(held).toEqual([WORDS, 3]);
    await expect.poll(() => unsavedLines(page), { message: "a line is unsaved" }).toEqual([]);
    await expect(row.getByRole("button", { exact: true, name: "Save it" })).toHaveCount(0);
    expect(answers).toEqual([{ key: expect.any(String), ...now, status: 200 }]);
    expect(answers[0]?.key, "the press went out under the key of the first try").not.toBe(key);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seeded issue, a press whose answer the page waits for, and a reload of it.
test("a new line of the outline that the person takes back while the address of its first try answers that it has ended is not sent to the next one", async ({
  browser,
}) => {
  const pressed = await outlineLine("new", []);
  const { held, now } = pressed;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { path } = await keptByEarlierPage(page, pressed, false);
    await endAddress(page, path);
    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === path,
      async (route) => {
        if (route.request().method() === "POST") {
          asked.resolve();
          await answer.promise;
        }
        await route.fallback();
      }
    );
    const answers = answersAt(page, [now.path, path]);
    await page.reload();
    await asked.promise;
    const line = page.locator("[data-tree-line]").filter({ hasText: WORDS });
    await line.click();
    await page.keyboard.press("Enter");
    await page.locator("[data-tree-line] textarea").fill("");
    await page.keyboard.press("Escape");
    await expect(page.locator("[data-tree-line]")).toHaveCount(0);
    const sent: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST") sent.push(new URL(request.url()).pathname);
    });
    answer.resolve();
    await expect.poll(() => answers.map(({ status }) => status)).toEqual([410]);
    await page.evaluate(() => fetch("/healthz").then(() => undefined));
    expect(sent, "what the page sent after the first address answered").not.toContain(now.path);
    expect(await held(), "what the server holds").toEqual([]);
  } finally {
    await alice.close();
  }
});

interface KeptMessage {
  readonly at: string;
  readonly goesOn: string;
  readonly held: () => Promise<readonly string[]>;
  readonly kept: KeptWrite;
  readonly saysSo: (page: Page) => Promise<void>;
  readonly store: () => Promise<unknown>;
}

async function directText(key: string): Promise<KeptMessage> {
  const input = { body: WORDS, delivery: "steer" } as const;
  return {
    at: "/agents",
    goesOn: `/api/v2/agents/${AGENT.session_id}/comments`,
    held: async () => bodiesOf(await listAgentComments(AGENT.session_id)),
    kept: keptAgentSend(AGENT, key, WORDS, "went out"),
    saysSo: async (page) => {
      const card = agentRow(page, AGENT.session_id);
      await card.getByRole("button", { exact: true, name: AGENT.title }).click();
      await expect(card.getByText(MAY_BE_THERE)).toBeVisible();
      await expect(card.getByRole("textbox", { name: "Comment" })).toHaveValue(WORDS);
    },
    store: () => createAgentMessage(AGENT.session_id, input, { idempotencyKey: key }),
  };
}

async function issueMessage(key: string): Promise<KeptMessage> {
  const issue = await issueWith("A kept message");
  const input = { body: WORDS, delivery: "steer", target: AGENT_TARGET } as const;
  return {
    at: `/issues/${issue}/threads?threads=1`,
    goesOn: `/api/v2/issues/${issue}/comments`,
    held: async () => bodiesOf(await listComments(issue)),
    kept: {
      carried: "POST",
      detail: { body: WORDS, issueKey: issue },
      issue,
      key,
      keyed: true,
      kind: "threads-message",
      label: "New thread",
      login: "alice",
      made: "Sent",
      presentation: "indicator",
      pressedAt: Date.now() - 1_000,
      request: { body: input, method: "POST", path: `/api/v1/issues/${issue}/messages` },
      sent: true,
      state: { status: "sending" },
      target: null,
    },
    saysSo: async (page) => {
      const pending = page.getByRole("region", { name: "Pending changes" });
      await expect(pending).toContainText(MAY_BE_THERE);
      await expect(pending).toContainText(WORDS);
    },
    store: () => createMessage(issue, input, { idempotencyKey: key }),
  };
}

const MESSAGES = {
  "a direct text": directText,
  "a message on an issue": issueMessage,
} as const;

for (const [what, seed] of Object.entries(MESSAGES)) {
  for (const { address, arrived } of CASES) {
    // SLOW(>=2s): a page loaded over the kept write, and a read of what the server holds.
    test(`${what} that an earlier page kept ${address === "alive" ? "is there once" : "is not sent again, and can be read"}, ${standing(address, arrived)}`, async ({
      browser,
    }) => {
      await setLiveSessions([AGENT]);
      const key = randomUUID();
      const { at, goesOn, held, kept, saysSo, store } = await seed(key);
      if (arrived) await store();
      const earlier = { method: "POST", path: kept.request?.path ?? "" };
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        await page.setViewportSize({ height: 900, width: 1440 });
        await plantKept(page, kept);
        if (address === "ended") await endAddress(page, earlier.path);
        const later = earlier.path.replace("/api/v1/", "/api/v2/");
        const answers = answersAt(page, [earlier.path, later, goesOn]);
        await page.goto(at);
        await expect.poll(() => answers.length, { message: "the page sent nothing" }).toBe(1);
        if (address === "ended") await saysSo(page);
        else {
          await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
          await expect(page.getByText(MAY_BE_THERE)).toHaveCount(0);
        }
        expect(await held()).toEqual(arrived || address === "alive" ? [WORDS] : []);
        expect(answers).toEqual([
          { key, ...earlier, status: address === "ended" ? 410 : expect.any(Number) },
        ]);
      } finally {
        await alice.close();
      }
    });
  }
}

for (const arrived of [false, true]) {
  // SLOW(>=2s): the tree loaded over the kept edit, whose row the person opens where it is unsaved.
  test(`new words in the outline that a page before the kept lines kept are saved once, where their first try ${arrived ? "was stored and its answer lost" : "never arrived"}`, async ({
    browser,
  }) => {
    const issue = await issueWith("A kept edit");
    const { id } = await createComment(issue, {
      body: OLD_WORDS,
      under: `dispatch://${issue}`,
    });
    const key = randomUUID();
    const request = {
      body: { body: WORDS },
      method: "PATCH",
      path: `/api/v1/comments/${id}`,
    } as const;
    const alice = await asUser(browser, "alice");
    try {
      if (arrived) {
        const stored = await alice.request.patch(request.path, {
          data: request.body,
          headers: { "Idempotency-Key": key, Origin: dashboardOrigin },
        });
        expect(stored.ok(), await stored.text()).toBe(true);
      }
      const page = await alice.newPage();
      await plantKept(page, {
        carried: "PATCH",
        detail: null,
        issue,
        key,
        keyed: true,
        kind: "write",
        label: "Save the words",
        login: "alice",
        made: "saved",
        presentation: "indicator",
        pressedAt: Date.now() - 1_000,
        request,
        sent: true,
        state: { status: "sending" },
        target: null,
      });
      const now = { method: "PATCH", path: `/api/v2/comments/${id}` };
      const answers = answersAt(page, [now.path, request.path]);
      const sent = writesTo(page, [now.path, request.path]);
      await page.goto(`/issues/${issue}/conversation?conversation=tree`);
      await expect(page.locator(`[data-tree-row="comment/${id}"]`)).toContainText(WORDS);
      if (!arrived) {
        expect(sent, "a send before the person opens the row").toEqual([]);
        await expect(await editWords(page, id)).toHaveValue(WORDS);
        await page.keyboard.press("Escape");
      }
      await expect.poll(() => wordsAndEdits(id)).toEqual([WORDS, 1]);
      await expect.poll(() => unsavedLines(page), { message: "a line is unsaved" }).toEqual([]);
      expect(await keptWrites(page), "a kept write is left").toBe(0);
      expect(answers).toEqual(arrived ? [] : [{ key: expect.any(String), ...now, status: 200 }]);
      expect(sent).toHaveLength(answers.length);
    } finally {
      await alice.close();
    }
  });
}
