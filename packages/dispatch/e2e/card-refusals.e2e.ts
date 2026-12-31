/** @stack real each refusal is a routed 403 or 404 in front of the real server, whose state the
 *  rows read back after the refusal; the reads the card makes, the Inbox read and the live event
 *  that makes the page read again are the server's */
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { MAX_BACKOFF_MS } from "../web/src/features/writes/keyed-write";
import { setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createProject,
  getAsk,
  getIssue,
  listComments,
  patchIssue,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { listTrigger, pickFromList } from "./filters";
import { drawer } from "./inbox-drawer";
import { inboxPane, readingView, selectedRow, selectRow } from "./inbox-pane";
import { inboxAt } from "./inbox-pane-scroll";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { watchWrites } from "./keyed-writes";
import { inboxRead, openInboxDrawer } from "./pick-writes";
import { spendPageClock } from "./round-trips";
import { expect, type Locator, type Page, type Route, test } from "./test";

const INBOX = "/?assignee=everyone";
const QUESTION = "Ship the lease handover on Friday?";
const NOTE = "Only after the mirror review on Thursday.";
const HALF = "Only after the mirror rev";
const ROOT = "Who holds the pager this week?";
const THREAD_REPLY = "I do, until Sunday at six.";
const REPLY = "Then I take it from Monday morning.";
const CHANGES = "Name the rollback step first.";
const SPEC = "The plan keeps the ledger as the one clock.";
const MOVED = "Moved to a project the reader cannot see";
const LEFT = "This item left your Inbox.";
const THREAD_UNREAD = "Could not load this thread.";
const THREADS_UNREAD = "Couldn't load this issue's threads.";
const ISSUE_GONE: Record<Status, string> = {
  403: "Couldn't load this issue",
  404: "Issue not found",
};
const PRIORITY = 3;

const refusals = {
  403: { code: "FORBIDDEN", reason: "Only the people of project CORE may act on this item." },
  404: { code: "NOT_FOUND", reason: "This item is in no project you can see." },
} as const;

type Status = keyof typeof refusals;

const statuses: readonly Status[] = [403, 404];

type Kind = "approval" | "question" | "thread";

interface Item {
  readonly artifact?: string;
  readonly askId?: string;
  readonly key: string;
  readonly kind: Kind;
  readonly record: string;
  readonly rowId: string;
  readonly text: string;
}

async function seedIssue(title: string, spec?: string) {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec, title });
  await patchIssue(issue.key, { priority: PRIORITY });
  return issue;
}

const seeds: Record<Kind, () => Promise<Item>> = {
  approval: async () => {
    const issue = await seedIssue("Design gate", SPEC);
    const { ask } = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, {}, asSession())
    );
    return {
      artifact: issue.primary_artifact_id,
      askId: ask.id,
      key: issue.key,
      kind: "approval",
      record: ask.id,
      rowId: ask.id,
      text: SPEC,
    };
  },
  question: async () => {
    const issue = await seedIssue("Lease handover");
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Yes" }, { label: "No" }], question: QUESTION },
      asSession()
    );
    return {
      askId: ask.id,
      key: issue.key,
      kind: "question",
      record: ask.id,
      rowId: ask.id,
      text: QUESTION,
    };
  },
  thread: async () => {
    const issue = await seedIssue("Pager rota");
    const thread = await seedCommentThread(issue.key, ROOT, THREAD_REPLY);
    return {
      key: issue.key,
      kind: "thread",
      record: thread,
      rowId: replyRowId(thread),
      text: THREAD_REPLY,
    };
  },
};

type Place = "drawer" | "pane" | "phone" | "threads";

interface Surface {
  readonly frame: (page: Page, item: Item) => Locator;
  readonly name: string;
  readonly open: (page: Page, item: Item) => Promise<void>;
  readonly place: Place;
  readonly tag: string;
}

