import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { Browser, BrowserContext, Frame, Page, Response, TestInfo } from "@playwright/test";
import { baseUrl, createAsk, createIssue, createProject, devSignInPath } from "./api";
import {
  apiPinCookie,
  type DispatchProcess,
  pinnedTo,
  entryChunkOf,
  pagePinCookie,
  processPinCookie,
  responseAttributionHeader,
  webDistOf,
} from "./harness-processes";
import { expect, test } from "./test";

const origin = new URL(baseUrl).origin;
const drafts = "dispatch.draft:";
const noticeText = "This draft could not be saved in this tab. It stays on this page until you reload or switch readers.";
const orders = [["alice", "bob"], ["bob", "alice"]] as const;
type Send = { path: string; key: string | undefined; body: string | null };
type Reader = typeof orders[number][number];
const hash = (bytes: Buffer) => createHash("sha256").update(bytes).digest("hex");

async function fixtureContext(browser: Browser) {
  const context = await browser.newContext({ serviceWorkers: "block" });
  // Enable routing without replacing any content, so every observed entry response has network bytes.
  await context.route("**/assets/**", (route) => route.fallback());
  return context;
}

function report(info: TestInfo, phase: string, value: unknown) {
  console.log(`draft-legacy ${JSON.stringify({ case: info.title, phase, value })}`);
}

async function pin(context: BrowserContext, build: DispatchProcess) {
  await context.addCookies([processPinCookie, pagePinCookie, apiPinCookie].map((name) => ({ name, url: origin, value: build })));
}

async function showReader(page: Page, login: Reader) {
  await expect(page.getByText(`Signed in as ${login}`, { exact: true })).toBeVisible();
}

async function loginAtFixture(page: Page, login: Reader) {
  const route = new URL(devSignInPath(login), origin);
  const loginResponse = page.waitForResponse((response) => response.url() === route.href);
  await page.goto(route.href);
  const receipt = await loginResponse;
  expect(receipt.status()).toBe(302);
  await showReader(page, login);
  return { url: receipt.url(), status: receipt.status() };
}

async function identity(page: Page, login: Reader) {
  const response = await page.request.get(`${origin}/auth/whoami`);
  expect(response.status()).toBe(200);
  expect(await response.json()).toMatchObject({ login });
}

async function served(page: Page, build: DispatchProcess, go: () => Promise<Response | null>) {
  const expectedEntry = entryChunkOf(webDistOf(build));
  const asset = page.waitForResponse((response) => response.url() === `${origin}${expectedEntry}`);
  const document = await go();
  expect(document?.status()).toBe(200);
  const attribution = JSON.parse((await document?.headerValue(responseAttributionHeader)) ?? "null");
  expect(attribution).toMatchObject({ process: build });
  await expect(page.locator('head script[type="module"][src^="/assets/"]')).toHaveAttribute("src", expectedEntry);
  const loaded = await asset;
  expect(loaded.status()).toBe(200);
  const digest = hash(await loaded.body());
  expect(digest).toBe(hash(readFileSync(join(webDistOf(build), expectedEntry))));
  return { attribution, page: document?.url(), entry: loaded.url(), sha256: digest };
}

function rowBytes(page: Page, key: string) {
  return page.evaluate(({ key, prefix }) => {
    const matching = (storage: Storage) => Object.fromEntries(Object.entries(storage).filter(([name]) =>
      name.startsWith(prefix) || name.includes(key),
    ));
    return { session: matching(sessionStorage), local: matching(localStorage) };
  }, { key, prefix: drafts });
}

function bytes(key: string, login: Reader, text: string) {
  const raw = JSON.stringify({ held: false, other: false, selected: [], questionBack: "", login, text, version: 1 });
  return { session: { [key]: raw }, local: {} };
}

const empty = { session: {}, local: {} };

async function fixture() {
  await createProject({ key: "DRAFT", name: "Disposable draft proof" }, { process: "a" });
  const issue = await createIssue({ project: "DRAFT", title: "Draft kept at one ask address" }, { process: "a" });
  const ask = await createAsk(issue.key, { question: "Draft answer for this issue?" }, {
    actor: { kind: "session", id: "e2e-draft-legacy" },
    as: "agent",
    process: "a",
  });
  return { id: ask.id, path: `${origin}/issues/${issue.key}/conversation`, key: `${drafts}answer:${ask.id}` };
}

const answer = (page: Page, id: string) => page.getByTestId("main-content").getByTestId(`ask-${id}`).locator("[data-ask-answer]");
const note = (page: Page) => page.getByTestId("drafts-not-kept");

