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
    /** Whether this document began a navigation of its own; unset where the browser has no
     *  Navigation API to say so. */
    __dispatchNavigationBegun?: boolean;
  }
}

/** Core's two issues, one whose code never downloads and one with a margin; a third whose spec
 *  opens with a heading and holds an ask, which puts it in the Inbox; one architecture component
 *  of Core's, whose body the Architecture view draws as Markdown; and enough projects that the
 *  navigation is taller than any viewport under test. The architecture sync is the seeding's own
 *  check that the component reached the project, and runs in record mode alone. */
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

// whoami answers 503 EVENT_HEAD_READ_FAILED when it cannot read the event log's head at all: the
// database or its pool does not answer. Unlike EVENT_HEAD_UNAVAILABLE that need not end on its own,
// so the page asks again only as any read does, and then shows that it could not reach Dispatch,
// with Retry, rather than loading for ever.
//
// It takes no `scene`: every `whoami` is this row's own refusal, the app never opens, and so no
// read of it reaches the API. There is nothing for a recording to answer.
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
  // The two retries this code gets (`queryRetry`, `web/src/api/query-client.ts`) wait
  // `QUERY_RETRY_DELAY_MS` each: page timers, fired here rather than waited out.
  for (let ask = 1; ask <= 3; ask += 1) {
    await expect.poll(() => refused).toBeGreaterThanOrEqual(ask);
    await page.clock.fastForward(QUERY_RETRY_DELAY_MS);
  }
  await expect(page.getByText("Couldn't reach Dispatch.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Retry" })).toBeVisible();
  const shown = refused;
  expect(shown).toBeLessThanOrEqual(3);
  // A minute of the page's own time, in which a retry tier the policy does not have would fire;
  // the margin is for such a request reaching the route above.
  await page.clock.fastForward(60_000);
  // The margin that paragraph names: a fourth ask would leave the page inside the jump above,
  // and this window in Node is for it to reach the route that counts it; an ask the policy never
  // makes marks nothing else to wait on, so the window is the check.
  await sleep(100);
  expect(refused).toBe(shown);
});

test("a page chunk that fails on every load reloads three times and then shows the failed download", async ({
  page,
  scene,
}) => {
  // Every download of the issue page's code fails, the way a request does when the network
  // changes under it (a VPN reconnect, a Wi-Fi switch).
  await page.route(/\/assets\/IssuePage-[^/]+\.js$/u, (route) => route.abort());
  let loads = 0;
  page.on("load", () => {
    loads += 1;
  });

  await page.goto(`/issues/${scene.unreachable}`);
  // Each of the first three failures reloads the page; the fourth, with the tab's three reloads
  // of the last five minutes spent, stays.
  await expect.poll(() => loads).toBe(4);
  const box = page.getByTestId("error-boundary");
  await expect(box).toContainText("Failed to fetch dynamically imported module");
  await expect(box).not.toContainText("Cannot read properties of undefined");
  await expect(box.getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
});

// During a rolling deploy the load balancer can send a page's HTML to one server and its entry
// chunk to another that never built it. Nothing of the app has run, so only the page itself can
// recover: it reloads, and the next load asks for both again.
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

// The entry's reloads come from the tab's budget, so a page whose entry chunk never loads reloads
// three times and then stays blank rather than reloading for ever.
//
// It takes no `scene`: nothing of the app ever runs, so no read of it reaches the API.
test("a page whose entry chunk is missing on every load reloads three times and stops", async ({
  baseURL,
  page,
}) => {
  const counts = await missEntryChunk(page, () => true, baseURL ?? "");

  await page.goto("/", { waitUntil: "commit" });
  await expect.poll(() => counts.entryRequests).toBe(4);
  // The recovery's reload starts from the failed-asset handler of the load that just counted
  // that request, so a fifth document request would already be out; this margin is four frames
  // for it.
  await sleep(250);
  expect(counts).toEqual({ documents: 4, entryRequests: 4 });
  await expect(page.locator("#root")).toBeEmpty();
});

// One budget for the whole tab: a page chunk's failures that already reloaded the page three times
// leave none for the entry chunk, so the two recoveries cannot hand the page back and forth.
test("a missing entry chunk after a page chunk spent the tab's reloads stays", async ({
  baseURL,
  page,
  scene,
}) => {
  await page.route(/\/assets\/IssuePage-[^/]+\.js$/u, (route) => route.abort());
  let entryMissing = false;
  const counts = await missEntryChunk(page, () => entryMissing, baseURL ?? "");
  // Each document notes, from before its own scripts run, whether it began a navigation of its
  // own: the Navigation API's `navigate` event fires in the task that begins one, the recovery's
  // `location.reload()` included (`web/index.html`).
  await page.addInitScript(() => {
    if (!("navigation" in window) || !(window.navigation instanceof EventTarget)) return;
    window.__dispatchNavigationBegun = false;
    window.navigation.addEventListener("navigate", () => {
      window.__dispatchNavigationBegun = true;
    });
  });

  await page.goto(`/issues/${scene.unreachable}`, { waitUntil: "commit" });
  // The issue page's code failed, reloaded the page three times, and failed again.
  await expect.poll(() => ({ ...counts })).toEqual({ documents: 4, entryRequests: 4 });
  await expect(page.getByTestId("error-boundary")).toBeVisible();

  entryMissing = true;
  await page.reload({ waitUntil: "commit" });
  await expect.poll(() => counts.entryRequests).toBe(5);
  // The recovery's reload would start from the entry chunk's failed-asset handler, and the
  // document's `load` comes after that error event, so by then a reload is begun or never will
  // be: begun and not yet committed, this document noted it; committed, its document request
  // was counted on the way.
  await page.waitForLoadState("load");
  expect(
    await page.evaluate(() => window.__dispatchNavigationBegun),
    "the document whose entry chunk is missing began a navigation of its own, or could not say"
  ).toBe(false);
  expect(counts).toEqual({ documents: 5, entryRequests: 5 });
  await expect(page.locator("#root")).toBeEmpty();
});

// The inline script and the bundle's own handler spend one budget between them: a page whose entry
// chunk is missing twice reloads twice, and its route's chunk failing after that reloads it once
// more and then stays. The broadcasts page's chunk imports nothing the entry does not already, so
// Vite inserts no preload link for it and only the bundle's handler sees it fail.
//
// The recording is what answers the reads of the load that does open; the row names nothing of
// the seeding, so it binds the fixture under a name that says why it is here.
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
  // The recovery's reload starts from the failed-asset handler of the load whose boundary is
  // drawn above, so a fifth document request would already be out; four frames of margin.
  await sleep(250);
  expect(counts).toEqual({ documents: 4, entryRequests: 4 });
});

