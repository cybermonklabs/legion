/** @stack real the server sends each page its policy, built from the page it serves and the address
 *  the browser asked, sends each worker script a policy of its own, and counts on `/metrics` each
 *  report the browser sends to the policy's `report-uri`.
 */

import { readFile } from "node:fs/promises";
import { createServer } from "node:https";
import type { AddressInfo } from "node:net";

import {
  baseUrl,
  createIssue,
  createMessage,
  createProject,
  dashboardOrigin,
  uploadIssueFile,
} from "./api";
import { type KnownReport, knownReports } from "./csp-known-reports";
import { documentEditor, openedTurnThread } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import {
  issueFileVideoRoute,
  listedRequests,
  reviewedRoutes,
  waitForRouteSettled,
} from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import {
  citedFile,
  citedText,
  countedNoun,
  heldKindNoun,
  heldNoun,
  seedExplorerPolicyFiles,
} from "./stack-explorer-policy-fixture";
import { expect, type Locator, type Page, test } from "./test";
import { throwawayCertificate } from "./throwaway-certificate";
import { asUser, withAlice } from "./users";

const REPORT_ROUTE = "/api/csp-reports";

const SCRIPT_DIRECTIVES = new Set(["script-src-elem", "script-src"]);

const PROBE_ORIGIN = "http://127.0.0.2:9";

const HASH_SOURCE = /^'sha256-[A-Za-z0-9+/]+={0,2}'$/;

const BLOCKED_KEYWORDS = new Set([
  "inline",
  "eval",
  "wasm-eval",
  "trusted-types-policy",
  "trusted-types-sink",
  "data",
  "blob",
  "filesystem",
]);

function blockedOrigin(blocked: string): string {
  if (blocked === "") return "none";
  if (BLOCKED_KEYWORDS.has(blocked)) return blocked;
  try {
    const url = new URL(blocked);
    const scheme = url.protocol.replace(/:$/, "");
    if (["http", "https", "ws", "wss"].includes(scheme) && url.host !== "") {
      return `${scheme}://${url.host}`.toLowerCase();
    }
    return scheme;
  } catch {
    return "other";
  }
}

interface Violation {
  readonly directive: string;
  readonly blocked: string;
  readonly disposition: string;
}

declare global {
  interface Window {
    __cspViolations?: Violation[];
  }
}

function recordViolations(): void {
  const seen: Violation[] = [];
  window.__cspViolations = seen;
  document.addEventListener(
    "securitypolicyviolation",
    (event) => {
      seen.push({
        blocked: event.blockedURI,
        directive: event.effectiveDirective,
        disposition: event.disposition,
      });
    },
    true
  );
}

function keyOf(route: string, directive: string, blocked: string): string {
  return `${route} ${directive} ${blocked}`;
}

function knownKey(report: KnownReport): string {
  return keyOf(report.route, report.directive, report.blocked);
}

const knownKeys = new Set(knownReports.map(knownKey));

const visitedHere = new Set<string>();
const matchedHere = new Set<string>();

for (const route of reviewedRoutes) {
  // SLOW(>=2s): a database reset, the review corpus, a sign-in and a drawn page.
  test(`${route.name} raises no CSP violation the known reports do not name`, async ({
    browser,
  }) => {
    const seed = await seedReviewRoutes({
      boundMs: expectTimeout,
      includeVideo: route === issueFileVideoRoute,
    });
    await withAlice(browser, async (page) => {
      await page.addInitScript(recordViolations);
      await page.goto(route.path(seed));
      await waitForRouteSettled(page, route, listedRequests(page));
      const violations = await violationsOf(page);
      const unknown = new Set<string>();
      for (const violation of violations) {
        const blocked = blockedOrigin(violation.blocked);
        const key = keyOf(route.name, violation.directive, blocked);
        if (knownKeys.has(key)) {
          matchedHere.add(key);
        } else {
          unknown.add(
            `${violation.directive} refused ${blocked} on ${route.name} (${violation.disposition})`
          );
        }
      }
      console.log(`CSP route=${route.name} reports=${violations.length}`);
      visitedHere.add(route.name);
      expect(
        [...unknown],
        "CSP violations that no entry of e2e/csp-known-reports.ts names"
      ).toEqual([]);
    });
  });
}

