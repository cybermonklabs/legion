/** @stack real
 *  A throwaway probe, never merged: where the keyboard focus lands as a composer closes, by its
 *  own close control, by Escape in the field, by the Discard of the `Discard draft?` prompt either
 *  raises, and by Discard draft after a stopped send. Each row prints one `PROBE` line and asserts
 *  nothing about the focus; a row fails only where it cannot reach its press. */
import { answerAsk, createAsk, createComment, createIssue, createProject } from "./api";
import { barAction, marginCard, openSpec, selectEditorText } from "./editor";
import { nextFrames } from "./frames";
import { phase } from "./issue-page";
import { loadThreads, openedRecord, recordBox, recordEntry } from "./issue-page-threads";
import { runClockUntil } from "./keyed-writes";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

type Path =
  | "Cancel reply"
  | "Close"
  | "Escape"
  | "Close then Discard"
  | "Escape then Discard"
  | "Discard draft";

const WORD = "probeword";
const SPEC = "The quick brown fox";
const PHONE = { height: 844, width: 390 };
const AGENT = {
  actor: { id: "e2e-probe-agent", kind: "session" as const },
  as: "agent" as const,
};

/** The composer under probe, the controls a row presses in it, and the region around it where a
 *  stopped send draws Stop trying and Discard draft. */
interface Host {
  readonly composer: Locator;
  readonly field: Locator;
  readonly scope: Locator;
  readonly send: Locator;
}

interface Probe {
  readonly site: number;
  readonly host: string;
  readonly path: Path;
}

type Run = (page: Page, host: Host) => Promise<void>;

/** One host: where it is, which paths it draws, and how a row seeds it and opens its composer. */
interface HostCase {
  readonly site: number;
  readonly host: string;
  readonly phone?: boolean;
  readonly paths: readonly Path[];
  readonly open: (browser: Browser, path: Path, run: Run) => Promise<void>;
}

function line(fields: Record<string, unknown>): void {
  console.log(`PROBE ${JSON.stringify(fields)}`);
}

function visible(locator: Locator): Promise<number> {
  return locator.filter({ visible: true }).count();
}

function pause(ms: number): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, ms);
  return promise;
}

async function pressFromKeyboard(page: Page, control: Locator, key: string): Promise<void> {
  await control.focus();
  await page.keyboard.press(key);
}

/** The composer form in `scope` whose field is named `field`. */
function formWith(page: Page, scope: Locator, field: string): Locator {
  return scope
    .getByRole("form", { name: "Comment composer" })
    .filter({ has: page.getByRole("textbox", { exact: true, name: field }) });
}

function hostOf(page: Page, scope: Locator, field: string, send: string): Host {
  const composer = formWith(page, scope, field);
  return {
    composer,
    field: composer.getByRole("textbox", { exact: true, name: field }),
    scope,
    send: composer.getByRole("button", { exact: true, name: send }),
  };
}

/** Answers every `method` to `pattern` with a 500, which the page tries again under the write's
 *  key until its deadline, and installs the page's clock so `runClockUntil` can reach that
 *  deadline. Both before the page loads. */
async function failSaves(page: Page, pattern: string, method: string): Promise<void> {
  await page.route(pattern, (route) =>
    route.request().method() === method
      ? route.fulfill({
          body: JSON.stringify({ code: "UNAVAILABLE", error: "Dispatch is down." }),
          contentType: "application/json",
          status: 500,
        })
      : route.fallback()
  );
  await page.clock.install();
}

const commentPosts = (key: string) => `**/api/v1/issues/${key}/comments`;
const bodySaves = (id: string) => `**/api/v2/comments/${id}/body`;

