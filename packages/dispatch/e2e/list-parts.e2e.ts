/** @stack real measures the lists and the board from records this file seeds through Dispatch */
import { mkdirSync, writeFileSync } from "node:fs";
import type { Ask, Comment, Issue } from "../web/src/api/types";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createPriority,
  createProject,
  getIssue,
  mintAgentToken,
  patchIssue,
} from "./api";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { gotoIssue, openDetails } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { searchable } from "./search";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";

test.use({ actionTimeout: 20_000 });
import { asUser } from "./users";

let OUT = process.env.LW_OUT ?? "";

const DAY_MS = 24 * 60 * 60 * 1000;
const CLOCK_SPAN_MS = 3 * DAY_MS + 60 * 60 * 1000;

const HOLDERS = {
  inherits: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.observer,
    title: "Quartz builder",
  },
  own: {
    capabilities: ["aside", "btw", "steer"],
    roles: [],
    session_id: sessionIds.tester,
    title: "Lantern builder",
  },
} as const satisfies Record<string, FakeSession>;

const READER = "alice";

type Side = keyof typeof HOLDERS;
const SIDES: readonly Side[] = ["own", "inherits"];

const STATUS = {
  inherits: { status: "todo", words: "Todo" },
  own: { status: "in_progress", words: "In progress" },
} as const satisfies Record<Side, { status: string; words: string }>;

const LABELS = { inherits: ["gamma"], own: ["alpha", "beta"] } as const;


interface SeededThread {
  readonly root: Comment;
  readonly reply: Comment;
}

interface Seeded {
  readonly parent: Issue;
  readonly issues: Readonly<Record<Side, Issue>>;
  readonly asks: Readonly<Record<Side, Ask>>;
  readonly threads: Readonly<Record<Side, SeededThread>>;
  readonly clock: number;
}

async function seedSide(
  side: Side,
  key: string,
  token: string
): Promise<{ ask: Ask; thread: SeededThread }> {
  const holder = HOLDERS[side];
  await patchIssue(key, { status: STATUS[side].status });
  await claimIssue(key, {
    actor: { id: holder.session_id, kind: "session", origin: { session_title: holder.title } },
    as: "agent",
    token,
  });
  const ask = await createAsk(
    key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: `Ship the ${side} work now?`,
      urgency: "high",
    },
    asSession(holder)
  );
  const root = await createComment(key, { body: `How far is the ${side} work?` });
  const reply = await createComment(
    key,
    { body: `The ${side} work is half done.`, reply_to: root.id },
    asSession()
  );
  return { ask, thread: { reply, root } };
}

async function seedMatrix(): Promise<Seeded> {
  await setLiveSessions([HOLDERS.own, HOLDERS.inherits, THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ priority: 0, project: "CORE", title: "Harbor roadmap" });
  const own = await createIssue({
    labels: [...LABELS.own],
    priority: 1,
    project: "CORE",
    title: "Lantern rollout",
  });
  const inherits = await createIssue({
    labels: [...LABELS.inherits],
    parent: parent.key,
    project: "CORE",
    title: "Quartz migration",
  });
  const token = await mintAgentToken("list-parts", READER);
  const seededOwn = await seedSide("own", own.key, token);
  const seededInherits = await seedSide("inherits", inherits.key, token);
  const issues = { inherits: await getIssue(inherits.key), own: await getIssue(own.key) };
  const instants = [
    ...SIDES.flatMap((side) => [issues[side].created_at, issues[side].updated_at]),
    ...SIDES.flatMap((side) => issues[side].claim?.at ?? []),
    ...[seededOwn, seededInherits].flatMap(({ ask, thread }) => [
      ask.created_at,
      thread.reply.created_at,
    ]),
  ];
  return {
    asks: { inherits: seededInherits.ask, own: seededOwn.ask },
    clock: Math.max(...instants.map((at) => Date.parse(at))) + CLOCK_SPAN_MS,
    issues,
    parent: await getIssue(parent.key),
    threads: { inherits: seededInherits.thread, own: seededOwn.thread },
  };
}