// The main stylesheet is linked after the inline recovery script, so one a server that never built
// it fails to serve reloads the page as a missing entry chunk does, rather than leaving the app
// running unstyled.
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
  // The stylesheet's preflight takes away the browser's own 8px margin around the body.
  await expect.poll(() => page.evaluate(() => getComputedStyle(document.body).margin)).toBe("0px");
  expect({ ...counts, stylesheetRequests }).toEqual({
    documents: 2,
    entryRequests: 2,
    stylesheetRequests: 2,
  });
});

// A failed download while the browser is offline is an outage, not a replaced deployment, and a
// reload would swap the blank page for the browser's offline page.
//
// It takes no `scene`: nothing of the app ever runs, so no read of it reaches the API.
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
  // The miss is counted as the request is routed and answered 404 at once, so a reload it
  // started would already be out; four frames of margin for it.
  await sleep(250);
  expect(counts).toEqual({ documents: 1, entryRequests: 1 });
});

// The recovery is for this build's own assets. A script another origin serves (a browser
// extension's, or a third party's) is not this build's, whatever its path, so its failure to load
// neither reloads a page the reader is using nor spends the tab's budget.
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
  // The script's own error event is awaited above, so a reload the failure started would
  // already be out; four frames of margin for it.
  await sleep(250);
  expect(counts).toEqual({ documents: 1, entryRequests: 1 });
  expect(await tabReloads(page)).toBeNull();
});

// The sidebar's footer holds Sign out, and the navigation above it grows with the project list.
// A column that is only as tall as the viewport at its minimum pushes the footer and the lower
// links off the bottom of the screen, where a reader reaches them only by scrolling to the end
// of the page.
test("the sidebar scrolls, so Sign out is reachable with a navigation taller than the viewport", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 720, width: 1280 });
  await page.goto("/");

  const signOut = page.getByRole("button", { name: "Sign out" });
  await expect(signOut).toBeAttached();
  // The rail is its own scroll container: the footer comes into view by scrolling the rail,
  // and the page itself never moves, so the footer is never left past the end of a long
  // issue, reachable only by scrolling the document to its end.
  await signOut.scrollIntoViewIfNeeded();
  await expect(signOut).toBeInViewport();
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
  await signOut.focus();
  await expect(signOut).toBeInViewport();
  await expect(signOut).toBeFocused();
  // Every project link is reachable by scrolling that container, still not the page.
  const lastProject = page.getByRole("link", { name: new RegExp(scene.lastProject) });
  await lastProject.scrollIntoViewIfNeeded();
  await expect(lastProject).toBeInViewport();
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
});