function readingPaneAt(width: number): Surface {
  return {
    frame: (page) => page.locator("[data-inbox-reading-row]").or(inboxPane(page)).first(),
    name: `the Inbox reading pane at ${width} px`,
    open: async (page, item) => {
      await page.setViewportSize({ height: 900, width });
      await page.goto(inboxAt(item.rowId));
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", item.rowId);
    },
    place: "pane",
    tag: "",
  };
}

function threadsTabAt(width: number): Surface {
  return {
    frame: (page) => page.locator("#issue-threads-panel [data-testid='inbox-pane']"),
    name: `the issue's Threads tab at ${width} px`,
    open: async (page, item) => {
      await page.setViewportSize({ height: width < 768 ? 844 : 900, width });
      await page.goto(
        `${buildIssuePath({ key: item.key, kind: "threads", record: item.record })}?threads=1`
      );
    },
    place: "threads",
    tag: "",
  };
}

const surfaces: readonly Surface[] = [
  readingPaneAt(1440),
  readingPaneAt(1024),
  {
    frame: (page) => readingView(page),
    name: "the phone reading view",
    open: async (page, item) => {
      await page.goto(INBOX);
      await selectRow(page, item.rowId);
    },
    place: "phone",
    tag: " @phone-only",
  },
  {
    frame: (page, item) =>
      drawer(page)
        .locator(`[data-inbox-row="${item.rowId}"]`)
        .or(drawer(page).getByTestId(`ask-${item.rowId}`))
        .first(),
    name: "the Inbox drawer at 1440 px",
    open: async (page) => {
      await page.setViewportSize({ height: 900, width: 1440 });
      await page.goto("/agents");
      await openInboxDrawer(page);
    },
    place: "drawer",
    tag: "",
  },
  threadsTabAt(1440),
  threadsTabAt(390),
];

function visible(locator: Locator): Locator {
  return locator.filter({ visible: true }).first();
}

function drawnItem(frame: Locator, item: Item): Locator {
  if (item.kind === "thread") return visible(frame.getByText(item.text));
  if (item.kind === "question") return visible(frame.locator(`[data-ask-card="${item.askId}"]`));
  return visible(
    frame
      .getByRole("button", { exact: true, name: /^(?:Approve|More)$/ })
      .or(frame.getByRole("radio", { name: /^Approve/ }))
  );
}

async function inHead(frame: Locator, find: (scope: Locator) => Locator): Promise<Locator> {
  const control = visible(find(frame));
  const more = visible(frame.getByRole("button", { exact: true, name: "More" }));
  await expect(control.or(more).first(), "the control or the strip's More").toBeVisible();
  if (await control.isVisible()) return control;
  await more.click();
  await expect(control).toBeVisible();
  return control;
}

function isRadio(control: Locator): Promise<boolean> {
  return control.evaluate(
    (node) =>
      node.getAttribute("role") === "radio" ||
      (node instanceof HTMLInputElement && node.type === "radio")
  );
}

function answerButton(frame: Locator): Locator {
  return visible(frame.getByRole("button", { exact: true, name: "Answer" }));
}

interface Write {
  readonly method: string;
  readonly path: string;
}

interface Act {
  readonly kind: Kind;
  readonly name: string;
  readonly press: (page: Page, frame: Locator, item: Item) => Promise<Locator | undefined>;
  readonly typed?: string;
  readonly unchanged: (item: Item) => Promise<void>;
  readonly writes: (item: Item) => readonly Write[];
}

async function stillOpen(item: Item): Promise<void> {
  expect((await getAsk(item.askId ?? "")).ask.state, "the server kept the ask open").toBe("open");
}

function reviewWrites(item: Item): readonly Write[] {
  return [
    { method: "POST", path: `/api/v1/asks/${item.askId}/answer` },
    { method: "POST", path: `/api/v1/artifacts/${item.artifact}/reviews` },
  ];
}