const PARTS = {
  alert: '[role="alert"]',
  boardCard: '[data-list-part="issue-card"]',
  boardEmpty: "[data-board-column] .border-dashed",
  boardHead: '[data-testid="board-column-header"]',
  boardHeadLine: '[data-testid="board-column-header"] > div',
  blockedSign: '[data-details-property="Blocked by"] span[aria-hidden]',
  blockedLabel: '[data-details-property="Blocked by"] span[aria-hidden] + span',
  detailsRow: "[data-details-property]",
  holderChip: '[data-list-part="holder"]',
  inboxRow: "[data-inbox-row]",
  inboxRowInner: "[data-inbox-row] div:has(> [data-inbox-row-head])",
  laneHead: 'section[aria-label$=" lane"] > h2',
  priority: '[data-list-part="priority"]',
  priorityInner: '[data-list-part="priority"] span.inline-flex, [data-list-part="priority"] button',
  searchHead: '[id^="search-group-"]',
  status: '[data-list-part="status"]',
  table: '[data-testid="issues-table-scroll"], [data-testid="priorities-table-scroll"]',
  tableHead: '[data-testid="issues-table-scroll"] [role="row"]:has([role="columnheader"]), [data-testid="issues-table-scroll"] thead, [data-testid="priorities-table-scroll"] thead',
  tableRow: '[data-list-part="issue-row"], [data-testid="priorities-table-scroll"] tbody tr',
} as const;

async function read(page: Page): Promise<unknown> {
  return page.evaluate((parts) => {
    const round = (value: number) => Math.round(value * 100) / 100;
    return Object.fromEntries(
      Object.entries(parts).map(([name, selector]) => [
        name,
        [...document.querySelectorAll<HTMLElement>(selector)]
          .filter((it) => it.getClientRects().length > 0)
          .slice(0, 14)
          .map((it) => {
            const box = it.getBoundingClientRect();
            const css = getComputedStyle(it);
            return {
              box: [round(box.x), round(box.y), round(box.width), round(box.height)],
              cut: it.scrollWidth > it.clientWidth + 1 && css.overflowX !== "visible" && css.display !== "inline",
              font: `${css.fontSize}/${css.lineHeight} ${css.fontWeight}`,
              gap: css.gap,
              pad: css.padding,
              radius: css.borderRadius,
              scrollPad: css.scrollPaddingTop,
              text: (it.innerText ?? "").replace(/\s+/g, " ").slice(0, 60),
              transform: css.textTransform,
              form: it.getAttribute("data-list-form"),
              z: css.zIndex,
            };
          }),
      ])
    );
  }, PARTS);
}