/** The chunks of the margin's code and of the Markdown engine, by the name each file starts
 *  with. Rollup names the engine's largest chunk after one of the modules it holds, `block-ids`
 *  or `linked-image`, so either name stands for it. */
const MARGIN_OR_ENGINE =
  /\/assets\/(Margin|ThreadCard|lib-headless|block-ids|linked-image|markdown-serializer|proof-schema)-/;
/** The Markdown engine's largest file, 272,469 of its 397,000 bytes at `main` `e3ffe20c`: a page
 *  that fetched it has fetched the engine, not only the small module that imports it. */
const ENGINE = /\/assets\/(block-ids|linked-image)-/;
/** Every file of the engine that `markdown-engine.ts`'s two imports load. */
const ENGINE_FILES =
  /\/assets\/(lib-headless|block-ids|linked-image|empty-list-paragraph|syntax|hard-break-before-html|task-check-outside-item|proof-schema|markdown-serializer)-/;

/** Each request the page sends from now on, in the order the browser sends them. */
function requestsOf(page: Page): Request[] {
  const sent: Request[] = [];
  page.on("request", (request) => sent.push(request));
  return sent;
}

/** Waits for the page's first request for the engine and its first `GET` of `readPath` once
 *  `open` runs, then checks that the engine's request started first. The stub answers each read
 *  at once from its recording, so the order checked is of the requests' starts. */
async function expectEngineBefore(
  page: Page,
  readPath: string,
  open: () => Promise<unknown>
): Promise<Request[]> {
  const sent = requestsOf(page);
  const both = Promise.all([
    page.waitForRequest((request) => ENGINE.test(new URL(request.url()).pathname)),
    page.waitForRequest(
      (request) => request.method() === "GET" && new URL(request.url()).pathname === readPath
    ),
  ]);
  await open();
  await both;
  const started = sent.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
  const engine = started.findIndex((line) => ENGINE.test(line));
  const read = started.indexOf(`GET ${readPath}`);
  expect.soft(engine, `${started[engine]} before ${started[read]}`).toBeLessThan(read);
  return sent;
}

// One row of five steps, each opening its page with a new load: the gutter a route with no margin
// reserves, and the four checks of which lazy chunks a first load fetches, which share its 1440 px
// signed-in page and its seed. The page's routes (the recording's) keep the browser's cache off,
// so no step reads a file an earlier one fetched. Each check is soft, so a build that breaks one
// still runs and reports the others. The gutter's step runs last, because it hides the margin
// and the sidebar, which the page keeps as preferences.
test("a route with no margin reserves no gutter for a margin rail, and fetches neither the margin's chunks nor the Markdown engine's; on a Markdown route the engine's chunk is requested before the issue read; on the Architecture view of a component the engine is requested before the architecture read; the margin draws on an issue opened after the Inbox", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });

  await test.step("a route with no margin and no Markdown fetches neither the margin's chunks nor the Markdown engine's", async () => {
    const sent = requestsOf(page);
    const traffic = await watchLoad(page);
    await page.goto("/settings");
    // The page and the shell around it drew, so the margin had its chance to mount: an absence
    // read off a page that never drew would pass for any build.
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

  // The engine is fetched before the app's first render on a page that draws Markdown
  // (`main.tsx`), not when the first body draws: a page that waited for its body would fetch it
  // only after its own read had answered. The step then waits for the page to settle, since the
  // spec's body comes through the document room, which the stub does not replay. Each file of the
  // engine is fetched once and answers 200: a second import under another URL would fetch it
  // again.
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

  // The Architecture view of a component draws the component's body as Markdown on its first
  // screen, so the project's own chunk starts the engine's load with the page's first reads
  // (`ProjectPage.tsx`), before the architecture read starts, rather than once the body mounts
  // after that read answers.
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

  // The right gutter is reserved for the collapsed-margin rail, and that rail only exists where
  // the route has a margin. Reading the raw preference instead left 80px of padding on the right
  // of the Inbox, beside nothing.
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
