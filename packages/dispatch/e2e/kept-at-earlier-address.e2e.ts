/** @stack real a write that the page kept is put back to the address where an earlier page sent it,
 *  the server holds that first try or not, and its one effect is read back from the server */
import { randomUUID } from "node:crypto";
import type { WriteMethod } from "../web/src/api/client";
import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../web/src/features/writes/write-storage";
import { agentRow, boxSession, openAgents, setLiveSessions } from "./agents";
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
import { keptWrites } from "./keyed-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser } from "./users";

const WORDS = "Is the rollout green?";
const MAY_BE_THERE = /it may have been (?:posted|saved|sent)\b/i;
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
  readonly resent?: string;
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
    resent: `/api/v2/${post}s/${id}/deliveries`,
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
    body: "Who reads the log last?",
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

const LINE_FORMS: Readonly<Record<string, readonly LineMark[]>> = {
  "": [],
  ", with no revision,": ["revision", "typed"],
  ", with no revision and no time of the typing,": ["revision", "typed", "typedAt"],
  ", with no name of its tab,": ["typed"],
};

const LINES: Readonly<Record<string, () => Promise<Pressed>>> = Object.fromEntries(
  Object.entries(LINE_FORMS).flatMap(([form, lacks]) => [
    [`a new line of the outline${form}`, () => outlineLine("new", lacks)],
    [`new words in the outline${form}`, () => outlineLine("edit", lacks)],
  ])
);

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
  now: Sent,
  earlier: Sent & Earlier,
  lacks: readonly string[]
): Promise<void> {
  await page.addInitScript(
    ({ earlier, lacks, now }) => {
      type Kept = { carried?: unknown; request?: { method: string; path: string } | null };
      interface Line {
        create?: Kept;
        edit?: Kept;
      }
      const back = <K extends Kept | undefined>(kept: K): K =>
        kept?.request?.method === now.method && kept.request.path === now.path
          ? { ...kept, carried: earlier.method, request: { ...kept.request, ...earlier } }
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
    { earlier, lacks, now }
  );
}

interface Answered extends Sent {
  readonly key: string | undefined;
  readonly status: number;
}

function answersAt(page: Page, paths: readonly string[]): Answered[] {
  const answers: Answered[] = [];
  page.on("response", (response) => {
    const request = response.request();
    const { pathname: path } = new URL(response.url());
    if (request.method() === "GET" || !paths.includes(path)) return;
    answers.push({
      key: request.headers()["idempotency-key"],
      method: request.method() as WriteMethod,
      path,
      status: response.status(),
    });
  });
  return answers;
}

async function expectOnceAnswered(
  answers: readonly Answered[],
  held: () => Promise<unknown>,
  once: unknown
): Promise<void> {
  await expect.poll(() => answers.length, { message: "the page sent nothing" }).toBeGreaterThan(0);
  expect(await held(), "what the server holds once the page has its answer").toEqual(once);
}

function unsavedLines(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    Object.keys(window.localStorage).filter((name) =>
      /^dispatch\.tree-lines\.v\d+:.*-\d+$/u.test(name)
    )
  );
}

for (const [what, seed] of Object.entries(PRESSED)) {
  for (const arrived of [false, true]) {
    // SLOW(>=2s): a seeded issue, a press whose answer the page waits for, and a reload of it.
    test(`${what} that an earlier page kept is made once, where its first try ${arrived ? "was stored and its answer lost" : "never arrived"}`, async ({
      browser,
    }) => {
      const {
        at,
        earlier,
        held,
        lacks = [],
        now,
        once,
        press,
        resent,
        says,
        settledByItsRead,
      } = await seed();
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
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
        const key = first.headers()["idempotency-key"] ?? "";
        const request = { body: first.postDataJSON() as unknown, ...now, ...earlier };
        expect(await held(), "the write reached the server before the reload").not.toEqual(once);
        if (arrived) {
          const stored = await alice.request.fetch(request.path, {
            ...(request.body === undefined ? {} : { data: request.body }),
            headers: { "Idempotency-Key": key, Origin: dashboardOrigin },
            method: request.method,
          });
          expect(stored.ok(), `${request.path} answered ${await stored.text()}`).toBe(true);
          expect(await held(), "the first try's one effect").toEqual(once);
        }
        await putBack(page, now, request, lacks);
        const sent = { ...now, path: resent ?? now.path };
        const answers = answersAt(page, [now.path, request.path, sent.path]);
        await page.reload();

        const isOnlyRead = arrived && settledByItsRead === true;
        if (!isOnlyRead) await expectOnceAnswered(answers, held, once);
        if (arrived && says !== undefined) await says(page);
        else {
          await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
          await expect.poll(() => unsavedLines(page), { message: "a line is unsaved" }).toEqual([]);
        }
        const answered = { key, ...sent, status: arrived ? 422 : expect.any(Number) };
        expect(answers, "what the page sent after the reload").toEqual(
          isOnlyRead ? [] : [answered]
        );
        expect(await held(), "what the server holds").toEqual(once);
        if (says === undefined) await expect(page.getByText(MAY_BE_THERE)).toHaveCount(0);
      } finally {
        await alice.close();
      }
    });
  }
}