// SLOW(>=2s): a fresh project, two binary uploads and a draw in the real viewer.
test("the stack explorer draws under the enforced frame policy", async ({ page }) => {
  const project = "CORE";
  const architecture = `/projects/${project}/architecture`;
  await createProject({ key: project, name: "Core" });
  const source = await seedExplorerPolicyFiles(page.request, project);
  const sourcePath = `/api/v2/artifacts/${source.id}/versions/1`;
  let sourceReads = 0;
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === sourcePath) sourceReads += 1;
  });

  await page.clock.install();
  await page.addInitScript(recordViolations);
  const explorerEntry = /\/assets\/explorer-[^/]+\.js$/;
  const releaseEntry = Promise.withResolvers<void>();
  let entryRequests = 0;
  await page.route(explorerEntry, async (route) => {
    entryRequests++;
    await releaseEntry.promise;
    await route.continue();
  });
  const frame = page.locator('iframe[title="Stack explorer"]');
  const viewer = frame.contentFrame();
  const notice = page.getByRole("alert").getByText("The stack explorer did not respond.", {
    exact: true,
  });
  try {
    const [frameResponse] = await Promise.all([
      page.waitForResponse(
        (response) =>
          response.request().resourceType() === "document" &&
          new URL(response.url()).pathname === "/explorer.html"
      ),
      page.waitForRequest(explorerEntry),
      page.goto(architecture, { waitUntil: "commit" }),
    ]);
    expect(frameResponse.ok()).toBe(true);
    const policy = await frameResponse.headerValue("content-security-policy");
    expect(directivesOf(policy ?? "").get("frame-ancestors")).toEqual(["'self'"]);
    await expect(page.getByRole("tab", { name: "Architecture", selected: true })).toBeVisible();
    await expect(viewer.locator("#explorer-status")).toBeVisible();
    await page.clock.fastForward(11_000);
    await expect(notice).toBeVisible();
    await expect(frame).toHaveCount(1, { timeout: 2500 });
  } finally {
    releaseEntry.resolve();
  }
  await expect(notice).toHaveCount(0);
  const graph = viewer.getByRole("img", { name: /^Example Engine 3D architecture stack/ });
  await expect(graph.getByRole("button", { name: "Open Lookup" })).toBeVisible();
  await expect(graph.getByRole("button", { name: "Open Archive" })).toBeVisible();
  await expect(graph.locator(".iso-edge--top .iso-edge-line")).toBeVisible();
  await expect(viewer.locator(".stack-hero__meta")).toContainText("1 <MARK>MODULE</MARK>S");
  await expect(viewer.locator("#explorer-status")).toBeHidden();
  expect(entryRequests).toBe(1);
  await page.unroute(explorerEntry);

  const panel = viewer.locator("#panel");
  const counts = panel.getByText(`1 ${countedNoun}.`, { exact: false });
  await expect(counts).toBeVisible();
  await expect(counts).toContainText(`1 ${heldKindNoun} (1 ${heldNoun} connection)`);
  await panel.getByText("About this picture", { exact: true }).click();
  await expect(panel.getByText(`lists the ${heldNoun} rows`, { exact: false })).toBeVisible();

  const flatGraph = viewer.locator("#svg");
  await panel.getByRole("button", { name: "Open Top view →", exact: true }).click();
  await expect(flatGraph.locator('g.node[data-id="lookup"]')).toBeVisible();
  await viewer.locator("#top-menu > summary").click();
  await viewer.getByRole("button", { name: /^What is not shown/ }).click();
  const omitted = viewer.locator("#bar");
  await omitted.getByText(/Show the 1 connection we know is missing/).click();
  const citation = omitted.getByRole("button", { name: `${citedFile}:2`, exact: true });
  await expect(citation).toBeVisible();
  await expect(omitted.getByRole("link", { name: "GitHub", exact: true })).toHaveAttribute(
    "href",
    "https://github.com/example/engine/blob/0123456789abcdef0123456789abcdef01234567/src/read%23part%3Fmode%25.ts#L2"
  );
  expect(sourceReads).toBe(0);
  await citation.click();
  const excerpt = omitted.locator("pre.code .hit code");
  await expect(excerpt).toHaveText(citedText);
  await citation.click();
  await expect(excerpt).toHaveText(citedText);
  expect(sourceReads).toBe(1);
  expect(await viewer.locator("body").evaluate(() => window.__cspViolations)).toEqual([]);

  for (const savedView of ["room=constructor&s=missing", "room=removed-room"]) {
    await test.step(`Open saved view #${savedView}`, async () => {
      await page.goto("about:blank");
      await page.goto(`${architecture}#${savedView}`);
      await expect(flatGraph.locator('g.node[data-id="lookup"]')).toBeVisible();
      await expect(flatGraph.locator('g.node[data-id="archive"]')).toBeVisible();
    });
  }
});

