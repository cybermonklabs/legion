/** @stack stub
 *  What the application shell draws when its own assets fail to download, what it reserves for
 *  the rails beside a route, and which of its lazy chunks a page's first load fetches: the
 *  margin's code only on a route where the margin draws, and the Markdown engine's only on a
 *  route whose first screen draws Markdown, where its load starts before the page's own read.
 *
 *  Every row here is about the page: a chunk the browser could not download, a `whoami` the row
 *  itself refuses, a sidebar taller than the viewport, the gutter a route with no margin takes,
 *  the files a page fetches.
 *  None of it is a claim about what the server computes, so each runs against a recording rather
 *  than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). Three of
 *  them run with no recording at all, and take no `scene`: their page never reaches the API,
 *  because the row answers `whoami` itself or the entry chunk never loads.
 *
 *  What stayed in `shell.e2e.ts`, and why, is written there.
 */
import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Page, type Request } from "@playwright/test";

import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import {
  createAsk,
  createIssue,
  createPriority,
  createProject,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { missEntryChunk, pageAssetPath, tabReloads } from "./shell";
import { stubbed } from "./stub/stub-test";
import { expectNothingLater, watchLoad } from "./traffic";

declare global {
  interface Window {
    __dispatchNavigationBegun?: boolean;
  }
}

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const unreachable = await createIssue({ project: "CORE", title: "Unreachable page" });
  const withMargin = await createIssue({ project: "CORE", title: "Has a margin" });
  const markdown = await createIssue({
    project: "CORE",
    spec: "# The first heading\n\nThe spec's first paragraph.",
    title: "Spec drawn as Markdown",
  });
  await createAsk(
    markdown.key,
    { question: "Does the margin draw here?" },
    { actor: { id: "e2e-shell", kind: "session" }, as: "agent" }
  );
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  for (let index = 0; index < 17; index += 1) {
    const key = `P${String(index).padStart(2, "0")}`;
    await createProject({ key, name: `Project ${key}` });
  }
  return {
    lastProject: "P16",
    markdown: markdown.key,
    person: "alice",
    project: "CORE",
    unreachable: unreachable.key,
    withMargin: withMargin.key,
  };
});

const PRIORITY_TITLE = "Keep the first screen light";
const PRIORITY_DESCRIPTION = "Read the priority before editing its description.";

const priorityTest = stubbed(async () => {
  const priority = await createPriority({
    description: PRIORITY_DESCRIPTION,
    owner: "alice",
    title: PRIORITY_TITLE,
  });
  return { priority: priority.id };
});

test("a page stops on Couldn't reach Dispatch. while whoami answers EVENT_HEAD_READ_FAILED", async ({
  page,
}) => {
  let refused = 0;
  await page.route("**/auth/whoami", (route) => {
    refused++;
    return route.fulfill({
      body: JSON.stringify({
        code: "EVENT_HEAD_READ_FAILED",
        error: "the event log's head could not be read",
      }),
      contentType: "application/json",
      status: 503,
    });
  });

  await page.clock.install();
  await page.goto("/");
  for (let ask = 1; ask <= 3; ask += 1) {
    await expect.poll(() => refused).toBeGreaterThanOrEqual(ask);
    await page.clock.fastForward(QUERY_RETRY_DELAY_MS);
  }
  await expect(page.getByText("Couldn't reach Dispatch.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Retry" })).toBeVisible();
  const shown = refused;
  expect(shown).toBeLessThanOrEqual(3);
  await page.clock.fastForward(60_000);
  await sleep(100);
  expect(refused).toBe(shown);
});