function watchSends(context: BrowserContext, id: string) {
  const posts: Send[] = [];
  context.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() !== "POST" || !path.includes(`/asks/${id}/answer`)) return;
    posts.push({ path, key: request.headers()["idempotency-key"], body: request.postData() });
  });
  return posts;
}

async function noSend(tab: Page, id: string, posts: Send[]) {
  for (const process of ["a", "b"] as const) {
    const response = await tab.request.get(`${origin}/api/v1/asks/${id}`, { headers: pinnedTo(process) });
    expect(response.status()).toBe(200);
    const attribution = JSON.parse(response.headers()[responseAttributionHeader.toLowerCase()] ?? "null");
    expect(attribution).toMatchObject({ process });
    expect(await response.json()).toMatchObject({ ask: { id }, answers: [] });
  }
  expect(posts).toEqual([]);
}

async function switchReader(tab: Page, signer: Page, login: Reader, info: TestInfo) {
  let navigated = false;
  const navigatedMain = (frame: Frame) => {
    if (frame === tab.mainFrame()) navigated = true;
  };
  const refreshed = tab.waitForResponse((response) => new URL(response.url()).pathname === "/auth/whoami" && response.status() === 200);
  tab.on("framenavigated", navigatedMain);
  try {
    const receipt = await loginAtFixture(signer, login);
    expect(await (await refreshed).json()).toMatchObject({ login });
    await showReader(tab, login);
    expect(navigated).toBe(false);
    report(info, "broadcast switch", { ...receipt, login, unchangedPage: tab.url() });
  } finally {
    tab.off("framenavigated", navigatedMain);
  }
}

for (const [first, second] of orders) {
  test(`legacy draft: v51.8.5 writes, candidate switches ${first} to ${second} and back`, async ({ browser }, info) => {
    test.setTimeout(90_000);
    const { id, path, key } = await fixture();
    const context = await fixtureContext(browser);
    const posts = watchSends(context, id);
    try {
      await pin(context, "b");
      const signer = await context.newPage();
      report(info, "sign in", await loginAtFixture(signer, first));
      const tab = await context.newPage();
      tab.on("dialog", (dialog) => void dialog.accept());
      report(info, "v51.8.5 writer assets", await served(tab, "b", () => tab.goto(path)));
      await showReader(tab, first);
      const box = answer(tab, id);
      await expect(box).toHaveValue("");
      const original = `Original unsent ${first} answer Ω\n\nSecond paragraph.`;
      const competing = "Unsent replacement from the other reader é.";
      await box.fill(original);
      await expect(box).toHaveValue(original);
      const kept = bytes(key, first, original);
      await expect.poll(() => rowBytes(tab, key)).toEqual(kept);
      report(info, "v51.8.5 original", await rowBytes(tab, key));
      await noSend(tab, id, posts);

      const control = process.env.DRAFT_LEGACY_CONTROL === "1";
      const readerBuild = control ? "b" : "a";
      await pin(context, readerBuild);
      report(info, "same-tab reader assets", await served(tab, readerBuild, () => tab.reload()));
      await showReader(tab, first);
      await expect(box).toHaveValue(original);
      await expect.poll(() => rowBytes(tab, key)).toEqual(kept);

      await switchReader(tab, signer, second, info);
      await expect(box).toHaveValue("");
      await expect(tab.locator("body")).not.toContainText(original.split("\n")[0]);
      const afterSwitch = await rowBytes(tab, key);
      report(info, "foreign reader before typing", { row: afterSwitch, visibleAnswer: await box.inputValue() });
      if (control) {
        expect(afterSwitch).toEqual(empty);
        expect(() => expect(afterSwitch).toEqual(kept)).toThrow();
        await noSend(tab, id, posts);
        return;
      }
      expect(afterSwitch).toEqual(kept);
      await expect(note(tab)).toHaveCount(0);
      await box.fill(competing);
      await expect(box).toHaveValue(competing);
      await expect(note(tab)).toHaveText(noticeText);
      expect(await rowBytes(tab, key)).toEqual(kept);
      expect(await note(tab).textContent()).not.toMatch(/alice|bob|Original unsent|replacement from the other reader/i);
      report(info, "foreign reader after typing", { row: await rowBytes(tab, key), notice: await note(tab).textContent() });
      await noSend(tab, id, posts);

      await switchReader(tab, signer, first, info);
      await expect(box).toHaveValue(original);
      await expect(note(tab)).toHaveCount(0);
      expect(await rowBytes(tab, key)).toEqual(kept);
      await noSend(tab, id, posts);
      report(info, "owner recovered", { row: await rowBytes(tab, key), visibleAnswer: await box.inputValue(), posts, storedAnswers: 0 });
    } finally {
      await context.close();
    }
  });

  test(`legacy draft: candidate writes for ${first}, v51.8.5 reads and clears, candidate stays empty`, async ({ browser }, info) => {
    test.setTimeout(90_000);
    const { id, path, key } = await fixture();
    const context = await fixtureContext(browser);
    const posts = watchSends(context, id);
    try {
      await pin(context, "a");
      const signer = await context.newPage();
      report(info, "sign in", await loginAtFixture(signer, first));
      const tab = await context.newPage();
      tab.on("dialog", (dialog) => void dialog.accept());
      report(info, "candidate writer assets", await served(tab, "a", () => tab.goto(path)));
      await showReader(tab, first);
      const box = answer(tab, id);
      await expect(box).toHaveValue("");
      const original = `Candidate unsent ${first} answer Ω\n\nSecond paragraph.`;
      const kept = bytes(key, first, original);
      await box.fill(original);
      await expect(box).toHaveValue(original);
      await expect.poll(() => rowBytes(tab, key)).toEqual(kept);
      report(info, "candidate original", await rowBytes(tab, key));
      await noSend(tab, id, posts);

      await pin(context, "b");
      report(info, "v51.8.5 same-tab rollback assets", await served(tab, "b", () => tab.reload()));
      await showReader(tab, first);
      await identity(tab, first);
      await expect(box).toHaveValue(original);
      expect(await rowBytes(tab, key)).toEqual(kept);
      report(info, "v51.8.5 read", { row: await rowBytes(tab, key), visibleAnswer: await box.inputValue() });
      await box.fill("");
      await expect(box).toHaveValue("");
      await expect.poll(() => rowBytes(tab, key)).toEqual(empty);
      report(info, "v51.8.5 clear", { row: await rowBytes(tab, key), visibleAnswer: await box.inputValue() });
      await noSend(tab, id, posts);

      await pin(context, "a");
      report(info, "candidate same-tab return assets", await served(tab, "a", () => tab.reload()));
      await showReader(tab, first);
      await expect(box).toHaveValue("");
      expect(await rowBytes(tab, key)).toEqual(empty);
      await switchReader(tab, signer, second, info);
      await expect(box).toHaveValue("");
      await switchReader(tab, signer, first, info);
      await expect(box).toHaveValue("");
      expect(await rowBytes(tab, key)).toEqual(empty);
      await noSend(tab, id, posts);
      report(info, "clear persisted", { row: await rowBytes(tab, key), visibleAnswer: await box.inputValue(), posts, storedAnswers: 0 });
    } finally {
      await context.close();
    }
  });
}