// SLOW(>=2s): seeds the review corpus and plays the clip under the server policy and on a control page.
test("the video view holds under the enforced page policy", async ({ browser }) => {
  expect(new URL(baseUrl).hostname, "the media policy probe needs a loopback Dispatch server").toBe(
    "127.0.0.1"
  );
  const route = issueFileVideoRoute;
  const seed = await seedReviewRoutes({ boundMs: expectTimeout, includeVideo: true });
  const alice = await asUser(browser, "alice", { ignoreHTTPSErrors: true });
  try {
    const page = await alice.newPage();
    await page.addInitScript(recordViolations);
    const response = await page.goto(route.path(seed));
    const policy = response?.headers()["content-security-policy"];
    expect(policy, "the file page carries no enforced policy").toBeDefined();
    await waitForRouteSettled(page, route, listedRequests(page));
    const video = page.locator("video");
    await expect(video).toHaveAttribute("src", /^blob:/);
    await video.evaluate(async (video: HTMLVideoElement) => {
      video.muted = true;
      await video.play();
    });
    await expect
      .poll(() => video.evaluate((element: HTMLVideoElement) => element.currentTime))
      .toBeGreaterThan(0.1);
    const violations = await page.evaluate(() => window.__cspViolations);
    expect(Array.isArray(violations)).toBe(true);
    expect(violations).toEqual([]);
    await expectWithheldMedia(page);
  } finally {
    await alice.close();
  }
});

async function tryVideoSource(page: Page, src: string): Promise<number | null> {
  return page.evaluate(async (src) => {
    const video = document.createElement("video");
    video.muted = true;
    document.body.append(video);
    try {
      video.src = src;
      await video.play();
      return null;
    } catch (error) {
      if (video.error === null) throw error;
      return video.error.code;
    } finally {
      video.remove();
    }
  }, src);
}

async function expectWithheldMedia(page: Page): Promise<void> {
  const clip = await readFile(new URL("./fixtures/file-kinds/clip.webm", import.meta.url));
  const host = "127.0.0.1";
  let mediaRequests = 0;
  const outside = createServer(throwawayCertificate([host]), (request, response) => {
    if (request.url !== "/clip.webm") {
      response.writeHead(404).end();
      return;
    }
    mediaRequests += 1;
    response
      .writeHead(200, {
        "cache-control": "no-store",
        "content-length": clip.length,
        "content-type": "video/webm",
      })
      .end(clip);
  });
  const listening = Promise.withResolvers<void>();
  outside.once("error", listening.reject);
  outside.listen(0, host, listening.resolve);
  await listening.promise;
  try {
    const origin = `https://${host}:${(outside.address() as AddressInfo).port}`;
    expect(origin).not.toBe(new URL(page.url()).origin);
    const sources = [
      { blocked: origin, name: "cross-origin URL", src: `${origin}/clip.webm` },
      {
        blocked: "data",
        name: "data URL",
        src: `data:video/webm;base64,${clip.toString("base64")}`,
      },
    ];
    const control = await page.context().newPage();
    try {
      await control.setContent("<!doctype html><title>Media source control</title>");
      for (const { name, src } of sources) {
        expect(await tryVideoSource(control, src), `${name} plays outside the policy`).toBeNull();
      }
    } finally {
      await control.close();
    }
    const requestsBefore = mediaRequests;
    expect(requestsBefore, "the control browser reached the loopback media server").toBeGreaterThan(
      0
    );

    for (const { blocked, name, src } of sources) {
      expect(await tryVideoSource(page, src), `the page refuses playback from the ${name}`).toBe(4);
      await expect
        .poll(
          async () =>
            (await violationsOf(page)).map((violation) => ({
              ...violation,
              blocked: blockedOrigin(violation.blocked),
            })),
          { message: `the enforced media-src directive reports the ${name} sink` }
        )
        .toContainEqual({ blocked, directive: "media-src", disposition: "enforce" });
    }
    expect(mediaRequests, "the enforced page did not contact the loopback media server").toBe(
      requestsBefore
    );
  } finally {
    outside.closeAllConnections();
    outside.close();
  }
}

