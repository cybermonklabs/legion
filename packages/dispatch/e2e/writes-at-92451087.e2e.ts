/** @stack real each case presses the Inbox's real controls with real mouse, touch and keyboard input, and reads back from Dispatch's database which request received a write */
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import { KEPT_SEND_RESUME_MS } from "../web/src/features/writes/write-storage";
import {
  createAsk,
  createIssue,
  createProject,
  editArtifact,
  getAsk,
  latestVersion,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { drawer, peekTrigger } from "./inbox-drawer";
import { selectRow } from "./inbox-pane";
import { asSession } from "./inbox-threads";
import { keptWrites, outage, pendingWrites, runClockUntil } from "./keyed-writes";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";

const PROJECT = "WR";
const WORDS = "The clock section is wrong.";
const WIDTHS = [1440, 390] as const;
type Width = (typeof WIDTHS)[number];

interface Spot {
  readonly x: number;
  readonly y: number;
}

interface Item {
  readonly id: string;
  readonly title: string;
  readonly artifact?: string;
}

function log(record: Record<string, unknown>): void {
  console.log(`WR66 ${JSON.stringify(record)}`);
}

async function question(title: string): Promise<Item> {
  const issue = await createIssue({ assignee: "alice", force: true, project: PROJECT, title });
  const text = `Ship the ${title}?`;
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: text },
    asSession()
  );
  return { id: ask.id, title: text };
}

async function approval(title: string): Promise<Item> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: `# ${title}\n\nThe ledger moves to the mirror clock.\n`,
    title,
  });
  const opened = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "Ready to read." }, asSession())
  );
  return { artifact: issue.primary_artifact_id, id: opened.ask.id, title: opened.ask.question };
}

function lastNumber(out: string): number {
  const all = out.match(/\d+/g);
  return all === null ? -1 : Number(all[all.length - 1]);
}

async function server(item: Item): Promise<Record<string, unknown>> {
  const read = await getAsk(item.id);
  const answers = lastNumber(
    await sql(
      `select count(*) from events where type = 'ask.answered' and payload::text like '%${item.id}%'`
    )
  );
  const reviews =
    item.artifact === undefined
      ? undefined
      : (
          await sql(
            `select coalesce(string_agg(version::text || ':' || state, ',' order by created_at), 'none') from artifact_reviews where artifact_id = '${item.artifact}'`
          )
        ).trim();
  return {
    answers,
    id: item.id,
    replies: (read.replies ?? []).map(({ body }) => body),
    reviews,
    state: read.ask.state,
    title: item.title,
  };
}

function watch(page: Page): Record<string, unknown>[] {
  const seen: Record<string, unknown>[] = [];
  const started = Date.now();
  page.on("response", (response) => {
    const request = response.request();
    const url = new URL(request.url());
    if (request.method() === "GET" || !url.pathname.startsWith("/api/v1/")) return;
    if (url.pathname.endsWith("/read") || url.pathname.includes("/me/")) return;
    seen.push({
      at: Date.now() - started,
      body: (request.postData() ?? "").slice(0, 200),
      method: request.method(),
      path: url.pathname,
      status: response.status(),
    });
  });
  page.on("requestfailed", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" || !url.pathname.startsWith("/api/v1/")) return;
    seen.push({
      at: Date.now() - started,
      body: (request.postData() ?? "").slice(0, 200),
      method: request.method(),
      path: url.pathname,
      status: `failed: ${request.failure()?.errorText ?? "?"}`,
    });
  });
  return seen;
}

async function centre(control: Locator, along = 0.5): Promise<Spot> {
  await expect(control).toBeVisible();
  const box = await control.boundingBox();
  if (box === null) throw new Error("the control has no box");
  return { x: box.x + box.width * along, y: box.y + box.height / 2 };
}

async function pressAt(page: Page, width: Width, spot: Spot): Promise<void> {
  if (width === 390) await page.touchscreen.tap(spot.x, spot.y);
  else await page.mouse.click(spot.x, spot.y);
}