type KeptStanding = "went out" | "re-pressed" | "stale" | "never out";

function keptAgentSend(key: string, standing: KeptStanding): KeptWrite {
  const out = standing === "went out" || standing === "stale";
  const words = {
    ask: { multiple: false, options: [], urgency: "med" },
    draft: { body: WORDS, replacement: "" },
  };
  return {
    carried: standing === "never out" ? null : "POST",
    detail: {
      draft: words,
      mutationKey: ["agent-composer", AGENT.session_id],
      request: {
        ...words,
        edit: null,
        kind: "comment",
        owner: { kind: "session", sessionId: AGENT.session_id },
        plainDelivery: "steer",
        replyTo: null,
        sendKey: key,
      },
    },
    key,
    keyed: true,
    kind: "composer",
    label: `Message to ${AGENT.title}`,
    login: "alice",
    made: "Sent",
    presentation: "composer",
    pressedAt: Date.now() - (standing === "stale" ? KEPT_SEND_RESUME_MS + 60_000 : 1_000),
    request:
      standing === "re-pressed"
        ? null
        : {
            body: { body: WORDS, delivery: "steer" },
            method: "POST",
            path: `/api/v1/agents/${AGENT.session_id}/messages`,
          },
    sent: out,
    state: out ? { status: "sending" } : { status: "queued" },
    target: AGENT_TARGET,
  };
}

async function plantKept(page: Page, kept: KeptWrite): Promise<void> {
  await page.addInitScript(
    ({ name, value }) => {
      const planted = `e2e.planted:${name}`;
      if (window.sessionStorage.getItem(planted) !== null) return;
      window.sessionStorage.setItem(planted, "1");
      window.sessionStorage.setItem(name, value);
    },
    { name: `dispatch.write:${kept.key}`, value: JSON.stringify({ ...kept, version: 1 }) }
  );
}

for (const standing of ["went out", "re-pressed", "stale"] as const) {
  for (const arrived of [false, true]) {
    // SLOW(>=2s): the Agents page loaded over the kept write, and a read of the conversation.
    test(`a direct text that an earlier page kept ${standing === "went out" ? "as sent" : standing === "stale" ? "as sent, more than five minutes ago," : "as pressed again"} is there once, where its first try ${arrived ? "was stored and its answer lost" : "never arrived"}`, async ({
      browser,
    }) => {
      await setLiveSessions([AGENT]);
      const key = randomUUID();
      const input = { body: WORDS, delivery: "steer" } as const;
      if (arrived) await createAgentMessage(AGENT.session_id, input, { idempotencyKey: key });
      const alice = await asUser(browser, "alice");
      try {
        const page = await alice.newPage();
        await plantKept(page, keptAgentSend(key, standing));
        const now = { method: "POST", path: `/api/v2/agents/${AGENT.session_id}/messages` };
        const answers = answersAt(page, [
          now.path,
          `/api/v1/agents/${AGENT.session_id}/messages`,
          `/api/v2/agents/${AGENT.session_id}/comments`,
        ]);
        await openAgents(page);
        if (standing === "stale") {
          const card = agentRow(page, AGENT.session_id);
          await card.getByRole("button", { exact: true, name: AGENT.title }).click();
          const retry = card.getByRole("button", { exact: true, name: "Retry" });
          await expect(retry).toBeVisible();
          expect(answers, "a send before Retry").toEqual([]);
          await retry.click();
        }
        const held = async () => bodiesOf(await listAgentComments(AGENT.session_id));
        await expectOnceAnswered(answers, held, [WORDS]);
        await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
        expect(answers).toEqual([{ key, ...now, status: arrived ? 422 : 201 }]);
        expect(await held()).toEqual([WORDS]);
        await expect(page.getByText(MAY_BE_THERE)).toHaveCount(0);
      } finally {
        await alice.close();
      }
    });
  }
}