test("a page chunk that fails on every load reloads three times and then shows the failed download", async ({
  page,
  scene,
}) => {
  await page.route(/\/assets\/IssuePage-[^/]+\.js$/u, (route) => route.abort());
  let loads = 0;
  page.on("load", () => {
    loads += 1;
  });

  await page.goto(`/issues/${scene.unreachable}`);
  await expect.poll(() => loads).toBe(4);
  const box = page.getByTestId("error-boundary");
  await expect(box).toContainText("Failed to fetch dynamically imported module");
  await expect(box).not.toContainText("Cannot read properties of undefined");
  await expect(box.getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
});

test("a page whose entry chunk is missing once reloads and renders the app", async ({
  baseURL,
  page,
  scene,
}) => {
  const counts = await missEntryChunk(page, (request) => request === 1, baseURL ?? "");

  await page.goto("/", { waitUntil: "commit" });
  await expect(page.getByText(`Signed in as ${scene.person}`)).toBeVisible();
  expect(counts).toEqual({ documents: 2, entryRequests: 2 });
});

test("a page whose entry chunk is missing on every load reloads three times and stops", async ({
  baseURL,
  page,
}) => {
  const counts = await missEntryChunk(page, () => true, baseURL ?? "");

  await page.goto("/", { waitUntil: "commit" });
  await expect.poll(() => counts.entryRequests).toBe(4);
  await sleep(250);
  expect(counts).toEqual({ documents: 4, entryRequests: 4 });
  await expect(page.locator("#root")).toBeEmpty();
});

test("a missing entry chunk after a page chunk spent the tab's reloads stays", async ({
  baseURL,
  page,
  scene,
}) => {
  await page.route(/\/assets\/IssuePage-[^/]+\.js$/u, (route) => route.abort());
  let entryMissing = false;
  const counts = await missEntryChunk(page, () => entryMissing, baseURL ?? "");
  await page.addInitScript(() => {
    if (!("navigation" in window) || !(window.navigation instanceof EventTarget)) return;
    window.__dispatchNavigationBegun = false;
    window.navigation.addEventListener("navigate", () => {
      window.__dispatchNavigationBegun = true;
    });
  });

  await page.goto(`/issues/${scene.unreachable}`, { waitUntil: "commit" });
  await expect.poll(() => ({ ...counts })).toEqual({ documents: 4, entryRequests: 4 });
  await expect(page.getByTestId("error-boundary")).toBeVisible();

  entryMissing = true;
  await page.reload({ waitUntil: "commit" });
  await expect.poll(() => counts.entryRequests).toBe(5);
  await page.waitForLoadState("load");
  expect(
    await page.evaluate(() => window.__dispatchNavigationBegun),
    "the document whose entry chunk is missing began a navigation of its own, or could not say"
  ).toBe(false);
  expect(counts).toEqual({ documents: 5, entryRequests: 5 });
  await expect(page.locator("#root")).toBeEmpty();
});

test("an entry chunk's reloads and a page chunk's share the tab's three", async ({
  baseURL,
  page,
  scene: _recording,
}) => {
  await page.route(/\/assets\/BroadcastsPage-[^/]+\.js$/u, (route) => route.abort());
  const counts = await missEntryChunk(page, (request) => request <= 2, baseURL ?? "");

  await page.goto("/agents/broadcasts", { waitUntil: "commit" });
  await expect.poll(() => ({ ...counts })).toEqual({ documents: 4, entryRequests: 4 });
  await expect(page.getByTestId("error-boundary")).toContainText(
    "Failed to fetch dynamically imported module"
  );
  await sleep(250);
  expect(counts).toEqual({ documents: 4, entryRequests: 4 });
});

test("a page whose main stylesheet fails once reloads and renders styled", async ({
  baseURL,
  page,
  scene,
}) => {
  const stylesheet = await pageAssetPath(
    /<link\b[^>]*\brel="stylesheet"[^>]*\bhref="([^"]+)"/u,
    "stylesheet",
    baseURL ?? ""
  );
  const counts = await missEntryChunk(page, () => false, baseURL ?? "");
  let stylesheetRequests = 0;
  await page.route(
    (url) => url.pathname === stylesheet,
    async (route) => {
      stylesheetRequests += 1;
      if (stylesheetRequests === 1) {
        await route.abort();
        return;
      }
      await route.continue();
    }
  );

  await page.goto("/", { waitUntil: "commit" });
  await expect(page.getByText(`Signed in as ${scene.person}`)).toBeVisible();
  await expect.poll(() => page.evaluate(() => getComputedStyle(document.body).margin)).toBe("0px");
  expect({ ...counts, stylesheetRequests }).toEqual({
    documents: 2,
    entryRequests: 2,
    stylesheetRequests: 2,
  });
});

test("a page whose entry chunk fails while the browser is offline does not reload", async ({
  baseURL,
  page,
}) => {
  await page.addInitScript(() => {
    Object.defineProperty(Navigator.prototype, "onLine", { configurable: true, get: () => false });
  });
  const counts = await missEntryChunk(page, () => true, baseURL ?? "");

  await page.goto("/", { waitUntil: "commit" });
  await expect.poll(() => counts.entryRequests).toBeGreaterThan(0);
  await sleep(250);
  expect(counts).toEqual({ documents: 1, entryRequests: 1 });
});

