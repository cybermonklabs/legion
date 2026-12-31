import { mkdirSync, writeFileSync } from "node:fs";

import { getArtifact, getAsk } from "./api";
import { type AskTodaySeed, type MainHolds, mainHolds, READER, seedAskToday } from "./dashboard-seed";
import { threadsPath } from "./issue-page-threads";
import { expect, type Locator, type Page, test } from "./test";

const OUT = `${process.env.CS66_PICS ?? "/tmp/cs66-pics"}/approve`;

test.use({ signedIn: READER });

let holds: MainHolds | undefined;
test.beforeAll(async () => {
  holds = await mainHolds();
});

async function seed(): Promise<AskTodaySeed> {
  if (holds === undefined) throw new Error("no holds");
  return seedAskToday(holds);
}

function save(name: string, value: unknown): void {
  mkdirSync(OUT, { recursive: true });
  writeFileSync(`${OUT}/${name}.json`, `${JSON.stringify(value, null, 1)}\n`);
}

interface Write {
  method: string;
  path: string;
  body: string | null;
  status?: number;
  response?: string;
}

function recordWrites(page: Page): Write[] {
  const writes: Write[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" || !url.pathname.startsWith("/api/")) return;
    writes.push({ body: request.postData(), method: request.method(), path: url.pathname + url.search });
  });
  page.on("response", async (response) => {
    const request = response.request();
    const url = new URL(request.url());
    if (request.method() === "GET" || !url.pathname.startsWith("/api/")) return;
    const write = writes.find((one) => one.path === url.pathname + url.search && one.status === undefined);
    if (write === undefined) return;
    write.status = response.status();
    write.response = (await response.text().catch(() => "")).slice(0, 600);
  });
  return writes;
}

async function open(page: Page, data: AskTodaySeed): Promise<Locator> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(`${threadsPath(data.key, data.asks.approval.id)}?threads=1`);
  const card = page.locator("#issue-threads-panel").getByTestId(`ask-${data.asks.approval.id}`);
  await expect(card).toBeVisible({ timeout: 20_000 });
  const review = page.locator('[data-sidebar-group="Review"]');
  await expect(review.locator("[data-approval-loading]")).toHaveCount(0, { timeout: 20_000 });
  return card;
}

async function describe(control: Locator): Promise<Record<string, unknown>> {
  const aria = await control.ariaSnapshot().catch((error: Error) => `(no snapshot: ${error.message})`);
  const where = await control.evaluate((element) => {
    const attrs = (node: Element | null) => {
      const found: Record<string, string> = {};
      for (let at = node, depth = 0; at !== null && depth < 8; at = at.parentElement, depth += 1) {
        for (const attr of Array.from(at.attributes)) {
          if (/artifact|version|ask|approval|document|request|sidebar-group|testid/i.test(attr.name)) {
            found[`${depth}:${at.tagName.toLowerCase()} ${attr.name}`] = attr.value.slice(0, 120);
          }
        }
      }
      return found;
    };
    const group = element.closest("[data-sidebar-group]")?.getAttribute("data-sidebar-group") ?? null;
    const card = element.closest('[data-testid^="ask-"]')?.getAttribute("data-testid") ?? null;
    const head = element.closest("[data-ask-card-head]") !== null;
    const header = element.closest("[data-issue-header]") !== null;
    const panel = element.closest("#issue-threads-panel") !== null;
    const box = element.getBoundingClientRect();
    return {
      attributes: attrs(element),
      box: { height: Math.round(box.height), width: Math.round(box.width), x: Math.round(box.x), y: Math.round(box.y) },
      card,
      checked: (element as HTMLInputElement).checked ?? null,
      disabled: (element as HTMLButtonElement).disabled ?? null,
      group,
      head,
      header,
      panel,
      tag: element.tagName.toLowerCase(),
      text: (element.textContent ?? "").trim().slice(0, 80),
      type: element.getAttribute("type"),
    };
  });
  return { aria, ...where };
}