// SLOW(>=2s): the Agents page loaded over the kept write, which the page takes up as the person.
test("a direct text that an earlier page kept and never sent goes as a comment", async ({
  browser,
}) => {
  await setLiveSessions([AGENT]);
  const key = randomUUID();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await plantKept(page, keptAgentSend(key, "never out"));
    const now = { method: "POST", path: `/api/v2/agents/${AGENT.session_id}/comments` };
    const answers = answersAt(page, [now.path, `/api/v2/agents/${AGENT.session_id}/messages`]);
    await openAgents(page);
    await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
    expect(answers).toEqual([{ key, ...now, status: 201 }]);
    expect(bodiesOf(await listAgentComments(AGENT.session_id))).toEqual([WORDS]);
  } finally {
    await alice.close();
  }
});

for (const arrived of [false, true]) {
  // SLOW(>=2s): Threads loaded over the kept write, then a read of the issue's comments.
  test(`a message on an issue that an earlier page kept is there once, where its first try ${arrived ? "was stored and its answer lost" : "never arrived"}`, async ({
    browser,
  }) => {
    await setLiveSessions([AGENT]);
    const issue = await issueWith("A kept message");
    const key = randomUUID();
    const input = { body: WORDS, delivery: "steer", target: AGENT_TARGET } as const;
    if (arrived) await createMessage(issue, input, { idempotencyKey: key });
    const earlier = `/api/v1/issues/${issue}/messages`;
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 900, width: 1440 });
      await plantKept(page, {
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
        request: { body: input, method: "POST", path: earlier },
        sent: true,
        state: { status: "sending" },
        target: null,
      });
      const now = { method: "POST", path: `/api/v2/issues/${issue}/messages` };
      const answers = answersAt(page, [now.path, earlier, `/api/v2/issues/${issue}/comments`]);
      await page.goto(`/issues/${issue}/threads?threads=1`);
      const held = async () => bodiesOf(await listComments(issue));
      await expectOnceAnswered(answers, held, [WORDS]);
      if (arrived) {
        const pending = page.getByRole("region", { name: "Pending changes" });
        await expect(pending).toContainText(MAY_BE_THERE);
        await expect(pending).toContainText(WORDS);
      } else {
        await expect.poll(() => keptWrites(page), { message: "a kept write is left" }).toBe(0);
        await expect(page.locator("#issue-threads-panel").getByText(WORDS).first()).toBeVisible();
      }
      expect(answers).toEqual([{ key, ...now, status: arrived ? 422 : 201 }]);
      expect(await held()).toEqual([WORDS]);
    } finally {
      await alice.close();
    }
  });
}

for (const arrived of [false, true]) {
  // SLOW(>=2s): the tree loaded over the kept edit, whose row the person opens where it is unsaved.
  test(`new words in the outline that a page before the kept lines kept are saved once, where their first try ${arrived ? "was stored and its answer lost" : "never arrived"}`, async ({
    browser,
  }) => {
    const issue = await issueWith("A kept edit");
    const { id } = await createComment(issue, {
      body: "Who reads the log last?",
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
      await page.goto(`/issues/${issue}/conversation?conversation=tree`);
      await expect(page.locator(`[data-tree-row="comment/${id}"]`)).toContainText(WORDS);
      if (!arrived) {
        expect(answers, "a send before the person opens the row").toEqual([]);
        await expect(await editWords(page, id)).toHaveValue(WORDS);
        await page.keyboard.press("Escape");
      }
      await expect.poll(() => wordsAndEdits(id)).toEqual([WORDS, 1]);
      await expect.poll(() => unsavedLines(page), { message: "a line is unsaved" }).toEqual([]);
      expect(await keptWrites(page), "a kept write is left").toBe(0);
      expect(answers).toEqual(arrived ? [] : [{ key: expect.any(String), ...now, status: 200 }]);
    } finally {
      await alice.close();
    }
  });
}