test("a script from another origin that fails under an /assets/ path leaves the page alone", async ({
  baseURL,
  page,
  scene,
}) => {
  await page.route("https://extension.invalid/**", (route) => route.abort());
  const counts = await missEntryChunk(page, () => false, baseURL ?? "");

  await page.goto("/");
  await expect(page.getByText(`Signed in as ${scene.person}`)).toBeVisible();
  await page
    .evaluate(
      () =>
        new Promise<void>((resolve) => {
          const script = document.createElement("script");
          script.src = "https://extension.invalid/assets/inject.js";
          script.addEventListener("error", () => resolve());
          document.head.append(script);
        })
    )
    .catch(() => undefined);
  await sleep(250);
  expect(counts).toEqual({ documents: 1, entryRequests: 1 });
  expect(await tabReloads(page)).toBeNull();
});

test("the sidebar scrolls, so Sign out is reachable with a navigation taller than the viewport", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 720, width: 1280 });
  await page.goto("/");

  const signOut = page.getByRole("button", { name: "Sign out" });
  await expect(signOut).toBeAttached();
  await signOut.scrollIntoViewIfNeeded();
  await expect(signOut).toBeInViewport();
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
  await signOut.focus();
  await expect(signOut).toBeInViewport();
  await expect(signOut).toBeFocused();
  const lastProject = page.getByRole("link", { name: new RegExp(scene.lastProject) });
  await lastProject.scrollIntoViewIfNeeded();
  await expect(lastProject).toBeInViewport();
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
});

const MARGIN_OR_ENGINE =
  /\/assets\/(Margin|ThreadCard|lib-headless|block-ids|markdown-serializer|proof-schema)-/;
const ENGINE = /\/assets\/block-ids-/;
const ENGINE_FILES =
  /\/assets\/(lib-headless|block-ids|empty-list-paragraph|syntax|hard-break-before-html|task-check-outside-item|proof-schema|markdown-serializer)-/;

function requestsOf(page: Page): Request[] {
  const sent: Request[] = [];
  page.on("request", (request) => sent.push(request));
  return sent;
}

async function expectEngineBefore(
  page: Page,
  readPath: string,
  open: () => Promise<unknown>,
  readSearch?: string
): Promise<Request[]> {
  const sent = requestsOf(page);
  const isRead = (request: Request) => {
    const { pathname, search } = new URL(request.url());
    return (
      request.method() === "GET" &&
      pathname === readPath &&
      (readSearch === undefined || search === readSearch)
    );
  };
  const both = Promise.all([
    page.waitForRequest((request) => ENGINE.test(new URL(request.url()).pathname)),
    page.waitForRequest(isRead),
  ]);
  await open();
  await both;
  const started = sent.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
  const engine = started.findIndex((line) => ENGINE.test(line));
  const read = sent.findIndex(isRead);
  expect.soft(engine, `${started[engine]} before ${started[read]}`).toBeLessThan(read);
  return sent;
}