test("list scale: read every changed place", async ({ browser }) => {
  test.setTimeout(1_500_000);
  if (OUT === "") OUT = test.info().outputDir;
  mkdirSync(OUT, { recursive: true });
  const seeded = await seedMatrix();
  await patchIssue(seeded.issues.inherits.key, { blocked_by: [seeded.issues.own.key] });
  const long = await createIssue({
    labels: ["alpha", "beta", "gamma"],
    priority: 2,
    project: "CORE",
    title: "A long title that takes more than one line on a card of the board and on a phone",
  });
  await createPriority({ owner: "alice", title: "Finish the first audit" });
  await createPriority({ owner: "bob", title: "Cut the review queue" });
  await searchable("Lantern", "issue", seeded.issues.own.key);
  const all: Record<string, unknown> = {};
  const failures: string[] = [];
  for (const width of [390, 1280]) {
    const phone = width < 768;
    const context = await asUser(browser, "alice", phone ? { hasTouch: true, isMobile: true, viewport: { height: 844, width } } : { viewport: { height: 900, width } });
    const issueContext = await asUser(browser, "alice", phone ? { hasTouch: true, isMobile: true, viewport: { height: 844, width } } : { viewport: { height: 900, width } });
    await withIssuePage(issueContext, "alice");
    const page = await context.newPage();
    const issues = await issueContext.newPage();
    const keep = async (place: string, of: Page) => {
      await of.waitForTimeout(400);
      for (const scheme of ["light", "dark"] as const) {
        await of.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
        await of.waitForTimeout(150);
        all[`${place} ${width} ${scheme}`] = await read(of);
        await of.screenshot({ path: `${OUT}/${place}-${width}-${scheme}.png` });
      }
      await of.emulateMedia({ colorScheme: "light" });
      writeFileSync(`${OUT}/read.json`, JSON.stringify(all, null, 1));
    };
    const step = async (name: string, run: () => Promise<void>) => {
      try {
        await run();
      } catch (error) {
        failures.push(`${name} ${width}: ${String(error).slice(0, 700)}`);
        await page.screenshot({ path: `${OUT}/failed-${name}-${width}.png` });
        await issues.screenshot({ path: `${OUT}/failed-${name}-${width}-new.png` });
      }
    };
    await step("issues", async () => {
    await page.goto("/projects/CORE");
    await page.getByRole("button", { exact: true, name: "List" }).click();
    await expect(page.getByTestId("issues-table-scroll")).toBeVisible();
    await expect(page.locator('[data-list-part="issue-row"]').first()).toBeVisible();
    await keep("issues", page);
    });
    await step("priorities", async () => {
    await page.goto("/priorities");
    await expect(page.getByTestId("priorities-table-scroll")).toBeVisible();
    await expect(page.getByText("Cut the review queue").first()).toBeVisible();
    await keep("priorities", page);
    });
    await step("board", async () => {
    await page.goto("/projects/CORE");
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await expect(page.locator('[data-list-part="issue-card"]').first()).toBeVisible();
    await keep("board", page);
    await page.locator("[data-board-column] .border-dashed").first().scrollIntoViewIfNeeded();
    await keep("board-empty", page);
    });
    await step("alert", async () => {
    await page.route("**/api/v1/issues/*", async (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      await route.fulfill({ body: JSON.stringify({ code: "INVALID", error: "refused" }), contentType: "application/json", status: 400 });
    });
    await page.locator('[data-list-part="issue-card"]').first().focus();
    await page.keyboard.press("Shift+L");
    await expect(page.getByRole("alert")).toBeVisible();
    await page.getByRole("alert").scrollIntoViewIfNeeded();
    await keep("board-alert", page);
    });
    await step("lanes", async () => {
    await page.unroute("**/api/v1/issues/*");
    await page.goto("/projects/CORE");
    await page.getByRole("button", { exact: true, name: "Board" }).click();
    await page.getByRole("button", { name: "Show lanes" }).click();
    await expect(page.getByRole("region", { name: "P0 lane" })).toBeVisible();
    await keep("lanes", page);
    await page.getByRole("button", { name: "Hide lanes" }).click();
    await page.getByRole("button", { exact: true, name: "List" }).click();
    });
    await step("inbox", async () => {
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
    await keep("inbox", page);
    await page.locator("[data-inbox-row] time").first().click();
    await keep("inbox-selected", page);
    });
    await step("threads", async () => {
    await page.goto(`${buildIssuePath({ key: seeded.issues.own.key, kind: "conversation" })}?threads=1`);
    await page.getByRole("tab", { name: "Threads" }).click();
    await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
    await keep("threads", page);
    });
    await step("issue", async () => {
    for (const [name, key] of [["own", seeded.issues.own.key], ["inherits", seeded.issues.inherits.key], ["long", long.key]] as const) {
      await page.goto(buildIssuePath({ key, kind: "issue" }));
      await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
      await expect(page.locator('[data-list-part="status"]').first()).toBeVisible();
      await keep(`today-${name}`, page);
      await gotoIssue(issues, buildIssuePath({ key, kind: "issue" }));
      await keep(`page-${name}`, issues);
      await openDetails(issues);
      await keep(`details-${name}`, issues);
    }
    });
    await step("search", async () => {
    await page.goto("/projects/CORE");
    await expect(page.getByRole("button", { exact: true, name: "Board" })).toBeVisible();
    await page.keyboard.press("Control+k");
    await page.getByRole("combobox", { name: "Search" }).fill("Lantern");
    await expect(page.locator('[id^="search-group-"]').first()).toBeVisible();
    await keep("search", page);
    });
    await context.close();
    await issueContext.close();
  }
  expect(failures.join("\n"), "PLACES").toBe("");
});