// SLOW(>=2s): navigates an isolated control and the app, then probes both responses.
test("the app refuses a new base, a same-origin object, and an off-origin form", async ({
  page,
}) => {
  const controlAddress = new URL("/csp-document-control", baseUrl).href;
  const objectAddress = new URL("/csp-object-probe", baseUrl).href;
  const form = new URL("/csp-form-probe", baseUrl);
  form.hostname = "localhost";
  const formAddress = form.href;
  expect(form.origin).not.toBe(new URL(baseUrl).origin);

  const objects: string[] = [];
  const submissions: string[] = [];
  const context = page.context();
  await context.route(controlAddress, (route) =>
    route.fulfill({
      contentType: "text/html",
      body: "<!doctype html><title>Policy control</title>",
    })
  );
  await context.route(objectAddress, (route) => {
    objects.push(route.request().method());
    return route.fulfill({ contentType: "text/html", body: "<p>Synthetic object</p>" });
  });
  await context.route(formAddress, (route) => {
    submissions.push(route.request().method());
    return route.fulfill({ contentType: "text/html", body: "<p>Synthetic form answer</p>" });
  });

  const addCanaries = (target: Page) =>
    target.evaluate(
      ({ objectAddress, formAddress }) => {
        const base = document.createElement("base");
        base.href = formAddress;
        document.head.append(base);
        const object = document.createElement("object");
        object.type = "text/html";
        object.data = objectAddress;
        document.body.append(object);
        const form = document.createElement("form");
        form.action = formAddress;
        form.method = "post";
        const submit = document.createElement("button");
        submit.textContent = "Submit policy probe";
        form.append(submit);
        document.body.append(form);
      },
      { objectAddress, formAddress }
    );

  const control = await context.newPage();
  try {
    await control.goto(controlAddress);
    await addCanaries(control);
    expect(await control.evaluate(() => document.baseURI)).toBe(formAddress);
    await expect.poll(() => objects).toEqual(["GET"]);
    await control.getByRole("button", { name: "Submit policy probe" }).click();
    await expect.poll(() => submissions).toEqual(["POST"]);
  } finally {
    await control.close();
  }

  await page.addInitScript(recordViolations);
  await page.goto("/");
  const originalBase = await page.evaluate(() => document.baseURI);
  await addCanaries(page);
  await page.getByRole("button", { name: "Submit policy probe" }).click({ noWaitAfter: true });
  await expect
    .poll(async () =>
      (await violationsOf(page))
        .filter(({ disposition }) => disposition === "enforce")
        .map(({ directive }) => directive)
    )
    .toEqual(expect.arrayContaining(["base-uri", "object-src", "form-action"]));
  expect(await page.evaluate(() => document.baseURI)).toBe(originalBase);
  expect(objects).toEqual(["GET"]);
  expect(submissions).toEqual(["POST"]);
});