const acts: readonly Act[] = [
  {
    kind: "question",
    name: "Answer with a note typed in its box",
    press: async (_page, frame) => {
      await frame.getByRole("radio", { exact: true, name: "Yes" }).check();
      const box = frame.getByLabel("Your answer");
      await box.fill(NOTE);
      await answerButton(frame).click();
      return box;
    },
    typed: NOTE,
    unchanged: stillOpen,
    writes: (item) => [{ method: "POST", path: `/api/v1/asks/${item.askId}/answer` }],
  },
  {
    kind: "thread",
    name: "a Reply typed in a reply thread's box and sent",
    press: async (_page, frame) => {
      const box = frame.getByRole("textbox", { name: "Reply" });
      await box.fill(REPLY);
      await visible(frame.getByRole("button", { exact: true, name: "Send" })).click();
      return box;
    },
    typed: REPLY,
    unchanged: async (item) => {
      const bodies = (await listComments(item.key)).map((comment) => comment.body);
      expect(bodies, "the server stored no reply").not.toContain(REPLY);
    },
    writes: (item) => [{ method: "POST", path: `/api/v1/issues/${item.key}/comments` }],
  },
  {
    kind: "approval",
    name: "Approve",
    press: async (_page, frame) => {
      const approve = await inHead(frame, (scope) =>
        scope
          .getByRole("button", { exact: true, name: "Approve" })
          .or(scope.getByRole("radio", { name: /^Approve/ }))
      );
      if (await isRadio(approve)) {
        await approve.check();
        await answerButton(frame).click();
      } else {
        await approve.click();
      }
      return undefined;
    },
    unchanged: stillOpen,
    writes: reviewWrites,
  },
  {
    kind: "approval",
    name: "Request changes with a reason typed",
    press: async (page, frame) => {
      const request = await inHead(frame, (scope) =>
        scope
          .getByRole("button", { exact: true, name: "Request changes" })
          .or(scope.getByRole("radio", { name: /^Request changes/ }))
      );
      if (await isRadio(request)) {
        await request.check();
        const box = frame.getByLabel("Reason (required)");
        await box.fill(CHANGES);
        await answerButton(frame).click();
        return box;
      }
      await request.click();
      const dialog = page.getByRole("dialog", { name: "Request changes" });
      const box = visible(
        frame
          .getByRole("textbox", { exact: true, name: "Reason (required)" })
          .or(dialog.getByRole("textbox"))
      );
      await box.fill(CHANGES);
      await visible(
        frame
          .getByRole("button", { exact: true, name: "Send request for changes" })
          .or(dialog.getByRole("button", { exact: true, name: "Request changes" }))
      ).click();
      return box;
    },
    typed: CHANGES,
    unchanged: stillOpen,
    writes: reviewWrites,
  },
  {
    kind: "question",
    name: "a priority pick from the card head",
    press: async (_page, frame, item) => {
      const picker = await inHead(frame, (scope) => listTrigger(scope, `Priority of ${item.key}`));
      await pickFromList(picker, "P1");
      return undefined;
    },
    unchanged: async (item) => {
      expect((await getIssue(item.key)).priority, "the server kept the priority").toBe(PRIORITY);
    },
    writes: (item) => [{ method: "PATCH", path: `/api/v1/issues/${item.key}` }],
  },
];

const coveredElsewhere: Record<string, true> = {
  "Approve|the Inbox reading pane at 1440 px|403": true,
  "Approve|the phone reading view|403": true,
};

async function refuseWrites(page: Page, writes: readonly Write[], status: Status) {
  const { code, reason } = refusals[status];
  for (const write of writes) {
    await page.route(`**${write.path}`, (route: Route) =>
      route.request().method() === write.method
        ? route.fulfill({ json: { code, error: reason }, status })
        : route.fallback()
    );
  }
  const sent = writes.map((write) => watchWrites(page, write.method, write.path));
  const answered = page.waitForResponse((response) =>
    writes.some(
      (write) =>
        response.request().method() === write.method &&
        new URL(response.url()).pathname === write.path
    )
  );
  answered.catch(() => undefined);
  return { answered, sent: () => sent.reduce((count, list) => count + list.length, 0) };
}