test("a route with no margin reserves no gutter for a margin rail, and fetches neither the margin's chunks nor the Markdown engine's; on a Markdown route the engine's chunk is requested before the issue read; on the Architecture view of a component the engine is requested before the architecture read; the margin draws on an issue opened after the Inbox", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });

  await test.step("a route with no margin and no Markdown fetches neither the margin's chunks nor the Markdown engine's", async () => {
    const sent = requestsOf(page);
    const traffic = await watchLoad(page);
    await page.goto("/settings");
    await expectNothingLater(page, traffic, () =>
      expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible()
    );
    expect
      .soft(
        sent
          .map((request) => new URL(request.url()).pathname)
          .filter((path) => MARGIN_OR_ENGINE.test(path))
      )
      .toEqual([]);
  });

  await test.step("on a Markdown route the engine's chunk is requested before the issue read", async () => {
    const traffic = await watchLoad(page);
    const issueRead = `/api/v1/issues/${scene.markdown}`;
    const sent = await expectEngineBefore(page, issueRead, () =>
      page.goto(`/issues/${scene.markdown}/spec`)
    );
    await expectNothingLater(page, traffic, async () => {
      const read = sent.find(
        (request) => request.method() === "GET" && new URL(request.url()).pathname === issueRead
      );
      if (!read) throw new Error(`no issue read for ${issueRead}`);
      await read.response();
    });
    const engineRequests = sent.filter((request) =>
      ENGINE_FILES.test(new URL(request.url()).pathname)
    );
    const names = engineRequests.map((request) =>
      new URL(request.url()).pathname.replace(/-[\w-]{8}\.js$/, "")
    );
    expect.soft(names, names.join(", ")).toEqual([...new Set(names)]);
    for (const request of engineRequests) {
      expect.soft((await request.response())?.status(), request.url()).toBe(200);
    }
  });

  await test.step("on the Architecture view of a component the engine is requested before the architecture read", async () => {
    await expectEngineBefore(page, `/api/v1/projects/${scene.project}/architecture`, () =>
      page.goto(`/projects/${scene.project}/architecture?component=platform`)
    );
  });

  await test.step("the margin draws on an issue opened after the Inbox", async () => {
    await page.goto("/");
    await page.locator(`a[href^="/issues/${scene.markdown}"]`).first().click();
    await page.getByRole("tab", { name: "Spec" }).click();
    await expect.soft(page.getByTestId("desktop-margin-shell")).toBeVisible();
  });

  await test.step("a route with no margin reserves no gutter for a margin rail", async () => {
    await page.goto(`/issues/${scene.withMargin}`);
    await page.getByRole("button", { name: "Hide margin" }).click();
    await expect.soft(page.getByTestId("margin-rail")).toBeVisible();
    const main = page.getByTestId("main-content");
    expect.soft(await main.evaluate((node) => getComputedStyle(node).paddingRight)).toBe("80px");

    await page.goto("/");
    await expect.soft(page.getByTestId("margin-rail")).toHaveCount(0);
    expect.soft(await main.evaluate((node) => getComputedStyle(node).paddingRight)).toBe("24px");
    await expect.soft(main).toHaveAttribute("data-shell-layout", "standard");

    await page.getByRole("button", { name: "Hide sidebar" }).click();
    await expect.soft(main).toHaveAttribute("data-shell-layout", "full-width");
    expect.soft(await main.evaluate((node) => getComputedStyle(node).paddingRight)).toBe("24px");
    expect.soft(await main.evaluate((node) => getComputedStyle(node).paddingLeft)).toBe("80px");
  });
});