// SLOW(>=2s): navigates an isolated control and the app, then probes both responses.
test("the app keeps fetches, fonts, stylesheets, and child frames on its origin", async ({
  page,
}) => {
  const controlAddress = new URL("/csp-resource-control", baseUrl).href;
  const outside = new URL("/csp-resource/", baseUrl);
  outside.hostname = outside.hostname === "localhost" ? "127.0.0.1" : "localhost";
  expect(outside.origin).not.toBe(new URL(baseUrl).origin);
  const context = page.context();
  const requests: string[] = [];
  await context.route(controlAddress, (route) =>
    route.fulfill({
      contentType: "text/html",
      body: "<!doctype html><title>Policy control</title>",
    })
  );
  await context.route(`${outside.href}**`, (route) => {
    const name = new URL(route.request().url()).pathname.split("/").at(-1) ?? "";
    requests.push(name);
    const stylesheet = name === "outside.css";
    return route.fulfill({
      contentType: stylesheet ? "text/css" : "text/plain",
      headers: { "access-control-allow-origin": "*", "cache-control": "no-store" },
      body: stylesheet ? "#outside-style { --from-outside: present }" : "synthetic resource",
    });
  });
  const tryResources = (target: Page) =>
    target.evaluate((address) => {
      const at = (path: string) => new URL(path, address).href;
      const marker = document.createElement("div");
      marker.id = "outside-style";
      marker.setAttribute("style", "--from-inline: present");
      document.body.append(marker);
      const sheet = document.createElement("link");
      sheet.rel = "stylesheet";
      sheet.href = at("outside.css");
      document.head.append(sheet);
      const frame = document.createElement("iframe");
      frame.src = at("frame");
      document.body.append(frame);
      void new FontFace("OutsidePolicyProbe", `url("${at("font")}")`).load().catch(() => {});
      void fetch(at("fetch")).catch(() => {});
    }, outside.href);
  const style = (target: Page, name: string) =>
    target
      .locator("#outside-style")
      .evaluate(
        (element, property) => getComputedStyle(element).getPropertyValue(property).trim(),
        name
      );

  const control = await context.newPage();
  try {
    await control.goto(controlAddress);
    await tryResources(control);
    await expect
      .poll(() => [...requests].sort())
      .toEqual(["fetch", "font", "frame", "outside.css"]);
    await expect.poll(() => style(control, "--from-outside")).toBe("present");
  } finally {
    await control.close();
  }

  await page.addInitScript(recordViolations);
  await page.goto("/");
  await tryResources(page);
  await expect
    .poll(async () =>
      (await violationsOf(page))
        .filter(
          ({ blocked, disposition }) =>
            blockedOrigin(blocked) === outside.origin && disposition === "enforce"
        )
        .map(({ directive }) => directive)
    )
    .toEqual(expect.arrayContaining(["connect-src", "font-src", "frame-src", "style-src-elem"]));
  expect(requests.sort()).toEqual(["fetch", "font", "frame", "outside.css"]);
  expect(await style(page, "--from-outside")).toBe("");
  expect(await style(page, "--from-inline")).toBe("present");
});

// SLOW(>=2s): navigates to the app and starts workers from two separately served routes.
test("a built worker can compile WebAssembly while the service worker route cannot", async ({
  page,
}) => {
  const source = `
    (async () => {
      const canRun = async (run) => {
        try {
          await run();
          return true;
        } catch {
          return false;
        }
      };
      self.postMessage({
        wasm: await canRun(() => WebAssembly.compile(Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0))),
        javascript: await canRun(() => Function("return true")()),
      });
    })();
  `;
  const origin = new URL(baseUrl).origin;
  await page.route(
    (url) => url.origin === origin && url.searchParams.get("worker-policy-probe") === "1",
    async (route) => {
      const response = await route.fetch();
      expect(response.ok()).toBe(true);
      const policy = response.headers()["content-security-policy"];
      const type = response.headers()["content-type"];
      if (!policy || !type) {
        throw new Error(`worker response lacks browser headers: ${response.url()}`);
      }
      await route.fulfill({
        status: response.status(),
        headers: { "content-security-policy": policy, "content-type": type },
        body: source,
      });
    }
  );
  await page.goto("/");
  const script = await page.locator('script[type="module"][src]').first().getAttribute("src");
  if (script === null) throw new Error("the app page supplied no module script");
  for (const [path, wasm] of [
    [script, true],
    ["/sw.js", false],
  ] as const) {
    const address = new URL(path, page.url());
    expect(address.origin).toBe(origin);
    address.searchParams.set("worker-policy-probe", "1");
    const answer = await page.evaluate((url) => {
      const { promise, resolve, reject } = Promise.withResolvers<unknown>();
      const worker = new Worker(url);
      worker.onmessage = ({ data }) => {
        worker.terminate();
        resolve(data);
      };
      worker.onerror = (error) => {
        worker.terminate();
        reject(new Error(error.message));
      };
      return promise;
    }, address.href);
    expect(answer).toEqual({ wasm, javascript: false });
  }
});