test("legacy draft: candidate signs out with an answer draft and its next login sees none", async ({ browser }, info) => {
  test.setTimeout(90_000);
  const { id, path, key } = await fixture();
  const context = await fixtureContext(browser);
  const posts = watchSends(context, id);
  try {
    await pin(context, "a");
    const signer = await context.newPage();
    report(info, "sign in", await loginAtFixture(signer, "alice"));
    const tab = await context.newPage();
    tab.on("dialog", (dialog) => void dialog.accept());
    report(info, "candidate loaded", await served(tab, "a", () => tab.goto(path)));
    await showReader(tab, "alice");
    const box = answer(tab, id);
    const text = "Unsubmitted answer before actual sign-out Ω.";
    await box.fill(text);
    await expect(box).toHaveValue(text);
    await expect.poll(() => rowBytes(tab, key)).toEqual(bytes(key, "alice", text));
    report(info, "sign-out original", await rowBytes(tab, key));
    const logout = tab.waitForResponse((response) => new URL(response.url()).pathname === "/auth/logout" && response.request().method() === "POST");
    await tab.getByRole("button", { exact: true, name: "Sign out" }).click();
    expect((await logout).ok()).toBe(true);
    await expect(tab.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    await expect.poll(() => rowBytes(tab, key)).toEqual(empty);
    report(info, "sign-out response and cleared row", { status: (await logout).status(), row: await rowBytes(tab, key) });
    await loginAtFixture(signer, "bob");
    report(info, "candidate Bob reload", await served(tab, "a", () => tab.goto(path)));
    await showReader(tab, "bob");
    await expect(box).toHaveValue("");
    expect(await rowBytes(tab, key)).toEqual(empty);
    await noSend(tab, id, posts);
    report(info, "after sign-out and Bob sign-in", { row: await rowBytes(tab, key), visibleAnswer: await box.inputValue(), posts, storedAnswers: 0 });
  } finally {
    await context.close();
  }
});