priorityTest(
  "the priority page fetches the editor's chunk only after the reader focuses its text",
  async ({ page, scene }) => {
    const traffic = await watchLoad(page);
    const editorChunk = /\/assets\/lib-(?!headless-)[^/]+\.js$/;
    const description = page.getByRole("region", { exact: true, name: "Description" });
    const box = description.getByRole("textbox", { exact: true, name: "Description" });
    const preview = box.getByText(PRIORITY_DESCRIPTION, { exact: true });
    const editor = box.and(page.locator('[contenteditable="true"]'));

    const sent = await expectEngineBefore(
      page,
      "/api/v1/priorities",
      () => page.goto(`/priorities/${scene.priority}`),
      ""
    );
    await expectNothingLater(page, traffic, async () => {
      await expect(
        page.getByRole("heading", { exact: true, level: 1, name: PRIORITY_TITLE })
      ).toBeVisible();
      await expect(description.getByText(PRIORITY_DESCRIPTION, { exact: true })).toBeVisible();
    });
    expect(
      sent
        .map((request) => new URL(request.url()).pathname)
        .filter((path) => editorChunk.test(path)),
      "no full editor chunk should be requested before Description gets focus"
    ).toEqual([]);

    await preview.scrollIntoViewIfNeeded();
    const { start, end } = await preview.evaluate((node) => {
      const text = document.createRange();
      text.selectNodeContents(node);
      const lines = Array.from(text.getClientRects());
      const first = lines[0];
      const last = lines.at(-1);
      if (!first || !last || first.width === 0 || last.width === 0) {
        throw new Error("Description preview has no laid-out text");
      }
      return {
        start: { x: first.left + 1, y: first.top + first.height / 2 },
        end: { x: last.right + 2, y: last.top + last.height / 2 },
      };
    });
    await page.mouse.move(start.x, start.y);
    await page.mouse.down();
    await page.mouse.move(end.x, end.y, { steps: 5 });
    await page.mouse.up();
    expect(await page.evaluate(() => window.getSelection()?.toString())).toBe(PRIORITY_DESCRIPTION);
    await expect(editor).toHaveCount(0);
    expect(
      sent.some((request) => editorChunk.test(new URL(request.url()).pathname)),
      "selecting preview text should not request the editor"
    ).toBe(false);

    const characterAt = (offset: number) =>
      preview.evaluate((node, wanted) => {
        const texts = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
        let rest = wanted;
        for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
          const length = text.textContent?.length ?? 0;
          if (rest < length) {
            const character = document.createRange();
            character.setStart(text, rest);
            character.setEnd(text, rest + 1);
            const { height, left, right, top } = character.getBoundingClientRect();
            return { left: left + 1, right: right - 1, y: top + height / 2 };
          }
          rest -= length;
        }
        throw new Error(`Description preview holds no character at ${wanted}`);
      }, offset);
    const at = PRIORITY_DESCRIPTION.indexOf(" before");
    const pressed = await characterAt(at);
    const inside = { x: pressed.left, y: pressed.y };
    await Promise.all([
      page.waitForRequest((request) => editorChunk.test(new URL(request.url()).pathname)),
      page.mouse.click(inside.x, inside.y),
    ]);
    await expect(editor).toBeFocused();
    await expect(editor).toContainText(PRIORITY_DESCRIPTION);

    await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 1_000);
    await page.keyboard.insertText("X");
    try {
      expect(await editor.innerText(), "the press's caret").toBe(
        `${PRIORITY_DESCRIPTION.slice(0, at)}X${PRIORITY_DESCRIPTION.slice(at)}`
      );
    } finally {
      await page.keyboard.press("Backspace");
    }
    expect(await editor.innerText()).toBe(PRIORITY_DESCRIPTION);

    await page.clock.resume();
    const word = "priority";
    const from = PRIORITY_DESCRIPTION.indexOf(word);
    const replaced = `${PRIORITY_DESCRIPTION.slice(0, from)}Z${PRIORITY_DESCRIPTION.slice(from + word.length)}`;
    for (const choose of ["a drag", "a double-click"] as const) {
      await page.reload();
      await expect(preview).toBeVisible();
      const first = await characterAt(from);
      const last = await characterAt(from + word.length - 1);
      if (choose === "a drag") {
        await page.mouse.move(first.left, first.y);
        await page.mouse.down();
        await page.mouse.move(last.right, last.y, { steps: 5 });
        await page.mouse.up();
        await expect(editor).toHaveCount(0);
      } else {
        await page.mouse.dblclick(first.left + 2, first.y);
      }
      expect(await page.evaluate(() => window.getSelection()?.toString()), choose).toBe(word);
      await page.keyboard.press("Z");
      await expect(editor, `a key after ${choose} replaces what it selected`).toHaveText(replaced);
    }

    let gate = Promise.withResolvers<void>();
    gate.resolve();
    const release = () => gate.resolve();
    const hold = async () => {
      gate = Promise.withResolvers<void>();
      await page.reload();
      await expect(preview).toBeVisible();
    };
    await page.route(editorChunk, async (route) => {
      await gate.promise;
      await route.continue();
    });

    await hold();
    const later = PRIORITY_DESCRIPTION.indexOf("before");
    const typedAt = await characterAt(from);
    const laterAt = await characterAt(later);
    await page.mouse.click(typedAt.left, typedAt.y);
    await page.keyboard.type("big ");
    await page.mouse.click(laterAt.left, laterAt.y);
    await page.keyboard.type("X");
    release();
    await expect(editor, "a press after typed text lands where it was made").toHaveText(
      `${PRIORITY_DESCRIPTION.slice(0, from)}big ${PRIORITY_DESCRIPTION.slice(from, later)}X${PRIORITY_DESCRIPTION.slice(later)}`
    );

    await hold();
    const lastAt = await characterAt(PRIORITY_DESCRIPTION.length - 1);
    await page.mouse.click(lastAt.right, lastAt.y);
    await preview.evaluate(() => {
      const clipboardData = new DataTransfer();
      clipboardData.setData("text/plain", " **done**");
      document.activeElement?.dispatchEvent(
        new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
      );
    });
    release();
    await expect(
      editor.locator("strong"),
      "a paste before the editor is read as markdown"
    ).toHaveText("done");

    await hold();
    const tripleAt = await characterAt(from + 2);
    await page.mouse.click(tripleAt.left, tripleAt.y, { clickCount: 3 });
    await page.keyboard.press("Z");
    release();
    await expect(editor, "a key after a triple press replaces the paragraph").toHaveText("Z");
  }
);