test.afterAll(() => {
  const stale = knownReports
    .filter((report) => visitedHere.has(report.route) && !matchedHere.has(knownKey(report)))
    .map(knownKey);
  expect(
    stale,
    "entries of e2e/csp-known-reports.ts whose route was visited and which matched nothing"
  ).toEqual([]);
});

async function reportsOf(directives: ReadonlySet<string>): Promise<number> {
  const response = await fetch(new URL("/metrics", baseUrl));
  const text = await response.text();
  if (!response.ok) throw new Error(`GET /metrics answered ${response.status}: ${text}`);
  let sum = 0;
  for (const line of text.split("\n")) {
    const series = /^envoy_dispatch_csp_reports_total\{([^}]*)\} (\d+)$/.exec(line);
    const directive = series && /(?:^|,)directive="([^"]*)"/.exec(series[1] ?? "");
    if (series && directive && directives.has(directive[1] ?? "")) {
      sum += Number(series[2]);
    }
  }
  return sum;
}

function directivesOf(policy: string): Map<string, string[]> {
  return new Map(
    policy.split(";").map((directive): [string, string[]] => {
      const [name = "", ...sources] = directive.trim().split(/\s+/);
      return [name.toLowerCase(), sources];
    })
  );
}

function violationsOf(page: Page): Promise<Violation[]> {
  return page.evaluate(() => window.__cspViolations ?? []);
}

test("a script from an origin the page's policy does not allow is reported and counted @firefox @webkit", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    const response = await page.goto("/");
    await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();

    const policy = response?.headers()["content-security-policy"];
    expect(policy, "the page carries no policy").toBeDefined();
    const directives = directivesOf(policy ?? "");
    expect(directives.get("report-uri"), `the policy reports elsewhere: ${policy}`).toEqual([
      REPORT_ROUTE,
    ]);
    const scriptSources =
      directives.get("script-src-elem") ??
      directives.get("script-src") ??
      directives.get("default-src");
    expect(
      scriptSources?.filter((source) => !HASH_SOURCE.test(source)),
      `the policy allows scripts from more than the build's assets and inline scripts: ${policy}`
    ).toEqual([`${new URL(baseUrl).host}/assets/`, `${new URL(baseUrl).host}/push-label.js`]);

    const before = await reportsOf(SCRIPT_DIRECTIVES);
    await page.evaluate((src) => {
      const script = document.createElement("script");
      script.src = src;
      document.head.append(script);
    }, `${PROBE_ORIGIN}/csp-probe.js`);
    await expect
      .poll(() => reportsOf(SCRIPT_DIRECTIVES), {
        message: `the server counted no script-src-elem or script-src report after a script from ${PROBE_ORIGIN}`,
      })
      .toBeGreaterThan(before);
  });
});

async function pixelWidth(picture: Locator): Promise<number | undefined> {
  await picture.scrollIntoViewIfNeeded();
  return picture.evaluate((image: HTMLImageElement) =>
    image.complete ? image.naturalWidth : undefined
  );
}