interface Focus {
  readonly aria: string;
  readonly body: boolean;
  readonly card: string;
  readonly inAskCard: boolean | null;
  readonly inFrame: boolean;
  readonly tag: string;
}

async function focusNow(page: Page, frame: Locator, item: Item): Promise<Focus> {
  const root = await frame.elementHandle({ timeout: 1000 }).catch(() => null);
  const where = await page.evaluate(
    ({ askId, root }) => {
      const node = document.activeElement;
      const card = node?.closest(
        "[data-ask-card], [data-inbox-thread-card], [data-testid='inbox-pane'], [data-inbox-row]"
      );
      const marks = ["data-testid", "data-ask-card", "data-inbox-thread-card", "data-inbox-row"];
      return {
        body: node === null || node === document.body,
        card:
          card === null || card === undefined
            ? "none"
            : [card.tagName, ...marks.filter((mark) => card.hasAttribute(mark))].join(" "),
        inAskCard:
          askId === null ? null : node?.closest(`[data-ask-card="${CSS.escape(askId)}"]`) != null,
        inFrame: node !== null && root?.contains(node) === true,
        tag: node?.tagName ?? "none",
      };
    },
    { askId: item.askId ?? null, root }
  );
  const aria = where.body
    ? "BODY"
    : await page
        .locator("*:focus")
        .ariaSnapshot({ timeout: 1000 })
        .catch(() => "");
  return { ...where, aria: aria.split("\n")[0] ?? "" };
}

function note(kind: string, title: string, value: unknown): void {
  const line = `${kind}|${title}|${JSON.stringify(value)}`;
  console.log(line);
  test.info().annotations.push({ description: line, type: kind });
}

for (const surface of surfaces) {
  for (const act of acts) {
    for (const status of statuses) {
      if (coveredElsewhere[`${act.name}|${surface.name}|${status}`]) continue;
      const title = `refused write: a ${status} on ${act.name} in ${surface.name} says why, keeps what was typed, sends once and keeps the focus in the card${surface.tag}`;
      // SLOW(>=2s): a seeded item, a refused write and thirty seconds of page clock spent on it.
      test(title, async ({ page }) => {
        const item = await seeds[act.kind]();
        const { reason } = refusals[status];
        await page.clock.install();
        const { answered, sent } = await refuseWrites(page, act.writes(item), status);
        await surface.open(page, item);
        const frame = surface.frame(page, item);
        await expect(drawnItem(frame, item)).toBeVisible();
        const box = await act.press(page, frame, item);
        expect((await answered).status(), "the refusal answered the write").toBe(status);
        await expect
          .soft(
            frame.getByRole("alert").filter({ hasText: reason }),
            "an alert in the card says why the server refused"
          )
          .toBeVisible({ timeout: 8000 });
        const focus = await focusNow(page, frame, item);
        note("F2", title, focus);
        expect.soft(focus.body, "the focus fell to the body after the refusal").toBe(false);
        expect
          .soft(focus.inFrame, `the focus left the card after the refusal: ${focus.aria}`)
          .toBe(true);
        if (box !== undefined && act.typed !== undefined) {
          await expect.soft(box, "the typed text is still in its box").toHaveValue(act.typed);
        }
        await spendPageClock(page, MAX_BACKOFF_MS + 1, sent, 1, "the refused write was sent again");
        await act.unchanged(item);
      });
    }
  }
}

function itemReads(item: Item, keepIssue: boolean): (url: URL) => boolean {
  const ids = [item.askId, item.record, item.key].filter(
    (id): id is string => id !== undefined && id !== ""
  );
  return (url) =>
    url.pathname.startsWith("/api/") &&
    url.pathname !== "/api/v2/me/inbox" &&
    !(keepIssue && url.pathname === `/api/v1/issues/${item.key}`) &&
    ids.some((id) => url.pathname.includes(id) || url.search.includes(encodeURIComponent(id)));
}