function describeAt(page: Page, spot: Spot | "focus"): Promise<string> {
  return page.evaluate((at) => {
    const element =
      at === "focus"
        ? document.activeElement === document.body
          ? null
          : document.activeElement
        : document.elementFromPoint(at.x, at.y);
    if (element === null) return at === "focus" ? "body" : "nothing";
    const control = element.closest(
      "button, a, input, textarea, select, [role=button], [role=radio], [role=combobox]"
    );
    const holder = element.closest("[data-ask-card], [data-pending-write], [data-inbox-row]");
    const shown = control ?? element;
    const name = (shown.getAttribute("aria-label") ?? shown.textContent ?? "").trim().slice(0, 50);
    const where =
      holder === null
        ? "no item"
        : Array.from(holder.attributes)
            .filter((attr) =>
              ["data-ask-card", "data-pending-write", "data-inbox-row"].includes(attr.name)
            )
            .map((attr) => `${attr.name}=${attr.value}`)
            .join(" ");
    const off = shown.getAttribute("aria-disabled") === "true" ? " (aria-disabled)" : "";
    return `${shown.tagName.toLowerCase()} "${name}"${off} in ${where}`;
  }, spot);
}

async function tabTo(page: Page, name: string): Promise<boolean> {
  for (let step = 0; step < 10; step += 1) {
    const now = await page.evaluate(() => {
      const active = document.activeElement;
      return (active?.getAttribute("aria-label") ?? active?.textContent ?? "").trim();
    });
    if (now === name) return true;
    await page.keyboard.press("Tab");
  }
  return false;
}

async function inListOrder(rows: Locator, items: readonly Item[]): Promise<Item[]> {
  for (const item of items) {
    await expect(rows.and(rows.page().locator(`[data-inbox-row="${item.id}"]`))).toHaveCount(1);
  }
  const order = await rows.evaluateAll((all) =>
    all.map((row) => row.getAttribute("data-inbox-row") ?? "")
  );
  return [...items].sort((a, b) => order.indexOf(a.id) - order.indexOf(b.id));
}

function cardOf(page: Page, id: string): Locator {
  return page.locator(`[data-ask-card="${id}"]`).first();
}

async function shows(locator: Locator): Promise<string> {
  if ((await locator.count()) === 0) return "(not drawn)";
  return (await locator.innerText().catch(() => "(unreadable)")).replace(/\s+/g, " ").slice(0, 400);
}

async function pendingText(page: Page): Promise<string> {
  const region = pendingWrites(page);
  if ((await region.count()) === 0 || !(await region.isVisible())) return "(not shown)";
  return shows(region);
}

const listRows = (page: Page) => page.locator("[data-inbox-row]");

/** What the card draws as its version: the head's "spec.md vN", the question's "(version N)" and the picker's name. */
async function drawn(page: Page, card: Locator): Promise<Record<string, string>> {
  const text = await shows(card);
  const picker = card.getByRole("combobox", { name: /^Version/ }).first();
  return {
    head: /spec\.md v(\d+)/.exec(text)?.[0] ?? "(none)",
    picker:
      (await picker.count()) === 0
        ? "(none)"
        : ((await picker.getAttribute("aria-label").catch(() => null)) ??
          (await picker.innerText().catch(() => "(unreadable)"))),
    question: /\(version \d+\)/.exec(text)?.[0] ?? "(none)",
    refusal: /This question changed[^.]*\.|Nothing was approved[^.]*\.|Your answer was not saved[^.]*\./.exec(text)?.[0] ?? "",
    focus: await describeAt(page, "focus"),
  };
}