/** Waits for the composer to go or for 1 s, then prints where the focus is. */
async function report(page: Page, probe: Probe, composer: Locator): Promise<void> {
  const deadline = Date.now() + 1000;
  while (Date.now() < deadline && (await visible(composer)) > 0) await pause(50);
  await nextFrames(page);
  await pause(100);
  const composerPresent = (await visible(composer)) > 0;
  const active = await page.evaluate(() => {
    const element = document.activeElement;
    if (element === null) return null;
    const words =
      element instanceof HTMLTextAreaElement || element instanceof HTMLInputElement
        ? element.value
        : (element.textContent ?? "");
    return {
      ariaLabel: element.getAttribute("aria-label"),
      role: element.getAttribute("role"),
      tag: element.tagName,
      testid: element.getAttribute("data-testid"),
      text: words.replace(/\s+/g, " ").trim().slice(0, 60),
    };
  });
  line({ ...probe, active, composerPresent });
  if (composerPresent) {
    const buttons = await composer
      .getByRole("button")
      .filter({ visible: true })
      .evaluateAll((all) =>
        all.map((button) => (button.getAttribute("aria-label") ?? button.textContent ?? "").trim())
      );
    console.log(`PROBE-NOTE ${JSON.stringify({ ...probe, buttons })}`);
  }
}

/** Presses the composer's own control named `name` with Enter; false where it draws none. */
async function pressControl(page: Page, host: Host, name: string): Promise<boolean> {
  const control = host.composer.getByRole("button", { exact: true, name }).filter({ visible: true });
  if ((await control.count()) === 0) return false;
  await pressFromKeyboard(page, control.first(), "Enter");
  return true;
}

/** Types a word, presses the path's controls from the keyboard, and reports. */
async function drive(page: Page, probe: Probe, host: Host): Promise<void> {
  const { path } = probe;
  await host.field.focus();
  await page.keyboard.type(WORD);
  if (path === "Cancel reply" || path === "Close") {
    if (!(await pressControl(page, host, path))) return line({ ...probe, drawn: false });
  } else if (path === "Escape") {
    await pressFromKeyboard(page, host.field, "Escape");
  } else if (path === "Close then Discard" || path === "Escape then Discard") {
    if (path === "Close then Discard") {
      if (!(await pressControl(page, host, "Close"))) return line({ ...probe, drawn: false });
    } else {
      await pressFromKeyboard(page, host.field, "Escape");
    }
    const discard = host.composer.getByRole("button", { exact: true, name: "Discard" });
    try {
      await expect(discard).toBeVisible({ timeout: 3000 });
    } catch {
      return line({ ...probe, drawn: false });
    }
    await pressFromKeyboard(page, discard, "Enter");
  } else {
    await expect(host.send).toBeEnabled();
    await host.send.click();
    const stop = host.scope.getByRole("button", { name: "Stop trying" });
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 90_000 }));
    await stop.click();
    const discard = host.scope.getByRole("button", { exact: true, name: "Discard draft" });
    try {
      await expect(discard).toBeVisible({ timeout: 5000 });
    } catch {
      return line({ ...probe, drawn: false });
    }
    await pressFromKeyboard(page, discard, "Enter");
  }
  await report(page, probe, host.composer);
}

async function inContext(
  browser: Browser,
  run: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice");
  try {
    await run(await context.newPage());
  } finally {
    await context.close();
  }
}

/** An issue with a spec and one comment of alice's, anchored on "brown" where `anchored`. */
async function seedComment(title: string, anchored = false) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title });
  const comment = await createComment(issue.key, {
    ...(anchored ? { anchor: { artifact: "spec" as const, quote: "brown" } } : {}),
    body: "A comment of alice's",
  });
  return { comment, key: issue.key };
}

/** Opens the Conversation tab and expands the comment's thread from the keyboard; on a phone the
 *  thread opens in the full-screen Thread dialog, which the answer is then. */
async function expandConversationThread(page: Page, key: string, id: string): Promise<Locator> {
  await page.goto(`/issues/${key}/conversation`);
  const turn = page.locator(`[data-turn="comment:${id}"]`);
  const expand = turn.getByRole("button", { name: "Expand thread" });
  await expect(expand).toBeVisible();
  await pressFromKeyboard(page, expand, "Enter");
  return turn;
}

async function openEdit(page: Page, scope: Locator): Promise<Host> {
  const edit = scope.getByRole("button", { exact: true, name: "Edit" });
  await expect(edit).toBeVisible();
  await pressFromKeyboard(page, edit, "Enter");
  const host = hostOf(page, scope, "Edit comment", "Save");
  await expect(host.composer).toBeVisible();
  // Save is named so once the editor's read of the body is in; until then it waits.
  await expect(host.send).toBeVisible();
  return host;
}