async function controls(page: Page): Promise<Record<string, unknown>[]> {
  const found: Record<string, unknown>[] = [];
  for (const role of ["button", "radio", "menuitem", "link"] as const) {
    const all = page.getByRole(role, { name: /approv/i });
    const count = await all.count();
    for (let index = 0; index < count; index += 1) {
      found.push({ role, ...(await describe(all.nth(index))) });
    }
  }
  return found;
}

async function state(data: AskTodaySeed): Promise<Record<string, unknown>> {
  const ask = (await getAsk(data.asks.approval.id)) as Record<string, unknown>;
  const artifact = (await getArtifact(data.specArtifactId)) as Record<string, unknown>;
  return {
    askRaw: JSON.stringify(ask).slice(0, 900),
    artifactApprovalRaw: JSON.stringify(artifact.approval ?? artifact).slice(0, 600),
    ask: { answer: ask.answer ?? null, id: ask.id, kind: ask.kind, state: ask.state, resolution: ask.resolution ?? null },
    artifact: { approval: artifact.approval ?? null, id: artifact.id, version: artifact.version ?? artifact.latest_version ?? null },
  };
}

test("cs66 approve trace: the Approve controls on the Threads tab at 1440 px", async ({ page }) => {
  test.setTimeout(240_000);
  const data = await seed();
  await open(page, data);
  mkdirSync(OUT, { recursive: true });
  await page.screenshot({ path: `${OUT}/threads-1440.png` });
  await page.locator('[data-sidebar-group="Review"]').scrollIntoViewIfNeeded();
  await page.screenshot({ path: `${OUT}/threads-1440-review-group.png` });
  save("controls", {
    approvalAsk: data.asks.approval,
    controls: await controls(page),
    issue: data.key,
    specArtifactId: data.specArtifactId,
    state: await state(data),
    url: page.url(),
  });
});

test("cs66 approve trace: one press of the sidebar's Approve", async ({ page }) => {
  test.setTimeout(240_000);
  const data = await seed();
  await open(page, data);
  const before = await state(data);
  const writes = recordWrites(page);
  const control = page.locator('[data-sidebar-group="Review"]').getByRole("button", { exact: true, name: "Approve" });
  const described = await describe(control);
  await control.click();
  await page.waitForTimeout(4_000);
  const dialog = page.getByRole("dialog");
  const dialogText = (await dialog.count()) > 0 ? (await dialog.first().innerText()).slice(0, 600) : null;
  await page.screenshot({ path: `${OUT}/after-sidebar-approve.png` });
  const card = page.locator("#issue-threads-panel").getByTestId(`ask-${data.asks.approval.id}`);
  save("press-sidebar", {
    after: await state(data),
    approvalAsk: data.asks.approval,
    before,
    cardAfter: (await card.count()) > 0 ? (await card.innerText()).slice(0, 600) : "(card gone)",
    control: described,
    dialogText,
    specArtifactId: data.specArtifactId,
    writes,
  });
});

test("cs66 approve trace: one press of the card's Approve", async ({ page }) => {
  test.setTimeout(240_000);
  const data = await seed();
  const card = await open(page, data);
  const before = await state(data);
  const radio = card.getByRole("radio", { name: /^Approve/ });
  const radioDescribed = await describe(radio);
  await radio.check();
  const send = card.getByRole("button", { exact: true, name: "Answer" });
  const sendDescribed = (await send.count()) > 0 ? await describe(send) : null;
  const buttonsAfterChoice = await card.getByRole("button").evaluateAll((all) =>
    all.map((one) => (one.getAttribute("aria-label") ?? one.textContent ?? "").trim()).filter(Boolean)
  );
  const writes = recordWrites(page);
  if (sendDescribed !== null) await send.click();
  await page.waitForTimeout(4_000);
  await page.screenshot({ path: `${OUT}/after-card-approve.png` });
  const review = page.locator('[data-sidebar-group="Review"]');
  save("press-card", {
    after: await state(data),
    approvalAsk: data.asks.approval,
    before,
    buttonsAfterChoice,
    radio: radioDescribed,
    reviewGroupAfter: (await review.innerText()).slice(0, 400),
    send: sendDescribed,
    specArtifactId: data.specArtifactId,
    writes,
  });
});