interface Refused {
  readonly dropped: () => number;
  readonly paths: string[];
  readonly settled: (needed: string | undefined) => Promise<void>;
}

const READS_QUIET_MS = 3000;

async function refuseReads(
  page: Page,
  item: Item,
  status: Status,
  { dropRow, keepIssue }: { readonly dropRow: boolean; readonly keepIssue: boolean }
): Promise<Refused> {
  const { code, reason } = refusals[status];
  const paths: string[] = [];
  let dropped = 0;
  let lastAt = 0;
  const matches = itemReads(item, keepIssue);
  await page.route(
    (url) => matches(url),
    (route) => {
      if (route.request().method() !== "GET") return route.fallback();
      const url = new URL(route.request().url());
      paths.push(`${url.pathname}${url.search}`);
      lastAt = Date.now();
      return route.fulfill({ json: { code, error: reason }, status });
    }
  );
  if (dropRow) {
    await page.route(
      (url) => inboxRead(url),
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        const response = await route.fetch();
        const read = (await response.json()) as {
          items?: { ask?: { id?: string }; kind: string; thread?: { thread_id?: string } }[];
          total?: number;
        };
        const listed = read.items ?? [];
        const items = listed.filter(
          (entry) => entry.ask?.id !== item.askId && entry.thread?.thread_id !== item.record
        );
        if (items.length !== listed.length) {
          dropped += 1;
          lastAt = Date.now();
        }
        const total = (read.total ?? listed.length) - (listed.length - items.length);
        await route.fulfill({ json: { ...read, items, total }, response });
      }
    );
  }
  const settled = async (needed: string | undefined) => {
    const from = Date.now();
    if (needed !== undefined) {
      await expect.poll(() => paths.length + dropped, { message: needed }).toBeGreaterThan(0);
    }
    await expect
      .poll(() => Date.now() - Math.max(lastAt, from) > READS_QUIET_MS, {
        message: "the refused reads went quiet",
        timeout: 30_000,
      })
      .toBe(true);
  };
  return { dropped: () => dropped, paths, settled };
}

async function drawnState(page: Page, frame: Locator, item: Item) {
  const frameCount = await frame.count();
  const inFrame = frameCount === 0 ? undefined : frame.first();
  return {
    alerts: inFrame === undefined ? [] : await inFrame.getByRole("alert").allInnerTexts(),
    frame:
      inFrame === undefined
        ? ""
        : (await inFrame.innerText()).replace(/\s+/g, " ").replace(/Board rank[^.]*\./, ""),
    heading: await page
      .getByRole("heading", { level: 1 })
      .allInnerTexts()
      .then((texts) => texts.join(" / ")),
    pageAlerts: await page.getByRole("alert").allInnerTexts(),
    privateInFrame: inFrame === undefined ? 0 : await visible(inFrame.getByText(item.text)).count(),
    privateOnPage: await visible(page.getByText(item.text)).count(),
    statuses: (await page.getByRole("status").allInnerTexts()).filter((text) => text !== ""),
  };
}

const readKinds: readonly Kind[] = ["question", "thread"];

for (const surface of surfaces) {
  for (const kind of readKinds) {
    for (const status of statuses) {
      const inInbox = surface.place !== "threads";
      const title =
        kind === "question" && inInbox
          ? `refused read: a question whose issue reads answer ${status} in ${surface.name} draws its question from the Inbox read as main does, and no message in its card gives a reason the server did not give${surface.tag}`
          : `refused read: a ${kind} whose own reads answer ${status} in ${surface.name} draws none of its words and says why${surface.tag}`;
      // SLOW(>=2s): a seeded item opened with its reads refused until they go quiet.
      test(title, async ({ page }) => {
        const item = await seeds[kind]();
        const { reason } = refusals[status];
        const refused = await refuseReads(page, item, status, {
          dropRow: false,
          keepIssue: !inInbox,
        });
        await surface.open(page, item);
        const frame = surface.frame(page, item);
        await refused.settled(undefined);
        const state = await drawnState(page, frame, item);
        note("A1", title, { refused: refused.paths, ...state });
        if (kind === "question" && inInbox) {
          await expect(visible(frame.getByText(QUESTION))).toBeVisible();
          for (const text of state.alerts) {
            expect(text, "a message in the card names a reason the server did not give").toContain(
              reason
            );
          }
          return;
        }
        await expect(visible(page.getByText(item.text)), "the item's words stay drawn").toHaveCount(
          0
        );
        await expect(
          page.getByText(inInbox ? THREAD_UNREAD : THREADS_UNREAD).first(),
          "a message says the item could not load"
        ).toBeVisible();
        await expect(page.locator("body"), "the message says why").toContainText(reason);
      });
    }
  }
}