/** Answers both questions in the Inbox with real clicks; at 390 px the reading view goes back to the list after each. */
async function answerBoth(page: Page, width: Width, items: readonly Item[]): Promise<void> {
  for (const item of items) {
    await selectRow(page, item.id);
    const card = cardOf(page, item.id);
    await card.getByRole("radio", { name: "Ship" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    if (width === 390) await page.goBack();
  }
}

for (const width of WIDTHS) {
  test.describe(`at ${width} px`, () => {
    test.use(
      width === 390
        ? { hasTouch: true, isMobile: true, viewport: { height: 664, width: 390 } }
        : { hasTouch: true, viewport: { height: 900, width: 1440 } }
    );

    for (const how of ["pointer", "Enter"] as const) {
      for (const after of [0, 1_200] as const) {
        test(`case 1: Cancel of Request changes by ${how}, then the same ${how} ${after === 0 ? "at once" : "after 1.2 s"}`, async ({
          page,
        }) => {
          test.setTimeout(120_000);
          await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
          const asked = [await approval("Ledger"), await approval("Mirror")];
          const seen = watch(page);
          await page.goto("/");
          const [first, next] = await inListOrder(listRows(page), asked);
          if (first === undefined || next === undefined) throw new Error("two items");
          await selectRow(page, first.id);
          const card = cardOf(page, first.id);
          await card.getByRole("button", { exact: true, name: "Request changes" }).click();
          await card.getByRole("textbox", { name: "Reason (required)" }).click();
          await page.keyboard.type(WORDS);
          const cancel = card.getByRole("button", { exact: true, name: "Cancel" });
          const spot = await centre(cancel, 0.25);
          let reached = true;
          if (how === "pointer") await pressAt(page, width, spot);
          else {
            reached = await tabTo(page, "Cancel");
            await page.keyboard.press("Enter");
          }
          const afterCancel = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
          if (after > 0) await page.waitForTimeout(after);
          const atSecond = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
          if (how === "pointer") await pressAt(page, width, spot);
          else await page.keyboard.press("Enter");
          await page.waitForTimeout(3_000);
          log({
            afterCancel,
            atSecond,
            case: "1 Cancel of Request changes",
            end: { focus: await describeAt(page, "focus"), shows: await shows(cardOf(page, first.id)) },
            first: await server(first),
            input: how === "pointer" ? (width === 390 ? "tap" : "mouse") : "Enter",
            next: await server(next),
            reachedCancelByTab: reached,
            second: after === 0 ? "at once" : "after 1.2 s",
            width,
            writes: seen,
          });
        });
      }
    }

    for (const after of [0, 1_200] as const) {
      test(`case 1: Cancel pressed while Send request for changes is under way, then the same spot ${after === 0 ? "at once" : "after 1.2 s"}`, async ({
        page,
      }) => {
        test.setTimeout(120_000);
        await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
        const asked = [await approval("Ledger"), await approval("Mirror")];
        const seen = watch(page);
        let held = false;
        await page.route("**/api/v1/asks/*/answer", async (route) => {
          if (route.request().method() === "POST" && !held) {
            held = true;
            await page.waitForTimeout(700).catch(() => undefined);
          }
          await route.fallback().catch(() => undefined);
        });
        await page.goto("/");
        const [first, next] = await inListOrder(listRows(page), asked);
        if (first === undefined || next === undefined) throw new Error("two items");
        await selectRow(page, first.id);
        const card = cardOf(page, first.id);
        await card.getByRole("button", { exact: true, name: "Request changes" }).click();
        await card.getByRole("textbox", { name: "Reason (required)" }).click();
        await page.keyboard.type(WORDS);
        const spot = await centre(card.getByRole("button", { exact: true, name: "Cancel" }));
        const sendSpot = await centre(
          card.getByRole("button", { exact: true, name: "Send request for changes" })
        );
        await pressAt(page, width, sendSpot);
        await page.waitForTimeout(100);
        const atCancel = await describeAt(page, spot);
        await pressAt(page, width, spot);
        const afterCancel = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
        if (after > 0) await page.waitForTimeout(after);
        const atSecond = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
        await pressAt(page, width, spot);
        await page.waitForTimeout(3_000);
        log({
          afterCancel,
          atCancel,
          atSecond,
          case: "1 Cancel while Send request for changes is under way",
          end: {
            first: await shows(cardOf(page, first.id)),
            focus: await describeAt(page, "focus"),
            next: await shows(cardOf(page, next.id)),
          },
          first: await server(first),
          input: width === 390 ? "tap" : "mouse",
          next: await server(next),
          second: after === 0 ? "at once" : "after 1.2 s",
          width,
          writes: seen,
        });
      });
    }

    for (const after of [0, 1_200] as const) {
      test(`case 1: Stop trying on the card's Approve under way, then the same press ${after === 0 ? "at once" : "after 1.2 s"}`, async ({
        page,
      }) => {
        test.setTimeout(180_000);
        await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
        const asked = [await approval("Ledger"), await approval("Mirror")];
        const seen = watch(page);
        const network = await outage(page, "**/api/v1/asks/*/answer", "POST");
        await page.goto("/");
        const [first, next] = await inListOrder(listRows(page), asked);
        if (first === undefined || next === undefined) throw new Error("two items");
        await selectRow(page, first.id);
        const approve = cardOf(page, first.id).getByRole("button", { exact: true, name: "Approve" });
        await expect(approve).not.toHaveAttribute("aria-disabled", "true");
        await approve.click();
        const stop = page.getByRole("button", { exact: true, name: "Stop trying" }).first();
        await expect(stop).toBeVisible({ timeout: SEND_DEADLINE_MS + 15_000 });
        const spot = await centre(stop);
        const stopIn = await describeAt(page, spot);
        await pressAt(page, width, spot);
        const afterStop = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
        if (after > 0) await page.waitForTimeout(after);
        const atSecond = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
        await pressAt(page, width, spot);
        await page.waitForTimeout(1_500);
        const beforeNetwork = { first: await server(first), next: await server(next) };
        network.end();
        await page.waitForTimeout(8_000);
        log({
          afterStop,
          atSecond,
          beforeNetwork,
          case: "1 Stop trying on the card",
          end: {
            focus: await describeAt(page, "focus"),
            pending: await pendingText(page),
            shows: await shows(cardOf(page, first.id)),
          },
          first: await server(first),
          input: width === 390 ? "tap" : "mouse",
          next: await server(next),
          second: after === 0 ? "at once" : "after 1.2 s",
          stopIn,
          width,
          writes: seen,
        });
      });
    }

    for (const control of ["Discard", "Stop trying"] as const) {
      for (const after of [0, 1_200] as const) {
        test(`case 1: ${control} in Pending changes, then the same press ${after === 0 ? "at once" : "after 1.2 s"}`, async ({
          page,
        }) => {
          test.setTimeout(180_000);
          await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
          const asked = [await question("ledger"), await question("mirror")];
          const seen = watch(page);
          let blocked = true;
          await page.route("**/api/v1/asks/*/answer", (route) =>
            blocked && route.request().method() === "POST"
              ? route.abort("internetdisconnected")
              : route.fallback()
          );
          await page.clock.install();
          await page.goto("/");
          const items = await inListOrder(listRows(page), asked);
          await answerBoth(page, width, items);
          await expect.poll(() => keptWrites(page)).toBe(2);
          // Discard stands on a row whose send a reload cut and that waits for Retry; Stop trying on
          // a row whose send went on after the reload and is late.
          if (control === "Discard") await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
          await page.goto("/settings");
          await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
          const rows = pendingWrites(page).locator("[data-pending-write]");
          const buttons = rows.getByRole("button", { exact: true, name: control });
          if (control === "Stop trying") {
            await runClockUntil(page, expect(buttons).toHaveCount(2, { timeout: 90_000 }));
          } else {
            await expect(buttons).toHaveCount(2);
          }
          const before = await pendingText(page);
          const rowIds = await rows.evaluateAll((all) =>
            all.map((row) => row.getAttribute("data-pending-write") ?? "")
          );
          // A row waiting for Retry sends nothing by itself, so the network opens first: a press that
          // reaches a Retry then reaches Dispatch. A late row would land by itself, so it opens after.
          if (control === "Discard") blocked = false;
          const spot = await centre(buttons.first());
          await pressAt(page, width, spot);
          const afterFirst = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
          if (after > 0) await page.waitForTimeout(after);
          const atSecond = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot) };
          await pressAt(page, width, spot);
          const afterSecond = { focus: await describeAt(page, "focus"), under: await describeAt(page, spot), pending: await pendingText(page) };
          blocked = false;
          await page.waitForTimeout(2_000);
          // A send still going may wait out a step of its back-off before it tries again.
          await page.clock.runFor(20_000);
          await page.waitForTimeout(3_000);
          log({
            afterFirst,
            afterSecond,
            atSecond,
            before,
            case: `1 ${control} in Pending changes`,
            end: {
              focus: await describeAt(page, "focus"),
              kept: await keptWrites(page),
              pending: await pendingText(page),
            },
            input: width === 390 ? "tap" : "mouse",
            items: await Promise.all(items.map(server)),
            rowIds,
            second: after === 0 ? "at once" : "after 1.2 s",
            width,
            writes: seen,
          });
        });
      }
    }

    for (const nextKind of ["approval", "approval with Approve picked", "question with a draft"] as const) {
      for (const second of ["again at once", "held down"] as const) {
        test(`case 2: drawer, Ctrl+Enter answers the first, then Ctrl+Enter ${second}, the next being a ${nextKind}`, async ({
          page,
        }) => {
          test.setTimeout(120_000);
          await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
          const nextItem = nextKind === "question with a draft" ? await question("mirror") : await approval("Mirror");
          await page.waitForTimeout(50);
          const firstItem = await question("ledger");
          const seen = watch(page);
          await page.goto("/agents");
          await peekTrigger(page).click();
          const list = drawer(page);
          const rows = list.locator("[data-inbox-row]");
          const order = await inListOrder(rows, [firstItem, nextItem]);
          const row = (id: string) => list.locator(`[data-inbox-row="${id}"]`);
          if (nextKind === "question with a draft") {
            await row(nextItem.id).getByRole("radio", { name: "Hold" }).click();
          }
          if (nextKind === "approval with Approve picked") {
            await row(nextItem.id).getByRole("radio", { name: /^Approve/ }).click();
          }
          await row(firstItem.id).getByRole("radio", { name: "Ship" }).click();
          const draftRadio =
            nextKind === "question with a draft"
              ? row(nextItem.id).getByRole("radio", { name: "Hold" })
              : row(nextItem.id).getByRole("radio", { name: /^Approve/ });
          const picked = async () =>
            (await draftRadio.count()) === 0 ? "(no radio)" : String(await draftRadio.isChecked());
          const pickedBefore = await picked();
          const focusBefore = await describeAt(page, "focus");
          if (second === "again at once") {
            await page.keyboard.press("Control+Enter");
            await page.keyboard.press("Control+Enter");
          } else {
            await page.keyboard.down("Control");
            for (let beat = 0; beat < 10; beat += 1) {
              await page.keyboard.down("Enter");
              await page.waitForTimeout(33);
            }
            await page.keyboard.up("Enter");
            await page.keyboard.up("Control");
          }
          await page.waitForTimeout(3_000);
          const pickedAfter = await picked();
          const nextAfterPresses = await server(nextItem);
          const writesAtPresses = [...seen];
          const endAfterPresses = {
            focus: await describeAt(page, "focus"),
            next: await shows(row(nextItem.id)),
          };
          // The control: a meant answer on the next item must show up in the same count.
          await page.waitForTimeout(1_500);
          await draftRadio.click();
          await page.keyboard.press("Control+Enter");
          await page.waitForTimeout(3_000);
          log({
            case: "2 drawer Ctrl+Enter twice",
            control: {
              meant: "picked the next item's choice by a click, then Control+Enter",
              next: await server(nextItem),
              writes: seen.slice(writesAtPresses.length),
            },
            end: endAfterPresses,
            first: await server(firstItem),
            focusBefore,
            input: second === "again at once" ? "Control+Enter, Control+Enter" : "Control held, Enter held with repeats (10 keydowns, 33 ms apart)",
            next: nextAfterPresses,
            nextKind,
            order: order.map(({ id }) => id),
            orderAsMeant: order[0]?.id === firstItem.id,
            pickedAfter,
            pickedBefore,
            width,
            writes: writesAtPresses,
          });
        });
      }
    }

    const versionCases = [
      { press: "Approve", way: "Retry in the card" },
      { press: "Send request for changes", way: "Retry in the card" },
      { press: "Send request for changes", way: "a second press before version 5 is drawn" },
    ] as const;
    for (const { press, way } of versionCases) {
      test(`case 3: ${press} on version 4, version 5 saved, then ${way}`, async ({ page }) => {
        test.setTimeout(180_000);
        await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
        const issue = await createIssue({
          assignee: "alice",
          force: true,
          project: PROJECT,
          spec: "The plan.\n",
          title: "Versions",
        });
        const spec = issue.primary_artifact_id;
        for (const n of [2, 3, 4]) {
          await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: `plan ${n}` }] });
        }
        const startVersion = await latestVersion(spec);
        const opened = withOpenedAsk(await requestApproval(spec, {}, asSession()));
        const item: Item = { artifact: spec, id: opened.ask.id, title: opened.ask.question };
        const path = `/api/v1/asks/${item.id}/answer`;
        const network = await outage(page, `**${path}`, "POST");
        const seen = watch(page);
        await page.goto("/");
        await selectRow(page, item.id);
        const card = cardOf(page, item.id);
        const picker = card.getByRole("combobox", { name: /^Version/ }).first();
        const version = async () =>
          (await picker.count()) === 0
            ? "(no version picker)"
            : picker.evaluate(
                (element) =>
                  element.getAttribute("aria-label") ??
                  (element as HTMLSelectElement).selectedOptions?.[0]?.textContent ??
                  element.textContent ??
                  ""
              );
        const shownAtPress = await version();
        if (press === "Send request for changes") {
          await card.getByRole("button", { exact: true, name: "Request changes" }).click();
          await card.getByRole("textbox", { name: "Reason (required)" }).click();
          await page.keyboard.type(WORDS);
        }
        await card.getByRole("button", { exact: true, name: press }).click();
        const stop = page.getByRole("button", { exact: true, name: "Stop trying" }).first();
        await expect(stop).toBeVisible({ timeout: SEND_DEADLINE_MS + 10_000 });
        await stop.click();
        await page.waitForTimeout(1_000);
        const afterStop = { card: await shows(card), pending: await pendingText(page) };
        await editArtifact(
          spec,
          { ops: [{ find: "plan", op: "replace", with: "plan 5" }] },
          asSession()
        );
        await expect
          .poll(async () =>
            (await getAsk(item.id)).ask.approval?.documents?.map(({ version: number }) => number)
          )
          .toEqual([5]);
        network.end();
        await page.waitForTimeout(1_100);
        const retry =
          way === "Retry in Pending changes"
            ? pendingWrites(page).getByRole("button", { exact: true, name: "Retry" }).first()
            : card.getByRole("button", { exact: true, name: "Retry" }).first();
        const retryShown = (await retry.count()) > 0 && (await retry.isVisible());
        const firstAnswer = page
          .waitForResponse(
            (response) =>
              response.request().method() === "POST" && new URL(response.url()).pathname === path,
            { timeout: 15_000 }
          )
          .catch(() => null);
        let secondPress: Record<string, unknown> | undefined;
        if (way === "a second press before version 5 is drawn") {
          const send = card.getByRole("button", { exact: true, name: "Retry" }).first();
          await send.click();
          const refused = await firstAnswer;
          const atSecond = await version();
          const again = card.getByRole("button", { exact: true, name: "Send request for changes" });
          const againShown = (await again.count()) > 0;
          if (againShown) await again.click();
          secondPress = {
            firstAnswerStatus: refused?.status() ?? "no answer",
            firstAnswerBody: refused === null ? "" : (await refused.text()).slice(0, 200),
            pressedSendAgain: againShown,
            versionDrawnAtSecondPress: atSecond,
          };
        } else if (retryShown) {
          await retry.click();
        }
        const answered = way === "a second press before version 5 is drawn" ? null : await firstAnswer;
        await page.waitForTimeout(4_000);
        log({
          afterStop,
          answer:
            answered === null
              ? undefined
              : { body: (await answered.text()).slice(0, 200), status: answered.status() },
          case: "3 version changed, then Retry",
          end: { card: await shows(card), pending: await pendingText(page), version: await version() },
          input: "mouse clicks and typed words",
          item: await server(item),
          press,
          retryShown,
          secondPress,
          shownAtPress,
          startVersion,
          way,
          width,
          writes: seen,
        });
      });
    }

    async function versionFour(): Promise<{ item: Item; spec: string; startVersion: number }> {
      await createProject({ default_assignee: "alice", key: PROJECT, name: "Writes" });
      const issue = await createIssue({
        assignee: "alice",
        force: true,
        project: PROJECT,
        spec: "The plan.\n",
        title: "Versions",
      });
      const spec = issue.primary_artifact_id;
      for (const n of [2, 3, 4]) {
        await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: `plan ${n}` }] });
      }
      const startVersion = await latestVersion(spec);
      const opened = withOpenedAsk(await requestApproval(spec, {}, asSession()));
      return {
        item: { artifact: spec, id: opened.ask.id, title: opened.ask.question },
        spec,
        startVersion,
      };
    }

    async function versionFive(spec: string, item: Item): Promise<void> {
      await editArtifact(spec, { ops: [{ find: "plan", op: "replace", with: "plan 5" }] }, asSession());
      await expect
        .poll(async () =>
          (await getAsk(item.id)).ask.approval?.documents?.map(({ version: number }) => number)
        )
        .toEqual([5]);
    }

    for (const press of ["Approve", "Send request for changes"] as const) {
      test(`case 3: ${press} on version 4 cut by a reload, version 5 saved, then Retry in Pending changes`, async ({
        page,
      }) => {
        test.setTimeout(180_000);
        const { item, spec, startVersion } = await versionFour();
        const path = `/api/v1/asks/${item.id}/answer`;
        const network = await outage(page, `**${path}`, "POST");
        const seen = watch(page);
        await page.clock.install();
        await page.goto("/");
        await selectRow(page, item.id);
        const card = cardOf(page, item.id);
        const atPress = await drawn(page, card);
        if (press === "Send request for changes") {
          await card.getByRole("button", { exact: true, name: "Request changes" }).click();
          await card.getByRole("textbox", { name: "Reason (required)" }).click();
          await page.keyboard.type(WORDS);
        }
        await card.getByRole("button", { exact: true, name: press }).click();
        await expect.poll(() => keptWrites(page)).toBe(1);
        await page.clock.fastForward(KEPT_SEND_RESUME_MS + 1_000);
        await page.goto("/settings");
        await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
        const retry = pendingWrites(page)
          .locator("[data-pending-write]")
          .getByRole("button", { exact: true, name: "Retry" });
        await expect(retry).toHaveCount(1);
        const before = await pendingText(page);
        await versionFive(spec, item);
        network.end();
        const answered = page
          .waitForResponse(
            (response) =>
              response.request().method() === "POST" && new URL(response.url()).pathname === path,
            { timeout: 15_000 }
          )
          .catch(() => null);
        const spot = await centre(retry);
        await pressAt(page, width, spot);
        const answer = await answered;
        const answerRead =
          answer === null
            ? undefined
            : { body: (await answer.text().catch(() => "(unreadable)")).slice(0, 200), status: answer.status() };
        await page.waitForTimeout(2_000);
        const afterRetry = {
          focus: await describeAt(page, "focus"),
          pending: await pendingText(page),
          under: await describeAt(page, spot),
        };
        const serverAfterRetry = await server(item);
        await page.goto("/");
        await selectRow(page, item.id);
        await page.waitForTimeout(1_500);
        log({
          afterRetry,
          answer: answerRead,
          atPress,
          before,
          case: "3 version changed, then Retry",
          end: { card: await drawn(page, cardOf(page, item.id)), pending: await pendingText(page) },
          input: `${width === 390 ? "tap" : "mouse"} on Retry; clicks and typed words before`,
          item: await server(item),
          press,
          serverAfterRetry,
          startVersion,
          way: "Retry in Pending changes, the send cut by a reload",
          width,
          writes: seen,
        });
      });
    }

    for (const how of ["at one spot", "on the button where it then stands", "by Enter"] as const) {
    for (const lists of ["as they come", "the Inbox list's reread held 4 s"] as const) {
      test(`case 3: Send request for changes pressed twice at once ${how}, version 5 saved while version 4 is drawn, Inbox reads ${lists}`, async ({
        page,
      }) => {
        test.setTimeout(120_000);
        const { item, spec, startVersion } = await versionFour();
        const path = `/api/v1/asks/${item.id}/answer`;
        let holdLists = false;
        await page.route(`**${path}`, (route) => {
          if (route.request().method() === "POST" && lists !== "as they come") holdLists = true;
          return route.fallback();
        });
        await page.route(/\/api\/(v1\/inbox|v2\/me\/inbox)(\?|$)/, async (route) => {
          const url = route.request().url();
          if (holdLists && route.request().method() === "GET" && !url.includes("shape=counts")) {
            await page.waitForTimeout(4_000).catch(() => undefined);
          }
          await route.fallback().catch(() => undefined);
        });
        const seen = watch(page);
        await page.goto("/");
        await selectRow(page, item.id);
        const card = cardOf(page, item.id);
        await card.getByRole("button", { exact: true, name: "Request changes" }).click();
        await card.getByRole("textbox", { name: "Reason (required)" }).click();
        await page.keyboard.type(WORDS);
        const atStart = await drawn(page, card);
        await versionFive(spec, item);
        const atFirst = await drawn(page, card);
        const send = card.getByRole("button", { exact: true, name: "Send request for changes" });
        const spot = await centre(send);
        const answerTo = () =>
          page
            .waitForResponse(
              (response) =>
                response.request().method() === "POST" &&
                new URL(response.url()).pathname === path,
              { timeout: 8_000 }
            )
            .catch(() => null);
        const firstAnswer = answerTo();
        if (how === "by Enter") {
          if (!(await tabTo(page, "Send request for changes"))) throw new Error("Tab never reached Send");
          await page.keyboard.press("Enter");
        } else {
          await pressAt(page, width, spot);
        }
        const first = await firstAnswer;
        const againSpot = how === "on the button where it then stands" ? await centre(send) : spot;
        const atSecond = {
          ...(await drawn(page, card)),
          underSpot: how === "by Enter" ? "(Enter)" : await describeAt(page, againSpot),
        };
        const secondAnswer = answerTo();
        if (how === "by Enter") await page.keyboard.press("Enter");
        else await pressAt(page, width, againSpot);
        const second = await secondAnswer;
        await page.waitForTimeout(5_000);
        log({
          answers: [
            first === null ? "none" : `${first.status()} ${(await first.text()).slice(0, 120)}`,
            second === null ? "none" : `${second.status()} ${(await second.text()).slice(0, 120)}`,
          ],
          atFirst,
          atSecond,
          atStart,
          case: "3 version changed, then Retry",
          end: { card: await drawn(page, card), shows: await shows(card) },
          input: `${how === "by Enter" ? "Enter" : width === 390 ? "tap" : "mouse"} twice ${how}, the second as soon as the first answer came`,
          item: await server(item),
          press: "Send request for changes",
          startVersion,
          way: `twice at once ${how}, Inbox reads ${lists}`,
          width,
          writes: seen,
        });
      });
    }
    }
  });
}