const HOSTS: readonly HostCase[] = [
  // `ConversationTab.tsx`'s phone thread composer (`phone.endReply`), which a comment's Reply
  // opens in the Thread dialog.
  {
    host: "phone-thread",
    open: async (browser, path, run) => {
      const { comment, key } = await seedComment("Probe site 17");
      await inContext(browser, async (page) => {
        await page.setViewportSize(PHONE);
        if (path === "Discard draft") await failSaves(page, commentPosts(key), "POST");
        await page.goto(`/issues/${key}/conversation`);
        const reply = page
          .locator(`[data-turn="comment:${comment.id}"]`)
          .getByRole("button", { exact: true, name: "Reply" });
        await expect(reply).toBeVisible();
        await pressFromKeyboard(page, reply, "Enter");
        const host = hostOf(page, page.getByRole("dialog", { name: "Thread" }), "Comment", "Send");
        await expect(host.composer).toBeVisible();
        await run(page, host);
      });
    },
    paths: ["Cancel reply", "Escape", "Discard draft"],
    phone: true,
    site: 17,
  },
  // The new issue page's Threads edit box (`CommentBox.tsx`'s `CommentEditBox`, `onLeave` ->
  // `ThreadRecord.tsx`'s `leave`).
  {
    host: "threads-edit",
    open: async (browser, path, run) => {
      await phase(
        browser,
        () => seedComment("Probe site 18"),
        async (page, { comment, key }) => {
          if (path === "Discard draft") await failSaves(page, bodySaves(comment.id), "PUT");
          await loadThreads(page, key, comment.id);
          await expect(recordEntry(page, comment.id)).toBeVisible();
          const host = await openEdit(page, recordEntry(page, comment.id));
          await run(page, { ...host, scope: openedRecord(page) });
        }
      );
    },
    paths: ["Escape then Discard", "Discard draft"],
    site: 18,
  },
  // The margin's compose (`CommentsTab.tsx`'s `MarginComposerSlot` -> `MarginSheet.tsx` ->
  // `useMarginSheet.ts`'s `closeComposer`), opened by the selection bar's Comment.
  {
    host: "margin-compose",
    open: async (browser, path, run) => {
      const { key } = await seedComment("Probe site 19");
      await inContext(browser, async (page) => {
        if (path === "Discard draft") await failSaves(page, commentPosts(key), "POST");
        await openSpec(page, key, SPEC);
        await selectEditorText(page, "quick");
        await barAction(page, "Comment");
        const host = hostOf(page, page.locator("[data-margin-composer]"), "Comment", "Send");
        await expect(host.composer).toBeVisible();
        await run(page, host);
      });
    },
    paths: ["Close", "Escape", "Close then Discard", "Discard draft"],
    site: 19,
  },
  // `ThreadCard.tsx`'s edit (`setEditingId(undefined)`) on the margin's card of a document.
  {
    host: "margin-card",
    open: async (browser, path, run) => {
      const { comment, key } = await seedComment("Probe site 20 margin card", true);
      await inContext(browser, async (page) => {
        if (path === "Discard draft") await failSaves(page, bodySaves(comment.id), "PUT");
        await openSpec(page, key, SPEC);
        const card = marginCard(page, comment.id);
        const opener = card.getByRole("button", { expanded: false });
        await expect(opener).toBeVisible();
        await pressFromKeyboard(page, opener, "Enter");
        await expect(card).toHaveAttribute("aria-expanded", "true");
        await run(page, await openEdit(page, card));
      });
    },
    paths: ["Escape then Discard", "Discard draft"],
    site: 20,
  },
  // The same edit on a Conversation card at desktop width.
  {
    host: "conversation",
    open: async (browser, path, run) => {
      const { comment, key } = await seedComment("Probe site 20 conversation");
      await inContext(browser, async (page) => {
        if (path === "Discard draft") await failSaves(page, bodySaves(comment.id), "PUT");
        const turn = await expandConversationThread(page, key, comment.id);
        await run(page, await openEdit(page, turn));
      });
    },
    paths: ["Escape then Discard", "Discard draft"],
    site: 20,
  },
  // The same edit in the Conversation's phone view, in the Thread dialog.
  {
    host: "conversation-phone",
    open: async (browser, path, run) => {
      const { comment, key } = await seedComment("Probe site 20 conversation phone");
      await inContext(browser, async (page) => {
        await page.setViewportSize(PHONE);
        if (path === "Discard draft") await failSaves(page, bodySaves(comment.id), "PUT");
        await expandConversationThread(page, key, comment.id);
        const thread = page.getByRole("dialog", { name: "Thread" });
        await expect(thread).toBeVisible();
        await run(page, await openEdit(page, thread));
      });
    },
    paths: ["Escape then Discard", "Discard draft"],
    phone: true,
    site: 20,
  },
  // `ThreadCard.tsx`'s own reply composer in a Conversation card at desktop width, which the
  // expanded thread draws.
  {
    host: "conversation-card-reply",
    open: async (browser, path, run) => {
      const { comment, key } = await seedComment("Probe site 21");
      await inContext(browser, async (page) => {
        if (path === "Discard draft") await failSaves(page, commentPosts(key), "POST");
        const turn = await expandConversationThread(page, key, comment.id);
        const host = hostOf(page, turn, "Reply", "Send");
        await expect(host.composer).toBeVisible();
        await run(page, host);
      });
    },
    paths: ["Cancel reply", "Escape", "Discard draft"],
    site: 21,
  },
  // The new issue page's Threads reply box under an entry (`ThreadRecord.tsx`'s `replyBox`).
  {
    host: "threads-entry-reply",
    open: async (browser, path, run) => {
      await phase(
        browser,
        () => seedComment("Probe site 22 entry"),
        async (page, { comment, key }) => {
          if (path === "Discard draft") await failSaves(page, commentPosts(key), "POST");
          await loadThreads(page, key, comment.id);
          const reply = recordEntry(page, comment.id).getByRole("button", {
            exact: true,
            name: "Reply",
          });
          await expect(reply).toBeVisible();
          await pressFromKeyboard(page, reply, "Enter");
          const host = hostOf(page, recordBox(page, comment.id), "Reply", "Send");
          await expect(host.composer).toBeVisible();
          await run(page, { ...host, scope: openedRecord(page) });
        }
      );
    },
    paths: ["Cancel reply", "Escape", "Discard draft"],
    site: 22,
  },
  // The new issue page's Threads reply box under a settled ask (`ThreadRecord.tsx`, the ask's
  // Reply).
  {
    host: "threads-ask-reply",
    open: async (browser, _path, run) => {
      await phase(
        browser,
        async () => {
          await createProject({ key: "CORE", name: "Core" });
          const issue = await createIssue({ project: "CORE", title: "Probe site 22 ask" });
          const ask = await createAsk(issue.key, { question: "Is the probe settled?" }, AGENT);
          await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: "Yes." });
          return { askId: ask.id, key: issue.key };
        },
        async (page, { askId, key }) => {
          await loadThreads(page, key, askId);
          const reply = recordEntry(page, askId).getByRole("button", {
            exact: true,
            name: "Reply",
          });
          await expect(reply).toBeVisible();
          await pressFromKeyboard(page, reply, "Enter");
          const host = hostOf(page, recordBox(page, askId), "Reply", "Send");
          await expect(host.composer).toBeVisible();
          await run(page, { ...host, scope: openedRecord(page) });
        }
      );
    },
    paths: ["Cancel reply", "Escape"],
    site: 22,
  },
];

for (const hostCase of HOSTS) {
  for (const path of hostCase.paths) {
    const tag = hostCase.phone === true ? " @phone @phone-only" : "";
    test(`site ${hostCase.site} ${hostCase.host} ${path}${tag}`, async ({ browser }) => {
      test.setTimeout(150_000);
      await hostCase.open(browser, path, (page, host) =>
        drive(page, { host: hostCase.host, path, site: hostCase.site }, host)
      );
    });
  }
}