for (const surface of surfaces) {
  for (const kind of readKinds) {
    for (const status of statuses) {
      const told =
        surface.place === "threads"
          ? "takes its words away as main does"
          : "tells the reader it left the Inbox and keeps the draft under the focus";
      const title = `access taken away: a ${kind} open with a half-typed ${kind === "question" ? "answer" : "reply"} whose reads then answer ${status} in ${surface.name} ${told}${surface.tag}`;
      // SLOW(>=2s): a seeded item opened, its access taken away, a live event and reads again.
      test(title, async ({ page }) => {
        const item = await seeds[kind]();
        await surface.open(page, item);
        const frame = surface.frame(page, item);
        await expect(visible(frame.getByText(item.text))).toBeVisible();
        if (kind === "question") {
          await frame.getByRole("radio", { exact: true, name: "Yes" }).check();
        }
        const box =
          kind === "question"
            ? frame.getByLabel("Your answer")
            : frame.getByRole("textbox", { name: "Reply" });
        await box.fill(HALF);
        const refused = await refuseReads(page, item, status, { dropRow: true, keepIssue: false });
        await patchIssue(item.key, { title: MOVED });
        await page.evaluate(() => {
          document.dispatchEvent(new Event("visibilitychange"));
          window.dispatchEvent(new Event("focus"));
        });
        await refused.settled("the page read the item or the Inbox again");
        const state = await drawnState(page, frame, item);
        note("A2", title, {
          dropped: refused.dropped(),
          refused: refused.paths,
          ...state,
          boxCount: await box.count(),
          focus: await focusNow(page, frame, item),
          listed: await page.locator(`[data-inbox-row="${item.rowId}"]`).count(),
        });
        if (surface.place === "threads") {
          await expect(
            visible(page.getByText(item.text)),
            "the item's words stay drawn"
          ).toHaveCount(0);
          await expect(
            page.getByRole("heading", { level: 1, name: ISSUE_GONE[status] }),
            "the page says the issue cannot be read"
          ).toBeVisible();
          return;
        }
        await expect(page.getByText(LEFT).first(), "the reader is told").toBeVisible();
        await expect(box, "the half-typed text is kept").toHaveValue(HALF);
        await expect(box, "the focus stays in the box").toBeFocused();
        await expect(visible(frame.getByText(item.text))).toBeVisible();
        if (surface.place === "drawer") {
          await expect(frame.getByText(LEFT), "the drawer's card says it left").toBeVisible();
          await box.blur();
          if (kind === "thread") {
            await expect(frame, "the card goes once the focus leaves it").toHaveCount(0);
            await expect(drawer(page).getByText(item.text)).toHaveCount(0);
            return;
          }
          await page.evaluate(() => window.dispatchEvent(new Event("focus")));
          await refused.settled(undefined);
          await expect(frame.getByText(LEFT), "the card stays with its draft").toBeVisible();
          await expect(box, "the half-typed answer is kept").toHaveValue(HALF);
        } else {
          await expect(
            page.locator(`[data-inbox-row="${item.rowId}"]`),
            "the row left the list"
          ).toHaveCount(0);
        }
      });
    }
  }
}