// SLOW(>=2s): it draws a document and a conversation page beside an HTTPS server of its own.
test("no page requests an outside image, whose refusal is reported and counted", async ({
  browser,
}) => {
  const asked: string[] = [];
  const outside = createServer(throwawayCertificate(["127.0.0.1"]), (request, response) => {
    asked.push(request.url ?? "");
    response
      .writeHead(200, { "content-type": "image/png" })
      .end(Buffer.from(ONE_PIXEL_PNG, "base64"));
  });
  const listening = Promise.withResolvers<void>();
  outside.once("error", listening.reject);
  outside.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  try {
    const origin = `https://127.0.0.1:${(outside.address() as AddressInfo).port}`;
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Pictures from three places" });
    const { artifact: own } = await uploadIssueFile(issue.key, {
      bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
      contentType: "image/png",
      name: "own.png",
    });
    const pictures = (from: string) =>
      [
        `![outside](${origin}/${from}.png?marker=carried-out)`,
        `![own](dispatch://${issue.key}/artifact/${own.slug}@v1)`,
        `![inlined](data:image/png;base64,${ONE_PIXEL_PNG})`,
        "Below the pictures.",
      ].join("\n\n");
    const documented = await createIssue({
      project: "CORE",
      spec: pictures("document"),
      title: "A document with the pictures",
    });
    const post = await createMessage(issue.key, { body: pictures("conversation") });

    const alice = await asUser(browser, "alice", { ignoreHTTPSErrors: true });
    try {
      expect((await alice.request.get(`${origin}/control.png`)).status()).toBe(200);
      const page = await alice.newPage();
      await page.addInitScript(recordViolations);
      const before = await reportsOf(new Set(["img-src"]));
      for (const { drawnIn, path } of [
        {
          drawnIn: () => Promise.resolve(documentEditor(page)),
          path: `/issues/${documented.key}/spec`,
        },
        {
          drawnIn: () => openedTurnThread(page, page.locator(`[data-turn="comment:${post.id}"]`)),
          path: `/issues/${issue.key}/conversation`,
        },
      ]) {
        await page.goto(path);
        const scope = await drawnIn();
        await expect(scope.getByText("Below the pictures.").last()).toBeVisible();
        for (const drawn of ["own", "inlined"]) {
          await expect
            .poll(() => pixelWidth(scope.getByRole("img", { name: drawn })), `${drawn} on ${path}`)
            .toBe(1);
        }
        await expect
          .poll(() => pixelWidth(scope.getByRole("img", { name: "outside" })), `outside on ${path}`)
          .toBe(0);
        const refused = (await violationsOf(page)).map(
          ({ blocked, directive, disposition }) =>
            `${disposition} ${directive} ${blockedOrigin(blocked)}`
        );
        expect(new Set(refused), `the refusals on ${path}`).toEqual(
          new Set([`enforce img-src ${origin}`])
        );
      }
      await expect
        .poll(() => reportsOf(new Set(["img-src"])), {
          message: "the server counted no img-src report for each of the two pages",
        })
        .toBeGreaterThanOrEqual(before + 2);
      expect(asked).toEqual(["/control.png"]);
    } finally {
      await alice.close();
    }
  } finally {
    outside.closeAllConnections();
    outside.close();
  }
});

declare global {
  interface Window {
    __uploadRan?: boolean;
  }
}

test("an upload that a browser stored as JavaScript runs neither as a script nor as a worker", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An uploaded script" });
  const source = "globalThis.__uploadRan = true; globalThis.postMessage?.('ran');";
  const { artifact: upload } = await uploadIssueFile(issue.key, {
    bytes: new TextEncoder().encode(source),
    contentType: "text/javascript",
    name: "stored.js",
  });
  const address = `${dashboardOrigin}/api/v2/artifacts/${upload.id}/versions/1`;
  await page.route(address, (route) =>
    route.fulfill({ body: source, contentType: "text/javascript" })
  );
  await page.addInitScript(recordViolations);
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  const outcomes = await page.evaluate(async (src) => {
    const script = await new Promise((resolve) => {
      const element = document.createElement("script");
      element.onload = () => resolve("loaded");
      element.onerror = () => resolve("refused");
      element.src = src;
      document.head.append(element);
    });
    const worker = await new Promise((resolve) => {
      try {
        const started = new Worker(src);
        started.onmessage = () => resolve("ran");
        started.onerror = () => resolve("refused");
      } catch {
        resolve("refused");
      }
    });
    return { ran: window.__uploadRan ?? false, script, worker };
  }, address);
  expect(outcomes).toEqual({ ran: false, script: "refused", worker: "refused" });
  expect(
    (await violationsOf(page)).map(({ blocked, directive }) => `${directive} ${blocked}`).sort()
  ).toEqual([`script-src-elem ${address}`, `worker-src ${address}`]);
});
